package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/artifactreports"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/cliout"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/cliprompt"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/i18n"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/tools"
	"github.com/everyapi-ai/everyapi-sdk/api"
	"github.com/everyapi-ai/everyapi-sdk/config"
	"github.com/everyapi-ai/everyapi-sdk/sanitizer"
)

// useUsage is split so the prose can embed literal backticks (e.g. "`-- <flag>`") without colliding with the raw-string delimiter.
const useUsage = `everyapi use — launch a third-party CLI routed through EveryAPI

USAGE
  everyapi use [<tool>] [--group <name> | --channel <name>] [--model <id>] [--sanitize] [--transparent[=false]] [-- tool args...]

ARGUMENTS
	<tool>                 claude | codex | opencode | mimo-code | gemini | antigravity
	                       aider | goose | crush | cline | openclaw | continue
	                       kilo | pi | vibe | copilot | droid | openhands
	                       forge | llxprt | grok
	                       qwen-code | kimi-code
	                       hermes | librefang
	                       open-webui | pi-web | pi-harness | deepseek-harness
                         Omit to open an interactive picker over installed tools.

FLAGS
  --group <name>         Relay via the key bound to that routing group.
  --channel <name>       Alias of --group.
  (bare --group/--channel, no value) → interactive picker over your
                         enabled keys' routing groups.
  --model <id>           choose the model for this launch, and remember it.
						 Model-selected tools skip their native picker.
                         codex/opencode boot on it — it is written into their
                         process-scoped config. claude boots on it through its
                         own --model; a remembered choice (not an explicit one)
                         yields to the project's .claude settings and to
                         --resume/--continue.
                         '--model default' (the first entry in claude's picker)
                         leaves claude on its own default, which follows the
                         newest Opus the key can route instead of pinning one
                         version. Every model-selected tool remembers the
                         choice per tool and reuses it without asking; only its
                         first launch, or one whose remembered model this key
                         can no longer route, opens EveryAPI's picker, where
                         unavailable Claude models stay visible but disabled.
                         A model set through the tool's own model environment
                         variable wins for that launch and is not remembered.
                         A bare --model (no value) reopens that picker on
                         demand, along with the reasoning-level step.
                         grok and antigravity/agy receive the validated
                         selection through their own --model flag; agy also gets
                         the catalog through session-only --settings, where
                         /model switches between its models.
  --sanitize             Opt in to the local sanitizer proxy (masks detected secrets before they reach the gateway). Off by default — the mask/restore step corrupts coding-agent sessions; for non-agentic SDK traffic use the standalone 'everyapi proxy' instead.
  --transparent[=false]  Transparent mode keeps the tool on its vendor's
                         official API origin and relays registered model routes
                         through a process-scoped local TLS connector, so the
                         EveryAPI relay key never reaches the child's env or
						 config. ON BY DEFAULT for codex. Claude uses the injected
						 API-key path by default because Claude Code can interpret
						 transparent placeholder auth as a disabled subscription.
						 LibreFang uses its native integration instead.
						 Pass --transparent to opt in; Claude defaults to
						 API-key injection. Pass --transparent=false to force
						 the injected path for tools that default to transparent.
						 Other routed tools use their documented injected path.
  --                     End of everyapi's option parsing; remaining args are
                         forwarded verbatim to the tool's argv.

Safety preferences: on the first interactive launch, everyapi asks whether to
enable dangerous mode (and, for Codex, whether to bypass hook trust review).
Your choices are saved in settings.json and reused without prompting. The
prompt defaults to Yes, but no dangerous option is enabled before you confirm.

Terminal preference: the first interactive launch asks whether to use the native terminal or a persistent tmux session, then saves 'terminal_mode' in settings.json. Tmux launches expose the session name and attach command to every client. Codex, Claude Code, OpenCode, and Kilo receive the EveryAPI Artifact delivery standard on every launch — turn it off with 'everyapi settings set artifact_reports false', which stops the agent publishing a completion report on its own without disabling 'everyapi artifacts' — plus proactive tmux context when applicable. A bare Codex resume reattaches the sole live tmux session for the same project instead of starting a duplicate; dead EveryAPI sessions are pruned before launch. A non-interactive launch always uses the native terminal. Change it later with 'everyapi settings set terminal_mode native|tmux'.

EXAMPLES
  everyapi use claude                  (API-key routing by default)
  everyapi use claude --transparent
  everyapi use codex --channel byteplus
  everyapi use codex -- resume          (reattach the sole live project tmux, otherwise open the current-directory picker)
  everyapi use opencode --model gpt-5
	 everyapi use mimo-code --model mimo-v2.5-pro
	 everyapi use continue --model gpt-5
	 everyapi use kilo --model gpt-5
	 everyapi use pi --model gpt-5
	 everyapi use vibe --model gpt-5
	 everyapi use copilot --model gpt-5
	 everyapi use droid --model gpt-5
	 everyapi use openhands --model gpt-5
	 everyapi use forge --model gpt-5
	 everyapi use llxprt --model gpt-5
  everyapi use grok
  everyapi use qwen-code              (official Qwen Code; pick a model)
  everyapi use kimi-code --model kimi-k2.5
  everyapi use claude -- --model opus
  everyapi use claude --model          (pick, then remember it)
  everyapi use claude --model claude-opus-4-8
  everyapi use hermes                  (pick a model interactively)
  everyapi use hermes --model gpt-5.1  (skip the picker)
	 everyapi use librefang               (native credential process)
	 everyapi use open-webui               (start a configured local server)
	 everyapi use pi-web                   (start Pi's browser UI on 127.0.0.1:30141)
	 everyapi use pi-harness               (start the plugin-first Pi Harness web UI on 127.0.0.1:30142)
`

// Use is the buyer onboarding bridge: verify credentials, configure the tool's env vars to point at EveryAPI, exec into the tool.
//
// Usage:
//
//	everyapi use <tool>            (the registered tools are listed in useUsage, which TestUseUsageListsEveryRegisteredTool keeps in step with tools.Names(); an enumeration here would be a second copy to forget) everyapi use            (no arg → interactive picker over installed tools) everyapi use claude --group byteplus   (relay through the key bound to the "byteplus" group instead of the default key; --channel is an alias for --group) everyapi use claude --channel  (bare --group/--channel, no value → interactive picker over the routing groups your enabled keys are bound to) everyapi use claude --sanitize (opt in to the local sanitizer proxy, which is off by default; it chains behind the transparent connector when explicitly selected) everyapi use claude --transparent (opt in to transparent mode) everyapi use claude --transparent=false (force the injected gateway Base URL + relay key path) everyapi use claude -- --dangerously-skip-permissions (everything after `--` is forwarded verbatim to the tool's argv)
//
// Flags may appear before or after the tool name; a value attached with `=` (`--channel=byteplus`) is always explicit. Space form (`--channel team-a`) consumes the next token as the value unless it's another flag or a known tool name — so `everyapi use claude --channel` opens the picker while `--channel team-a claude` is explicit. A group literally named like a registered tool needs the `=` form when it appears before the tool positional. A bare `--` ends everyapi's option parsing; everything after is forwarded raw to the tool — use it for tool flags like claude's `--dangerously-skip-permissions` or codex's `--dangerously-bypass-*`.
func Use(args []string) error {
	var err error
	args, err = consumeTmuxUseArgs(args)
	if err != nil {
		return err
	}
	return use(args, true)
}

// The launch preflight is split in two because the two halves belong on
// opposite sides of the tool picker, and both belong before
// relaunchUseInTerminal. That relaunch replaces the user's terminal with a tmux
// client whose only window runs the re-entered `use`, so an error raised after
// it is written to a pane tmux destroys the instant that process exits: the user
// is left with the launch banner, tmux's own "[exited]", and a reattach hint for
// a session that no longer exists — never the line that says what to fix.
//
// The rule both halves keep: if a launch cannot succeed and we can know that
// from local state alone, say so before anything is prompted for and before the
// terminal is handed away. Prompts that need the answer to be made *inside* the
// session — the group picker, the installer offer — stay on the far side.

// useCredentialPreflight runs the checks that do not need to know which tool was
// asked for, so it can sit ahead of the tool picker: being told to log in should
// not cost the user a scroll through a tool list first.
func useCredentialPreflight(group string, pickGroup bool) (*config.Credentials, error) {
	creds, err := config.Load()
	if errors.Is(err, config.ErrNoCredentials) {
		return nil, errors.New(i18n.T("auth.not_logged_in"))
	}
	if err != nil {
		return nil, err
	}
	// OAuth2 (relay-key) logins carry no management credential, so the per-group relay-key lookup (uncached ListTokens path) 401s and the downstream handler mistranslates that into "session expired — re-login", which re-login cannot fix. Refuse --group/--channel up front with an actionable message. The default-group path works off the cached relay key, so only guard when a group was explicitly requested (flag value or the interactive picker).
	if creds.OAuthClientID != "" && (group != "" || pickGroup) {
		return nil, errors.New(i18n.T("use.relay_key_mode_group"))
	}
	return creds, nil
}

// useToolPreflight resolves the tool and rejects every argument combination the
// registry alone proves cannot work. Each check here is a pure function of the
// parsed arguments and the tool's own metadata — no network, no prompts — which
// is what makes them safe to run before the boundary and wrong to run after it.
func useToolPreflight(toolName string, extraArgs []string, model string, transparentFlag *bool, sanitize bool) (*tools.Tool, error) {
	t, err := tools.Lookup(toolName)
	if err != nil {
		return nil, err
	}
	// Checked against the raw extraArgs, before toolArgsForLaunch rewrites them.
	if unavailable := nativeUnavailableModelArgument(t, extraArgs); unavailable != "" {
		return nil, fmt.Errorf(
			"model %q cannot be selected through %s's native flags; choose an available model with `everyapi use %s --model <id>` before `--`",
			unavailable, t.ExecName, t.ExecName,
		)
	}
	// A tool with no transparent adapter has no third-party origin to preserve. Defaulting silently keeps the injected path for such a tool, but an explicit --transparent still fails: the user asked for something that cannot be delivered.
	if transparentFlag != nil && *transparentFlag {
		if !t.SupportsTransparent() {
			return nil, fmt.Errorf("transparent mode is not supported for %s", t.Name)
		}
		// Same principle applied to the network: when ALL_PROXY is the user's only proxy variable neither side reads it, so transparent mode strands every request. The default path downgrades with a note (see below); an explicit --transparent fails loudly, because silently doing something other than what was asked is worse.
		if envVar := allProxyOnlyEgressVar(); envVar != "" {
			return nil, fmt.Errorf(
				"--transparent cannot use the proxy configured in %s: the local\n"+
					"connector resolves proxies the way Go does, which ignores %s. Set\n"+
					"HTTPS_PROXY instead, or drop --transparent to launch through the\n"+
					"gateway Base URL.", envVar, envVar)
		}
	}
	// --model applies to tools EveryAPI picks a model for: hermes and the official qwen-code/kimi-code clients (ModelEnv), plus the clients whose boot model EveryAPI can steer without an env var (claude, codex, opencode, grok, and antigravity — see toolRemembersModel).
	if model != "" && t.ModelEnv == "" && !toolRemembersModel(t) {
		return nil, fmt.Errorf(i18n.T("use.model_unsupported"), t.ExecName, t.ExecName)
	}
	if t.Native && sanitize {
		return nil, fmt.Errorf("--sanitize is not supported for native %s", t.ExecName)
	}
	return t, nil
}

// use owns the launch flow. persistModelSelection is false only for Connect's
// benchmark candidates: an experiment may select six models concurrently, and
// none of them should race to become the user's normal next-launch default.
func use(args []string, persistModelSelection bool) error {
	return useWithRouting(args, persistModelSelection, false)
}

// DesktopUse launches one catalog entry without prompting for a tool or accepting arbitrary flags.
func DesktopUse(args []string) error {
	if len(args) != 1 || tools.Registry[args[0]] == nil {
		return errors.New(i18n.T("use.usage"))
	}
	return useWithRouting(args, true, true)
}

