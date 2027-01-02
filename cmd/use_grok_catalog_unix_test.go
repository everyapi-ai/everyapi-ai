//go:build !windows

package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/everyapi-ai/everyapi-sdk/config"
)

const (
	useGrokCallerEnv = "EVERYAPI_TEST_USE_GROK_CALLER" // runs Use()
	useGrokShimEnv   = "EVERYAPI_TEST_USE_GROK_SHIM"   // stands in for `grok`
)

// TestUseGrokBackendFollowsTheSanitizer launches a stand-in for Grok CLI and reads the model row it is served. A plain launch runs a Grok model on Responses. A --sanitize launch has to stay on Chat Completions, because the sanitizer does not restore placeholders in Responses events: the answer would show placeholder tokens instead of the user's own text.
func TestUseGrokBackendFollowsTheSanitizer(t *testing.T) {
	switch {
	case os.Getenv(useGrokShimEnv) == "1":
		base := os.Getenv("GROK_MODELS_BASE_URL")
		if base == "" {
			return // a flag probe, not the launch
		}
		resp, err := http.Get(base + "/models")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		rows, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("EVERYAPI_TEST_USE_ROWS_FILE"), rows, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	case os.Getenv(useGrokCallerEnv) == "1":
		// tools.Exec never returns, so Use runs in its own process.
		if err := Use(strings.Split(os.Getenv("EVERYAPI_TEST_USE_ARGS"), ",")); err != nil {
			t.Fatal(err)
		}
		return
	}

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{map[string]any{
			"id": "grok-4.5", "owned_by": "xai", "supported_endpoint_types": []string{"openai", "openai-response"},
			"supported_reasoning_efforts": []string{"low", "medium", "high"}, "default_reasoning_effort": "high",
		}}})
	}))
	defer gateway.Close()

	for _, tc := range []struct {
		name, args  string
		wantBackend any
	}{
		{"plain launch", "grok", "responses"},
		{"sanitized launch", "grok,--sanitize", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configRoot := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", configRoot)
			if err := config.Save(&config.Credentials{APIBase: gateway.URL, RelayKey: "sk-everyapi-test"}); err != nil {
				t.Fatal(err)
			}
			shimDir := t.TempDir()
			shim := "#!/bin/sh\n" + useGrokShimEnv + "=1 exec \"$EVERYAPI_TEST_USE_TEST_BINARY\" -test.run=^TestUseGrokBackendFollowsTheSanitizer$\n"
			if err := os.WriteFile(filepath.Join(shimDir, "grok"), []byte(shim), 0o755); err != nil {
				t.Fatal(err)
			}
			rowsPath := filepath.Join(t.TempDir(), "rows.json")

			child := exec.Command(os.Args[0], "-test.run=^TestUseGrokBackendFollowsTheSanitizer$")
			child.Env = append(os.Environ(),
				useGrokCallerEnv+"=1",
				"EVERYAPI_TEST_USE_ARGS="+tc.args,
				"EVERYAPI_TEST_USE_ROWS_FILE="+rowsPath,
				"EVERYAPI_TEST_USE_TEST_BINARY="+os.Args[0],
				"XDG_CONFIG_HOME="+configRoot,
				"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			)
			if out, err := child.CombinedOutput(); err != nil {
				t.Fatalf("use failed: %v\n%s", err, out)
			}

			raw, err := os.ReadFile(rowsPath)
			if err != nil {
				t.Fatalf("grok was never launched: %v", err)
			}
			var catalog struct {
				Data []map[string]any `json:"data"`
			}
			if err := json.Unmarshal(raw, &catalog); err != nil {
				t.Fatal(err)
			}
			if len(catalog.Data) != 1 {
				t.Fatalf("rows = %s", raw)
			}
			if got := catalog.Data[0]["api_backend"]; got != tc.wantBackend {
				t.Errorf("api_backend = %v, want %v", got, tc.wantBackend)
			}
			if catalog.Data[0]["reasoning_efforts"] == nil {
				t.Errorf("the effort menu is missing: %s", raw)
			}
		})
	}
}
