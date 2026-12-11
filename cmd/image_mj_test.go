package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/everyapi-ai/everyapi-sdk/api"
)

func TestMjActionNameCoversEveryBillableAction(t *testing.T) {
	cases := map[string]string{
		"MJ::JOB::upsample::1::h":                    "u1",
		"MJ::JOB::upsample::4::h":                    "u4",
		"MJ::JOB::variation::3::h":                   "v3",
		"MJ::JOB::reroll::0::h::SOLO":                "reroll",
		"MJ::JOB::high_variation::1::h::SOLO":        "vary-strong",
		"MJ::JOB::low_variation::1::h::SOLO":         "vary-subtle",
		"MJ::JOB::upsample_v6_2x_subtle::1::h::SOLO": "upscale-subtle",
		"MJ::JOB::upsample_v7_2x_creative::1::h":     "upscale-creative",
		"MJ::Outpaint::50::1::h::SOLO":               "zoom-2x",
		"MJ::Outpaint::75::1::h::SOLO":               "zoom-1.5x",
		"MJ::JOB::pan_left::1::h::SOLO":              "pan-left",
		"MJ::JOB::pan_down::1::h::SOLO":              "pan-down",
		// Buttons the gateway cannot press: they need a modal, or no mj_* model serves them.
		"MJ::Inpaint::1::h::SOLO":       "",
		"MJ::CustomZoom::h":             "",
		"MJ::BOOKMARK::h":               "",
		"MJ::JOB::animate_high::1::h":   "",
		"MJ::JOB::variation::9::h":      "",
		"not-a-midjourney-component-id": "",
	}
	for customID, want := range cases {
		if got := mjActionName(customID); got != want {
			t.Errorf("mjActionName(%q) = %q, want %q", customID, got, want)
		}
	}
}

func TestMjActionsKeepOrderAndDropUnpressable(t *testing.T) {
	got := mjActionNames(mjActions([]api.MidjourneyButton{
		{CustomID: "MJ::JOB::upsample::1::h"},
		{CustomID: "MJ::JOB::upsample::2::h"},
		{CustomID: "MJ::JOB::reroll::0::h::SOLO"},
		{CustomID: "MJ::JOB::variation::1::h"},
		{CustomID: "MJ::Inpaint::1::h::SOLO"},
		{CustomID: "MJ::JOB::upsample::1::h"},
	}))
	if strings.Join(got, " ") != "u1 u2 reroll v1" {
		t.Fatalf("actions = %v", got)
	}
}

func TestParseMjArgsAcceptsFlagsAroundTheWords(t *testing.T) {
	opts, err := parseMjArgs([]string{"a", "red", "fox", "-o", "out", "in", "snow", "--json", "--", "--ar", "16:9"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(opts.words, " ") != "a red fox in snow --ar 16:9" || opts.outDir != "out" || !opts.asJSON {
		t.Fatalf("opts = %+v", opts)
	}
}

// mjFakeGateway serves one imagine job (task 1) that finishes on the second fetch, and answers a U2 press on it with task 2.
func mjFakeGateway(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var fetches atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/mj/submit/action":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["taskId"] != "1" || body["customId"] != "MJ::JOB::upsample::2::h" {
				t.Errorf("action body = %v", body)
			}
			_, _ = w.Write([]byte(`{"code":1,"result":"2"}`))
		case r.URL.Path == "/mj/task/1/fetch":
			if fetches.Add(1) < 2 {
				_, _ = w.Write([]byte(`{"id":"1","status":"IN_PROGRESS","progress":"40%"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"1","action":"IMAGINE","status":"SUCCESS","progress":"100%","imageURL":"` + srv.URL + `/img/1.png",
				"buttons":[{"customID":"MJ::JOB::upsample::1::h","label":"U1"},{"customID":"MJ::JOB::upsample::2::h","label":"U2"},{"customID":"MJ::JOB::reroll::0::h::SOLO","emoji":"🔄"}]}`))
		case r.URL.Path == "/mj/task/2/fetch":
			_, _ = w.Write([]byte(`{"id":"2","action":"UPSCALE","status":"SUCCESS","imageURL":"` + srv.URL + `/img/2.png","buttons":[{"customID":"MJ::Outpaint::50::1::h::SOLO"}]}`))
		case r.URL.Path == "/mj/task/3/fetch":
			_, _ = w.Write([]byte(`{"id":"3","status":"FAILURE","failReason":"banned prompt"}`))
		case strings.HasPrefix(r.URL.Path, "/img/"):
			if r.Header.Get("Authorization") != "" {
				t.Errorf("the relay key must not be sent to the image host")
			}
			_, _ = w.Write(pngHeader)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &fetches
}

func TestMjWaitPollsUntilTheJobFinishesAndSaves(t *testing.T) {
	srv, fetches := mjFakeGateway(t)
	client := api.New(srv.URL, "sk-relay")

	task, err := mjWait(context.Background(), client, "1")
	if err != nil {
		t.Fatal(err)
	}
	if fetches.Load() != 2 || task.ImageURL == "" {
		t.Fatalf("fetches=%d task=%+v", fetches.Load(), task)
	}

	dir := t.TempDir()
	if err := mjSave(context.Background(), task, mjOptions{outDir: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "everyapi-mj-1.png")); err != nil {
		t.Fatalf("grid not saved: %v", err)
	}
}

func TestMjSubmitActionPressesTheNamedButton(t *testing.T) {
	srv, fetches := mjFakeGateway(t)
	fetches.Store(5)
	client := api.New(srv.URL, "k")

	id, err := mjSubmitAction(context.Background(), client, "1", "U2")
	if err != nil || id != "2" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	_, err = mjSubmitAction(context.Background(), client, "1", "zoom-2x")
	if err == nil || !strings.Contains(err.Error(), "u1 u2 reroll") {
		t.Fatalf("an unknown action must list the available ones, got %v", err)
	}
}

func TestMjWaitReportsAFailedJob(t *testing.T) {
	srv, _ := mjFakeGateway(t)
	_, err := mjWait(context.Background(), api.New(srv.URL, "k"), "3")
	if err == nil || !strings.Contains(err.Error(), "banned prompt") {
		t.Fatalf("err = %v", err)
	}
}