func useWithRouting(args []string, persistModelSelection, desktop bool) error {
	if wantsUseHelp(args) {
		cliout.Println(useUsage)
		return nil
	}

	toolName, group, pickGroup, sanitize, transparentFlag, extraArgs, model, pickModel, err := parseUseArgsWithTransparent(args)
	if err != nil {
		return err
	}
	creds, err := useCredentialPreflight(group, pickGroup)
	if err != nil {
		return err
	}
	// Desktop account launches explicitly request the auto key. OAuth credentials are already bound to their relay key and reject group selection.
	if desktop && creds.OAuthClientID == "" {
		group = "auto"
		args = []string{toolName, "--group", group}
	}
	if toolName == "" {
		toolName, err = interactivePicker()
		if err != nil {
			return err
		}
		args = useArgsWithSelectedTool(args, toolName)
	}
	t, err := useToolPreflight(toolName, extraArgs, model, transparentFlag, sanitize)
	if err != nil {
		return err
	}
	if err := relaunchUseInTerminal(args); err != nil {
		return err
	}

	// Top the account switch up once per launch, before anything reads it. Placed after the terminal
	// relaunch so a tmux launch pays for it in the child that actually builds the tool config, not twice.
	// Best-effort and bounded: see internal/artifactreports.
	artifactreports.Refresh(cliout.WithCtx())

	// The gateway to dial: settings.gateway_region is applied here (not just at login) so `everyapi settings set gateway_region cn/global` takes effect without a re-login. creds.APIBase stays the login value — login is its only author — so the RelayKey cache Save below never rewrites the stored api_base. A self-hosted --api-base survives because ResolveAPIBaseForBase returns a non-official creds base as-is.
	gw := config.ResolveAPIBaseForBase(creds.APIBase)

	if pickGroup {
		group, err = pickGroupInteractive(creds)
		if err != nil {
			return err
		}
	}

	extraArgs = toolArgsForLaunch(t, extraArgs)
	// Claude Code defaults to the injected API-key path. Its official-origin
	// client can interpret the connector placeholder as Anthropic subscription
	// auth and reject the launch before the request reaches EveryAPI. Other
	// tools retain their registry-defined transparent default.
	transparent := t.SupportsTransparent() && t.TransparentByDefault()
	if transparentFlag != nil {
		transparent = *transparentFlag
	}
	// When ALL_PROXY is the user's only proxy variable, neither side honors it: http.ProxyFromEnvironment ignores ALL_PROXY so the connector dials direct, and TransparentEnv strips it from the child. On a network where direct egress is firewalled that hangs every request. Defaulting must not break a setup that works today, so fall back to the injected path, where the child reads ALL_PROXY itself exactly as before. Only the default path reaches here — an explicit --transparent was already refused in useToolPreflight.
	if transparent {
		if envVar := allProxyOnlyEgressVar(); envVar != "" {
			cliout.Printf(
				"Note: %s is your only proxy setting, which the transparent connector does\n"+
					"not read — launching %s on the injected path instead.\n", envVar, t.ExecName)
			transparent = false
		}
	}

	// Preflight: if the tool's binary isn't on PATH, offer to run its installer. This runs BEFORE the relay-key probe + sanitizer boot so a buyer who's never installed the agent doesn't pay for two network round-trips just to hit "not installed" at the very end. Non-interactive callers (CI, piped stdin) get the original ErrToolNotFound — we're not going to start writing to npm's global prefix from a script that didn't ask for it.
	if err := ensureToolInstalled(t); err != nil {
		return err
	}
	maybeNotifyClaudeUpdate(toolName)
	if t.Native {
		// --sanitize on a native tool was already refused in useToolPreflight.
		return launchNativeTool(t, extraArgs)
	}

	// The device-auth access token can't relay (it's a management credential); resolve the account's relay API key instead.
	relayKey, err := resolveRelayKey(creds, group)
	if err != nil {
		if errors.Is(err, errNoRelayKey) && group == "" {
			relayKey, err = createDefaultRelayKeyInteractive(creds)
		}
	}
	if err != nil {
		if errors.Is(err, errNoRelayKeyForGroup) {
			return fmt.Errorf(
				"no enabled relay API key in group %q on your account. Create an\n"+
					"API key assigned to that group in the EveryAPI dashboard (%s),\n"+
					"then run 'everyapi auth login' again — or drop --group/--channel to use\n"+
					"the default key.",
				group, api.WebOriginFromBase(gw))
		}
		if errors.Is(err, errNoRelayKey) {
			return fmt.Errorf(i18n.T("use.no_relay_key_long"), api.WebOriginFromBase(gw))
		}
		// A 401 here means the management token expired while resolving the relay key (the uncached path calls ListTokens with it). Surface the actionable "re-login" line instead of the raw "look up relay API key: 401 …" wrap, which doesn't tell the user what to do.
		if api.IsUnauthorized(err) {
			return errors.New(i18n.T("auth.session_expired"))
		}
		return err
	}

	// Confirm the relay key actually works before exec'ing the tool. /v1/models runs the same TokenAuth/ValidateUserToken as the real traffic, so a 401 here means the tool would just loop on "401 Invalid token" (invalid / expired / disabled / out of quota key) with no hint why. Bail with an actionable message. Only a definitive 401 is fatal: non-401 probe errors (network, 5xx, the transient SystemPerformanceCheck gate) are left to the tool's own retry — false-blocking a working setup on a flaky probe is worse than letting it through.
	//
	relayDirectory, catalogErr := api.New(gw, relayKey).GetRelayModelDirectory(cliout.WithCtx())
	var relayCatalog []api.RelayModel
	if relayDirectory != nil {
		relayCatalog = promotionalRelayCatalog(relayDirectory)
	}
	if catalogErr != nil && api.IsUnauthorized(catalogErr) {
		invalidateCachedKeyOnReject(creds, group)
		return relayKeyRejectedErr(t.ExecName, gw)
	}
	if catalogErr == nil && relayDirectory != nil && relayDirectory.PromotionalOnly {
		requiredGroup := requiredPromotionalRouteGroup(relayDirectory.RequiredGroup)
		if group != "" && group != requiredGroup {
			return fmt.Errorf(i18n.T("use.promotional_only_group"), cliout.Sanitize(requiredGroup))
		}
		cliout.Printf(i18n.T("use.promotional_only")+"\n", cliout.Sanitize(requiredGroup))
	}
	if toolInvocationNeedsEndpoint(extraArgs) {
		if catalogErr != nil {
			return fmt.Errorf("load live model catalog for %s: %w", t.ExecName, catalogErr)
		}
		if len(relayCatalog) == 0 {
			return fmt.Errorf("no models are available for %s with this relay key/group", t.ExecName)
		}
	}
	if catalogErr == nil && t.RequiredEndpoint != "" && toolInvocationNeedsEndpoint(extraArgs) &&
		!catalogSupportsToolEndpoint(relayCatalog, t) {
		// Written for the person holding the key, not the operator: the usual cause is an auto key whose exclusions leave only route groups that serve another vendor's models, and "add a channel" is not something a buyer can do.
		return fmt.Errorf(i18n.T("use.no_tool_models"), t.ExecName, api.WebOriginFromBase(gw))
	}
	// The launch succeeds here, but on models the user may not expect: Connect always launches with the auto key, so someone who narrowed that key to a GPT-only route group and clicks Claude gets Claude Code on GPT models. Say so before the client opens rather than leave them to find out from its /model picker.
	if catalogErr == nil && toolInvocationNeedsEndpoint(extraArgs) && claudeRunsOnBridgeOnly(t, relayCatalog) {
		cliout.Println(i18n.T("use.claude_bridge_only"))
	}

	// Resolve the upstream model for tools EveryAPI picks for (Hermes, Qwen Code, and Kimi Code). Sets t.ModelEnv in this process so the tool's prepareFn reads it when generating its config. Runs after the relay-key probe so we don't prompt for a model only to bail on a dead key, and uses the relay key (not the management token) so the catalog is scoped to what this key/group can actually reach. No-op for claude/codex/grok (ModelEnv == "").
	// Loaded here rather than at the managed boot-model step below because the ModelEnv picker reuses and persists its answer in the same settings.json.
	settings, err := config.LoadSettings()
	if err != nil {
		return err
	}
	if err := resolveRememberedToolModelFromCatalog(t, settings, relayCatalog, catalogErr, model, pickModel, persistModelSelection); err != nil {
		return err
	}

	// Claude resume preflight must run before proxy selection: a polluted transcript is cloned under a fresh ID before the recovered process is launched.
	claudeDir := ""
	var recovery *claudeSessionRecovery
	if t.ExecName == "claude" {
		claudeDir = os.Getenv("CLAUDE_CONFIG_DIR")
		if claudeDir == "" {
			if home, homeErr := os.UserHomeDir(); homeErr == nil {
				claudeDir = filepath.Join(home, ".claude")
			}
		}
		extraArgs, recovery = prepareClaudeSessionRecovery(extraArgs, claudeDir, newClaudeSessionID)
		// A launch abandoned after this point (guard startup failure, a yolo-prompt cancel, a Prepare error) must not leave the freshly minted clone behind as a phantom resumable session. The happy path hands off via tools.Exec, which os.Exec/os.Exits and never runs defers, so the clone survives exactly when the tool runs.
		defer recovery.discard()
		switch {
		case recovery == nil:
		case recovery.GuardOnly:
			cliout.Printf(i18n.T("use.claude_polluted_resume_selfrecovered")+"\n",
				recovery.NewSessionID,
				recovery.Pollution.FirstTimestamp,
			)
		case recovery.Pollution != nil:
			cliout.Printf(i18n.T("use.claude_polluted_resume_recovered")+"\n",
				recovery.OriginalSessionID,
				recovery.Pollution.FirstTimestamp,
				recovery.Pollution.AffectedMessages,
				recovery.NewSessionID,
			)
		default:
			cliout.Printf(i18n.T("use.claude_resume_redirected")+"\n",
				recovery.OriginalSessionID,
				recovery.NewSessionID,
			)
		}
		if tokens, inflated := claudeInflatedResume(extraArgs, claudeDir); inflated {
			cliout.Printf(i18n.T("use.claude_inflated_resume")+"\n", tokens)
		}
	}

	// Sanitizer integration. Off by default — opt in with --sanitize. When on, the proxy intercepts the tool's traffic, masks sensitive substrings before they reach the gateway, and restores them on the way back. It stays off by default because the mask/restore step corrupts coding-agent sessions: the model writes placeholders into code/files that escape the HTTP round-trip and leak into the transcript. 'everyapi proxy' is the home for non-agentic SDK traffic.
	//
	// The proxy runs IN THIS PROCESS (a goroutine on an ephemeral loopback port), and `everyapi use` stays alive as the tool's parent (see tools.Exec). So the proxy's lifetime is exactly the tool's lifetime — no detached daemon, no pid file, no shared instance, and therefore none of the cross-session orphaning that a shared 127.0.0.1:8888 proxy suffered (kill the session that spawned it and every other session got connection-refused).
	apiBaseForEnv := gw
	connectorUpstream := gw
	// Loopback hops between the tool and the gateway, in the order they are created. Each new hop takes the previous one as its upstream, so traffic traverses them in reverse — see transparentTopology.
	//
	// A launch adds at most ONE hop, however many transforms it enables: the catalogue filter and the sanitizer are content transforms, not transport, so they compose onto a single socket (see modelCatalogTransform). Reach for a second hop only for something that genuinely needs its own listener — the connector needs one because it terminates TLS.
	var relayHops []string
	var modelCatalogProxyStop func()

	// Boot-model selection for the clients that choose a model themselves. Resolved here rather than at the yolo prompt further down because the catalogue the tool is handed depends on it: the chosen model is sorted to position 0, which is where a client that picks for itself looks.
	interactive := cliprompt.IsInteractive()
	bootModel := ""
	if managedBootPickerNeeded(t, extraArgs) && !claudeOwnsBootModel(t, extraArgs, model, pickModel) {
		bootModel, err = resolveRememberedModelWithPersistence(t, settings, relayCatalog, model, pickModel, interactive, persistModelSelection)
		if err != nil {
			return err
		}
	}
	extraArgs = managedBootModelArgs(t, extraArgs, bootModel, settings.ClaudeLongContextEnabled())
	if t.Name == "claude" && bootModel == tools.ClaudeDefaultModel {
		// The argv now carries the family alias; everything below keys on a catalogue id, so it sees the Opus id that alias resolves to.
		bootModel, _ = tools.ClaudeDefaultModelID(launchModelsForTool(t, relayCatalog, ""))
	}

	// Reasoning level, for the clients that have one. Runs after both model paths — the ModelEnv picker above and the managed picker just now — because the levels on offer depend on which model was chosen. Called unconditionally, including for a metadata-only invocation: the call also clears an inherited ReasoningLevelEnv, and skipping it here would let a nested launch forward the outer session's level.
	if err := resolveReasoningLevel(t, settings, relayCatalog, launchedModelID(t, bootModel), interactive, toolInvocationNeedsEndpoint(extraArgs), pickModel); err != nil {
		return err
	}

	// Build the transforms first; hosting them is a separate decision below.
	var (
		catalogTransform func(http.Handler) http.Handler
		catalogLog       *log.Logger
	)
	if toolNeedsFilteredCatalogProxy(t) {
		if filtered := launchModelsForTool(t, relayCatalog, bootModel); len(filtered) > 0 {
			catalogModels := filtered
			var aliases map[string]string
			var withheld []tools.Model
			if t.ExecName == "claude" {
				catalogModels, aliases, withheld = claudeCatalogModels(filtered)
			}
			if t.Name == "grok" && sanitize {
				// The sanitizer restores placeholders in Chat Completions streams but not in Responses events, and it leaves the opt-in card and ID detectors off inside a Responses `input`. A sanitized launch therefore stays on Chat Completions.
				catalogModels = withoutResponsesEndpoint(filtered)
			}
			// The catalogue keeps its own log file whichever socket ends up hosting it: a user chasing a wrong /model picker looks for model-catalog.log, not for whichever hop happened to carry it.
			var closeCatalogLog func()
			catalogLog, closeCatalogLog = loopbackProxyLogger("model-catalog.log")
			defer closeCatalogLog()
			// Record what the catalogue will publish, here rather than at either host. The standalone proxy logs its own bind address, but when the sanitizer hosts the transform — which --sanitize and Claude recovery both make the default — nothing else writes to this file at all, so a user following the comment above found it empty precisely when the catalogue was active. The withheld count is here too: a picker missing a model is exactly what sends someone to this file, and "0 models" with a non-zero withheld count is the difference between a broken filter and a catalogue that is entirely family rows.
			catalogLog.Printf("catalogue: %s publishing %d models, %d aliased, %d withheld as family rows",
				t.ExecName, len(catalogModels), len(aliases), len(withheld))
			catalogTransform = modelCatalogTransform(catalogModels, withheld, aliases, t.Name == "grok", catalogLog)
		}
	}

	guardClaudeRecovery := recovery != nil
	transformsHosted := false
	if sanitize || guardClaudeRecovery {
		proxyAddr, stop, perr := startInProcessSanitizer(gw, sanitize, guardClaudeRecovery, catalogTransform)
		if perr != nil {
			if guardClaudeRecovery {
				return fmt.Errorf("start Claude recovery response guard: %w", perr)
			}
			cliout.Printf(i18n.T("use.sanitizer_warn"), perr)
			cliout.Printf(i18n.T("use.fallback_direct"), gw)
			cliout.Printf("%s", i18n.T("use.fallback_hint"))
			// Falls through to host the catalogue on its own listener below — losing the sanitizer must not silently also lose the catalogue filter, which has nothing to do with why the sanitizer failed.
		} else {
			// Both launch paths route relayed traffic through this server, so its mask/restore, the Claude recovery response guard and the catalogue transform apply regardless of transparent mode. The injected path points the tool straight at it; the transparent path keeps the tool on the vendor origin and makes the connector relay THROUGH it (child -> connector -> transforms -> gateway). Keeping the transforms out of the connector leaves one implementation of the SSE handling instead of two that drift.
			apiBaseForEnv = proxyAddr
			connectorUpstream = proxyAddr
			relayHops = append(relayHops, proxyAddr)
			transformsHosted = true
			// Tear the in-process proxy down if Use returns BEFORE handing off to tools.Exec — a yolo-prompt cancel/EOF, a Prepare error, etc. (defers are function-scoped, so this fires on any such return). On the happy path tools.Exec os.Exits, which skips defers, so the proxy lives for the tool's life.
			defer stop()
		}
	}
	if catalogTransform != nil && !transformsHosted {
		proxyURL, stop, proxyErr := startModelCatalogProxy(gw, catalogTransform, catalogLog)
		if proxyErr != nil {
			return fmt.Errorf("start filtered model catalog for %s: %w", t.ExecName, proxyErr)
		}
		modelCatalogProxyStop = stop
		defer stop()
		apiBaseForEnv = proxyURL
		connectorUpstream = proxyURL
		relayHops = append(relayHops, proxyURL)
	}

	var (
		env                map[string]string
		unsetEnv           []string
		transparentSession *transparentConnectorSession
	)
	if transparent {
		// connectorUpstream may be the sanitizer hop; gw is always the real gateway, which is what the connector's loop guard must validate.
		launch, launchErr := startTransparentLaunch(t, connectorUpstream, gw, relayKey)
		if launchErr != nil {
			return fmt.Errorf("start transparent mode for %s: %w", t.ExecName, launchErr)
		}
		transparentSession = launch.session
		env = launch.env
		unsetEnv = launch.unsetEnv
		// Covers prompt cancellation and prepare failures. On a successful launch ExecWithOptions also runs stop before propagating the child's exit code; stop is idempotent.
		defer transparentSession.stop()
	} else {
		env = t.Env(apiBaseForEnv, relayKey)
		if apiBaseForEnv != gw {
			// The tool is pointed at one of this process's loopback listeners, whichever one ended up hosting the launch's transforms. Keep ambient corporate HTTPS proxies (and a parent Codex connector) from receiving plain HTTP requests intended for it.
			//
			// Keyed on the base URL rather than on which hop was started: the catalogue used to be the only thing that could redirect the tool to loopback, so testing for its stop func was equivalent — it stopped being equivalent once the sanitizer could host the catalogue (leaving that func nil), and it never covered a launch where the sanitizer runs without a catalogue at all.
			//
			// PREPEND rather than replace. mergeEnvRemoving overlays this map onto os.Environ() by key, so assigning a bare loopback list drops whatever the user already had — a corporate NO_PROXY naming internal domains would be silently discarded, and every request the child makes to those hosts (update checks, spawned MCP servers) would be forced back through the corporate proxy.
			exempt := "127.0.0.1,localhost"
			// One ambient value for both spellings: x/net/http/httpproxy reads whichever of the two it finds first, so they must not disagree.
			ambient := strings.TrimSpace(os.Getenv("NO_PROXY"))
			if ambient == "" {
				ambient = strings.TrimSpace(os.Getenv("no_proxy"))
			}
			if ambient != "" {
				exempt += "," + ambient
			}
			env["NO_PROXY"] = exempt
			env["no_proxy"] = exempt
		}
	}
	if err := exposeEveryAPIExecutable(env); err != nil {
		return err
	}
	// Both preference-driven flags below are prepended to argv, and both can already be there without appearing in extraArgs: the `codex` on $PATH may be a wrapper that injects flags of its own before the real binary parses them. The probe asks the binary we are about to exec whether it would accept one more copy. See tools.FlagProbe.
	flagProbe := tools.NewFlagProbe(t)

	if t.Name == "codex" && !containsFlag(extraArgs, codexHookTrustBypassFlag) {
		enable, prefErr := resolveLaunchPreference(
			settings.CodexHookTrustBypass,
			interactive,
			func() (bool, error) {
				return cliprompt.YesNo(
					bufio.NewReader(os.Stdin),
					i18n.T("use.hook_trust_prompt"),
					true,
				)
			},
			func(value bool) error {
				settings.CodexHookTrustBypass = boolPointer(value)
				return config.SaveSettings(settings)
			},
		)
		if prefErr != nil {
			return prefErr
		}
		if enable && flagProbe.Accepts(codexHookTrustBypassFlag) {
			extraArgs = append([]string{codexHookTrustBypassFlag}, extraArgs...)
		}
	}

	// Dangerous-mode prompt. Each tool exposes a single "skip every confirmation" switch — an argv flag (Tool.YoloFlag, claude/codex/gemini/grok) or an env var (Tool.YoloEnv, hermes' HERMES_YOLO_MODE). If the user hasn't already passed the flag via `-- <flags>`, use the persisted choice or ask once on a TTY. The prompt defaults to YES, but the mode stays disabled until the user confirms and the choice is saved.
	yoloAlreadyPassed := t.YoloFlag != "" && containsFlag(extraArgs, t.YoloFlag)
	// A project that states its own permissions policy keeps it: EveryAPI's dangerous-mode preference is global, and injecting the bypass would disarm that policy from outside the project. Said out loud whenever a flag was actually withheld, because a user who answered yes once expects it and would otherwise read its absence as the preference having been lost.
	projectOwnsPermissionMode := claudeOwnsPermissionMode(t, extraArgs) && !yoloAlreadyPassed
	if projectOwnsPermissionMode && announceProjectOwnedPermissionMode(extraArgs, settings.DangerousMode, interactive) {
		cliout.Printf("%s\n", i18n.T("use.claude_project_permissions_owned"))
	}
	if (t.YoloFlag != "" || t.YoloEnv != "") && !yoloAlreadyPassed && !projectOwnsPermissionMode && toolAllowsAutomaticYolo(t, extraArgs) {
		enable, perr := resolveLaunchPreference(
			settings.DangerousMode,
			interactive,
			func() (bool, error) {
				return cliprompt.YesNo(
					bufio.NewReader(os.Stdin),
					fmt.Sprintf(i18n.T("use.yolo_prompt"), t.YoloLabel),
					true,
				)
			},
			func(value bool) error {
				settings.DangerousMode = boolPointer(value)
				return config.SaveSettings(settings)
			},
		)
		if perr != nil {
			return perr
		}
		if enable {
			if t.YoloFlag != "" && flagProbe.Accepts(t.YoloFlag) {
				// Prepend so a user-passed flag after `--` still wins on conflict (last-flag wins in Go's flag and in claude/codex/gemini/grok's argv parsing alike).
				extraArgs = append([]string{t.YoloFlag}, extraArgs...)
			}
			if t.YoloEnv != "" {
				// Set before Prepare()'s overlay, which only adds HERMES_HOME and won't clobber this.
				env[t.YoloEnv] = "1"
			}
		} else if t.YoloEnv != "" {
			// Declined. An env-var tool (hermes) may already have the yolo var exported in the parent environment; mergeEnv passes every ambient var through unless we override it, so without this the pre-exported HERMES_YOLO_MODE=1 would reach the child and yolo would stay ON — the opposite of the user's choice. Force it empty (off under any value-based parse: == "1", != "", ParseBool). Flag tools need no counterpart — their bypass is only ever added to argv on yes.
			env[t.YoloEnv] = ""
		}
	}
	extraArgs = codexWindowsDangerousModeArgs(runtime.GOOS, t, extraArgs)

	// Per-tool pre-exec setup — Codex writes a lifecycle-bound profile/catalog for its persistent EveryAPI-owned CODEX_HOME, and Antigravity receives a session-only --settings overlay that switches agy to API-key mode. Transparent mode uses separate hooks that retain the official provider/origin. Runs AFTER the yolo prompt so a user who Escs out doesn't pay for a file write that's about to be orphaned. Returned env overlays t.Env so the hook can pin CODEX_HOME.
	var extraEnv map[string]string
	if transparent {
		extraEnv, err = t.PrepareTransparentWithModels(launchModelsForTool(t, relayCatalog, bootModel), bootModel)
	} else {
		extraEnv, err = t.PrepareWithModels(apiBaseForEnv, relayKey, launchModelsForTool(t, relayCatalog, bootModel), bootModel)
	}
	if err != nil {
		return fmt.Errorf("prepare %s: %w", t.ExecName, err)
	}
	extraArgs = append(tools.TakePreparedArgs(extraEnv), extraArgs...)
	extraArgs = applyAgentContext(t, extraArgs)
	preparedCleanup := tools.TakePreparedCleanup(extraEnv)
	if preparedCleanup != nil {
		defer preparedCleanup()
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	// Clients whose only documented instruction surface is a user-owned file get a delimited block instead of a process-scoped copy; this is what takes it back out, and it also strips the marker so the child is not handed EveryAPI's bookkeeping as an environment variable.
	//
	// It reads `env`, and only after the overlay above, because that is the one map guaranteed to carry the marker. A managed block is written by the tool's envFn (Goose is the only one today), so the marker arrives in the launch environment, not in Prepare's overlay — taking it from the overlay found nothing to clean on any path at all.
	//
	// The defer does not cover the normal exit: ExecWithOptions supervises the tool and then os.Exits with its status, which skips every deferred call in this function. So the un-patch also travels in the launch cleanup chain — the defer keeps the paths that return before the launch (a prepare failure, a cancelled prompt), the chain keeps the one that never returns, and removeManagedBlock is idempotent, so the two overlapping is fine.
	blockCleanup := tools.TakeManagedBlockCleanup(env)
	if blockCleanup != nil {
		defer blockCleanup()
	}

	// Surface the resolved base URL so an aspiring debugger knows where the requests are heading. One line, just before we hand the terminal over to the tool. The hop addresses are an implementation detail of how this process reaches the gateway — ephemeral ports that differ every launch and mean nothing to someone who just wants to know where their requests are going. Printing them put that detail at the same weight as the destination and made a working launch read as a complicated one. They go to a log instead.
	//
	// Both paths get a record. The injected path needs one just as much: there the address is what the tool receives as its base URL, so without this line nothing connects the tool to the port it is actually talking to.
	switch {
	case transparent:
		// connector.log, where the rest of this path's transport diagnostics already live.
		topologyLog, closeTopologyLog := loopbackProxyLogger("connector.log")
		topologyLog.Printf("launch: %s via %s", t.ExecName,
			transparentTopology(transparentSession.proxyURL, relayHops, gw))
		closeTopologyLog()
	case apiBaseForEnv != gw && catalogLog != nil:
		// The catalogue's own file — on this path it is the transform being hosted, so its log is where someone debugging the launch already looks. A launch with a sanitizer but no catalogue (a tool that needs no model filtering) has no catalogue log to write to; the sanitizer records its own bind address there instead.
		catalogLog.Printf("launch: %s via %s → %s", t.ExecName, apiBaseForEnv, gw)
	}
	// One line, same shape whichever path ran: the tool, and the gateway its traffic ends up at. Transparent mode used to be flagged here, but the marker named an internal transport choice the reader has no way to act on — "transparent" relative to what was never on screen — so a launch that worked read as one that had done something unexplained. Which path carried the traffic is a transport detail, and it is already recorded in connector.log for whoever is actually debugging the hop chain.
	cliout.Printf(i18n.T("use.launching")+"\n", t.Name, gw)
	// Discard any terminal control-sequence reply (e.g. the OSC 11 background-color report a huh picker triggered) still buffered on stdin, so it doesn't leak into the launched tool as phantom input.
	cliprompt.DrainStdin()
	// Taken last, so it records the file as it stands at the moment the tool takes over rather than as it stood before a prompt the user answered on the way here. Left nil for every other tool and for a Claude installation with no readable settings file, so a launch that has nothing else to clean up still reaches the plain Exec below.
	var claudeModelRestore func()
	if claudeModel := snapshotClaudeUserModel(claudeDir); claudeModel != nil {
		claudeModelRestore = claudeModel.restore
	}
	if transparent {
		cleanup := combineCleanups(transparentSession.stop, modelCatalogProxyStop, preparedCleanup, blockCleanup, claudeModelRestore)
		return tools.ExecWithOptions(t, tools.ExecOptions{
			Env:      env,
			UnsetEnv: unsetEnv,
			Args:     extraArgs,
			Cleanup:  cleanup,
		})
	}
	if cleanup := combineCleanups(modelCatalogProxyStop, preparedCleanup, blockCleanup, claudeModelRestore); cleanup != nil {
		return tools.ExecWithOptions(t, tools.ExecOptions{Env: env, Args: extraArgs, Cleanup: cleanup})
	}
	return tools.Exec(t, env, extraArgs)
}

func useArgsWithSelectedTool(args []string, toolName string) []string {
	separator := len(args)
	for i, arg := range args {
		if arg == "--" {
			separator = i
			break
		}
	}
	result := make([]string, 0, len(args)+1)
	result = append(result, args[:separator]...)
	result = append(result, toolName)
	return append(result, args[separator:]...)
}

func applyAgentContext(t *tools.Tool, args []string) []string {
	instructions := tools.AgentInstructions()
	if t == nil || t.Name != "claude" || instructions == "" || !toolInvocationNeedsEndpoint(args) {
		return args
	}
	const flag = "--append-system-prompt"
	lastValue := -1
	lastEquals := -1
	for index := 0; index < len(args); index++ {
		switch {
		case args[index] == flag:
			if index+1 >= len(args) {
				return args
			}
			lastValue = index + 1
			lastEquals = -1
			index++
		case strings.HasPrefix(args[index], flag+"="):
			lastValue = -1
			lastEquals = index
		}
	}
	merged := append([]string(nil), args...)
	appendInstructions := func(existing string) string {
		existing = tools.StripAgentInstructions(existing)
		if existing == "" {
			return instructions
		}
		return existing + "\n\n" + instructions
	}
	switch {
	case lastValue >= 0:
		merged[lastValue] = appendInstructions(merged[lastValue])
		return merged
	case lastEquals >= 0:
		value := strings.TrimPrefix(merged[lastEquals], flag+"=")
		merged[lastEquals] = flag + "=" + appendInstructions(value)
		return merged
	default:
		return append([]string{flag, instructions}, merged...)
	}
}

func combineCleanups(cleanups ...func()) func() {
	active := make([]func(), 0, len(cleanups))
	for _, cleanup := range cleanups {
		if cleanup != nil {
			active = append(active, cleanup)
		}
	}
	if len(active) == 0 {
		return nil
	}
	return func() {
		for i := len(active) - 1; i >= 0; i-- {
			active[i]()
		}
	}
}

// transparentTopology renders the launch path as connector → hops… → gateway.
//
// relayHops arrives in CREATION order, and each hop is created pointing at the previous one as its upstream, so traffic traverses them backwards — the earliest hop built sits last, nearest the gateway. Reversing here rather than at the append sites keeps the collection order matching the code that builds the chain.
//
// Current launches build at most one hop (the transforms share a socket), so the reversal is not observable today. It stays because the invariant it encodes is a property of how hops are constructed, not of how many there happen to be — a second hop added without it would print the chain backwards.
func transparentTopology(connectorURL string, relayHops []string, gateway string) string {
	path := make([]string, 0, len(relayHops)+2)
	path = append(path, connectorURL)
	for i := len(relayHops) - 1; i >= 0; i-- {
		path = append(path, relayHops[i])
	}
	path = append(path, gateway)
	return strings.Join(path, " → ")
}

// toolRemembersModel reports whether EveryAPI both prompts for and persists a boot model for this tool.
//
// Limited to the clients whose boot model EveryAPI can actually steer without a model-specific env var. codex reads a root-level `model` from its isolated config.toml. opencode reads the selection from process-scoped OPENCODE_CONFIG_CONTENT. claude and grok both accept the selected id through their documented --model argument, which managedBootModelArgs adds after selection — for claude the filtered catalogue alone is not enough, since it decides its own boot model and reads GET /v1/models only for its /model picker.
func toolRemembersModel(t *tools.Tool) bool {
	// Keyed on Name, not ExecName, because Name is what persistToolModel uses for the settings entry — and the two differ for three tools already (antigravity/agy, qwen-code/qwen, kimi-code/kimi), so mixing them invites a launch that qualifies under one field and stores under another.
	return t.Name == "claude" || t.Name == "codex" || t.Name == "opencode" || t.Name == "grok" || t.Name == "antigravity"
}

// managedBootPickerNeeded keeps metadata-only invocations of third-party clients independent of model availability. Official Claude Code retains its prior behavior because its picker is not subject to the third-party policy.
func managedBootPickerNeeded(t *tools.Tool, args []string) bool {
	if !toolRemembersModel(t) {
		return false
	}
	return t.Name == "claude" || toolInvocationNeedsEndpoint(args)
}

// resolveRememberedModel returns the model this launch should boot on, and persists it when the user makes a choice.
//
// Precedence: an explicit --model wins, then a remembered choice is reused without prompting, and only a launch with nothing to reuse — or a bare --model asking to re-choose — opens the managed picker. That holds for every tool, official and third-party alike.
//
// Third-party clients used to be forced through the picker on every interactive launch, on the reasoning that a client whose native model schema cannot represent a disabled entry would make unavailable models vanish rather than grey out. That is a discoverability argument, and it was being paid for once per launch forever. It also protected nothing at the point it fired: by the time control reaches the reuse check the remembered id has already survived both modelUnavailableForTool and the live `offered` membership test, so it is known-routable for this key and group. Discovering the greyed-out rows is what a bare --model is for.
//
// Official Claude Code keeps its historical fail-soft behavior because its own catalogue remains authoritative. Third-party clients still treat the picker as a launch policy boundary whenever it does open: cancellation, an all-disabled catalogue, or a stale explicit/remembered model stops the launch instead of falling through to a native default that may select Claude.
func resolveRememberedModel(
	t *tools.Tool,
	settings *config.Settings,
	catalog []api.RelayModel,
	modelFlag string,
	pickModel, interactive bool,
) (string, error) {
	return resolveRememberedModelWithPersistence(t, settings, catalog, modelFlag, pickModel, interactive, true)
}

func resolveRememberedModelWithPersistence(
	t *tools.Tool,
	settings *config.Settings,
	catalog []api.RelayModel,
	modelFlag string,
	pickModel, interactive, persistSelection bool,
) (string, error) {
	remember := func(model string) {
		if persistSelection {
			persistToolModel(settings, t.Name, model)
		}
	}
	available := launchModelsForTool(t, catalog, "")
	offered := make([]string, 0, len(available))
	for _, m := range available {
		offered = append(offered, m.ID)
	}
	// Claude Code's default is routable exactly when the catalogue serves the Opus id it resolves to; it is never in `offered`, because it is a selection rather than a catalogue id.
	routable := func(model string) bool {
		if t.Name == "claude" && model == tools.ClaudeDefaultModel {
			_, served := tools.ClaudeDefaultModelID(available)
			return served
		}
		return slices.Contains(offered, model)
	}

	if modelFlag != "" {
		if modelUnavailableForTool(t, modelFlag) {
			return "", fmt.Errorf("model %q is unavailable to %s", modelFlag, t.ExecName)
		}
		if len(catalog) > 0 && t.Name == "claude" && modelFlag == tools.ClaudeDefaultModel && !routable(modelFlag) {
			return "", fmt.Errorf(
				"claude's default model is not available with this relay key/group: it serves no Opus model for the default to resolve to — run `everyapi use claude --model` to choose from the live list")
		}
		if len(catalog) > 0 && !routable(modelFlag) {
			return "", fmt.Errorf(
				"model %q is not available to %s with this relay key/group — run `everyapi use %s --model` to choose from the live list",
				modelFlag, t.ExecName, t.ExecName)
		}
		remember(modelFlag)
		return modelFlag, nil
	}

	remembered := settings.ToolModel(t.Name)
	if modelUnavailableForTool(t, remembered) {
		remembered = ""
		remember("")
	}
	// A remembered model that the account can no longer route is dropped rather than pinned: the key may have moved group, or the model may be gone.
	if remembered != "" && len(catalog) > 0 && !routable(remembered) {
		remembered = ""
		if t.Name != "claude" {
			remember("")
		}
	}
	// Whatever is left in remembered here is routable for this key and group, so reuse it silently. A bare --model is the one thing that reopens the picker on purpose.
	if remembered != "" && !pickModel {
		return remembered, nil
	}
	if !interactive {
		if t.Name != "claude" && len(catalog) > 0 && len(offered) == 0 {
			return "", fmt.Errorf(i18n.T("use.no_selectable_models"), t.ExecName)
		}
		// Nobody to ask. A scripted or CI launch must never block on a prompt; reuse the remembered model or let the client's filtered catalogue pick.
		return remembered, nil
	}
	if t.Name == "claude" && len(offered) == 0 {
		return remembered, nil
	}
	selected, err := pickManagedModelForTool(t, catalog, remembered)
	if err != nil {
		if t.Name == "claude" {
			// The official client is allowed to retain its own remembered/default selection when its optional picker is cancelled.
			return remembered, nil
		}
		return "", err
	}
	remember(selected)
	return selected, nil
}

func pickManagedModelForTool(t *tools.Tool, catalog []api.RelayModel, preferred string) (string, error) {
	choices := modelPickerChoicesForTool(catalog, t)
	if len(choices) == 0 {
		return "", fmt.Errorf(i18n.T("use.no_selectable_models"), t.ExecName)
	}
	// Claude Code's own default heads the list, so a first launch that just presses Enter keeps the model current instead of freezing today's newest id. Offered only when the catalogue serves the Opus id the default resolves to; without one the default is exactly the unroutable boot model pinning exists to avoid.
	if t.Name == "claude" {
		if id, served := tools.ClaudeDefaultModelID(launchModelsForTool(t, catalog, "")); served {
			choices = append([]toolModelChoice{{
				id:    tools.ClaudeDefaultModel,
				label: fmt.Sprintf(i18n.T("use.claude_default_model_choice"), id),
			}}, choices...)
		}
	}
	labels := make([]string, len(choices))
	disabled := make([]bool, len(choices))
	initial := 0
	for index, choice := range choices {
		labels[index] = choice.id
		if choice.label != "" {
			labels[index] = choice.label
		}
		disabled[index] = choice.unavailable
		if choice.id == preferred {
			initial = index
		}
	}
	idx, err := cliprompt.PickWithDisabled(
		fmt.Sprintf(i18n.T("use.model_picker"), t.ExecName), labels, disabled, initial)
	if err != nil {
		return "", err
	}
	return choices[idx].id, nil
}

// managedBootModelArgs applies a picker selection to clients whose model is steered through argv rather than an environment variable or generated process-scoped config. Raw Grok model flags are rejected before this point, so this is the only model argument that can reach the child.
//
// Claude Code is here because serving it a filtered catalogue does not, on its own, steer the model it boots on. It starts on its own built-in default and consults GET /v1/models for its /model picker, so sorting the selection to position 0 only changes what that picker shows. On an account whose relay key cannot route Claude Code's built-in default the very first request 403s with "该令牌无权访问模型 claude-opus-5" / "this token has no access to model …", which Claude Code surfaces as "Please run /login" — an instruction that cannot fix a model-permission error. Passing the selection through --model makes the remembered choice authoritative on that first request instead of a suggestion the client is free to ignore.
//
// The real upstream id is passed, not the synthetic claude-everyapi-* alias the catalogue publishes for non-claude ids: the alias only has meaning while the catalogue transform is hosted, and the gateway resolves the real id either way (rewriteModelAlias forwards ids it does not recognise untouched). A launch that ends up without the transform therefore still boots on the right model.
func managedBootModelArgs(t *tools.Tool, args []string, bootModel string, claudeLongContext bool) []string {
	if t == nil || bootModel == "" {
		return args
	}
	if t.Name != "grok" && t.Name != "claude" {
		return args
	}
	// Metadata-only invocations take no model and must not grow one, and a caller-supplied --model stays authoritative rather than being duplicated. Grok gets both for free — managedBootPickerNeeded gates it on toolInvocationNeedsEndpoint and its raw model flags are rejected earlier — but Claude's picker is unconditional, so the guard has to live here.
	if t.Name == "claude" && (!toolInvocationNeedsEndpoint(args) || containsFlag(args, "--model")) {
		return args
	}
	if t.Name == "claude" && bootModel == tools.ClaudeDefaultModel {
		return append([]string{"--model", tools.ClaudeDefaultBootModel(claudeLongContext)}, args...)
	}
	if t.Name == "claude" && claudeLongContext {
		// Claude Code selects Anthropic's 1M-context beta from the model string it boots on, so the id that travels here decides the session's context window. Passing the plain id pins an Opus launch to 200K — see tools.ClaudeBootModelWithContextMarker for why Opus and only Opus is marked, and why the marker cannot reach the gateway as a routing id. Off is a real choice, not a fallback: the beta is account-gated upstream, and a key whose channel lacks it rejects every request rather than running short.
		bootModel = tools.ClaudeBootModelWithContextMarker(bootModel)
	}
	return append([]string{"--model", bootModel}, args...)
}

// launchedModelID is the model this launch settled on, whichever path chose it: ModelEnv clients read theirs back out of the environment resolveToolModel exported it into, and the managed-picker clients carry theirs in bootModel.
func launchedModelID(t *tools.Tool, bootModel string) string {
	if t != nil && t.ModelEnv != "" {
		return strings.TrimSpace(os.Getenv(t.ModelEnv))
	}
	return bootModel
}

// resolveReasoningLevel asks which reasoning level to launch at and exports it for the tool's prepare hook to write into the generated config.
//
// It exists because the level is exactly as unrememberable as the model, and for the same reason: Codex records its effort in the lifecycle-bound profile, and pi records its thinking level in the settings.json inside the process-scoped agent dir — both deleted on exit. So a level chosen inside the tool lasts one session, and the launcher is the only place that can hold one across launches.
//
// A tool/model pairing with no level control returns early and prompts for nothing. A remembered level is reused without prompting — interactively too, not just in a script — and a remembered level the current model does not offer (a switch from gpt-5.6-sol's "ultra" to a model that stops at "xhigh") is dropped instead of forwarded, because the tool would reject it or, worse, accept it and send it upstream.
//
// reask is the bare --model that reopens the model picker. It reopens this one too: the level is chosen against a specific model's published steps, so the launch where the model is being reconsidered is exactly the launch where the level is worth reconsidering. There is no separate flag for it, because a level without a model to interpret it is not a thing anyone wants to pick.
//
// It clears ReasoningLevelEnv before deciding anything, because the variable reaches the launched tool's children: a nested `everyapi use codex` inside a pi session that chose "off" would otherwise inherit "off" and write it as codex's model_reasoning_effort, which is not a codex effort at all. Every path below either resolves a level for THIS launch or leaves the variable unset.
func resolveReasoningLevel(
	t *tools.Tool,
	settings *config.Settings,
	catalog []api.RelayModel,
	modelID string,
	interactive, needsEndpoint, reask bool,
) error {
	if err := os.Unsetenv(tools.ReasoningLevelEnv); err != nil {
		return err
	}
	// A metadata-only invocation (`--version`, `--help`) prompts for nothing, for the same reason the model prompts are skipped — but only after the clear above, which is the whole point of running this on that path at all.
	if !needsEndpoint {
		return nil
	}
	// Asked before the catalogue lookup: a client with no level control at all must not pay for a full per-tool model list it will never consult.
	if !tools.SupportsReasoningLevels(t) {
		return nil
	}
	model, ok := launchModelByID(t, catalog, modelID)
	if !ok {
		return nil
	}
	levels, toolDefault := tools.ReasoningLevels(t, model)
	if len(levels) == 0 {
		return nil
	}

	remembered := settings.ToolReasoningLevel(t.Name)
	stale := remembered != "" && !slices.Contains(levels, remembered)
	if stale {
		remembered = ""
	}
	if !interactive {
		if stale {
			persistToolReasoningLevel(settings, t.Name, "")
		}
		if remembered == "" {
			return nil
		}
		return os.Setenv(tools.ReasoningLevelEnv, remembered)
	}
	// Interactive reuse. remembered is non-empty only if it is one of the levels this model publishes, so there is nothing left to confirm.
	if remembered != "" && !reask {
		return os.Setenv(tools.ReasoningLevelEnv, remembered)
	}

	// The cursor starts on the remembered level, then on what the tool would have done by itself, then at the top of the list. Never on an arbitrary entry: a picker whose default answer differs from the no-picker behavior changes what a distracted Enter means.
	//
	// For codex, "what the tool would have done by itself" is the effort recorded in its persistent home, not the vendor's per-model default — inheritPersistentCodexReasoningEffort feeds that value into every launch today, and applySelectedCodexReasoningEffort now outranks it. Without this the first launch after upgrade would show a cursor on codex's own default and turn a distracted Enter into a silent downgrade of an effort the user had already chosen.
	initial := 0
	for _, candidate := range []string{remembered, tools.PersistedReasoningLevel(t), toolDefault} {
		if candidate == "" {
			continue
		}
		if index := slices.Index(levels, candidate); index >= 0 {
			initial = index
			break
		}
	}
	// model.ID came out of launchModelsForTool, which already sanitized it.
	idx, err := cliprompt.PickWithSelected(
		fmt.Sprintf(i18n.T("use.reasoning_picker"), t.ExecName, model.ID), levels, initial)
	if err != nil {
		return err
	}
	// One save, not two: a stale remembered level is overwritten by the pick rather than erased first.
	selected := levels[idx]
	persistToolReasoningLevel(settings, t.Name, selected)
	return os.Setenv(tools.ReasoningLevelEnv, selected)
}

// launchModelByID looks the chosen id up in the catalogue the tool will be handed, so the level step reads the same capability metadata the client will. A miss — an empty id, or a --model the live catalogue does not list — means the pairing's capabilities are unknown, and the caller skips the prompt rather than assuming.
func launchModelByID(t *tools.Tool, catalog []api.RelayModel, modelID string) (tools.Model, bool) {
	if modelID == "" {
		return tools.Model{}, false
	}
	for _, model := range launchModelsForTool(t, catalog, "") {
		if model.ID == modelID {
			return model, true
		}
	}
	return tools.Model{}, false
}

// persistToolReasoningLevel mirrors persistToolModel, including its fail-soft save: not being able to write settings.json is a reason the next launch asks again, not a reason to refuse this one.
func persistToolReasoningLevel(settings *config.Settings, tool, level string) {
	if settings.ToolReasoningLevel(tool) == level {
		return
	}
	settings.SetToolReasoningLevel(tool, level)
	if err := config.SaveSettings(settings); err != nil {
		cliout.Printf("could not save the %s reasoning level (%v); it will be asked again next launch\n", tool, err)
	}
}

// persistToolModel saves the selection so it can be reused as the next launch's default (or silently in a non-interactive launch).
//
// A failed save warns instead of returning an error. Not being able to write settings.json is a reason the NEXT launch will ask again, not a reason to refuse this one — the same rule the rest of this path follows. It is still said out loud, because silently forgetting a choice the user just made would look like the feature is broken.
func persistToolModel(settings *config.Settings, tool, model string) {
	if settings.ToolModel(tool) == model {
		return
	}
	settings.SetToolModel(tool, model)
	if err := config.SaveSettings(settings); err != nil {
		cliout.Printf("could not save the %s model selection (%v); it will be asked again next launch\n", tool, err)
	}
}

func toolNeedsFilteredCatalogProxy(t *tools.Tool) bool {
	return t.ExecName == "claude" || t.Name == "grok" || t.Name == "hermes"
}

func launchNativeTool(t *tools.Tool, args []string) error {
	env, err := nativeLaunchEnv(t)
	if err != nil {
		return err
	}
	if t.YoloFlag != "" && !containsFlag(args, t.YoloFlag) {
		settings, err := config.LoadSettings()
		if err != nil {
			return err
		}
		interactive := cliprompt.IsInteractive()
		// Same project-owned permissions rule as the relayed path above: the native launch reaches the same globally stored preference, so it has to yield to a project policy the same way. No native tool is named "claude" today, so this only arms the rule for one that later is.
		if claudeOwnsPermissionMode(t, args) {
			if announceProjectOwnedPermissionMode(args, settings.DangerousMode, interactive) {
				cliout.Printf("%s\n", i18n.T("use.claude_project_permissions_owned"))
			}
		} else {
			enable, err := resolveLaunchPreference(
				settings.DangerousMode,
				interactive,
				func() (bool, error) {
					return cliprompt.YesNo(
						bufio.NewReader(os.Stdin),
						fmt.Sprintf(i18n.T("use.yolo_prompt"), t.YoloLabel),
						true,
					)
				},
				func(value bool) error {
					settings.DangerousMode = boolPointer(value)
					return config.SaveSettings(settings)
				},
			)
			if err != nil {
				return err
			}
			// Same wrapper hazard as the relayed path: probe before prepending.
			if enable && tools.NewFlagProbe(t).Accepts(t.YoloFlag) {
				args = append([]string{t.YoloFlag}, args...)
			}
		}
	}
	cliout.Printf("%s\n", nativeLaunchNotice(t))
	cliprompt.DrainStdin()
	return tools.Exec(t, env, args)
}

// exposeEveryAPIExecutable gives launched agents a stable way to invoke
// `artifacts share` even when Connect's bundled sidecar is not on PATH.
func exposeEveryAPIExecutable(env map[string]string) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve EveryAPI executable for artifact delivery: %w", err)
	}
	env[tools.CLIPathEnvironment] = executable
	return nil
}

