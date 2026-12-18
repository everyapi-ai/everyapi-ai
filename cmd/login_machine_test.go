package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/cliout"
	"github.com/everyapi-ai/everyapi-sdk/api"
	"github.com/everyapi-ai/everyapi-sdk/config"
)

type fakeMachineLoginClient struct {
	start    *api.DeviceAuthStartResp
	startErr error
	// clientStartErr, when set, is what DeviceAuthStartForClient returns instead of start/startErr — e.g. a gateway that refuses the cli client.
	clientStartErr error
	calls          []string
	clients        []api.DeviceClient

	poll         *api.DeviceAuthPollResult
	pollErr      error
	oauthStart   *api.DeviceAuthStartResp
	oauthErr     error
	oauthToken   *api.OAuth2Token
	oauthPollErr error
}

func (f *fakeMachineLoginClient) DeviceAuthStartForClient(_ context.Context, client api.DeviceClient) (*api.DeviceAuthStartResp, error) {
	f.calls = append(f.calls, "client")
	f.clients = append(f.clients, client)
	if f.clientStartErr != nil {
		return nil, f.clientStartErr
	}
	return f.start, f.startErr
}

func (f *fakeMachineLoginClient) DeviceAuthStart(context.Context) (*api.DeviceAuthStartResp, error) {
	f.calls = append(f.calls, "legacy")
	return f.start, f.startErr
}

func (f *fakeMachineLoginClient) OAuth2DeviceStart(context.Context, string) (*api.DeviceAuthStartResp, error) {
	f.calls = append(f.calls, "oauth2")
	return f.oauthStart, f.oauthErr
}

func (f *fakeMachineLoginClient) PollUntilDone(context.Context, string, int) (*api.DeviceAuthPollResult, error) {
	return f.poll, f.pollErr
}

func (f *fakeMachineLoginClient) OAuth2PollUntilDone(context.Context, string, string, int) (*api.OAuth2Token, error) {
	return f.oauthToken, f.oauthPollErr
}

func decodeLoginMachineEvents(t *testing.T, out []byte) []loginMachineEvent {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(out))
	var events []loginMachineEvent
	for {
		var event loginMachineEvent
		if err := dec.Decode(&event); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode JSON-lines output %q: %v", out, err)
		}
		events = append(events, event)
	}
	return events
}

