package cmd

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/everyapi-ai/everyapi-sdk/api"
	"github.com/everyapi-ai/everyapi-sdk/config"
)

// cliDeviceClientName is the gateway's client identifier for this CLI. Logging in as it makes the gateway issue a revocable, full-scope per-device token (an eadt_ bearer labelled with this machine's host name) instead of the account's shared AccessToken, so signing out of one machine can revoke that machine's credential without touching any other.
const cliDeviceClientName = "cli"

// deviceTokenPrefix mirrors the gateway's DeviceTokenPrefix (backend/internal/modules/deviceauth). Only credentials carrying it are per-device and revocable; a legacy AccessToken is shared by every CLI on the account and must never be sent to the revoke endpoint.
const deviceTokenPrefix = "eadt_"

// deviceTokenRevokeTimeout bounds the best-effort server-side revoke on sign-out, so an offline machine or an unreachable gateway delays logout by at most this long. A variable so tests can shorten it.
var deviceTokenRevokeTimeout = 3 * time.Second

// cliHostname reports the machine name sent as the device name; a variable so tests can pin it.
var cliHostname = os.Hostname

// cliDeviceClient identifies this CLI to the gateway's device-auth and auth-code endpoints. The host name is only a label: the gateway sanitizes it and an unreadable host name simply yields the bare "EveryAPI CLI" label.
func cliDeviceClient() api.DeviceClient {
	name, err := cliHostname()
	if err != nil {
		name = ""
	}
	// Keep only the first DNS label: a macOS host name such as "devbox.local" or a fully qualified corporate name adds nothing to the label but noise and the network's domain.
	name, _, _ = strings.Cut(strings.TrimSpace(name), ".")
	return api.DeviceClient{Name: cliDeviceClientName, DeviceName: name}
}

func isDeviceToken(token string) bool {
	return strings.HasPrefix(token, deviceTokenPrefix)
}

// revokeDeviceTokens asks the gateway to revoke every per-device token among creds, in parallel and within one deviceTokenRevokeTimeout. It is strictly best effort: every error is ignored, because the local sign-out has already happened and an offline sign-out must still succeed. Credentials without the device-token prefix (legacy AccessTokens, OAuth relay keys) are skipped without any request.
func revokeDeviceTokens(creds ...*config.Credentials) {
	seen := make(map[string]bool, len(creds))
	var targets []*config.Credentials
	for _, c := range creds {
		if c == nil || !isDeviceToken(c.AccessToken) || seen[c.AccessToken] {
			continue
		}
		seen[c.AccessToken] = true
		targets = append(targets, c)
	}
	if len(targets) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), deviceTokenRevokeTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, c := range targets {
		wg.Add(1)
		go func(c *config.Credentials) {
			defer wg.Done()
			_ = api.ForCredentials(c).RevokePresentedDeviceToken(ctx)
		}(c)
	}
	wg.Wait()
}

// supersededDeviceToken returns old when it holds a per-device token that the newly stored credential replaces, i.e. the same account on the same gateway with a different bearer, and nil otherwise. The fresh token is never returned, so a re-login cannot revoke the credential it just obtained.
func supersededDeviceToken(old, fresh *config.Credentials) *config.Credentials {
	if old == nil || fresh == nil || !isDeviceToken(old.AccessToken) || old.AccessToken == fresh.AccessToken {
		return nil
	}
	if !sameLoginAccount(old, fresh) {
		return nil
	}
	return old
}
