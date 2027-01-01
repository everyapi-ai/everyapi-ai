package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/everyapi-ai/everyapi-sdk/config"
)

// Transparent mode is the default for Codex and the injected path is the fallback, so a tier that reaches only one of them would look random to the user.
func TestCodexServiceTierSettingReachesEveryGeneratedConfig(t *testing.T) {
	writers := map[string]func(home string) error{
		"transparent": func(home string) error {
			return writeCodexOfficialConfigTOMLWithCatalog(home, "", "gpt-6-astra")
		},
		"injected": func(home string) error {
			return writeCodexConfigTOMLWithCatalog(home, "https://api.everyapi.ai", "", "gpt-6-astra")
		},
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			codexTestHome(t)
			home := t.TempDir()
			// One home across all steps: the last one proves a cleared setting does not survive in the config a previous launch wrote.
			// "default" and " Fast " are what a hand-edited settings.json can hold, since `settings set` never stores either.
			for _, tc := range []struct{ saved, want string }{
				{"", ""}, {"fast", "fast"}, {"ultrafast", "ultrafast"}, {"default", ""}, {" Fast ", "fast"}, {"", ""},
			} {
				if err := config.SaveSettings(&config.Settings{CodexServiceTier: tc.saved}); err != nil {
					t.Fatal(err)
				}
				if err := write(home); err != nil {
					t.Fatalf("setting %q: %v", tc.saved, err)
				}
				var got map[string]any
				if _, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &got); err != nil {
					t.Fatal(err)
				}
				value, present := got["service_tier"]
				if tc.want == "" {
					if present {
						t.Errorf("setting %q: service_tier = %v, want it absent", tc.saved, value)
					}
				} else if value != tc.want {
					t.Errorf("setting %q: service_tier = %v, want %q", tc.saved, value, tc.want)
				}
				if got["model"] != "gpt-6-astra" {
					t.Errorf("setting %q: model = %v, want gpt-6-astra", tc.saved, got["model"])
				}
			}
		})
	}
}

func TestCodexServiceTierSettingRejectsUnknownValue(t *testing.T) {
	codexTestHome(t)
	if err := config.SaveSettings(&config.Settings{CodexServiceTier: "turbo"}); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	err := writeCodexOfficialConfigTOML(home)
	if err == nil || !strings.Contains(err.Error(), "everyapi settings set codex_service_tier") {
		t.Fatalf("error = %v, want one naming the command that fixes it", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config.toml")); !os.IsNotExist(err) {
		t.Errorf("a refused launch still wrote config.toml: %v", err)
	}
}
