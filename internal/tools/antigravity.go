package tools

import (
	"encoding/json"
	"fmt"
	"strings"
)

// antigravityModelURLScheme is agy's custom-model reference scheme. With GOOGLE_GEMINI_BASE_URL set, agy sends everything after the scheme as the Gemini API model id, so `gemini-api://<id>` becomes `POST <base>/v1beta/models/<id>:streamGenerateContent`.
const antigravityModelURLScheme = "gemini-api://"

// prepareAntigravityWithModels routes agy through the gateway's native Gemini API. agy's documented API-key mode (`modelProvider: "gemini"` plus GEMINI_API_KEY) is switched on through `--settings`, which agy applies to this session only and never saves, so the user's own ~/.gemini/antigravity-cli/settings.json and Google sign-in stay untouched for direct `agy` runs. Every catalogue model the gateway serves over the Gemini wire is registered as a custom model labelled by its EveryAPI id, so `/model` inside agy reaches the same set Claude Code sees. The first one becomes the session model through `--model`: Use sorts the remembered or picked model first and gemini-* ids next (sortLaunchModels), because agy's built-in model ids are not EveryAPI catalogue ids. The settings key `model` cannot carry it: agy fails to resolve a custom model selected that way, while the flag resolves it by label. A caller's own `--model` after `--` still wins, since agy keeps the last occurrence.
func prepareAntigravityWithModels(_, _ string, models []Model) (map[string]string, error) {
	settings := map[string]any{"modelProvider": "gemini"}
	customModels := make(map[string]map[string]string, len(models))
	selected := ""
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			continue
		}
		if _, seen := customModels[id]; seen {
			continue
		}
		customModels[id] = map[string]string{
			"modelName": antigravityModelURLScheme + id,
			"label":     id,
		}
		if selected == "" {
			selected = id
		}
	}
	if len(customModels) > 0 {
		settings["customModelsConfig"] = map[string]any{"customModels": customModels}
	}
	body, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encode Antigravity session settings: %w", err)
	}
	argv := []string{"--settings", string(body)}
	if selected != "" {
		argv = append(argv, "--model", selected)
	}
	args, err := json.Marshal(argv)
	if err != nil {
		return nil, fmt.Errorf("encode Antigravity session arguments: %w", err)
	}
	return map[string]string{preparedArgvMarker: string(args)}, nil
}
