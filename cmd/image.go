package cmd

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/cliout"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/i18n"
	"github.com/everyapi-ai/everyapi-sdk/api"
	"github.com/everyapi-ai/everyapi-sdk/config"
)

// imageModelPreference orders the defaults `everyapi image` picks when -m is omitted: general-purpose generators first, so a caller who just wants a picture gets a capable model rather than whichever id sorts first. Ids absent from the caller's catalogue are skipped; when none is present the first catalogue image model is used.
var imageModelPreference = []string{
	"gpt-image-2",
	"gemini-3.1-flash-image",
	"gemini-nano-banana-3",
	"imagen-4-standard",
	"doubao-seedream-5.0-pro",
}

// midjourneyModelRE matches the Midjourney models. They are submit-and-poll jobs on /mj, not /v1/images, so they must never be offered here even if a catalogue tags them as image models.
var midjourneyModelRE = regexp.MustCompile(`(?i)^(midjourney|mj[-_])`)

const (
	maxImagesPerRequest = 10
	imageDownloadLimit  = 64 << 20
	imageDownloadWait   = 2 * time.Minute
	imageRequestWait    = 6 * time.Minute
	maxReferenceBytes   = 20 << 20
)

// Image implements `everyapi image`: generate images through the caller's relay key and save them to disk.
//
//	everyapi image [generate] <prompt> [flags]   generate and save
//	everyapi image models [--group g]            image models the key can route to
//	everyapi image mj <prompt> | action | wait    Midjourney jobs (see image_mj.go)
func Image(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "help", "--help", "-h":
			cliout.Println(i18n.T("image.usage"))
			return nil
		case "models":
			return imageModels(args[1:])
		case "mj", "midjourney":
			return imageMidjourney(args[1:])
		case "generate":
			args = args[1:]
		}
	}
	return imageGenerate(args)
}

type imageGenerateOptions struct {
	prompt  string
	model   string
	n       int
	size    string
	quality string
	outDir  string
	group   string
	asJSON  bool
	// references are the files passed with -i, in the order given.
	references []string
	watermark  *bool
}

// parseImageGenerateArgs accepts flags before, after or between the words of the prompt, so `everyapi image a red fox -m gpt-image-2` works the way it reads. Everything after `--` is prompt text, which is how a prompt starting with a dash is passed.
func parseImageGenerateArgs(args []string, stdin io.Reader, stdinIsTTY bool) (imageGenerateOptions, error) {
	var opts imageGenerateOptions
	fs := flag.NewFlagSet("image", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.model, "model", "", "")
	fs.StringVar(&opts.model, "m", "", "")
	fs.IntVar(&opts.n, "n", 1, "")
	fs.StringVar(&opts.size, "size", "", "")
	fs.StringVar(&opts.quality, "quality", "", "")
	fs.StringVar(&opts.outDir, "out", ".", "")
	fs.StringVar(&opts.outDir, "o", ".", "")
	fs.StringVar(&opts.group, "group", "", "")
	fs.BoolVar(&opts.asJSON, "json", false, "")
	addReference := func(path string) error {
		if path == "" {
			return errors.New("empty path")
		}
		opts.references = append(opts.references, path)
		return nil
	}
	fs.Func("image", "", addReference)
	fs.Func("i", "", addReference)
	fs.Func("watermark", "", func(value string) error {
		on, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("use true or false")
		}
		opts.watermark = &on
		return nil
	})
	format := fs.String("format", "", "")

	var words, tail []string
	for i, arg := range args {
		if arg == "--" {
			tail = args[i+1:]
			args = args[:i]
			break
		}
	}
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return opts, err
			}
			return opts, fmt.Errorf("%v\n%s", err, i18n.T("image.usage"))
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		words = append(words, rest[0])
		args = rest[1:]
	}
	words = append(words, tail...)
	opts.prompt = strings.TrimSpace(strings.Join(words, " "))

	switch *format {
	case "", "text":
	case "json":
		opts.asJSON = true
	default:
		return opts, fmt.Errorf(i18n.T("image.bad_format"), *format)
	}
	if opts.n < 1 || opts.n > maxImagesPerRequest {
		return opts, fmt.Errorf(i18n.T("image.bad_n"), maxImagesPerRequest)
	}
	// A prompt piped in (`echo ... | everyapi image`) keeps long or multi-line text out of the shell's quoting rules and the process list. At a terminal — including the launcher's "generate" entry, which passes no words — ask for it instead.
	if opts.prompt == "" && stdin != nil {
		if stdinIsTTY {
			fmt.Fprint(os.Stderr, i18n.T("image.ask_prompt"))
			line, err := bufio.NewReader(stdin).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return opts, fmt.Errorf("read prompt: %w", err)
			}
			opts.prompt = strings.TrimSpace(line)
		} else {
			data, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
			if err != nil {
				return opts, fmt.Errorf("read prompt from stdin: %w", err)
			}
			opts.prompt = strings.TrimSpace(string(data))
		}
	}
	if opts.prompt == "" {
		return opts, errors.New(i18n.T("image.no_prompt"))
	}
	return opts, nil
}