func TestLoginMachineEmitsSecretFreeEventsAndPersistsCredentials(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const (
		accessToken = "management-access-secret"
		relayKey    = "sk-everyapi-relay-secret"
		deviceCode  = "device-poll-secret"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user/self":
			if got := r.Header.Get("Authorization"); got != "Bearer "+accessToken {
				t.Errorf("self Authorization = %q", got)
			}
			_, _ = io.WriteString(w, `{"success":true,"data":{"id":7,"username":"alice","role":1}}`)
		case "/api/token/":
			_, _ = io.WriteString(w, `{"success":true,"data":{"items":[{"id":11,"name":"desktop","status":1,"group":""}]}}`)
		case "/api/token/11/key":
			_, _ = io.WriteString(w, `{"success":true,"data":{"key":"`+relayKey+`"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := &fakeMachineLoginClient{
		start: &api.DeviceAuthStartResp{
			DeviceCode:      deviceCode,
			UserCode:        "ABCD-EFGH",
			VerificationURI: server.URL + "/verify",
			ExpiresIn:       600,
			Interval:        1,
		},
		poll: &api.DeviceAuthPollResult{
			State:       api.PollAuthorized,
			AccessToken: accessToken,
			UserID:      7,
			Username:    "alice",
		},
	}
	var out bytes.Buffer
	if err := runLoginMachine(context.Background(), server.URL, client, &out); err != nil {
		t.Fatalf("runLoginMachine: %v", err)
	}

	events := decodeLoginMachineEvents(t, out.Bytes())
	if len(events) != 2 {
		t.Fatalf("events = %#v, want verification + authorized", events)
	}
	if events[0].Version != 1 || events[0].Type != "verification" ||
		events[0].VerificationURI != server.URL+"/verify" || events[0].UserCode != "ABCD-EFGH" {
		t.Fatalf("verification event = %#v", events[0])
	}
	if events[1].Version != 1 || events[1].Type != "authorized" || events[1].Username != "alice" {
		t.Fatalf("authorized event = %#v", events[1])
	}
	for _, secret := range []string{accessToken, relayKey, deviceCode} {
		if strings.Contains(out.String(), secret) {
			t.Fatalf("stdout leaked %q: %s", secret, out.String())
		}
	}
	creds, err := config.Load()
	if err != nil {
		t.Fatalf("load persisted credentials: %v", err)
	}
	if creds.AccessToken != accessToken || creds.RelayKey != relayKey || creds.UserID != 7 || creds.Username != "alice" {
		t.Fatalf("credentials not persisted completely: %+v", creds)
	}
}

func TestLoginMachineSupportsOAuth2FallbackWithoutLeakingTokens(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const (
		accessToken  = "sk-everyapi-oauth-access-secret"
		refreshToken = "oauth-refresh-secret"
	)
	client := &fakeMachineLoginClient{
		startErr: &api.APIError{StatusCode: http.StatusNotFound, Message: "missing"},
		oauthStart: &api.DeviceAuthStartResp{
			DeviceCode:      "oauth-device-secret",
			UserCode:        "OAUTH-CODE",
			VerificationURI: "https://app.everyapi.ai/cli/auth?code=OAUTH-CODE",
			ExpiresIn:       600,
			Interval:        1,
		},
		oauthToken: &api.OAuth2Token{
			AccessToken:  accessToken,
			RefreshToken: refreshToken,
			ExpiresAt:    2_000_000_000,
		},
	}
	var out bytes.Buffer
	if err := runLoginMachine(context.Background(), config.DefaultAPIBase, client, &out); err != nil {
		t.Fatalf("runLoginMachine OAuth2: %v", err)
	}
	for _, secret := range []string{accessToken, refreshToken, "oauth-device-secret"} {
		if strings.Contains(out.String(), secret) {
			t.Fatalf("stdout leaked %q: %s", secret, out.String())
		}
	}
	events := decodeLoginMachineEvents(t, out.Bytes())
	if len(events) != 2 || events[1].Type != "authorized" {
		t.Fatalf("events = %#v", events)
	}
	creds, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if creds.AccessToken != accessToken || creds.RelayKey != accessToken || creds.RefreshToken != refreshToken {
		t.Fatalf("OAuth credentials not persisted: %+v", creds)
	}
}

func TestLoginMachineEmitsStableTerminalFailureCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{name: "expired", err: api.ErrDeviceAuthExpired, code: "expired"},
		{name: "denied", err: api.ErrDeviceAuthDenied, code: "denied"},
		{name: "region blocked", err: api.ErrDeviceAuthRegionBlocked, code: "region_blocked"},
		{name: "cancelled", err: context.Canceled, code: "cancelled"},
		{name: "unavailable", err: errors.New("backend included sk-everyapi-server-secret"), code: "unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			client := &fakeMachineLoginClient{
				start: &api.DeviceAuthStartResp{
					DeviceCode:      "device-secret",
					UserCode:        "CODE",
					VerificationURI: "https://app.everyapi.ai/cli/auth",
				},
				pollErr: tc.err,
			}
			var out bytes.Buffer
			err := runLoginMachine(context.Background(), config.DefaultAPIBase, client, &out)
			if err == nil || err.Error() != "EVERYAPI_LOGIN_ERROR:"+tc.code {
				t.Fatalf("error = %v, want stable %s code", err, tc.code)
			}
			if strings.Contains(err.Error(), "server-secret") {
				t.Fatalf("diagnostic leaked backend text: %v", err)
			}
			events := decodeLoginMachineEvents(t, out.Bytes())
			if len(events) != 2 || events[0].Type != "verification" ||
				events[1].Type != "failed" || events[1].ErrorCode != tc.code {
				t.Fatalf("events = %#v", events)
			}
		})
	}
}

func TestLoginMachineRejectsUnsafeVerificationURLBeforePolling(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	client := &fakeMachineLoginClient{
		start: &api.DeviceAuthStartResp{
			DeviceCode:      "device-secret",
			UserCode:        "CODE",
			VerificationURI: "file:///tmp/not-browsable",
		},
		poll: &api.DeviceAuthPollResult{State: api.PollAuthorized},
	}
	var out bytes.Buffer
	err := runLoginMachine(context.Background(), config.DefaultAPIBase, client, &out)
	if err == nil || err.Error() != "EVERYAPI_LOGIN_ERROR:invalid_response" {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(out.String(), "file://") || strings.Contains(out.String(), "device-secret") {
		t.Fatalf("unsafe server data leaked to stdout: %s", out.String())
	}
	events := decodeLoginMachineEvents(t, out.Bytes())
	if len(events) != 1 || events[0].Type != "failed" || events[0].ErrorCode != "invalid_response" {
		t.Fatalf("events = %#v", events)
	}
}

func TestLoginMachineModeRejectsHumanAndUnknownFlagsWithoutOutput(t *testing.T) {
	for _, args := range [][]string{
		{"--format=json-lines", "--no-browser"},
		{"--format=json-lines", "--no-qr=false"},
		{"--format=json-lines", "unexpected"},
		{"--format=json"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			var out bytes.Buffer
			previous := cliout.Out
			cliout.Out = &out
			t.Cleanup(func() { cliout.Out = previous })

			err := Login(args)
			if err == nil || err.Error() != "EVERYAPI_LOGIN_ERROR:invalid_request" {
				t.Fatalf("Login(%v) error = %v", args, err)
			}
			if out.Len() != 0 {
				t.Fatalf("Login(%v) wrote stdout: %q", args, out.String())
			}
		})
	}
}

// TestStartDeviceFlowOrder pins the start fallbacks: the cli-client start first; a gateway that refuses the client gets the legacy body-less start; a gateway without the device-auth endpoint (404 on either start) falls through to the OAuth2 device grant.
func TestStartDeviceFlowOrder(t *testing.T) {
	withCLIHostname(t, "devbox")
	start := &api.DeviceAuthStartResp{DeviceCode: "dev", UserCode: "CODE", VerificationURI: "https://app.everyapi.ai/cli/auth"}
	oauthStart := &api.DeviceAuthStartResp{DeviceCode: "oauth-dev", UserCode: "OAUTH", VerificationURI: "https://app.everyapi.ai/cli/auth"}
	notFound := &api.APIError{StatusCode: http.StatusNotFound}
	cases := []struct {
		name       string
		client     *fakeMachineLoginClient
		wantCalls  string
		wantStart  *api.DeviceAuthStartResp
		wantOAuth2 bool
		wantErr    bool
	}{
		{name: "cli client accepted", client: &fakeMachineLoginClient{start: start}, wantCalls: "client", wantStart: start},
		{name: "cli client refused falls back to legacy", client: &fakeMachineLoginClient{start: start, clientStartErr: &api.ErrDeviceAuthStartRejected{Message: "Invalid scope"}}, wantCalls: "client,legacy", wantStart: start},
		{name: "missing endpoint falls back to oauth2", client: &fakeMachineLoginClient{startErr: notFound, oauthStart: oauthStart}, wantCalls: "client,oauth2", wantStart: oauthStart, wantOAuth2: true},
		{name: "refused then missing legacy falls back to oauth2", client: &fakeMachineLoginClient{clientStartErr: &api.ErrDeviceAuthStartRejected{}, startErr: notFound, oauthStart: oauthStart}, wantCalls: "client,legacy,oauth2", wantStart: oauthStart, wantOAuth2: true},
		{name: "server error is not retried", client: &fakeMachineLoginClient{clientStartErr: &api.APIError{StatusCode: http.StatusBadGateway}}, wantCalls: "client", wantErr: true},
		{name: "non-scope envelope failure is not retried as legacy", client: &fakeMachineLoginClient{start: start, clientStartErr: errors.New("device-auth-start: Internal store error")}, wantCalls: "client", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, oauth2, err := startDeviceFlow(context.Background(), tc.client)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.wantStart || oauth2 != tc.wantOAuth2 {
				t.Fatalf("start = %+v oauth2 = %v", got, oauth2)
			}
			if strings.Join(tc.client.calls, ",") != tc.wantCalls {
				t.Fatalf("calls = %v, want %s", tc.client.calls, tc.wantCalls)
			}
			if tc.client.clients[0] != (api.DeviceClient{Name: "cli", DeviceName: "devbox"}) {
				t.Fatalf("device client = %+v", tc.client.clients[0])
			}
		})
	}
}

// TestLoginMachineFallsBackToLegacyStartWhenClientRefused pins the desktop machine login against a gateway that knows client-scoped tokens but not the cli client: it retries the legacy start and completes normally.
func TestLoginMachineFallsBackToLegacyStartWhenClientRefused(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const accessToken = "management-access-secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user/self":
			_, _ = io.WriteString(w, `{"success":true,"data":{"id":7,"username":"alice","role":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := &fakeMachineLoginClient{
		clientStartErr: &api.ErrDeviceAuthStartRejected{Message: "Invalid scope"},
		start: &api.DeviceAuthStartResp{
			DeviceCode:      "device-secret",
			UserCode:        "ABCD-EFGH",
			VerificationURI: server.URL + "/verify",
			Interval:        1,
		},
		poll: &api.DeviceAuthPollResult{State: api.PollAuthorized, AccessToken: accessToken, UserID: 7, Username: "alice"},
	}
	var out bytes.Buffer
	if err := runLoginMachine(context.Background(), server.URL, client, &out); err != nil {
		t.Fatalf("runLoginMachine: %v", err)
	}
	if strings.Join(client.calls, ",") != "client,legacy" {
		t.Fatalf("calls = %v", client.calls)
	}
	events := decodeLoginMachineEvents(t, out.Bytes())
	if len(events) != 2 || events[1].Type != "authorized" {
		t.Fatalf("events = %#v", events)
	}
	creds, err := config.Load()
	if err != nil || creds.AccessToken != accessToken {
		t.Fatalf("credentials = %+v, %v", creds, err)
	}
}
