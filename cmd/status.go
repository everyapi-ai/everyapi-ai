package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/autherr"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/cliout"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/i18n"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/style"
	"github.com/everyapi-ai/everyapi-sdk/api"
	"github.com/everyapi-ai/everyapi-sdk/config"
)

// styledQuota renders the "remaining / used" body of the quota line. The amounts are marked with **…** in status.remaining_used across every locale; routing the formatted string through style.Emph bolds them on a styled terminal and strips the markers to plain text when output is piped / NO_COLOR — keeping `everyapi auth status | grep` parseable. Markers live in the format string, never in the data, so formatting must happen before the Emph pass.
func styledQuota(quotaUSD, usedUSD float64) string {
	return style.Emph(fmt.Sprintf(i18n.T("status.remaining_used"), quotaUSD, usedUSD))
}

// Status renders the user's quota and usage in USD. Reads quota_per_unit from /api/status (unauthenticated) so a stale token produces a clean 401 from /api/user/self rather than a confusing "got JSON but no quota_per_unit" path.
//
// SIDE EFFECT: on first run after upgrade (when credentials.json has no relay_key), resolveRelayKey resolves and caches the relay API key, rewriting credentials.json. Subsequent runs are read-only. We accept the asymmetry because the alternative — making the user run `everyapi auth login` after upgrade — is worse UX, and the rewrite is a one-time migration.
func Status(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	if statusMachineRequested(args) {
		fs.SetOutput(io.Discard)
	}
	format := fs.String("format", "human", "output format (human or json)")
	includeBalance := fs.Bool("include-balance", false, "include live account balance in JSON output")
	if err := fs.Parse(args); err != nil {
		if statusMachineRequested(args) {
			return machineStatusError("invalid_request", err)
		}
		return err
	}
	if *format == "json" {
		if fs.NArg() != 0 {
			return machineStatusError("invalid_request", errors.New("machine status does not accept positional arguments"))
		}
		return statusMachine(*includeBalance)
	}
	if *format != "human" {
		return machineStatusError("invalid_request", fmt.Errorf("unsupported format %q", *format))
	}
	if *includeBalance {
		return errors.New("--include-balance requires --format=json")
	}
	if err := rejectFlagPositionals(fs); err != nil {
		return err
	}
	unlock, err := acquireCredentialLock()
	if err != nil {
		return fmt.Errorf("lock credential cache: %w", err)
	}
	defer unlock()
	creds, err := config.Load()
	if errors.Is(err, config.ErrNoCredentials) {
		return errors.New(i18n.T("auth.not_logged_in"))
	}
	if err != nil {
		return err
	}
	ctx := cliout.WithCtx()

	// OAuth2 relay-key logins (the fallback when the legacy /api/cli/device-auth-start is absent) carry no management session: the stored access token IS the relay key and there's no user id, so GetSelf/quota can't work. Don't mislead the user with the "session expired — re-login" string below (re-login via the same OAuth2 path reproduces this exact state). Show relay health only.
	if creds.OAuthClientID != "" {
		cliout.Println("")
		cliout.Println(i18n.T("status.relay_key_mode"))
		printRelayHealth(ctx, creds, 0)
		cliout.Println("")
		return nil
	}

	client := api.ForCredentials(creds)

	status, err := client.GetStatus(ctx)
	if err != nil {
		return fmt.Errorf("fetch system status: %w", err)
	}
	self, err := client.GetSelf(ctx)
	if err != nil {
		// GetStatus (public) just succeeded, so the backend is reachable. A rejected credential arrives either as a 401 or, from an old gateway, as the HTTP-200 invalid-access-token envelope; both map to the friendly "session expired, re-login" message. Any other envelope failure (a database error, for one) is not a credential problem and surfaces as-is.
		if autherr.IsCredentialRejected(err) {
			return errors.New(i18n.T("auth.session_expired"))
		}
		return fmt.Errorf("fetch user: %w", err)
	}
	// Lazy-migrate the cached role for credentials.json files written before the Role field existed. Old creds end up with Role=0 (treated as non-admin → help hides admin block); the first `everyapi auth status` from an admin user repopulates it without needing them to re-login. Save errors are non-fatal — status display is the primary job here.
	if self.Role != creds.Role || self.AvatarURL != creds.AvatarURL {
		creds.Role = self.Role
		creds.AvatarURL = self.AvatarURL
		_ = config.Save(creds)
	}

	perUnit := status.QuotaPerUnit
	if perUnit <= 0 {
		// Defensive: server should always send a positive value; if it doesn't, fall back to displaying raw quota integers rather than dividing by zero.
		perUnit = 1
	}
	quotaUSD := float64(self.Quota) / perUnit
	usedUSD := float64(self.UsedQuota) / perUnit

	cliout.Println("")
	if self.Email != "" {
		cliout.Printf("  %s (%s)\n", style.Bold(cliout.Sanitize(self.Username)), cliout.Sanitize(self.Email))
	} else {
		cliout.Printf("  %s\n", style.Bold(cliout.Sanitize(self.Username)))
	}
	printActiveAccountLine()
	cliout.Printf("  %-10s %s\n", i18n.T("status.quota"), styledQuota(quotaUSD, usedUSD))
	cliout.Printf("  %-10s %s\n", i18n.T("status.requests"), style.Bold(fmt.Sprintf("%d", self.RequestCount)))
	// The origin is derived from the stored api_base rather than from a response body, so it is a weaker source than the username and email above — but it is still text this command did not author being printed to a terminal, and it goes through the same sanitizer for the same reason.
	cliout.Printf("  %-10s %s/wallet\n", i18n.T("status.topup"), cliout.Sanitize(api.WebOriginFromBase(creds.APIBase)))

	printRelayHealth(ctx, creds, perUnit)

	cliout.Println("")
	return nil
}