func imageGenerate(args []string) error {
	opts, err := parseImageGenerateArgs(args, os.Stdin, term.IsTerminal(int(os.Stdin.Fd())))
	if errors.Is(err, flag.ErrHelp) {
		cliout.Println(i18n.T("image.usage"))
		return nil
	}
	if err != nil {
		return err
	}
	// Read the references before anything is sent, so a wrong path never costs a generation.
	references, err := readImageReferences(opts.references)
	if err != nil {
		return err
	}
	client, err := imageRelayClient(opts.group)
	if err != nil {
		return err
	}
	ctx, stop := cliout.SignalCtx()
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, imageRequestWait)
	defer cancel()

	model := opts.model
	if model == "" {
		catalog, err := client.RelayModelCatalog(ctx)
		if err != nil {
			return imageRelayErr(err)
		}
		model = defaultImageModel(imageModelIDs(catalog))
		if model == "" {
			return errors.New(i18n.T("image.no_image_models"))
		}
		fmt.Fprintf(os.Stderr, i18n.T("image.using_model")+"\n", cliout.Sanitize(model))
	}

	if err := os.MkdirAll(opts.outDir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	fmt.Fprintf(os.Stderr, i18n.T("image.generating")+"\n", cliout.Sanitize(model))
	generate := client.GenerateImages
	if len(references) > 0 {
		generate = func(ctx context.Context, req api.ImageGenerationRequest) ([]api.GeneratedImage, error) {
			return client.EditImages(ctx, req, references)
		}
	}
	images, requestFailures, err := generateImageSet(ctx, generate, api.ImageGenerationRequest{
		Model:     model,
		Prompt:    opts.prompt,
		Size:      opts.size,
		Quality:   opts.quality,
		Watermark: opts.watermark,
	}, opts.n)
	if err != nil {
		return imageRelayErr(err)
	}

	stamp := time.Now().Format("20060102-150405")
	type savedImage struct {
		Path          string `json:"path"`
		URL           string `json:"url,omitempty"`
		RevisedPrompt string `json:"revised_prompt,omitempty"`
	}
	saved := make([]savedImage, 0, len(images))
	failures := requestFailures
	for i, img := range images {
		data, err := imageBytes(ctx, img)
		if err != nil {
			failures = append(failures, fmt.Sprintf("#%d: %v", i+1, err))
			continue
		}
		path, err := writeImageFile(opts.outDir, fmt.Sprintf("everyapi-%s-%d", stamp, i+1), data)
		if err != nil {
			failures = append(failures, fmt.Sprintf("#%d: %v", i+1, err))
			continue
		}
		saved = append(saved, savedImage{Path: path, URL: img.URL, RevisedPrompt: img.RevisedPrompt})
	}

	if opts.asJSON {
		out, _ := json.MarshalIndent(struct {
			Model  string       `json:"model"`
			Images []savedImage `json:"images"`
			Errors []string     `json:"errors,omitempty"`
		}{model, saved, failures}, "", "  ")
		fmt.Println(string(out))
	} else {
		for _, img := range saved {
			cliout.Printf(i18n.T("image.saved")+"\n", img.Path)
			if img.RevisedPrompt != "" {
				cliout.Printf("  %s\n", cliout.Sanitize(img.RevisedPrompt))
			}
		}
		for _, f := range failures {
			fmt.Fprintf(os.Stderr, i18n.T("image.save_failed")+"\n", cliout.Sanitize(f))
		}
	}
	if len(saved) == 0 {
		return errors.New(i18n.T("image.nothing_saved"))
	}
	return nil
}

