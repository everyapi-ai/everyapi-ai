package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/cliout"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/i18n"
	"github.com/everyapi-ai/everyapi-sdk/api"
)

const (
	// mjJobWait bounds how long one invocation waits for a Midjourney job. A fast-mode imagine finishes in about a minute; a relaxed-mode queue can take several.
	mjJobWait = 10 * time.Minute
	// mjPollInterval paces the task fetches while a job runs.
	mjPollInterval = 3 * time.Second
)

// imageMidjourney implements `everyapi image mj`:
//
//	everyapi image mj <prompt> [flags]                 /imagine, wait, save the grid
//	everyapi image mj action <task-id> <action> [flags] press a button of a finished job (u1, v2, reroll, zoom-2x, ...)
//	everyapi image mj wait <task-id> [flags]           wait for an existing job and save its image
//
// Midjourney is a submit-and-poll API (/mj/submit/*, /mj/task/{id}/fetch), not /v1/images/generations, which is why it is its own subcommand rather than a model for -m.
func imageMidjourney(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "help", "--help", "-h":
			cliout.Println(i18n.T("image.mj_usage"))
			return nil
		case "action":
			return mjRun(args[1:], 2)
		case "wait":
			return mjRun(args[1:], 1)
		}
	}
	return mjRun(args, 0)
}

type mjOptions struct {
	words  []string
	outDir string
	group  string
	asJSON bool
}

// parseMjArgs accepts flags anywhere among the positional words, like `everyapi image`. Everything after `--` is positional, which is how a prompt that starts with "action" or a dash is passed.
func parseMjArgs(args []string) (mjOptions, error) {
	var opts mjOptions
	fs := flag.NewFlagSet("image mj", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.outDir, "out", ".", "")
	fs.StringVar(&opts.outDir, "o", ".", "")
	fs.StringVar(&opts.group, "group", "", "")
	fs.BoolVar(&opts.asJSON, "json", false, "")

	var tail []string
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
			return opts, fmt.Errorf("%v\n%s", err, i18n.T("image.mj_usage"))
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		opts.words = append(opts.words, rest[0])
		args = rest[1:]
	}
	opts.words = append(opts.words, tail...)
	return opts, nil
}

// mjRun drives all three forms. positional is the number of leading words that are ids rather than prompt: 0 for imagine, 1 for wait, 2 for action.
func mjRun(args []string, positional int) error {
	opts, err := parseMjArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		cliout.Println(i18n.T("image.mj_usage"))
		return nil
	}
	if err != nil {
		return err
	}
	if positional > 0 && len(opts.words) != positional {
		return errors.New(i18n.T("image.mj_usage"))
	}
	var prompt string
	if positional == 0 {
		prompt, err = mjPrompt(strings.TrimSpace(strings.Join(opts.words, " ")), os.Stdin, term.IsTerminal(int(os.Stdin.Fd())))
		if err != nil {
			return err
		}
	}

	client, err := imageRelayClient(opts.group)
	if err != nil {
		return err
	}
	ctx, stop := cliout.SignalCtx()
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, mjJobWait+imageDownloadWait)
	defer cancel()

	var taskID string
	switch positional {
	case 0:
		taskID, err = client.SubmitMidjourneyImagine(ctx, prompt)
	case 1:
		taskID = opts.words[0]
	case 2:
		taskID, err = mjSubmitAction(ctx, client, opts.words[0], opts.words[1])
	}
	if err != nil {
		return imageRelayErr(err)
	}
	if positional != 1 {
		fmt.Fprintf(os.Stderr, i18n.T("image.mj_submitted")+"\n", cliout.Sanitize(taskID))
	}

	task, err := mjWait(ctx, client, taskID)
	if err != nil {
		return err
	}
	return mjSave(ctx, task, opts)
}

func mjPrompt(prompt string, stdin io.Reader, stdinIsTTY bool) (string, error) {
	if prompt == "" && stdin != nil {
		if stdinIsTTY {
			fmt.Fprint(os.Stderr, i18n.T("image.ask_prompt"))
			line, err := bufio.NewReader(stdin).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return "", fmt.Errorf("read prompt: %w", err)
			}
			prompt = strings.TrimSpace(line)
		} else {
			data, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
			if err != nil {
				return "", fmt.Errorf("read prompt from stdin: %w", err)
			}
			prompt = strings.TrimSpace(string(data))
		}
	}
	if prompt == "" {
		return "", errors.New(i18n.T("image.mj_no_prompt"))
	}
	return prompt, nil
}

// mjSubmitAction resolves a short action name (u1, v3, reroll, zoom-2x) against the source job's own buttons and presses the matching one.
func mjSubmitAction(ctx context.Context, client *api.Client, taskID, name string) (string, error) {
	source, err := client.MidjourneyTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	actions := mjActions(source.Buttons)
	want := strings.ToLower(strings.TrimSpace(name))
	for _, a := range actions {
		if a.name == want {
			return client.SubmitMidjourneyAction(ctx, taskID, a.customID)
		}
	}
	if len(actions) == 0 {
		return "", fmt.Errorf(i18n.T("image.mj_no_actions"), cliout.Sanitize(taskID))
	}
	return "", fmt.Errorf(i18n.T("image.mj_unknown_action"), cliout.Sanitize(taskID), cliout.Sanitize(name), strings.Join(mjActionNames(actions), " "))
}