// nativeLaunchEnv preserves each native client's credential boundary. LibreFang additionally consumes EVERYAPI_CLI_PATH as its documented credential-process hook; exporting the same non-secret executable path to every native child keeps the artifact delivery integration available without exposing an EveryAPI relay key.
func nativeLaunchEnv(t *tools.Tool) (map[string]string, error) {
	env := map[string]string{}
	if err := exposeEveryAPIExecutable(env); err != nil {
		return nil, err
	}
	return env, nil
}

func nativeLaunchNotice(t *tools.Tool) string {
	if t.Name == "librefang" {
		return fmt.Sprintf("Launching native %s (LibreFang-owned authentication)", t.ExecName)
	}
	return fmt.Sprintf("Launching native %s (client-owned authentication)", t.ExecName)
}

// createDefaultRelayKeyInteractive is the first-run repair path for device-auth users who can manage their account but have not created a relay API key yet. Scripts keep the explicit error; an interactive shell can mint a default key and continue the launch in the same command.
func createDefaultRelayKeyInteractive(creds *config.Credentials) (string, error) {
	if !cliprompt.IsInteractive() {
		return "", errNoRelayKey
	}
	ok, err := cliprompt.YesNo(
		bufio.NewReader(os.Stdin),
		i18n.T("use.create_relay_key_prompt"),
		true,
	)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New(i18n.T("common.canceled"))
	}
	return createDefaultRelayKey(creds)
}

