package tools

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestAntigravityEntryRoutesThroughGateway(t *testing.T) {
	tool, err := Lookup("antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if tool.ExecName != "agy" {
		t.Fatalf("ExecName = %q, want agy", tool.ExecName)
	}
	if tool.YoloFlag != "--dangerously-skip-permissions" {
		t.Errorf("YoloFlag = %q", tool.YoloFlag)
	}
	if tool.Native {
		t.Fatal("agy must resolve an EveryAPI relay key like Claude Code, not keep its own Google sign-in")
	}
	if tool.RequiredEndpoint != "gemini" {
		t.Fatalf("RequiredEndpoint = %q, want gemini: agy speaks the native Gemini API", tool.RequiredEndpoint)
	}
	if tool.SupportsTransparent() {
		t.Fatal("agy has no verified transparent adapter")
	}
}

// agy's built-in model ids are not EveryAPI catalogue ids, so the session must boot on a catalogue model registered through customModelsConfig. Everything travels through --settings, which agy applies to the session only; a written settings.json would leak API-key mode into the user's direct `agy` runs.
func TestAntigravityPrepareRegistersCatalogModelsForTheSessionOnly(t *testing.T) {
	tool, err := Lookup("antigravity")
	if err != nil {
		t.Fatal(err)
	}
	extra, err := tool.PrepareWithModels("https://api.everyapi.ai", "secret-relay-key", []Model{
		{ID: "gemini-4-neon-high"}, {ID: "gemini-4-neon-low"}, {ID: "gemini-4-neon-high"}, {ID: " "},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	args := TakePreparedArgs(extra)
	if len(extra) != 0 {
		t.Fatalf("prepare must not add env beyond the argv marker: %#v", extra)
	}
	if len(args) != 4 || args[0] != "--settings" || args[2] != "--model" || args[3] != "gemini-4-neon-high" {
		t.Fatalf("args = %q, want [--settings <inline json> --model gemini-4-neon-high]", args)
	}
	if strings.Contains(args[1], "secret-relay-key") {
		t.Fatal("the relay key must stay in GEMINI_API_KEY, never in argv")
	}
	var settings struct {
		ModelProvider      string  `json:"modelProvider"`
		Model              *string `json:"model"`
		CustomModelsConfig struct {
			CustomModels map[string]struct {
				ModelName string `json:"modelName"`
				Label     string `json:"label"`
			} `json:"customModels"`
		} `json:"customModelsConfig"`
	}
	if err := json.Unmarshal([]byte(args[1]), &settings); err != nil {
		t.Fatalf("settings %q: %v", args[1], err)
	}
	if settings.ModelProvider != "gemini" {
		t.Errorf("modelProvider = %q, want gemini", settings.ModelProvider)
	}
	// agy cannot resolve a custom model selected through the settings key; the flag above is the only working selector.
	if settings.Model != nil {
		t.Errorf("settings must not carry model, got %q", *settings.Model)
	}
	custom := settings.CustomModelsConfig.CustomModels
	if len(custom) != 2 {
		t.Fatalf("customModels = %#v, want the two distinct ids", custom)
	}
	for _, id := range []string{"gemini-4-neon-high", "gemini-4-neon-low"} {
		entry := custom[id]
		if entry.ModelName != "gemini-api://"+id || entry.Label != id {
			t.Errorf("customModels[%q] = %#v", id, entry)
		}
	}
}

// `everyapi use gemini` is the Antigravity launcher under its familiar name, not Google's separate Gemini CLI. #845 made it so and a later registry rewrite split the two again, which sent `use gemini` to Gemini CLI's own sign-in dialog.
func TestGeminiIsAliasOfAntigravity(t *testing.T) {
	for _, name := range []string{"gemini", "Gemini", "GEMINI", "agy", "AGY"} {
		tool, err := Lookup(name)
		if err != nil {
			t.Fatalf("Lookup(%q): %v", name, err)
		}
		if tool != Registry["antigravity"] {
			t.Fatalf("Lookup(%q) = %q (exec %q), want the antigravity entry", name, tool.Name, tool.ExecName)
		}
	}
	if _, registered := Registry["gemini"]; registered {
		t.Fatal(`Registry must not carry a separate "gemini" entry; it would shadow the alias`)
	}
	if slices.Contains(Names(), "gemini") {
		t.Fatal("Names must list antigravity once, not again under its alias")
	}
	for alias, target := range toolAliases {
		if Registry[target] == nil {
			t.Errorf("alias %q points at unregistered tool %q", alias, target)
		}
	}
}
