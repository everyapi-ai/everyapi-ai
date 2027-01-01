package cmd

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/everyapi-ai/everyapi-sdk/api"
)

var pngHeader = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

func TestParseImageGenerateArgsAcceptsFlagsAroundThePrompt(t *testing.T) {
	opts, err := parseImageGenerateArgs([]string{"a", "red", "fox", "-m", "gpt-image-2", "in", "snow", "-n", "3", "--size", "1536x1024", "-o", "out", "--json"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if opts.prompt != "a red fox in snow" || opts.model != "gpt-image-2" || opts.n != 3 || opts.size != "1536x1024" || opts.outDir != "out" || !opts.asJSON {
		t.Fatalf("opts = %+v", opts)
	}
}

func TestParseImageGenerateArgsTreatsEverythingAfterDoubleDashAsPrompt(t *testing.T) {
	opts, err := parseImageGenerateArgs([]string{"--model", "m", "--", "-n", "is", "part", "of", "it"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if opts.prompt != "-n is part of it" || opts.n != 1 {
		t.Fatalf("opts = %+v", opts)
	}
}

func TestParseImageGenerateArgsReadsPipedPrompt(t *testing.T) {
	opts, err := parseImageGenerateArgs([]string{"-m", "m"}, strings.NewReader("a lighthouse\nat dusk\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	if opts.prompt != "a lighthouse\nat dusk" {
		t.Fatalf("prompt = %q", opts.prompt)
	}
}

func TestParseImageGenerateArgsAsksAtATerminal(t *testing.T) {
	opts, err := parseImageGenerateArgs(nil, strings.NewReader("a fox\nignored second line\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	if opts.prompt != "a fox" {
		t.Fatalf("prompt = %q", opts.prompt)
	}
}

func TestParseImageGenerateArgsRejectsBadInput(t *testing.T) {
	for name, args := range map[string][]string{
		"no prompt":  nil,
		"n too low":  {"p", "-n", "0"},
		"n too high": {"p", "-n", "11"},
		"bad format": {"p", "--format", "yaml"},
		"empty ref":  {"p", "-i", ""},
		"watermark":  {"p", "--watermark", "maybe"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseImageGenerateArgs(args, strings.NewReader(""), false); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
	opts, err := parseImageGenerateArgs([]string{"p", "--format", "json"}, nil, true)
	if err != nil || !opts.asJSON {
		t.Fatalf("--format json: %+v %v", opts, err)
	}
}

func TestImageModelIDsKeepsOnlyImageEndpointsAndDropsMidjourney(t *testing.T) {
	catalog := []api.RelayModel{
		{ID: "gpt-5.5", SupportedEndpointTypes: []string{"openai"}},
		{ID: "imagen-4-standard", SupportedEndpointTypes: []string{"image-generation", "gemini"}},
		{ID: "gpt-image-2", SupportedEndpointTypes: []string{"image-generation", "openai"}},
		{ID: "mj_imagine", SupportedEndpointTypes: []string{"image-generation"}},
	}
	got := imageModelIDs(catalog)
	if strings.Join(got, ",") != "gpt-image-2,imagen-4-standard" {
		t.Fatalf("ids = %v", got)
	}
}

func TestDefaultImageModelFollowsPreferenceThenCatalogue(t *testing.T) {
	if got := defaultImageModel([]string{"aaa-image", "imagen-4-standard", "gpt-image-2"}); got != "gpt-image-2" {
		t.Fatalf("preferred: %q", got)
	}
	if got := defaultImageModel([]string{"aaa-image", "zzz-image"}); got != "aaa-image" {
		t.Fatalf("fallback: %q", got)
	}
	if got := defaultImageModel(nil); got != "" {
		t.Fatalf("empty: %q", got)
	}
}

func TestGenerateImageSetSendsOneRequestPerImage(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	generate := func(_ context.Context, req api.ImageGenerationRequest) ([]api.GeneratedImage, error) {
		if req.N != 0 {
			t.Errorf("n must be left unset on each request, got %d", req.N)
		}
		mu.Lock()
		calls++
		mu.Unlock()
		return []api.GeneratedImage{{URL: "https://img.example/" + req.Prompt}}, nil
	}
	images, failures, err := generateImageSet(context.Background(), generate, api.ImageGenerationRequest{Prompt: "fox", N: 3}, 3)
	if err != nil || len(failures) != 0 {
		t.Fatalf("err=%v failures=%v", err, failures)
	}
	if calls != 3 || len(images) != 3 {
		t.Fatalf("want 3 requests and 3 images, got %d requests, %d images", calls, len(images))
	}
}

func TestGenerateImageSetKeepsPartialResults(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	generate := func(context.Context, api.ImageGenerationRequest) ([]api.GeneratedImage, error) {
		mu.Lock()
		calls++
		failNow := calls == 2
		mu.Unlock()
		if failNow {
			return nil, errors.New("upstream busy")
		}
		return []api.GeneratedImage{{B64JSON: "aGk="}}, nil
	}
	images, failures, err := generateImageSet(context.Background(), generate, api.ImageGenerationRequest{Prompt: "fox"}, 3)
	if err != nil {
		t.Fatalf("partial failure must not fail the run: %v", err)
	}
	if len(images) != 2 || len(failures) != 1 || !strings.Contains(failures[0], "upstream busy") {
		t.Fatalf("images=%d failures=%v", len(images), failures)
	}
}

func TestGenerateImageSetFailsWhenEveryRequestFails(t *testing.T) {
	generate := func(context.Context, api.ImageGenerationRequest) ([]api.GeneratedImage, error) {
		return nil, errors.New("no channel")
	}
	if _, _, err := generateImageSet(context.Background(), generate, api.ImageGenerationRequest{}, 2); err == nil || err.Error() != "no channel" {
		t.Fatalf("want the first request error, got %v", err)
	}
}

func TestImageBytesDecodesEveryResultShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("a result download must not carry credentials")
		}
		_, _ = w.Write(pngHeader)
	}))
	defer srv.Close()
	b64 := base64.StdEncoding.EncodeToString(pngHeader)
	for name, img := range map[string]api.GeneratedImage{
		"base64":   {B64JSON: b64},
		"data url": {URL: "data:image/png;base64," + b64},
		"http url": {URL: srv.URL + "/1.png"},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := imageBytes(context.Background(), img)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != string(pngHeader) {
				t.Fatalf("data = %q", data)
			}
		})
	}
	if _, err := imageBytes(context.Background(), api.GeneratedImage{URL: "file:///etc/passwd"}); err == nil {
		t.Fatal("a non-http URL must be refused")
	}
	if _, err := imageBytes(context.Background(), api.GeneratedImage{}); err == nil {
		t.Fatal("an empty result must be an error")
	}
}

func TestWriteImageFileNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	first, err := writeImageFile(dir, "everyapi-x-1", pngHeader)
	if err != nil {
		t.Fatal(err)
	}
	second, err := writeImageFile(dir, "everyapi-x-1", pngHeader)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(first) != "everyapi-x-1.png" || filepath.Base(second) != "everyapi-x-1-2.png" {
		t.Fatalf("names = %s, %s", first, second)
	}
	if data, _ := os.ReadFile(first); string(data) != string(pngHeader) {
		t.Fatal("first file was modified")
	}
}