// printActiveAccountLine names which stored account this status describes. It prints only when the machine holds more than one, or when the command was pinned to one with --account: for the single-account user the name is noise, while the moment there are two the username alone stops answering "which of my accounts am I looking at".
//
// Best effort — a status read must not fail because the account listing could not be built.
func printActiveAccountLine() {
	name := config.SelectedAccountName()
	if name == "" {
		infos, err := config.ListAccounts()
		if err != nil || len(infos) < 2 {
			return
		}
		for _, info := range infos {
			if info.Active {
				name = info.Name
				break
			}
		}
	}
	if name == "" {
		return
	}
	cliout.Printf("  %-10s %s\n", i18n.T("status.account"), style.Bold(cliout.Sanitize(name)))
}

// printRelayKeyCap reports the relay key's OWN remaining quota when the key is capped, because "relay: ok" alone hides the failure this exists to surface: the probe runs ValidateUserToken, which only refuses a key at remain <= 0, while the gateway refuses a REQUEST whose pre-consume estimate exceeds remain_quota. A key stranded a few cents above zero therefore probes ok, reports a healthy account balance on the line above, and 403s "token quota is not enough" on every actual call — with nothing in this command's output pointing at the key.
//
// Silent for an unlimited key (nothing to warn about, and the common case keeps its one-line output) and best-effort throughout: this is a detail line on a diagnostic command, so a failed lookup or an unknown quota scale prints nothing rather than turning a working status into an error. perUnit is 0 on the OAuth2 relay-key path, which never reads quota_per_unit.
func printRelayKeyCap(ctx context.Context, gw, relayKey string, perUnit float64) {
	if perUnit <= 0 {
		return
	}
	usage, err := api.New(gw, relayKey).GetTokenUsage(ctx)
	if err != nil || usage == nil || usage.UnlimitedQuota {
		return
	}
	cliout.Printf("             key %s is capped: %s left of %s (separate from the account quota above)\n",
		style.Bold(cliout.Sanitize(usage.Name)),
		style.Bold(fmt.Sprintf("$%.4f", float64(usage.TotalAvailable)/perUnit)),
		fmt.Sprintf("$%.2f", float64(usage.TotalGranted)/perUnit))
	cliout.Printf("             run 'everyapi token switch' to relay through a different key\n")
}

// printRelayHealth resolves the account's relay key and probes the relay path, emitting one `relay:` line. The quota line above comes from /api/user/self (UserAuth) and says nothing about whether the RELAY works: the access token can't relay at all (different auth path), and a relay key can be dead while the account quota is fine. We always emit a line — including `unknown` on transient lookup/probe failures — so the output shape stays consistent (a blank section is ambiguous). status reports account-level relay health, not a per-group override — always the default key path (group "").
func printRelayHealth(ctx context.Context, creds *config.Credentials, perUnit float64) {
	gw := config.ResolveAPIBaseForBase(creds.APIBase)
	relayKey, rkErr := resolveRelayKeyLocked(creds, "")
	switch {
	case errors.Is(rkErr, errNoRelayKey):
		cliout.Printf("  relay:     %s — no relay API key on the account\n", style.Bold("NOT CONFIGURED"))
		cliout.Printf("             create an API key in the dashboard, then 'everyapi auth login'\n")
	case rkErr != nil:
		// Token lookup itself failed (transport, 5xx, etc.). Not a verdict on the key — just say we couldn't check.
		cliout.Printf("  relay:     %s — could not resolve relay key (%v)\n", style.Bold("unknown"), rkErr)
	default:
		perr := api.New(gw, relayKey).ProbeRelayToken(ctx)
		switch {
		case perr == nil:
			cliout.Printf("  relay:     %s\n", style.Bold("ok"))
			printRelayKeyCap(ctx, gw, relayKey, perUnit)
		case api.IsUnauthorized(perr):
			cliout.Printf("  relay:     %s — relay key invalid / expired / disabled / out of quota\n", style.Bold("UNAVAILABLE"))
			cliout.Printf("             (account quota above is separate; top up %s/wallet or run 'everyapi auth login')\n",
				cliout.Sanitize(api.WebOriginFromBase(creds.APIBase)))
		default:
			// Non-401 probe failure (5xx, network). The key may be fine — we just couldn't get a verdict. Same shape as the lookup-failure branch.
			cliout.Printf("  relay:     %s — probe failed (%v)\n", style.Bold("unknown"), perr)
		}
	}
}