// The first key an account gets is created in the auto group with cross-group retry, matching the canonical "Auto" key `everyapi token switch` offers: it reaches every model the account can route instead of the single group a plain token is pinned to, and the default resolver prefers it from then on.
//
// The gateway gates that group on the account's tier (validateTokenGroup → CanUserUseAutoGroup) and rejects a create that names it without the grant, so a rejection retries once WITHOUT a group: an account that may not use auto must still come out of first run with a working key. Retrying beats probing the grant first — a probe can go stale between the read and the create, and this spends the extra round-trip only on the accounts that need it. A 401 is not retried; that is a dead session, and the second call would only repeat it.
func createDefaultRelayKey(creds *config.Credentials) (string, error) {
	name := "everyapi-cli-" + time.Now().Format("20060102-150405")
	client := api.ForCredentials(creds)
	req := api.TokenCreate{
		Name:            name,
		ExpiredTime:     api.TokenExpiresNever,
		UnlimitedQuota:  true,
		Group:           api.GroupAuto,
		CrossGroupRetry: true,
	}
	err := client.CreateToken(cliout.WithCtx(), req)
	if err != nil && !api.IsUnauthorized(err) {
		req.Group = ""
		req.CrossGroupRetry = false
		err = client.CreateToken(cliout.WithCtx(), req)
	}
	if err != nil {
		if api.IsUnauthorized(err) {
			return "", errors.New(i18n.T("auth.session_expired"))
		}
		return "", fmt.Errorf(i18n.T("use.create_relay_key_failed"), err)
	}
	cliout.Printf(i18n.T("use.create_relay_key_created")+"\n", name)
	key, err := resolveRelayKey(creds, "")
	if err != nil {
		if api.IsUnauthorized(err) {
			return "", errors.New(i18n.T("auth.session_expired"))
		}
		return "", fmt.Errorf(i18n.T("use.create_relay_key_resolve_failed"), err)
	}
	return key, nil
}

