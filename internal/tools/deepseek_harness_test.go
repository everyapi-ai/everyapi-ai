package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDeepSeekHarnessPreparationPreservesUserConfigAndWritesPrivateCredential(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DSH_HOME", "")
	dshHome := filepath.Join(home, ".dsh")
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(dshHome, "settings.yaml")
	if err := os.WriteFile(settingsPath, []byte("# keep me\nui:\n  theme: dark\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	credentialsPath := filepath.Join(dshHome, ".credentials.yaml")
	if err := os.WriteFile(credentialsPath, []byte("OTHER_KEY: keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env, err := prepareDeepSeekHarnessWithModels(
		"https://api.everyapi.ai",
		"sk-everyapi-test",
		[]Model{
			{ID: "chat-model", SupportedEndpointTypes: []string{"openai"}},
			{ID: "responses-only", SupportedEndpointTypes: []string{"openai-response"}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(env) != 0 {
		t.Fatalf("env = %#v, want no process credential copy", env)
	}

	settings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# keep me", "theme: dark", "everyapi:", "displayName: EveryAPI",
		"apiKeyEnv: EVERYAPI_API_KEY", "api: openai-completions",
		"baseURL: https://api.everyapi.ai/v1", "id: chat-model",
	} {
		if !strings.Contains(string(settings), want) {
			t.Errorf("settings missing %q:\n%s", want, settings)
		}
	}
	if strings.Contains(string(settings), "responses-only") {
		t.Fatalf("responses-only model leaked into chat-completions config:\n%s", settings)
	}

	credentials, err := os.ReadFile(credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(credentials), "OTHER_KEY: keep") ||
		!strings.Contains(string(credentials), "EVERYAPI_API_KEY: sk-everyapi-test") {
		t.Fatalf("credentials were not merged:\n%s", credentials)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(credentialsPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("credential mode = %v; want 0600", info.Mode().Perm())
		}
	}
}

func TestDeepSeekHarnessDefaultOnlyOnFirstLaunch(t *testing.T) {
	for _, tc := range []struct{ name, existing, want string }{
		{"fresh", "", "everyapi"},
		{"selected by user", "settings.yaml", "personal"},
		{"migrated settings", "profiles", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DSH_HOME", dir)
			path := filepath.Join(dir, "settings.yaml")
			switch tc.existing {
			case "settings.yaml":
				if err := os.WriteFile(path, []byte("agent-default-model:\n  provider: personal\n  model: saved\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "profiles":
				if err := os.Mkdir(filepath.Join(dir, "profiles"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			models := []Model{{ID: "responses", SupportedEndpointTypes: []string{"openai-response"}}, {ID: "chat", SupportedEndpointTypes: []string{"openai"}}}
			for range 2 {
				if _, err := prepareDeepSeekHarnessWithModels("https://api.everyapi.ai", "test", models); err != nil {
					t.Fatal(err)
				}
			}
			settings, err := loadYAMLMapping(path)
			if err != nil {
				t.Fatal(err)
			}
			selection := yamlMapValue(settings, "agent-default-model")
			if tc.want == "" {
				if selection != nil {
					t.Fatal("overrode an existing Harness profile")
				}
				return
			}
			if selection == nil {
				t.Fatal("missing default model")
			}
			wantModel := "chat"
			if tc.want == "personal" {
				wantModel = "saved"
			}
			provider, model := yamlMapValue(selection, "provider"), yamlMapValue(selection, "model")
			if provider == nil || provider.Value != tc.want || model == nil || model.Value != wantModel {
				t.Fatalf("want %s/%s", tc.want, wantModel)
			}
		})
	}
}

func TestDeepSeekHarnessPreparationHonorsDSHHome(t *testing.T) {
	home := t.TempDir()
	dshHome := filepath.Join(t.TempDir(), "custom-dsh")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DSH_HOME", dshHome)

	_, err := prepareDeepSeekHarnessWithModels(
		"https://api.everyapi.ai",
		"sk-everyapi-test",
		[]Model{{ID: "chat-model", SupportedEndpointTypes: []string{"openai"}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"settings.yaml", ".credentials.yaml"} {
		if _, err := os.Stat(filepath.Join(dshHome, name)); err != nil {
			t.Fatalf("custom DSH_HOME missing %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".dsh")); !os.IsNotExist(err) {
		t.Fatalf("default Harness home was unexpectedly created: %v", err)
	}
}

func TestDeepSeekHarnessPreparationRejectsIncompatibleSettingsWithoutOverwriting(t *testing.T) {
	for name, existing := range map[string]string{
		"root section": "llm-pi-ai: keep-me\n",
		"providers":    "llm-pi-ai:\n  providers: [keep, me]\n",
	} {
		t.Run(name, func(t *testing.T) {
			dshHome := t.TempDir()
			t.Setenv("DSH_HOME", dshHome)
			settingsPath := filepath.Join(dshHome, "settings.yaml")
			if err := os.WriteFile(settingsPath, []byte(existing), 0o600); err != nil {
				t.Fatal(err)
			}

			_, err := prepareDeepSeekHarnessWithModels(
				"https://api.everyapi.ai",
				"sk-everyapi-test",
				[]Model{{ID: "chat-model", SupportedEndpointTypes: []string{"openai"}}},
			)
			if err == nil || !strings.Contains(err.Error(), "must be a YAML mapping") {
				t.Fatalf("err = %v, want incompatible mapping error", err)
			}
			body, readErr := os.ReadFile(settingsPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(body) != existing {
				t.Fatalf("settings changed after rejection:\n%s", body)
			}
			if _, statErr := os.Stat(filepath.Join(dshHome, ".credentials.yaml")); !os.IsNotExist(statErr) {
				t.Fatalf("credential file created after rejection: %v", statErr)
			}
		})
	}
}

func TestDeepSeekHarnessPreparationRejectsMissingCompatibleModels(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("DSH_HOME", "")
	_, err := prepareDeepSeekHarnessWithModels(
		"https://api.everyapi.ai",
		"sk-everyapi-test",
		[]Model{{ID: "responses-only", SupportedEndpointTypes: []string{"openai-response"}}},
	)
	if err == nil || !strings.Contains(err.Error(), "OpenAI chat-completions") {
		t.Fatalf("err = %v, want compatible-model error", err)
	}
}

func TestDeepSeekHarnessRegistryUsesOfficialPackageAndWebLauncher(t *testing.T) {
	tool, err := Lookup("deepseek-harness")
	if err != nil {
		t.Fatal(err)
	}
	if tool.ExecName != "dsh" {
		t.Fatalf("ExecName = %q, want dsh", tool.ExecName)
	}
	if tool.InstallCmd != "npm install -g @deepseek-ai/dsh || npm install -g @deepseek-ai/dsh --registry=https://mirrors.cloud.tencent.com/npm/ || npm install -g @deepseek-ai/dsh --registry=https://registry.npmmirror.com" {
		t.Fatalf("InstallCmd = %q", tool.InstallCmd)
	}
	if strings.Join(tool.DefaultArgs, " ") != "web" {
		t.Fatalf("DefaultArgs = %v, want [web]", tool.DefaultArgs)
	}
	if tool.RequiredEndpoint != "openai" || tool.prepareCatalogFn == nil {
		t.Fatalf("registry entry does not configure the EveryAPI provider: %#v", tool)
	}
}

func TestDeepSeekHarnessCredentialDoesNotOutliveLogout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DSH_HOME", "")
	credentialsPath := filepath.Join(home, ".dsh", ".credentials.yaml")

	// Nothing configured yet: the scrub is a no-op rather than an error.
	if err := ScrubDeepSeekHarnessCredential(); err != nil {
		t.Fatalf("scrub with no Harness home: %v", err)
	}

	if _, err := prepareDeepSeekHarnessWithModels("https://api.everyapi.ai", "sk-everyapi-billable", []Model{
		{ID: "chat-model", SupportedEndpointTypes: []string{"openai"}},
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), "sk-everyapi-billable") {
		t.Fatalf("precondition failed: the launch should have persisted the key:\n%s", stored)
	}

	if err := ScrubDeepSeekHarnessCredential(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(credentialsPath); !os.IsNotExist(err) {
		remaining, _ := os.ReadFile(credentialsPath)
		t.Fatalf("a credentials file holding only the EveryAPI key should be removed, got:\n%s", remaining)
	}

	// The provider block is not a credential and stays, so Harness reports an unconfigured provider rather than losing the user's edits.
	settings, err := os.ReadFile(filepath.Join(home, ".dsh", "settings.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settings), "apiKeyEnv: EVERYAPI_API_KEY") {
		t.Errorf("settings.yaml should be untouched by the credential scrub:\n%s", settings)
	}
	if strings.Contains(string(settings), "sk-everyapi-billable") {
		t.Errorf("the key leaked into settings.yaml:\n%s", settings)
	}

	if err := ScrubDeepSeekHarnessCredential(); err != nil {
		t.Fatalf("scrub must be idempotent: %v", err)
	}
}

func TestDeepSeekHarnessScrubKeepsCredentialsBelongingToTheUser(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dshHome := filepath.Join(home, "custom-dsh")
	t.Setenv("DSH_HOME", dshHome)
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	credentialsPath := filepath.Join(dshHome, ".credentials.yaml")
	if err := os.WriteFile(credentialsPath, []byte("ANTHROPIC_API_KEY: user-own\nEVERYAPI_API_KEY: sk-everyapi-billable\nOPENAI_API_KEY: also-user-own\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ScrubDeepSeekHarnessCredential(); err != nil {
		t.Fatal(err)
	}

	remaining, err := os.ReadFile(credentialsPath)
	if err != nil {
		t.Fatalf("a file holding other credentials must survive: %v", err)
	}
	if strings.Contains(string(remaining), "sk-everyapi-billable") || strings.Contains(string(remaining), "EVERYAPI_API_KEY") {
		t.Errorf("EveryAPI entry survived the scrub:\n%s", remaining)
	}
	for _, want := range []string{"ANTHROPIC_API_KEY: user-own", "OPENAI_API_KEY: also-user-own"} {
		if !strings.Contains(string(remaining), want) {
			t.Errorf("scrub removed %q, which belongs to the user:\n%s", want, remaining)
		}
	}
	if info, err := os.Stat(credentialsPath); err != nil {
		t.Fatal(err)
	} else if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("rewritten credentials mode = %v, want 0600", perm)
	}
}

func TestDeepSeekHarnessScrubLeavesAFileWithNoEveryAPIEntryByteForByte(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DSH_HOME", "")
	dshHome := filepath.Join(home, ".dsh")
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	credentialsPath := filepath.Join(dshHome, ".credentials.yaml")
	// Comments and spacing a YAML round-trip would not necessarily reproduce.
	original := "# my keys\n\nANTHROPIC_API_KEY:   user-own\n"
	if err := os.WriteFile(credentialsPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ScrubDeepSeekHarnessCredential(); err != nil {
		t.Fatal(err)
	}

	remaining, err := os.ReadFile(credentialsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(remaining) != original {
		t.Errorf("logout reformatted a file it had nothing to remove from:\ngot:  %q\nwant: %q", remaining, original)
	}
}

func readDeepSeekHarnessCredentials(t *testing.T, path string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(body, &document); err != nil {
		t.Fatalf("credentials are not YAML: %v\n%s", err, body)
	}
	return document
}

func TestDeepSeekHarnessPreparationWritesTheVersionedLayoutToANewFile(t *testing.T) {
	dshHome := filepath.Join(t.TempDir(), "dsh")
	t.Setenv("DSH_HOME", dshHome)
	if _, err := prepareDeepSeekHarnessWithModels("https://api.everyapi.ai", "sk-everyapi-test", []Model{
		{ID: "chat-model", SupportedEndpointTypes: []string{"openai"}},
	}); err != nil {
		t.Fatal(err)
	}
	document := readDeepSeekHarnessCredentials(t, filepath.Join(dshHome, ".credentials.yaml"))
	if document["version"] != 1 {
		t.Errorf("version = %#v, want 1:\n%#v", document["version"], document)
	}
	refs, _ := document["refs"].(map[string]any)
	if refs["EVERYAPI_API_KEY"] != "sk-everyapi-test" {
		t.Errorf("refs.EVERYAPI_API_KEY missing:\n%#v", document)
	}
	if _, ok := document["EVERYAPI_API_KEY"]; ok {
		t.Errorf("Harness 0.2 rejects a top-level reference:\n%#v", document)
	}
}

// Harness 0.2 refused to start on the file earlier builds produced: a versioned document with the key appended at the top level.
func TestDeepSeekHarnessPreparationRepairsAVersionedFileWithATopLevelKey(t *testing.T) {
	dshHome := filepath.Join(t.TempDir(), "dsh")
	t.Setenv("DSH_HOME", dshHome)
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	credentialsPath := filepath.Join(dshHome, ".credentials.yaml")
	original := "version: 1\nrefs:\n  OTHER_KEY: keep\nrecords:\n  client-connection/browser-session:\n    kind: grant\n    payload:\n      version: 1\n      secret: grant-secret\nEVERYAPI_API_KEY: sk-everyapi-stale\n"
	if err := os.WriteFile(credentialsPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareDeepSeekHarnessWithModels("https://api.everyapi.ai", "sk-everyapi-fresh", []Model{
		{ID: "chat-model", SupportedEndpointTypes: []string{"openai"}},
	}); err != nil {
		t.Fatal(err)
	}
	document := readDeepSeekHarnessCredentials(t, credentialsPath)
	for key := range document {
		if key != "version" && key != "refs" && key != "records" {
			t.Errorf("unknown top-level key %q survived:\n%#v", key, document)
		}
	}
	refs, _ := document["refs"].(map[string]any)
	if refs["EVERYAPI_API_KEY"] != "sk-everyapi-fresh" || refs["OTHER_KEY"] != "keep" {
		t.Errorf("refs = %#v", refs)
	}
	records, _ := document["records"].(map[string]any)
	if _, ok := records["client-connection/browser-session"]; !ok {
		t.Errorf("the user's records were dropped:\n%#v", document)
	}
}

func TestDeepSeekHarnessScrubHandlesTheVersionedLayout(t *testing.T) {
	dshHome := filepath.Join(t.TempDir(), "dsh")
	t.Setenv("DSH_HOME", dshHome)
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	credentialsPath := filepath.Join(dshHome, ".credentials.yaml")

	withRecords := "version: 1\nrefs:\n  EVERYAPI_API_KEY: sk-everyapi-billable\nrecords:\n  client-connection/browser-session:\n    kind: grant\n    payload:\n      version: 1\n      secret: grant-secret\n"
	if err := os.WriteFile(credentialsPath, []byte(withRecords), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ScrubDeepSeekHarnessCredential(); err != nil {
		t.Fatal(err)
	}
	document := readDeepSeekHarnessCredentials(t, credentialsPath)
	if _, ok := document["refs"]; ok {
		t.Errorf("an emptied refs section should be dropped:\n%#v", document)
	}
	if _, ok := document["records"]; !ok || document["version"] != 1 {
		t.Errorf("the user's records must survive with the version:\n%#v", document)
	}

	onlyOurs := "version: 1\nrefs:\n  EVERYAPI_API_KEY: sk-everyapi-billable\n"
	if err := os.WriteFile(credentialsPath, []byte(onlyOurs), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ScrubDeepSeekHarnessCredential(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(credentialsPath); !os.IsNotExist(err) {
		t.Errorf("a file holding only the EveryAPI key should be removed")
	}
}