// readImageReferences loads the -i files and refuses anything that is not a picture: some providers ignore an input they cannot read and still bill a text-only result.
func readImageReferences(paths []string) ([]api.ImageReference, error) {
	references := make([]api.ImageReference, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("read reference image: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf(i18n.T("image.bad_reference"), path)
		}
		if info.Size() > maxReferenceBytes {
			return nil, fmt.Errorf(i18n.T("image.reference_too_large"), path, maxReferenceBytes>>20)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read reference image: %w", err)
		}
		if !strings.HasPrefix(http.DetectContentType(data), "image/") {
			return nil, fmt.Errorf(i18n.T("image.bad_reference"), path)
		}
		references = append(references, api.ImageReference{Name: filepath.Base(path), Data: data})
	}
	return references, nil
}

func imageModels(args []string) error {
	fs := flag.NewFlagSet("image models", flag.ContinueOnError)
	group := fs.String("group", "", "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), i18n.T("image.usage"))
	}
	client, err := imageRelayClient(*group)
	if err != nil {
		return err
	}
	catalog, err := client.RelayModelCatalog(cliout.WithCtx())
	if err != nil {
		return imageRelayErr(err)
	}
	ids := imageModelIDs(catalog)
	if *asJSON {
		out, _ := json.MarshalIndent(struct {
			Default string   `json:"default"`
			Models  []string `json:"models"`
		}{defaultImageModel(ids), ids}, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if len(ids) == 0 {
		cliout.Println(i18n.T("image.no_image_models"))
		return nil
	}
	def := defaultImageModel(ids)
	for _, id := range ids {
		marker := "  "
		if id == def {
			marker = "* "
		}
		cliout.Printf("%s%s\n", marker, cliout.Sanitize(id))
	}
	return nil
}

// imageRelayClient resolves the relay key the generation is billed to. The login token cannot relay; the same key `everyapi use` launches tools with does.
func imageRelayClient(group string) (*api.Client, error) {
	creds, err := config.Load()
	if errors.Is(err, config.ErrNoCredentials) {
		return nil, errors.New(i18n.T("auth.not_logged_in"))
	}
	if err != nil {
		return nil, err
	}
	gw := config.ResolveAPIBaseForBase(creds.APIBase)
	key, err := resolveRelayKey(creds, group)
	switch {
	case err == nil:
		return api.New(gw, key), nil
	case errors.Is(err, errNoRelayKeyForGroup):
		return nil, fmt.Errorf(i18n.T("image.no_relay_key_group"), group, api.WebOriginFromBase(gw))
	case errors.Is(err, errNoRelayKey):
		return nil, fmt.Errorf(i18n.T("image.no_relay_key"), api.WebOriginFromBase(gw))
	case api.IsUnauthorized(err):
		return nil, errors.New(i18n.T("auth.session_expired"))
	default:
		return nil, err
	}
}

func imageRelayErr(err error) error {
	if api.IsUnauthorized(err) {
		return errors.New(i18n.T("image.relay_key_rejected"))
	}
	var ae *api.APIError
	if errors.As(err, &ae) && ae.Message != "" {
		return fmt.Errorf("%d: %s", ae.StatusCode, cliout.Sanitize(ae.Message))
	}
	return err
}

// imageModelIDs is the sorted set of catalogue models that answer /v1/images/generations.
func imageModelIDs(catalog []api.RelayModel) []string {
	var ids []string
	for _, m := range catalog {
		if midjourneyModelRE.MatchString(m.ID) {
			continue
		}
		for _, t := range m.SupportedEndpointTypes {
			if t == api.EndpointTypeImageGeneration {
				ids = append(ids, m.ID)
				break
			}
		}
	}
	sort.Strings(ids)
	return ids
}

func defaultImageModel(ids []string) string {
	available := make(map[string]bool, len(ids))
	for _, id := range ids {
		available[id] = true
	}
	for _, id := range imageModelPreference {
		if available[id] {
			return id
		}
	}
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

// maxParallelImageRequests caps how many single-image requests one invocation has in flight, so -n 10 does not trip a per-key rate limit.
const maxParallelImageRequests = 4

// generateImageSet asks for n images as n single-image requests rather than one request with n set. Providers disagree on n: the ChatGPT-backed gpt-image-2 channels ignore it and return one image, and Gemini image models reject anything above 1. One image per request works everywhere and bills the same per image. n is also left unset on each request, because some providers reject an explicit "n":1. Results keep request order. A request that fails is reported in failures as "#i: error" and the rest are still returned; only when every request fails is the first error returned.
func generateImageSet(ctx context.Context, generate func(context.Context, api.ImageGenerationRequest) ([]api.GeneratedImage, error), req api.ImageGenerationRequest, n int) ([]api.GeneratedImage, []string, error) {
	req.N = 0
	if n <= 1 {
		images, err := generate(ctx, req)
		return images, nil, err
	}
	results := make([][]api.GeneratedImage, n)
	errs := make([]error, n)
	sem := make(chan struct{}, maxParallelImageRequests)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i], errs[i] = generate(ctx, req)
		}()
	}
	wg.Wait()

	var images []api.GeneratedImage
	var failures []string
	var firstErr error
	for i := range n {
		if errs[i] != nil {
			if firstErr == nil {
				firstErr = errs[i]
			}
			failures = append(failures, fmt.Sprintf("#%d: %v", i+1, imageRelayErr(errs[i])))
			continue
		}
		images = append(images, results[i]...)
	}
	if len(images) == 0 && firstErr != nil {
		return nil, nil, firstErr
	}
	return images, failures, nil
}