const codexHookTrustBypassFlag = "--dangerously-bypass-hook-trust"

const codexWindowsUnelevatedSandboxOverride = `windows.sandbox="unelevated"`

// codexWindowsDangerousModeArgs works around Codex's native Windows startup
// prompt checking the configured sandbox implementation even when
// --dangerously-bypass-approvals-and-sandbox has already selected full access.
// Selecting the setup-free implementation suppresses that unrelated prompt;
// the bypass flag still controls the effective permissions for this process.
// Prepending the override leaves a caller's later -c value authoritative.
func codexWindowsDangerousModeArgs(goos string, t *tools.Tool, args []string) []string {
	if goos != "windows" || t.Name != "codex" || !containsFlag(args, t.YoloFlag) {
		return args
	}
	return append([]string{"-c", codexWindowsUnelevatedSandboxOverride}, args...)
}

func boolPointer(value bool) *bool { return &value }

// resolveLaunchPreference distinguishes an absent preference from an explicit false. First interactive use asks and persists; scripts default safely off.
func resolveLaunchPreference(
	stored *bool,
	interactive bool,
	ask func() (bool, error),
	persist func(bool) error,
) (bool, error) {
	if stored != nil {
		return *stored, nil
	}
	if !interactive {
		return false, nil
	}
	value, err := ask()
	if err != nil {
		return false, err
	}
	if err := persist(value); err != nil {
		return false, err
	}
	return value, nil
}

// containsFlag reports whether the user already passed `flag` in `--`-trailing args. Matches both `--foo` and `--foo=value` forms. Cheap linear scan — extraArgs is at most a handful of tokens.
func containsFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

// toolAllowsAutomaticYolo reports whether a saved dangerous-mode preference can be applied to this invocation. Kimi Code rejects --yolo together with its non-interactive --prompt/-p mode, so leave prompt runs unmodified. An explicitly supplied conflicting --yolo remains the upstream CLI's error to report; this guard only controls EveryAPI's automatic injection.
func toolAllowsAutomaticYolo(t *tools.Tool, args []string) bool {
	return t.Name != "kimi-code" || (!containsFlag(args, "--prompt") && !containsFlag(args, "-p"))
}

const claudeInflatedSessionThreshold = 100_000

// claudeInflatedResume returns the first cache-creation size recorded for an explicitly resumed Claude session. Claude stores sessions below <config>/projects/<encoded-cwd>/<uuid>.jsonl; searching by UUID also handles sessions created from a different working directory. Read failures are deliberately non-fatal: this is a diagnostic warning, never a launch gate.
func claudeInflatedResume(args []string, claudeDir string) (int64, bool) {
	sessionID := ""
	for i, arg := range args {
		switch {
		case arg == "--resume" || arg == "-r":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				sessionID = args[i+1]
			}
		case strings.HasPrefix(arg, "--resume="):
			sessionID = strings.TrimPrefix(arg, "--resume=")
		}
	}
	if sessionID == "" || strings.ContainsAny(sessionID, `/\\`) || claudeDir == "" {
		return 0, false
	}
	paths, err := filepath.Glob(filepath.Join(claudeDir, "projects", "*", sessionID+".jsonl"))
	if err != nil || len(paths) == 0 {
		return 0, false
	}
	f, err := os.Open(paths[0])
	if err != nil {
		return 0, false
	}
	defer f.Close()

	type record struct {
		Message struct {
			Usage struct {
				CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	scanner := bufio.NewScanner(f)
	// Tool results can make individual transcript records much larger than the Scanner default, even though the first usage record is usually tiny.
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var rec record
		if json.Unmarshal(scanner.Bytes(), &rec) != nil {
			continue
		}
		if tokens := rec.Message.Usage.CacheCreationInputTokens; tokens > 0 {
			return tokens, tokens >= claudeInflatedSessionThreshold
		}
	}
	return 0, false
}

// wantsUseHelp reports whether argv asks for `everyapi use` help.
//
// Stops at `--` so `everyapi use claude -- --help` still forwards --help to the underlying tool. Skips the value token after a space-form --group/--channel so a routing group literally named "help" isn't hijacked as a usage request. Bare `help` only counts as a help command before the tool positional appears — after that it's just a stray arg and `parseUseArgs` will surface the real "two positionals" error.
func wantsUseHelp(args []string) bool {
	toolSeen := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return false
		}
		if a == "--help" || a == "-h" {
			return true
		}
		if a == "--group" || a == "-group" || a == "--channel" || a == "-channel" || a == "--model" || a == "-model" {
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		}
		if a == "help" && !toolSeen {
			return true
		}
		if !strings.HasPrefix(a, "-") {
			toolSeen = true
		}
	}
	return false
}

// startInProcessSanitizer launches the privacy sanitizer proxy as a goroutine in THIS process and returns the loopback URL the tool should use as its API base. Because the proxy shares our process and `everyapi use` stays alive as the tool's parent (see tools.Exec), the proxy lives for exactly the tool's lifetime: when the tool exits, tools.Exec calls os.Exit and the goroutine — and its listener — go with it. No detached daemon, no pid file, no shared instance, so the whole cross-session orphaning class is gone.
//
// Returns an error (caller then falls back to launching directly against the gateway) if the loopback listener can't be bound, the detector config won't load, the proxy can't be constructed, or it doesn't come up healthy in time — a launch with no privacy filter beats no launch at all. Every failure path releases the listener and log handle so a fall-back-to-direct session leaks neither.
//
// On success it also returns a stop func the caller MUST arrange to run if it abandons the launch (see the call site's defer) — that's what releases the goroutine, the bound port, and the log fd on a fall-back-to-direct or an early return before tools.Exec.
func startInProcessSanitizer(upstream string, sanitizeRequests, guardClaudeRecovery bool, middleware func(http.Handler) http.Handler) (string, func(), error) {
	// Bind the loopback listener OURSELVES and hold it. Owning the port end-to-end (rather than picking a free port, closing it, and letting the server re-bind) closes the TOCTOU window: no other process can grab the port in between, so the readiness probe below can only ever reach our own proxy — never a foreign sanitizer that would silently route this session's traffic (and relay key) through another account.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("bind loopback listener: %w", err)
	}
	listen := ln.Addr().String()

	detectors := []sanitizer.Detector{}
	if sanitizeRequests {
		fc, configErr := sanitizer.LoadFileConfig()
		if configErr != nil {
			_ = ln.Close()
			return "", nil, fmt.Errorf("load sanitizer config: %w", configErr)
		}
		detectors = fc.BuildDetectors()
	}
	logger, closeLog := sanitizerLogger()
	// Construct synchronously so a bad config (e.g. a non-loopback / malformed upstream) surfaces to the caller as a real error instead of vanishing into the background goroutine's log file.
	srv, err := sanitizer.New(sanitizer.Config{
		Listen:                    listen,
		UpstreamBase:              upstream,
		Detectors:                 detectors,
		Logger:                    logger,
		GuardClaudeToolCorruption: guardClaudeRecovery,
		// Hosting the launch's other transforms here rather than in front of this server is what keeps the chain flat: one socket carries both, so adding a transform no longer adds a hop.
		Middleware: middleware,
	})
	if err != nil {
		_ = ln.Close()
		closeLog()
		return "", nil, fmt.Errorf("construct sanitizer: %w", err)
	}

	// Serve on the listener we own, for the life of this process.
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(context.Background(), ln) // owns ln; closes it on return
	}()
	// stop unwinds everything: close the listener to make Serve return, wait for the goroutine, then close the log fd. Idempotent enough for our use (a second ln.Close is a harmless error). The happy path never calls it — tools.Exec os.Exits and the goroutine/listener/fd are reclaimed by process exit.
	stop := func() {
		_ = ln.Close()
		<-served
		closeLog()
	}

	// Hand the URL over only once the proxy is actually serving, so the tool doesn't race its first request into a connection-refused.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sanitizerHealthy(listen) {
			return "http://" + listen, stop, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Didn't come up in time: tear down (otherwise a fall-back-to-direct session would leak the goroutine, the bound port, and the fd for its whole, possibly hours-long, duration).
	stop()
	return "", nil, fmt.Errorf("sanitizer did not become healthy on %s within 2s", listen)
}

// loopbackProxyLogger opens ~/.config/everyapi/<name> in append mode and returns a logger writing to it plus a closer for the handle. It backs every in-process loopback hop `everyapi use` can start.
//
// No caller may log to stderr: that stream is shared with the launched tool's interactive TUI and log lines would corrupt the display. So a failure to open the file degrades to discarding rather than falling back to stderr — the hop keeps working, it just stops explaining itself.
//
// EnsureLogPath resolves ~/.config/everyapi and creates it if this is the first command to need it — otherwise a fresh install (where the directory does not exist yet) drops every line on the floor.
func loopbackProxyLogger(name string) (*log.Logger, func()) {
	discard := func() (*log.Logger, func()) { return log.New(io.Discard, "", 0), func() {} }
	path, err := config.EnsureLogPath(name)
	if err != nil {
		return discard()
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return discard()
	}
	return log.New(f, "", log.LstdFlags), func() { _ = f.Close() }
}