func mjWait(ctx context.Context, client *api.Client, taskID string) (*api.MidjourneyTask, error) {
	deadline := time.Now().Add(mjJobWait)
	lastProgress := ""
	for {
		task, err := client.MidjourneyTask(ctx, taskID)
		if err != nil {
			return nil, imageRelayErr(err)
		}
		if task.Status == api.MidjourneyStatusFailure {
			return nil, fmt.Errorf(i18n.T("image.mj_failed"), cliout.Sanitize(taskID), cliout.Sanitize(task.FailReason))
		}
		if task.Status == api.MidjourneyStatusSuccess && task.ImageURL != "" {
			return task, nil
		}
		if task.Progress != "" && task.Progress != lastProgress {
			lastProgress = task.Progress
			fmt.Fprintf(os.Stderr, i18n.T("image.mj_progress")+"\n", cliout.Sanitize(task.Progress))
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf(i18n.T("image.mj_timeout"), mjJobWait, cliout.Sanitize(taskID), cliout.Sanitize(taskID))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(mjPollInterval):
		}
	}
}

func mjSave(ctx context.Context, task *api.MidjourneyTask, opts mjOptions) error {
	if err := os.MkdirAll(opts.outDir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	data, err := imageBytes(ctx, api.GeneratedImage{URL: task.ImageURL})
	if err != nil {
		return fmt.Errorf(i18n.T("image.save_failed"), err)
	}
	path, err := writeImageFile(opts.outDir, "everyapi-mj-"+mjFileSafe(task.ID), data)
	if err != nil {
		return fmt.Errorf(i18n.T("image.save_failed"), err)
	}
	names := mjActionNames(mjActions(task.Buttons))

	if opts.asJSON {
		out, _ := json.MarshalIndent(struct {
			TaskID   string   `json:"task_id"`
			Action   string   `json:"action,omitempty"`
			Path     string   `json:"path"`
			ImageURL string   `json:"image_url"`
			Actions  []string `json:"actions"`
		}{task.ID, task.Action, path, task.ImageURL, names}, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	cliout.Printf(i18n.T("image.saved")+"\n", path)
	cliout.Printf(i18n.T("image.mj_task")+"\n", cliout.Sanitize(task.ID))
	if len(names) > 0 {
		cliout.Printf(i18n.T("image.mj_actions")+"\n", strings.Join(names, " "))
		cliout.Printf(i18n.T("image.mj_next")+"\n", fmt.Sprintf("everyapi image mj action %s %s", cliout.Sanitize(task.ID), names[0]))
	}
	return nil
}

// mjFileSafe keeps a task id usable as part of a file name; the gateway's ids are digits, but nothing upstream promises that.
func mjFileSafe(id string) string {
	var b strings.Builder
	for _, r := range id {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "task"
	}
	return b.String()
}

type mjAction struct {
	name     string
	customID string
}

// mjActions names the buttons a job offers that the gateway can press, in Midjourney's own order. The classification mirrors the backend's CoverPlusActionToNormalAction (backend/internal/relay/midjourney/service.go), which maps a customId to the mj_* model that is routed and billed, and the dashboard's lib/midjourney-actions.ts. Buttons it cannot map (Vary Region, Custom Zoom, Animate, bookmarks) need a modal or a model no channel serves, so they are left out.
func mjActions(buttons []api.MidjourneyButton) []mjAction {
	var out []mjAction
	seen := map[string]bool{}
	for _, b := range buttons {
		name := mjActionName(b.CustomID)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, mjAction{name: name, customID: b.CustomID})
	}
	return out
}

func mjActionNames(actions []mjAction) []string {
	names := make([]string, len(actions))
	for i, a := range actions {
		names[i] = a.name
	}
	return names
}

// mjActionName turns a Discord customId into the short name the CLI accepts: u1–u4 and v1–v4 on a grid, reroll, vary-strong / vary-subtle, upscale-subtle / upscale-creative, zoom-2x / zoom-1.5x and pan-left/right/up/down after an upscale. It returns "" for a button the gateway cannot press.
func mjActionName(customID string) string {
	parts := strings.Split(customID, "::")
	if len(parts) < 2 || parts[0] != "MJ" {
		return ""
	}
	action := parts[1]
	if action == "JOB" {
		if len(parts) < 3 {
			return ""
		}
		action = parts[2]
	}
	gridIndex := func() string {
		if len(parts) < 4 {
			return ""
		}
		if n, err := strconv.Atoi(parts[3]); err == nil && n >= 1 && n <= 4 {
			return strconv.Itoa(n)
		}
		return ""
	}
	switch {
	case action == "upsample":
		if i := gridIndex(); i != "" {
			return "u" + i
		}
		return ""
	case strings.Contains(action, "upsample"):
		// upsample_v6_2x_subtle, upsample_v7_2x_creative: the last segment is the mode.
		segs := strings.Split(action, "_")
		return "upscale-" + strings.ToLower(segs[len(segs)-1])
	case action == "variation":
		if i := gridIndex(); i != "" {
			return "v" + i
		}
		return ""
	case action == "high_variation":
		return "vary-strong"
	case action == "low_variation":
		return "vary-subtle"
	case strings.HasPrefix(action, "pan_"):
		return "pan-" + strings.ToLower(strings.TrimPrefix(action, "pan_"))
	case strings.Contains(action, "reroll"):
		return "reroll"
	case action == "Outpaint":
		// MJ::Outpaint::<percent>::1::<hash>: 50 is Zoom Out 2x, 75 is Zoom Out 1.5x.
		if len(parts) < 3 {
			return ""
		}
		switch parts[2] {
		case "50":
			return "zoom-2x"
		case "75":
			return "zoom-1.5x"
		}
		return "zoom-" + parts[2]
	}
	return ""
}