func TestImageExtensionSniffsContent(t *testing.T) {
	if imageExtension([]byte("\xff\xd8\xff\xe0")) != ".jpg" {
		t.Fatal("jpeg")
	}
	if imageExtension([]byte("RIFF\x00\x00\x00\x00WEBPVP8 ")) != ".webp" {
		t.Fatal("webp")
	}
	if imageExtension(pngHeader) != ".png" {
		t.Fatal("png")
	}
}

func TestParseImageGenerateArgsCollectsReferencesInOrder(t *testing.T) {
	opts, err := parseImageGenerateArgs([]string{"blend", "-i", "a.png", "both", "--image", "b.jpg", "--watermark=false"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if opts.prompt != "blend both" || strings.Join(opts.references, ",") != "a.png,b.jpg" || opts.watermark == nil || *opts.watermark {
		t.Fatalf("opts = %+v", opts)
	}
	if opts, err = parseImageGenerateArgs([]string{"p"}, nil, true); err != nil || opts.watermark != nil || opts.references != nil {
		t.Fatalf("unset options: %+v %v", opts, err)
	}
}

func TestReadImageReferencesAcceptsOnlyImages(t *testing.T) {
	dir := t.TempDir()
	png, text, huge := filepath.Join(dir, "a.png"), filepath.Join(dir, "fake.png"), filepath.Join(dir, "huge.png")
	for path, data := range map[string][]byte{png: pngHeader, text: []byte("not a picture"), huge: pngHeader} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(huge, maxReferenceBytes+1); err != nil {
		t.Fatal(err)
	}
	references, err := readImageReferences([]string{png})
	if err != nil || len(references) != 1 || references[0].Name != "a.png" || string(references[0].Data) != string(pngHeader) {
		t.Fatalf("references = %+v, err = %v", references, err)
	}
	for _, path := range []string{text, huge, dir, filepath.Join(dir, "missing.png")} {
		if _, err := readImageReferences([]string{png, path}); err == nil {
			t.Errorf("%s was accepted", filepath.Base(path))
		}
	}
}