func imageBytes(ctx context.Context, img api.GeneratedImage) ([]byte, error) {
	if img.B64JSON != "" {
		data, err := base64.StdEncoding.DecodeString(img.B64JSON)
		if err != nil {
			return nil, fmt.Errorf("decode base64 image: %w", err)
		}
		return data, nil
	}
	if img.URL == "" {
		return nil, errors.New("the response carried neither a URL nor image data")
	}
	if strings.HasPrefix(img.URL, "data:") {
		comma := strings.IndexByte(img.URL, ',')
		if comma < 0 || !strings.Contains(img.URL[:comma], ";base64") {
			return nil, errors.New("unsupported data URL")
		}
		return base64.StdEncoding.DecodeString(img.URL[comma+1:])
	}
	return downloadImage(ctx, img.URL)
}

// downloadImage fetches a provider-hosted result. No credentials are attached: the URL is the provider's or the gateway's signed link, and the relay key must not travel to whatever host a response names.
func downloadImage(ctx context.Context, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("unsupported image URL %q", cliout.Sanitize(raw))
	}
	ctx, cancel := context.WithTimeout(ctx, imageDownloadWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("download image: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, imageDownloadLimit+1))
	if err != nil {
		return nil, fmt.Errorf("download image: %w", err)
	}
	if len(data) > imageDownloadLimit {
		return nil, fmt.Errorf("image exceeds %d bytes", imageDownloadLimit)
	}
	return data, nil
}

// writeImageFile names the file by its sniffed content type and never overwrites: an existing name gets a numeric suffix, created with O_EXCL so a concurrent run cannot clobber it either.
func writeImageFile(dir, base string, data []byte) (string, error) {
	ext := imageExtension(data)
	for attempt := 0; attempt < 100; attempt++ {
		name := base + ext
		if attempt > 0 {
			name = fmt.Sprintf("%s-%d%s", base, attempt+1, ext)
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			os.Remove(path)
			return "", err
		}
		if err := f.Close(); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("no free file name for %s in %s", base, dir)
}

func imageExtension(data []byte) string {
	switch http.DetectContentType(data) {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/png":
		return ".png"
	}
	return ".png"
}