// sanitizerLogger writes to sanitizer.log — the same file the standalone `everyapi proxy` writes, so proxy events stay in one spot for the diagnose tooling.
//
// The caller closes the file on a startup-failure path; on success the handle is owned by the long-lived proxy goroutine and reclaimed when the process exits.
func sanitizerLogger() (*log.Logger, func()) {
	return loopbackProxyLogger("sanitizer.log")
}

// sanitizerHealthy is a 250ms probe to /__sanitizer/health. Returns true only on a 200 response — anything else (network error, 404 from some unrelated service occupying the port, 5xx) is treated as "not our proxy".
func sanitizerHealthy(listen string) bool {
	client := &http.Client{Timeout: 250 * time.Millisecond}
	resp, err := client.Get("http://" + listen + "/__sanitizer/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16))
	return strings.TrimSpace(string(body)) == "ok"
}

// parseUseArgs splits `everyapi use` argv into the tool name, the optional routing-group selector, and any args meant for the underlying tool. Hand-rolled instead of stdlib flag because flag stops at the first positional (so `everyapi use claude --channel` would never see the flag) and can't express "flag present but valueless" (the picker trigger).
//
// --group / --channel (and single-dash forms) are aliases. `=value` is an explicit value; an empty `=` or a bare flag opens the picker. Space form consumes the next token as the value unless it's another flag or a known tool name we still need.
//
// A bare `--` is the standard Unix end-of-options marker: every remaining token is appended to extraArgs verbatim and forwarded to the tool. Without `--`, unknown flags are an error — that's the typo-catching surface we don't want to give up just to spare users two characters when they want to pass `--dangerously-skip-permissions`.
func parseUseArgs(args []string) (toolName, group string, pickGroup, sanitize bool, extraArgs []string, model string, pickModel bool, err error) {
	knownTool := func(s string) bool { _, e := tools.Lookup(s); return e == nil }

	var positional []string
	groupSeen := false
	groupHasVal := false
	groupFlagName := ""

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// End of everyapi's option parsing — forward the rest raw.
			if i+1 < len(args) {
				extraArgs = append(extraArgs, args[i+1:]...)
			}
			break
		}
		if !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		val := ""
		hasEq := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			val, name, hasEq = name[eq+1:], name[:eq], true
		}
		switch name {
		case "sanitize":
			// Opt in to the local sanitizer proxy (masks detected secrets before they reach the gateway). Off by default — the mask/restore step leaks placeholders into coding-agent sessions and corrupts them; non-agentic SDK traffic should use the standalone 'everyapi proxy' instead.
			//
			// Honor an attached value so the standard `-flag=false` bool convention works (`--sanitize=false` must DISABLE, not silently enable). A bare `--sanitize` opts in.
			if hasEq {
				b, err := strconv.ParseBool(val)
				if err != nil {
					return "", "", false, false, nil, "", false, fmt.Errorf(i18n.T("use.sanitize_bad_value"), val)
				}
				sanitize = b
				continue
			}
			sanitize = true
		case "model":
			// Pin the upstream model for model-selectable tools, skipping the interactive picker. Validated against the tool's capability after Lookup. `=value` or space form; a bare/empty --model is an error since "no value" already has a meaning (the picker) reached by simply omitting the flag. The space form won't eat a not-yet-seen tool name (`--model hermes`) — that token is the tool, leaving --model dangling (the error path).
			if hasEq {
				if val == "" {
					return "", "", false, false, nil, "", false, errors.New(i18n.T("use.model_needs_value"))
				}
				model = val
				continue
			}
			if i+1 < len(args) {
				nx := args[i+1]
				if !strings.HasPrefix(nx, "-") && !(knownTool(nx) && len(positional) == 0) {
					model = nx
					i++
					continue
				}
			}
			// Bare --model: re-choose. For a ModelEnv tool the model half is what omitting the flag already does; for the clients that remember a model (claude, codex, opencode, grok) it reopens the picker a remembered choice would otherwise skip. It is never purely redundant, because it also travels to resolveReasoningLevel as its reask: a remembered reasoning level is reused silently on every other launch, and this is the only way to reopen that step. An explicit --model= is still an error — an empty value is a typo, not a request to choose.
			pickModel = true
		case "group", "channel":
			if groupFlagName != "" && groupFlagName != name {
				return "", "", false, false, nil, "", false, errors.New("--group and --channel are aliases; use only one")
			}
			groupFlagName = name
			groupSeen = true
			if hasEq {
				if val != "" {
					group, groupHasVal = val, true
				}
				continue
			}
			if i+1 < len(args) {
				nx := args[i+1]
				if !strings.HasPrefix(nx, "-") && !(knownTool(nx) && len(positional) == 0) {
					group, groupHasVal = nx, true
					i++
				}
			}
		default:
			return "", "", false, false, nil, "", false, fmt.Errorf(i18n.T("use.unknown_flag"), a, a)
		}
	}

	if len(positional) > 1 {
		return "", "", false, false, nil, "", false, errors.New(i18n.T("use.usage"))
	}
	if len(positional) == 1 {
		toolName = positional[0]
	}
	pickGroup = groupSeen && !groupHasVal
	return toolName, group, pickGroup, sanitize, extraArgs, model, pickModel, nil
}

// parseUseArgsWithTransparent layers the transparent flag onto the stable parser without changing its long-standing return contract. Tokens after `--` are never inspected, so a tool may receive a flag with the same name verbatim. Like Go boolean flags, the supported forms are a bare flag and an attached =true/false value; repeated flags use the last value.
//
// transparent is tri-state: nil means the user said nothing, so Use applies the per-tool default. A non-nil value is an explicit request, which Use honors even when that means erroring on a tool with no transparent adapter. The distinction lets Claude default to API-key injection while preserving an explicit --transparent request.
func parseUseArgsWithTransparent(args []string) (toolName, group string, pickGroup, sanitize bool, transparent *bool, extraArgs []string, model string, pickModel bool, err error) {
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			filtered = append(filtered, args[i:]...)
			break
		}
		// Only a token that begins with a dash can be the --transparent flag. A bare value — a positional tool name, or the space-form value of --group/--channel/--model — must pass through verbatim, even when it literally reads "transparent"; strings.TrimLeft returns such a token unchanged, so matching it here would eat a routing group named "transparent" (and silently flip on the connector) or swallow a --model value.
		if strings.HasPrefix(a, "-") {
			name := strings.TrimLeft(a, "-")
			if name == "transparent" {
				enabled := true
				transparent = &enabled
				continue
			}
			if strings.HasPrefix(name, "transparent=") {
				value := strings.TrimPrefix(name, "transparent=")
				parsed, parseErr := strconv.ParseBool(value)
				if parseErr != nil {
					return "", "", false, false, nil, nil, "", false, fmt.Errorf("--transparent=%q is not a valid true/false value", value)
				}
				transparent = &parsed
				continue
			}
		}
		filtered = append(filtered, a)
	}
	toolName, group, pickGroup, sanitize, extraArgs, model, pickModel, err = parseUseArgs(filtered)
	return
}

// resolveToolModel pins the upstream model for tools EveryAPI selects a model for (those with Tool.ModelEnv set). It exports the resolved id into t.ModelEnv in THIS process so the tool's prepareFn reads it when generating config. Precedence:
//
//  1. --model <id> (explicit flag) → use it, no prompt.
//  2. t.ModelEnv already set in the environment → respect it, no prompt.
//  3. interactive TTY → model picker over the live gateway catalog.
//  4. non-interactive with nothing set → deterministically select the first chat-capable model in that same live catalog.
//
// A no-op for claude/codex/grok, whose CLIs default the model themselves and route it by name through the gateway.
func resolveToolModel(t *tools.Tool, creds *config.Credentials, relayKey, modelFlag string) error {
	if t.ModelEnv == "" {
		return nil
	}
	// Compatibility wrapper for callers that already made their own explicit selection. Use itself calls resolveToolModelFromCatalog after fetching the live snapshot, so production launches still validate both forms.
	if modelFlag != "" {
		return os.Setenv(t.ModelEnv, modelFlag)
	}
	if os.Getenv(t.ModelEnv) != "" {
		return nil
	}
	directory, err := api.New(config.ResolveAPIBaseForBase(creds.APIBase), relayKey).GetRelayModelDirectory(cliout.WithCtx())
	if directory == nil {
		return resolveToolModelFromCatalog(t, nil, err, modelFlag)
	}
	return resolveToolModelFromCatalog(t, promotionalRelayCatalog(directory), err, modelFlag)
}

func resolveToolModelFromCatalog(t *tools.Tool, catalog []api.RelayModel, catalogErr error, modelFlag string) error {
	return resolveRememberedToolModelFromCatalog(t, nil, catalog, catalogErr, modelFlag, false, false)
}

// resolveRememberedToolModelFromCatalog is resolveToolModelFromCatalog with the same memory resolveRememberedModelWithPersistence gives the managed-picker clients: an explicit --model is remembered, a remembered model that is still routable for this key and group is reused without prompting (interactively too), one that is not is dropped and re-picked, and a bare --model (pickModel) reopens the picker on purpose. A nil settings remembers nothing. An env override of t.ModelEnv is honoured for this launch but never written back, because it belongs to the caller's environment rather than to a choice made here.
func resolveRememberedToolModelFromCatalog(
	t *tools.Tool,
	settings *config.Settings,
	catalog []api.RelayModel,
	catalogErr error,
	modelFlag string,
	pickModel, persistSelection bool,
) error {
	if t.ModelEnv == "" {
		return nil
	}
	remember := func(model string) {
		if settings != nil && persistSelection {
			persistToolModel(settings, t.Name, model)
		}
	}
	if modelFlag != "" {
		if catalogErr != nil {
			return fmt.Errorf("validate model %s for %s: %w", modelFlag, t.ExecName, catalogErr)
		}
		if !slices.Contains(chatModelsForTool(catalog, t), modelFlag) {
			return fmt.Errorf("model %q is not available through the %s endpoint for this relay key/group", modelFlag, t.RequiredEndpoint)
		}
		remember(modelFlag)
		return os.Setenv(t.ModelEnv, modelFlag)
	}
	if current := strings.TrimSpace(os.Getenv(t.ModelEnv)); current != "" {
		if catalogErr != nil {
			return fmt.Errorf("validate %s=%s for %s: %w", t.ModelEnv, current, t.ExecName, catalogErr)
		}
		if !slices.Contains(chatModelsForTool(catalog, t), current) {
			return fmt.Errorf("%s=%q is not available for this relay key/group", t.ModelEnv, current)
		}
		return nil // explicit env override; respect it
	}
	if catalogErr != nil {
		return fmt.Errorf("could not resolve a model for %s from the live catalog (%w); pass --model <id> to select one explicitly", t.ExecName, catalogErr)
	}
	models := chatModelsForTool(catalog, t)
	remembered := ""
	if settings != nil {
		remembered = settings.ToolModel(t.Name)
	}
	// A remembered model the account can no longer route is dropped rather than pinned: the key may have moved group, or the model may be gone.
	if remembered != "" && !slices.Contains(models, remembered) {
		remembered = ""
		remember("")
	}
	if remembered != "" && !pickModel {
		return os.Setenv(t.ModelEnv, remembered)
	}
	if !cliprompt.IsInteractive() {
		if len(models) == 0 {
			return fmt.Errorf("no chat-capable models are reachable for %s with this key/group; add a compatible channel or pass --model <id>", t.ExecName)
		}
		if remembered != "" {
			return os.Setenv(t.ModelEnv, remembered)
		}
		return os.Setenv(t.ModelEnv, preferredToolModel(t, models))
	}
	preferred := remembered
	if preferred == "" && len(models) > 0 {
		preferred = preferredToolModel(t, models)
	}
	selected, err := pickManagedModelForTool(t, catalog, preferred)
	if err != nil {
		return err
	}
	remember(selected)
	return os.Setenv(t.ModelEnv, selected)
}

// toolChatModels returns the chat-capable model ids the relay key can actually route to. A missing catalog is fatal because ModelEnv tools have no vendor-side model default; callers can always bypass catalog discovery explicitly with --model or the tool's model environment.
func toolChatModels(t *tools.Tool, creds *config.Credentials, relayKey string) ([]string, error) {
	gw := config.ResolveAPIBaseForBase(creds.APIBase)
	directory, err := api.New(gw, relayKey).GetRelayModelDirectory(cliout.WithCtx())
	if err != nil {
		return nil, fmt.Errorf("could not resolve a model for %s from the live catalog (%w); pass --model <id> to select one explicitly", t.ExecName, err)
	}
	catalog := promotionalRelayCatalog(directory)
	models := chatModelsForTool(catalog, t)
	if len(models) == 0 {
		return nil, fmt.Errorf("no chat-capable models are reachable for %s with this key/group; add a compatible channel or pass --model <id>", t.ExecName)
	}
	return models, nil
}

func preferredToolModel(t *tools.Tool, models []string) string {
	if t.Name == "hermes" {
		last := tools.LastHermesModel()
		for _, model := range models {
			if model == last {
				return last
			}
		}
	}
	return models[0]
}

func preferredToolModelIndex(t *tools.Tool, models []string) int {
	preferred := preferredToolModel(t, models)
	for i, model := range models {
		if model == preferred {
			return i
		}
	}
	return 0
}

// relayKeyRejectedErr is the actionable message shown when EveryAPI 401s a relay key. The pre-launch probe hits /v1/models with the same TokenAuth as inference, so a dead key gets actionable guidance before the client enters its own retry loop.
func relayKeyRejectedErr(execName, apiBase string) error {
	wallet := api.WebOriginFromBase(apiBase) + "/wallet"
	return fmt.Errorf(
		"EveryAPI rejected the relay API key — not launching %s, it would just\n"+
			"loop on 401. The key is invalid, expired, disabled, or out of quota.\n"+
			"  check:    everyapi auth status\n"+
			"  top up:   %s\n"+
			"  refresh:  everyapi auth login",
		execName, wallet)
}

// invalidateCachedKeyOnReject clears the cached default-group relay key after the pre-launch relay check came back a definitive 401, so the next `everyapi use` re-resolves to a live sibling token instead of re-handing-out the dead cached key (the bug this guards: a token disabled/revoked/expired server-side leaves the default-group cache pointing at a key the gateway now rejects, with nothing to teach it otherwise).
//
// Gated on group == "": only the default-group path caches its key. A --group/--channel key is resolved fresh and never cached, so its rejection must NOT wipe the unrelated (possibly still-valid) default cache. The on-disk clear is best-effort — the user is being told to re-login/refresh anyway (which rewrites credentials.json) — so a Save failure is surfaced as a warning rather than masking the real "key rejected" error we're about to return.
func invalidateCachedKeyOnReject(creds *config.Credentials, group string) {
	if group != "" {
		return
	}
	unlock, lockErr := acquireCredentialLock()
	if lockErr != nil {
		fmt.Fprintln(os.Stderr, "warning: could not lock credentials.json:", lockErr)
		return
	}
	defer unlock()
	latest, loadErr := config.Load()
	if loadErr != nil || latest.RelayKey != creds.RelayKey {
		return
	}
	creds = latest
	if err := api.InvalidateCachedRelayKey(creds); err != nil {
		fmt.Fprintln(os.Stderr, "warning: could not clear the rejected relay key from credentials.json:", err)
	}
}

