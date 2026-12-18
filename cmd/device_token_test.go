package cmd

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/everyapi-ai/everyapi-sdk/api"
	"github.com/everyapi-ai/everyapi-sdk/config"
)

// revokeRecorder is a fake gateway that records every bearer presented to POST /api/device-token/revoke and answers with status (200 by default) after delay.
type revokeRecorder struct {
	mu      sync.Mutex
	bearers []string
	others  []string
	status  int
	delay   time.Duration
	srv     *httptest.Server
}

func newRevokeRecorder(t *testing.T) *revokeRecorder {
	t.Helper()
	rec := &revokeRecorder{status: http.StatusOK}
	rec.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		if r.Method == http.MethodPost && r.URL.Path == "/api/device-token/revoke" {
			rec.bearers = append(rec.bearers, r.Header.Get("Authorization"))
		} else {
			rec.others = append(rec.others, r.Method+" "+r.URL.Path)
		}
		status, delay := rec.status, rec.delay
		rec.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"success":true,"data":{"revoked":true}}`))
	}))
	t.Cleanup(rec.srv.Close)
	return rec
}

func (r *revokeRecorder) revoked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.bearers...)
	sort.Strings(out)
	if len(r.others) > 0 {
		out = append(out, r.others...)
	}
	return out
}

func (r *revokeRecorder) creds(username string, id int, token string) *config.Credentials {
	return &config.Credentials{APIBase: r.srv.URL, AccessToken: token, UserID: id, Username: username}
}

// newRevokeTest isolates the config directory and the home directories the logout scrub touches, so no test reaches the developer's real client configs.
func newRevokeTest(t *testing.T) *revokeRecorder {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DSH_HOME", "")
	newAccountsTest(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	return newRevokeRecorder(t)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestLogoutRevokesDeviceToken(t *testing.T) {
	rec := newRevokeTest(t)
	seedActive(t, "alice", rec.creds("alice", 1, "eadt_alice"))

	var err error
	captureOut(t, func() { err = Logout(nil) })
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_alice"}) {
		t.Fatalf("revoke requests = %v", got)
	}
}

func TestLogoutLegacyTokenSendsNoRequest(t *testing.T) {
	rec := newRevokeTest(t)
	seedActive(t, "alice", rec.creds("alice", 1, "legacy-shared-access-token"))

	var err error
	captureOut(t, func() { err = Logout(nil) })
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	if got := rec.revoked(); len(got) != 0 {
		t.Fatalf("a legacy AccessToken must never reach the gateway on logout, got %v", got)
	}
}

func TestLogoutAllRevokesEveryDeviceToken(t *testing.T) {
	rec := newRevokeTest(t)
	seedActive(t, "work", rec.creds("alice", 1, "eadt_work"))
	seedParked(t, "personal", rec.creds("bob", 2, "eadt_personal"))
	seedParked(t, "old", rec.creds("carol", 3, "legacy-shared-access-token"))

	var err error
	captureOut(t, func() { err = Logout([]string{"--all"}) })
	if err != nil {
		t.Fatalf("logout --all: %v", err)
	}
	if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_personal", "Bearer eadt_work"}) {
		t.Fatalf("revoke requests = %v", got)
	}
	if infos, _ := config.ListAccounts(); len(infos) != 0 {
		t.Fatalf("accounts remain: %+v", infos)
	}
}

func TestLogoutUnderAccountSelectionRevokesOnlyThatToken(t *testing.T) {
	rec := newRevokeTest(t)
	seedActive(t, "work", rec.creds("alice", 1, "eadt_work"))
	seedParked(t, "personal", rec.creds("bob", 2, "eadt_personal"))
	if err := config.SelectAccount("personal"); err != nil {
		t.Fatalf("SelectAccount: %v", err)
	}

	var err error
	captureOut(t, func() { err = Logout(nil) })
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_personal"}) {
		t.Fatalf("revoke requests = %v", got)
	}
}

func TestAccountsRemoveRevokesDeviceToken(t *testing.T) {
	rec := newRevokeTest(t)
	seedActive(t, "work", rec.creds("alice", 1, "eadt_work"))
	seedParked(t, "personal", rec.creds("bob", 2, "eadt_personal"))

	var err error
	captureOut(t, func() { err = Accounts([]string{"remove", "personal"}) })
	if err != nil {
		t.Fatalf("accounts remove: %v", err)
	}
	if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_personal"}) {
		t.Fatalf("revoke requests = %v", got)
	}
}

// TestLogoutSucceedsWhenRevokeFails pins that the server-side revoke is best effort: a gateway error neither fails the logout nor keeps the credential on disk.
func TestLogoutSucceedsWhenRevokeFails(t *testing.T) {
	rec := newRevokeTest(t)
	rec.status = http.StatusInternalServerError
	seedActive(t, "alice", rec.creds("alice", 1, "eadt_alice"))

	var err error
	captureOut(t, func() { err = Logout(nil) })
	if err != nil {
		t.Fatalf("logout must ignore a failed revoke: %v", err)
	}
	if got := rec.revoked(); len(got) != 1 {
		t.Fatalf("revoke requests = %v", got)
	}
	if _, loadErr := config.Load(); loadErr == nil {
		t.Fatal("credential survived logout")
	}
}

// TestLogoutRevokeIsBoundedByTimeout pins that an unresponsive gateway delays logout by at most deviceTokenRevokeTimeout.
func TestLogoutRevokeIsBoundedByTimeout(t *testing.T) {
	rec := newRevokeTest(t)
	rec.delay = 10 * time.Second
	previous := deviceTokenRevokeTimeout
	deviceTokenRevokeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { deviceTokenRevokeTimeout = previous })
	seedActive(t, "alice", rec.creds("alice", 1, "eadt_alice"))

	started := time.Now()
	var err error
	captureOut(t, func() { err = Logout(nil) })
	if err != nil {
		t.Fatalf("logout must ignore a timed-out revoke: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("logout took %v, want it bounded by the revoke timeout", elapsed)
	}
	if _, loadErr := config.Load(); loadErr == nil {
		t.Fatal("credential survived logout")
	}
}

func TestCommitLoginCredentialsRevokesSupersededDeviceToken(t *testing.T) {
	t.Run("refresh active", func(t *testing.T) {
		rec := newRevokeTest(t)
		seedActive(t, "alice", rec.creds("alice", 1, "eadt_old"))
		if _, err := commitLoginCredentials(rec.creds("alice", 1, "eadt_new"), ""); err != nil {
			t.Fatalf("commitLoginCredentials: %v", err)
		}
		if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_old"}) {
			t.Fatalf("revoke requests = %v", got)
		}
	})
	t.Run("refresh parked", func(t *testing.T) {
		rec := newRevokeTest(t)
		seedActive(t, "alice", rec.creds("alice", 1, "eadt_alice"))
		seedParked(t, "work", rec.creds("bob", 2, "eadt_old"))
		if _, err := commitLoginCredentials(rec.creds("bob", 2, "eadt_new"), ""); err != nil {
			t.Fatalf("commitLoginCredentials: %v", err)
		}
		if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_old"}) {
			t.Fatalf("revoke requests = %v (the parked-away active account must not be revoked)", got)
		}
	})
	t.Run("refresh pinned slot", func(t *testing.T) {
		rec := newRevokeTest(t)
		seedActive(t, "work", rec.creds("alice", 1, "eadt_alice"))
		seedParked(t, "personal", rec.creds("bob", 2, "eadt_old"))
		if err := config.SelectAccount("personal"); err != nil {
			t.Fatalf("SelectAccount: %v", err)
		}
		if _, err := commitLoginCredentials(rec.creds("bob", 2, "eadt_new"), ""); err != nil {
			t.Fatalf("commitLoginCredentials: %v", err)
		}
		if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_old"}) {
			t.Fatalf("revoke requests = %v", got)
		}
	})
	t.Run("never the fresh token, never a legacy token, never another account", func(t *testing.T) {
		rec := newRevokeTest(t)
		seedActive(t, "alice", rec.creds("alice", 1, "eadt_same"))
		if _, err := commitLoginCredentials(rec.creds("alice", 1, "eadt_same"), ""); err != nil {
			t.Fatalf("commitLoginCredentials: %v", err)
		}
		// A different account parks alice rather than replacing her credential.
		if _, err := commitLoginCredentials(rec.creds("bob", 2, "eadt_bob"), ""); err != nil {
			t.Fatalf("commitLoginCredentials: %v", err)
		}
		if got := rec.revoked(); len(got) != 0 {
			t.Fatalf("revoke requests = %v, want none", got)
		}
	})
	t.Run("legacy predecessor is never sent", func(t *testing.T) {
		rec := newRevokeTest(t)
		seedActive(t, "alice", rec.creds("alice", 1, "legacy-shared-access-token"))
		if _, err := commitLoginCredentials(rec.creds("alice", 1, "eadt_new"), ""); err != nil {
			t.Fatalf("commitLoginCredentials: %v", err)
		}
		if got := rec.revoked(); len(got) != 0 {
			t.Fatalf("revoke requests = %v, want none", got)
		}
	})
	t.Run("other gateway is not the same credential", func(t *testing.T) {
		rec := newRevokeTest(t)
		other := newRevokeRecorder(t)
		seedActive(t, "alice", rec.creds("alice", 1, "eadt_old"))
		if _, err := commitLoginCredentials(other.creds("alice", 1, "eadt_new"), ""); err != nil {
			t.Fatalf("commitLoginCredentials: %v", err)
		}
		if got := append(rec.revoked(), other.revoked()...); len(got) != 0 {
			t.Fatalf("revoke requests = %v, want none", got)
		}
	})
}

// TestUninstallRevokesEveryDeviceToken pins that uninstall, which signs the machine out by deleting the config directory, revokes every stored per-device token like logout --all does, while a legacy AccessToken still sends no request.
func TestUninstallRevokesEveryDeviceToken(t *testing.T) {
	rec := newRevokeTest(t)
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "data"))
	_ = stubBinaryRemover(t)
	seedActive(t, "work", rec.creds("alice", 1, "eadt_work"))
	seedParked(t, "personal", rec.creds("bob", 2, "eadt_personal"))
	seedParked(t, "old", rec.creds("carol", 3, "legacy-shared-access-token"))

	var err error
	captureOut(t, func() { err = Uninstall([]string{"--yes", "--keep-binary"}) })
	if err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_personal", "Bearer eadt_work"}) {
		t.Fatalf("revoke requests = %v", got)
	}
	if _, loadErr := config.Load(); loadErr == nil {
		t.Fatal("credential survived uninstall")
	}
}

// TestUninstallWithPinnedAccountRevokesTheRealActiveToken pins that a --account / EVERYAPI_ACCOUNT selection does not hide the real active credential from uninstall: the selection redirects config.Load to the parked account, and the active credentials.json must still be read and revoked before the directory is wiped.
func TestUninstallWithPinnedAccountRevokesTheRealActiveToken(t *testing.T) {
	rec := newRevokeTest(t)
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "data"))
	_ = stubBinaryRemover(t)
	seedActive(t, "home", rec.creds("alice", 1, "eadt_home"))
	seedParked(t, "work", rec.creds("bob", 2, "eadt_work"))
	if err := config.SelectAccount("work"); err != nil {
		t.Fatalf("select account: %v", err)
	}
	t.Cleanup(func() { _ = config.SelectAccount("") })

	var err error
	captureOut(t, func() { err = Uninstall([]string{"--yes", "--keep-binary"}) })
	if err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if got := rec.revoked(); !equalStrings(got, []string{"Bearer eadt_home", "Bearer eadt_work"}) {
		t.Fatalf("revoke requests = %v", got)
	}
}

// TestCLIDeviceClientKeepsFirstHostLabel pins that only the first DNS label of the host name is sent, so "devbox.local" or a fully qualified name does not leak the network's domain into the device label.
func TestCLIDeviceClientKeepsFirstHostLabel(t *testing.T) {
	for in, want := range map[string]string{"devbox.local": "devbox", " build-01.corp.example.com ": "build-01", "devbox": "devbox", "": ""} {
		withCLIHostname(t, in)
		if got := cliDeviceClient(); got != (api.DeviceClient{Name: "cli", DeviceName: want}) {
			t.Fatalf("%q: got %+v, want device name %q", in, got, want)
		}
	}
}

// TestUninstallKeepConfigRevokesNothing pins that --keep-config, which leaves the credentials usable on disk, does not revoke them server-side.
func TestUninstallKeepConfigRevokesNothing(t *testing.T) {
	rec := newRevokeTest(t)
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "data"))
	_ = stubBinaryRemover(t)
	seedActive(t, "alice", rec.creds("alice", 1, "eadt_alice"))

	var err error
	captureOut(t, func() { err = Uninstall([]string{"--yes", "--keep-config", "--keep-binary"}) })
	if err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if got := rec.revoked(); len(got) != 0 {
		t.Fatalf("--keep-config must not revoke the kept credential, got %v", got)
	}
	if _, loadErr := config.Load(); loadErr != nil {
		t.Fatalf("--keep-config removed the credential: %v", loadErr)
	}
}
