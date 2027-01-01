package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReadCodexBundledCatalogReportsWhyCodexFailed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake codex is a shell script")
	}
	for _, tc := range []struct {
		name    string
		stderr  string
		exit    string
		want    string
		exclude string
	}{
		{
			name:    "npm wrapper without its platform package",
			stderr:  "file:///usr/local/lib/node_modules/@openai/codex/bin/codex.js:108\n  throw new Error(\n        ^\n\nError: Missing optional dependency @openai/codex-darwin-x64. Reinstall Codex: npm install -g @openai/codex@latest\n    at findCodexExecutable (codex.js:108:9)\n\nNode.js v26.15.1",
			exit:    "1",
			want:    "exit status 1: Error: Missing optional dependency @openai/codex-darwin-x64. Reinstall Codex: npm install -g @openai/codex@latest",
			exclude: "findCodexExecutable",
		},
		{
			name:    "outdated codex",
			stderr:  "error: unrecognized subcommand 'models'\n\nUsage: codex debug [OPTIONS] <COMMAND>",
			exit:    "2",
			want:    "exit status 2: error: unrecognized subcommand 'models'",
			exclude: "Usage:",
		},
		{
			name:   "no error line",
			stderr: "starting\nBad CPU type in executable\n",
			exit:   "1",
			want:   "exit status 1: Bad CPU type in executable",
		},
		{name: "silent failure", exit: "1", want: "exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\nprintf '%s' \"$FAKE_CODEX_STDERR\" >&2\nexit " + tc.exit + "\n"
			if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("FAKE_CODEX_STDERR", tc.stderr)

			_, err := readCodexBundledCatalog()
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.HasSuffix(err.Error(), tc.want) {
				t.Fatalf("error = %q, want suffix %q", err, tc.want)
			}
			if tc.exclude != "" && strings.Contains(err.Error(), tc.exclude) {
				t.Fatalf("error = %q, must not contain %q", err, tc.exclude)
			}
		})
	}
}

func TestCodexFailureReasonIgnoresNonExitErrors(t *testing.T) {
	if got := codexFailureReason(exec.ErrNotFound); got != "" {
		t.Fatalf("codexFailureReason = %q, want empty", got)
	}
}