func launchModelsForTool(t *tools.Tool, catalog []api.RelayModel, preferred string) []tools.Model {
	models := make([]tools.Model, 0, len(catalog))
	seen := make(map[string]bool, len(catalog))
	requiredEndpoint := t.RequiredEndpoint
	if t.ExecName == "claude" {
		requiredEndpoint = "anthropic"
	}
	for _, model := range catalog {
		if !chatCapable(model.SupportedEndpointTypes) {
			continue
		}
		if requiredEndpoint != "" && !relayModelServesTool(model, t, requiredEndpoint) {
			continue
		}
		id := cliout.Sanitize(model.ID)
		if id == "" || modelUnavailableForTool(t, id) || seen[id] {
			continue
		}
		seen[id] = true
		models = append(models, tools.Model{
			ID:                        id,
			OwnedBy:                   model.OwnedBy,
			SupportedEndpointTypes:    model.SupportedEndpointTypes,
			ContextWindow:             model.ContextWindow,
			MaxOutput:                 model.MaxOutput,
			SupportsThinking:          model.SupportsThinking,
			SupportedReasoningEfforts: model.SupportedReasoningEfforts,
			DefaultReasoningEffort:    model.DefaultReasoningEffort,
		})
	}
	sortLaunchModels(t, models, preferred)
	return models
}

// sortLaunchModels orders the catalogue a tool will see. Clients that pick a boot model on their own take the first entry, so position 0 is a decision, not a detail — plain alphabetical order made it an accident of the id, and an account holding e.g. "ark-…" models had claude boot on one of those purely because 'a' sorts before 'c'.
//
// Three tiers:
//
//  1. the model the user chose for this tool, so a remembered choice is what the client boots on;
//  2. models the tool can name natively — for claude that means claude-*, the ids claudeCatalogModels publishes under their own name rather than aliasing. Everything else reaches it as a synthetic claude-everyapi-<slug>-<hash> alias, which is a poor thing to default to and unreadable in its /model picker. A claude-* id that is its family's winner is ranked here but then withheld from the published catalogue entirely — it reaches the picker as the "Opus 5" family row instead, so ranking it native still puts the right thing at the front;
//  3. alphabetical, so the rest stays deterministic.
func sortLaunchModels(t *tools.Tool, models []tools.Model, preferred string) {
	// Tools that boot on the catalogue's first entry and have a namespace of their own. grok has the same exposure as claude: it is served a filtered catalogue (toolNeedsFilteredCatalogProxy) and takes the head of it, so alphabetical order alone put an unrelated vendor's model in front of its own. codex is absent on purpose — its boot model comes from a pinned config.toml field rather than from position 0, and "native" has no clean prefix there (gpt-*, o*, codex-*).
	// antigravity joins them: OpenAI-family channels also advertise the Gemini wire, so its launch catalogue carries every vendor and must still boot agy on a gemini-* model.
	nativePrefix := map[string]string{"claude": "claude-", "grok": "grok-", "antigravity": "gemini-"}[t.Name]
	native := func(id string) bool {
		if nativePrefix == "" {
			return false
		}
		return strings.HasPrefix(strings.ToLower(id), nativePrefix)
	}
	rank := func(id string) int {
		switch {
		case preferred != "" && id == preferred:
			return 0
		case native(id):
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(models, func(i, j int) bool {
		ri, rj := rank(models[i].ID), rank(models[j].ID)
		if ri != rj {
			return ri < rj
		}
		return models[i].ID < models[j].ID
	})
}

// chatCapableEndpoints are the GET /v1/models `supported_endpoint_types` supported by routed text clients. Dedicated media and embedding protocols are excluded from model pickers.
var chatCapableEndpoints = map[string]bool{
	"openai":                  true,
	"openai-response":         true,
	"openai-response-compact": true,
	"anthropic":               true,
	"gemini":                  true,
}

// Some dedicated media endpoints also advertise "openai" because their wire shape belongs to the OpenAI API family (for example gpt-image via /v1/images). The dedicated endpoint is the stronger signal: these models cannot be sent to /chat/completions even though "openai" is also present.
var nonChatEndpoints = map[string]bool{
	"audio-speech":     true,
	"embeddings":       true,
	"image-generation": true,
	"jina-rerank":      true,
	"openai-video":     true,
}

// chatModels returns all unique chat-capable ids in lexical order. When a tool
// declares a required wire endpoint, models that only expose a different chat
// protocol are excluded unless the gateway explicitly advertises a safe
// protocol bridge; missing metadata still fails open for older gateways.
func chatModels(catalog []api.RelayModel, requiredEndpoint string) []string {
	seen := make(map[string]struct{}, len(catalog))
	ids := make([]string, 0, len(catalog))
	for _, model := range catalog {
		if !chatCapable(model.SupportedEndpointTypes) {
			continue
		}
		if requiredEndpoint != "" && !relayModelSupportsEndpoint(model, requiredEndpoint) {
			continue
		}
		id := cliout.Sanitize(model.ID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func chatModelsForTool(catalog []api.RelayModel, tool *tools.Tool) []string {
	if tool == nil || tool.AlternativeEndpoint == "" {
		if tool == nil {
			return chatModels(catalog, "")
		}
		models := chatModels(catalog, tool.RequiredEndpoint)
		return slices.DeleteFunc(models, func(id string) bool {
			return modelUnavailableForTool(tool, id)
		})
	}
	primary := chatModels(catalog, tool.RequiredEndpoint)
	alternative := chatModels(catalog, tool.AlternativeEndpoint)
	seen := make(map[string]struct{}, len(primary)+len(alternative))
	models := make([]string, 0, len(primary)+len(alternative))
	for _, id := range append(primary, alternative...) {
		if modelUnavailableForTool(tool, id) {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, id)
	}
	sort.Strings(models)
	return models
}

type toolModelChoice struct {
	id          string
	label       string // shown instead of id when set
	unavailable bool
}

func modelPickerChoicesForTool(catalog []api.RelayModel, tool *tools.Tool) []toolModelChoice {
	selectable := chatModelsForTool(catalog, tool)
	choices := make([]toolModelChoice, 0, len(selectable))
	seen := make(map[string]struct{}, len(selectable))
	for _, id := range selectable {
		seen[id] = struct{}{}
		choices = append(choices, toolModelChoice{id: id})
	}
	for _, id := range chatModels(catalog, "") {
		if !modelUnavailableForTool(tool, id) {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		choices = append(choices, toolModelChoice{id: id, unavailable: true})
	}
	sort.Slice(choices, func(left, right int) bool { return choices[left].id < choices[right].id })
	return choices
}

func modelUnavailableForTool(tool *tools.Tool, modelID string) bool {
	if tool == nil || strings.EqualFold(tool.Name, "claude") {
		return false
	}
	normalized := strings.ToLower(strings.TrimSpace(modelID))
	for _, segment := range strings.FieldsFunc(normalized, func(character rune) bool {
		return character == '/' || character == ':'
	}) {
		for _, component := range strings.Split(segment, ".") {
			if component == "claude" || strings.HasPrefix(component, "claude-") {
				return true
			}
		}
	}
	return false
}

// nativeUnavailableModelArgument finds a Claude model selected through the launched client's own argv. Arguments after EveryAPI's `--` are normally forwarded verbatim, but allowing a third-party client's --model/-m flag to override the validated picker choice would make the disabled row cosmetic.
func nativeUnavailableModelArgument(tool *tools.Tool, args []string) string {
	if tool == nil || strings.EqualFold(tool.Name, "claude") {
		return ""
	}
	for index := 0; index < len(args); index++ {
		argument := args[index]
		flag, inlineValue, hasInlineValue := strings.Cut(argument, "=")
		if tool.Name == "pi" && flag == "--provider" {
			provider := inlineValue
			if !hasInlineValue && index+1 < len(args) {
				provider = args[index+1]
			}
			if strings.EqualFold(strings.TrimSpace(provider), "anthropic") {
				return "anthropic/*"
			}
		}
		longModelFlag := nativeLongModelFlag(tool, flag)
		shortModelFlag := nativeShortModelFlag(tool) && flag == "-m"
		var modelID string
		switch {
		case (longModelFlag || shortModelFlag) && hasInlineValue:
			modelID = inlineValue
		case longModelFlag || shortModelFlag:
			if index+1 < len(args) {
				modelID = args[index+1]
			}
		case nativeShortModelFlag(tool) && strings.HasPrefix(argument, "-m") && len(argument) > 2:
			modelID = strings.TrimPrefix(argument, "-m")
		}
		if tool.Name == "pi" && modelID != "" && (flag == "--model" || flag == "--models") {
			return modelID
		}
		if tool.Name == "grok" && modelID != "" {
			return modelID
		}
		if nativeModelUnavailable(tool, modelID) {
			return modelID
		}
	}
	return ""
}

func nativeLongModelFlag(tool *tools.Tool, flag string) bool {
	if flag == "--model" || flag == "--model-id" || flag == "--model-name" {
		return true
	}
	switch tool.Name {
	case "aider":
		return flag == "--weak-model" || flag == "--editor-model"
	case "pi":
		return flag == "--models"
	case "qwen-code":
		return flag == "--fallback-model"
	default:
		return false
	}
}

func nativeShortModelFlag(tool *tools.Tool) bool {
	switch tool.Name {
	case "codex", "grok", "opencode", "qwen-code":
		return true
	default:
		return false
	}
}

func nativeModelUnavailable(tool *tools.Tool, value string) bool {
	for candidate := range strings.SplitSeq(value, ",") {
		candidate = strings.TrimSpace(candidate)
		if modelUnavailableForTool(tool, candidate) || nativeClaudeAlias(candidate) {
			return true
		}
	}
	return false
}

func nativeClaudeAlias(value string) bool {
	for _, segment := range strings.FieldsFunc(strings.ToLower(value), func(character rune) bool {
		return character == '/' || character == ':'
	}) {
		switch strings.TrimSpace(segment) {
		case "sonnet", "opus", "haiku":
			return true
		}
	}
	return false
}

func supportsEndpoint(types []string, required string) bool {
	if types == nil {
		return true
	}
	for _, endpoint := range types {
		if strings.EqualFold(endpoint, required) {
			return true
		}
	}
	return false
}

// relayModelSupportsEndpoint includes gateway-declared protocol translations. A
// Responses-native model with ChatCompletionsBridge can safely serve an
// OpenAI Chat Completions client even though its native endpoint list does not
// contain "openai".
func relayModelSupportsEndpoint(model api.RelayModel, required string) bool {
	return supportsEndpoint(model.SupportedEndpointTypes, required) ||
		(strings.EqualFold(required, "openai") && model.ChatCompletionsBridge)
}

// chatCapable reports whether a model serving these endpoint types can be driven as a Claude Code chat model. A nil slice means an older gateway omitted the field and remains fail-open; a non-nil empty slice is an explicit statement that this key has no callable protocol for the model.
func chatCapable(types []string) bool {
	if types == nil {
		return true
	}
	for _, endpoint := range types {
		if nonChatEndpoints[strings.ToLower(endpoint)] {
			return false
		}
	}
	for _, endpoint := range types {
		if chatCapableEndpoints[strings.ToLower(endpoint)] {
			return true
		}
	}
	return false
}

// catalogSupportsEndpoint reports whether at least one routable model can serve the wire protocol required by a tool. Missing endpoint metadata fails open for compatibility with older gateways; an empty catalog or a catalog where every model explicitly declares only other endpoints fails closed.
func catalogSupportsEndpoint(catalog []api.RelayModel, endpoint string) bool {
	for _, model := range catalog {
		if relayModelSupportsEndpoint(model, endpoint) {
			return true
		}
	}
	return false
}

// relayModelServesTool reports whether a chat-capable model can be driven over the tool's wire protocol: natively on the required or alternative endpoint, or, for Claude Code, through the gateway's Messages bridge onto a Responses-only upstream. The launch preflight and the launch catalogue both ask this one question so they cannot disagree — when only the catalogue knew about the bridge, a key holding nothing but bridged models was refused before its catalogue was built.
func relayModelServesTool(model api.RelayModel, tool *tools.Tool, requiredEndpoint string) bool {
	if relayModelSupportsEndpoint(model, requiredEndpoint) ||
		(tool.AlternativeEndpoint != "" && relayModelSupportsEndpoint(model, tool.AlternativeEndpoint)) {
		return true
	}
	return tool.ExecName == "claude" && model.ClaudeMessagesBridge
}

// claudeRunsOnBridgeOnly reports that Claude Code can launch with this catalogue but only on models reached through the gateway's Messages bridge: no chat model serves the anthropic endpoint natively. A catalogue from an older gateway that omits endpoint metadata counts as native, so it never triggers the note.
func claudeRunsOnBridgeOnly(tool *tools.Tool, catalog []api.RelayModel) bool {
	if tool.ExecName != "claude" {
		return false
	}
	bridged := false
	for _, model := range catalog {
		if !chatCapable(model.SupportedEndpointTypes) {
			continue
		}
		if relayModelSupportsEndpoint(model, "anthropic") {
			return false
		}
		bridged = bridged || model.ClaudeMessagesBridge
	}
	return bridged
}

func catalogSupportsToolEndpoint(catalog []api.RelayModel, tool *tools.Tool) bool {
	for _, model := range catalog {
		if !chatCapable(model.SupportedEndpointTypes) {
			continue
		}
		if relayModelServesTool(model, tool, tool.RequiredEndpoint) {
			return true
		}
	}
	return false
}

func toolInvocationNeedsEndpoint(args []string) bool {
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "--help", "-h", "help", "--version", "-v", "version":
		return false
	default:
		return true
	}
}

// toolArgsForLaunch pins launch arguments whose tool defaults make the EveryAPI-managed experience misleading. Codex's profile is lifecycle-owned and Codex rejects duplicate --profile arguments, so remove caller overrides before prepending the generated profile. All other Codex arguments, including the cwd-scoped bare resume picker, retain their native semantics. Qwen project settings override its QWEN_HOME settings, so force the OpenAI protocol at CLI precedence. Continue and Cline receive lifecycle config through managed paths, so remove caller-supplied overrides that would escape those isolated directories. Remove Qwen's caller-supplied auth type too: forwarding another protocol would either bypass the EveryAPI OPENAI_* overlay or make duplicate yargs values ambiguous.
func toolArgsForLaunch(t *tools.Tool, args []string) []string {
	if t.Name == "openhands" {
		filtered := make([]string, 0, len(args)+1)
		filtered = append(filtered, "--override-with-envs")
		for _, arg := range args {
			if arg != "--override-with-envs" {
				filtered = append(filtered, arg)
			}
		}
		return filtered
	}
	if len(args) == 0 && len(t.DefaultArgs) > 0 {
		return append([]string(nil), t.DefaultArgs...)
	}
	if t.Name == "codex" {
		if len(args) == 0 {
			return args
		}
		filtered := make([]string, 0, len(args))
		for i := 0; i < len(args); i++ {
			if args[i] == "--" {
				return append(filtered, args[i:]...)
			}
			switch {
			case args[i] == "--profile" || args[i] == "-p":
				if i+1 < len(args) && args[i+1] != "--" {
					i++
				}
			case strings.HasPrefix(args[i], "--profile=") ||
				(strings.HasPrefix(args[i], "-p") && len(args[i]) > 2):
			default:
				filtered = append(filtered, args[i])
			}
		}
		return filtered
	}
	if t.Name == "continue" {
		filtered := make([]string, 0, len(args))
		for i := 0; i < len(args); i++ {
			switch {
			case args[i] == "--config":
				if i+1 < len(args) {
					i++
				}
			case strings.HasPrefix(args[i], "--config="):
			default:
				filtered = append(filtered, args[i])
			}
		}
		return filtered
	}
	if t.Name == "cline" {
		filtered := make([]string, 0, len(args))
		for i := 0; i < len(args); i++ {
			argument := args[i]
			switch {
			case argument == "--data-dir" || argument == "--config" ||
				argument == "--provider" || argument == "-P" ||
				argument == "--model" || argument == "-m" ||
				argument == "--key" || argument == "-k":
				if i+1 < len(args) {
					i++
				}
			case strings.HasPrefix(argument, "--data-dir=") || strings.HasPrefix(argument, "--config=") ||
				strings.HasPrefix(argument, "--provider=") || strings.HasPrefix(argument, "--model=") ||
				strings.HasPrefix(argument, "--key=") ||
				(strings.HasPrefix(argument, "-P") && len(argument) > 2) ||
				(strings.HasPrefix(argument, "-m") && len(argument) > 2) ||
				(strings.HasPrefix(argument, "-k") && len(argument) > 2):
			default:
				filtered = append(filtered, argument)
			}
		}
		return filtered
	}
	if t.Name == "droid" {
		filtered := make([]string, 0, len(args))
		for i := 0; i < len(args); i++ {
			switch {
			case args[i] == "--settings":
				if i+1 < len(args) {
					i++
				}
			case strings.HasPrefix(args[i], "--settings="):
			default:
				filtered = append(filtered, args[i])
			}
		}
		return filtered
	}
	if t.Name == "llxprt" {
		filtered := make([]string, 0, len(args))
		isReservedSet := func(value string) bool {
			key, _, ok := strings.Cut(value, "=")
			if !ok {
				return false
			}
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "provider", "model", "base-url", "api-key", "auth-key", "auth-keyfile", "auth-key-name":
				return true
			default:
				return false
			}
		}
		for i := 0; i < len(args); i++ {
			switch {
			case args[i] == "--provider" || args[i] == "--baseurl" || args[i] == "--base-url" ||
				args[i] == "--model" || args[i] == "-m" || args[i] == "--key" ||
				args[i] == "--keyfile" || args[i] == "--key-name" ||
				args[i] == "--profile-load" || args[i] == "--profile":
				if i+1 < len(args) {
					i++
				}
			case strings.HasPrefix(args[i], "--provider=") || strings.HasPrefix(args[i], "--baseurl=") ||
				strings.HasPrefix(args[i], "--base-url=") ||
				strings.HasPrefix(args[i], "--model=") || strings.HasPrefix(args[i], "-m=") ||
				strings.HasPrefix(args[i], "--key=") ||
				strings.HasPrefix(args[i], "--keyfile=") || strings.HasPrefix(args[i], "--key-name=") ||
				strings.HasPrefix(args[i], "--profile-load=") || strings.HasPrefix(args[i], "--profile="):
			case args[i] == "--set":
				start := i
				for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					if !isReservedSet(args[i]) {
						filtered = append(filtered, "--set="+args[i])
					}
				}
				if i == start {
					filtered = append(filtered, args[i])
				}
			case strings.HasPrefix(args[i], "--set="):
				if !isReservedSet(strings.TrimPrefix(args[i], "--set=")) {
					filtered = append(filtered, args[i])
				}
			default:
				filtered = append(filtered, args[i])
			}
		}
		return filtered
	}
	if t.Name != "qwen-code" {
		return args
	}
	filtered := make([]string, 0, len(args)+1)
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--auth-type":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		case strings.HasPrefix(args[i], "--auth-type="):
		default:
			filtered = append(filtered, args[i])
		}
	}
	return append(filtered, "--auth-type=openai")
}

// pickModelInteractive lists the chat-capable models the relay key can route to (GET /v1/models with the relay key — group-scoped, so the picker only offers models the launched tool will really reach) and asks the user to pick one. The cursor defaults to the model pinned on the last launch when it's still offered. A catalog-fetch failure or an empty catalog is fatal because ModelEnv tools have no hidden built-in model fallback; --model remains the explicit offline/script escape hatch.
func pickModelInteractive(t *tools.Tool, creds *config.Credentials, relayKey string) (string, error) {
	models, err := toolChatModels(t, creds, relayKey)
	if err != nil {
		return "", err
	}
	// Hermes remembers its last model; other ModelEnv tools begin at the deterministic first compatible catalog entry.
	initial := preferredToolModelIndex(t, models)
	idx, err := cliprompt.PickWithSelected(
		fmt.Sprintf(i18n.T("use.model_picker"), t.ExecName),
		models, initial)
	if err != nil {
		return "", err
	}
	return models[idx], nil
}

// pickGroupInteractive lists the distinct routing groups the account's ENABLED relay tokens are bound to and asks the user to pick one. The buyer CLI has no channel-listing endpoint (that's admin-only), so "available channels" is necessarily expressed as the groups the user already holds a key for. The empty group (default tokens) shows as "(default — resolve automatically)" and selecting it returns "" — the normal default path, which prefers the account's auto key. It is NOT a way to pin the group=="" token: pinning one specific key is what `everyapi token switch` is for, and the label says "resolve automatically" rather than naming a key so the two do not read as the same thing.
func pickGroupInteractive(creds *config.Credentials) (string, error) {
	client := api.ForCredentials(creds)
	directory, err := client.GetUserModelDirectory(cliout.WithCtx())
	if err != nil && !api.IsUnauthorized(err) {
		return "", fmt.Errorf("load model access for the group picker: %w", err)
	}
	if directory == nil {
		directory = &api.UserModelDirectory{}
	}
	tokens, err := client.ListTokens(cliout.WithCtx())
	if err != nil {
		return "", fmt.Errorf("list tokens for the group picker: %w", err)
	}
	seen := map[string]bool{}
	var groups []string
	for i := range tokens {
		if tokens[i].Status != api.TokenStatusEnabled {
			continue
		}
		if directory.PromotionalOnly && tokens[i].Group != requiredPromotionalRouteGroup(directory.RequiredGroup) {
			continue
		}
		if g := tokens[i].Group; !seen[g] {
			seen[g] = true
			groups = append(groups, g)
		}
	}
	if len(groups) == 0 {
		return "", errors.New(i18n.T("use.no_relay_keys"))
	}
	labels := make([]string, len(groups))
	for i, g := range groups {
		if g == "" {
			labels[i] = "(default — resolve automatically)"
		} else {
			labels[i] = cliout.Sanitize(g)
		}
	}
	idx, err := cliprompt.Pick(i18n.T("use.group_picker"), labels)
	if err != nil {
		return "", err
	}
	return groups[idx], nil
}

func promotionalRelayCatalog(directory *api.RelayModelDirectory) []api.RelayModel {
	if directory == nil || !directory.PromotionalOnly {
		if directory == nil {
			return nil
		}
		return directory.Models
	}
	// The gateway already filters this catalogue to platform routes that the
	// promotional policy allows. Keep every returned model so dedicated routes
	// remain selectable alongside the smart alias.
	return directory.Models
}

func requiredPromotionalRouteGroup(group string) string {
	if group == "" {
		return "auto"
	}
	return group
}

// ensureToolInstalled is the preflight gate between Lookup and the network probes. If the tool is already on PATH it's a no-op. If it's missing and the session is non-interactive (CI / piped stdin), or the tool has no usable auto-installer for this platform, the caller sees the original ErrToolNotFound — same behavior as before this helper existed. If it's missing AND we have a TTY AND CanAutoInstall returns true, we surface a yes/no confirm. Default is YES for routine package-manager installs and NO for installers that pipe a remote shell script into bash — pressing Enter shouldn't ever run untrusted code fetched at install time. On Yes we stream the installer's output to the terminal so npm / curl progress reaches the user live, then return nil so the caller proceeds to launch.
//
// `ErrInstalledButNotOnPath` from RunInstall is translated here so the user gets a localized "installed but not on PATH — open a new shell" message instead of the raw English error type.
func ensureToolInstalled(t *tools.Tool) error {
	if tools.IsInstalled(t) {
		return nil
	}
	if !cliprompt.IsInteractive() || !tools.CanAutoInstall(t) {
		return &tools.ErrToolNotFound{Tool: t}
	}
	// The auto-installer shells out to a package manager through a non-interactive shell that doesn't source the user's rc files. If that command isn't resolvable on PATH — the classic case being a version-manager npm exposed only as a shell function — offering the install just yields a cryptic "command not found". Catch it here and tell the user exactly what to install first. A missing npm is handled rather than reported: RunInstall bootstraps a pinned Node runtime for it.
	if missing := tools.InstallerMissing(t); missing != "" {
		return fmt.Errorf(i18n.T(installerMissingKey()), t.ExecName, missing, t.InstallHint)
	}
	cliout.Printf(i18n.T("use.tool_not_installed")+"\n", t.ExecName)
	cliout.Printf("  %s\n", t.InstallCmd)
	ok, err := cliprompt.YesNo(
		bufio.NewReader(os.Stdin),
		fmt.Sprintf(i18n.T("use.install_prompt"), t.Name),
		t.InstallPromptDefault(),
	)
	if err != nil {
		// Esc / Ctrl-C from the confirm propagates as cancellation so the launcher loop catches it. ensureToolInstalled is only reached after IsInteractive() — a TTY won't EOF on read — so we don't carve out an EOF special case here.
		return err
	}
	if !ok {
		return &tools.ErrToolNotFound{Tool: t}
	}
	cliout.Printf(i18n.T("use.installing")+"\n", t.Name)
	if err := describeInstallError(tools.RunInstall(t)); err != nil {
		return err
	}
	cliout.Printf(i18n.T("use.installed")+"\n", t.Name)
	return nil
}

// interactivePicker is the no-arg fallback. Renders the registered tools as an arrow-navigable list when run on a TTY; falls back to a numbered prompt otherwise (CI / piped input).
func interactivePicker() (string, error) {
	names := tools.Names()
	idx, err := cliprompt.Pick(i18n.T("use.tool_picker"), names)
	if err != nil {
		return "", err
	}
	return names[idx], nil
}

// allProxyOnlyEgressVar names the environment variable that leaves this process with an egress route neither the connector nor the child will honor under transparent mode, or "" when transparent mode can still reach the network. It exists because the connector and the child resolve proxies differently, and transparent mode silently strands anyone in the gap.
//
// The connector dials only https under transparent mode: its relay leg dials the https gateway (roundTrip forces the upstream scheme) and its pass-through CONNECT tunnels https. Go's http.ProxyFromEnvironment is per-scheme and reads HTTPS_PROXY — not HTTP_PROXY — for an https target, and never reads ALL_PROXY (both verified empirically). So from the connector's vantage only HTTPS_PROXY is usable, and HTTP_PROXY and ALL_PROXY are both inert. What each means:
//
//   - HTTPS_PROXY (any scheme, incl. socks5) is honored by the connector's relay leg — net/http dials socks5/socks5h proxy URLs natively — so it rescues the launch and is not reported.
//   - HTTP_PROXY is inert for the connector's https legs, so it must not count as connector-usable: it cannot rescue a launch (so it must not suppress an ALL_PROXY that would), and reporting it would needlessly divert an otherwise-fine transparent launch onto the injected path, writing the relay key into the child. So a lone HTTP_PROXY returns "" (stay transparent): the common non-firewalled launch works with no key leak. Known narrow limitation: on a network where direct egress is firewalled and HTTP_PROXY is the only variable, the connector cannot reach the gateway — set HTTPS_PROXY, the correct variable for https egress. (Whether the injected path would have fared better there is child-dependent: a catch-all client like gaxios reads HTTP_PROXY for https, a per-scheme one like reqwest does not — so falling back is not a reliable rescue, and it always leaks the key.)
//   - ALL_PROXY is the real gap: http.ProxyFromEnvironment never reads it so the connector dials direct, while TransparentEnv strips it from the child. But ALL_PROXY is a catch-all by definition — a user who set it means it for all traffic — and ALL_PROXY-only leaves the connector with no usable proxy at all, so fall back to the injected path where the child reads ALL_PROXY itself. That is the author's existing bet; the point here is only that an inert HTTP_PROXY must not pre-empt it.
//
// The earlier version listed HTTP_PROXY alongside HTTPS_PROXY as "a proxy the connector reads". It reads neither for an https dial, and treating HTTP_PROXY as connector-usable let an HTTP_PROXY set beside an ALL_PROXY short-circuit the ALL_PROXY fallback: the launch stayed transparent, the connector dialed direct, and a user who had a working catch-all proxy hung instead of falling back to the injected path that would have used it.
func allProxyOnlyEgressVar() string {
	// Only HTTPS_PROXY rescues transparent mode (the sole traffic is https), and it does so whatever its scheme — an earlier version refused a socks5 HTTPS_PROXY on the false premise that net/http could not speak socks, which downgraded a working, secure setup to the injected path and wrote the real relay key into the child env. HTTP_PROXY is deliberately absent: it applies only to http targets and so neither rescues nor strands an https launch.
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return "" // the connector has a proxy variable it will actually read
		}
	}
	// ALL_PROXY as the only usable variable strands the launch: neither the connector nor the transparent child reads it. Report it so Use falls back to the injected path.
	for _, name := range []string{"ALL_PROXY", "all_proxy"} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return name
		}
	}
	return ""
}
