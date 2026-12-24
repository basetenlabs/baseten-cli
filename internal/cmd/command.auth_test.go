package cmd_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	internalcmd "github.com/basetenlabs/baseten-cli/internal/cmd"
	"github.com/creack/pty"
)

// newAuthHarness returns a CommandHarness with the env credential vars cleared
// so auth commands exercise the profile store rather than ephemeral env auth.
func newAuthHarness(t *testing.T) *CommandHarness {
	h := NewCommandHarness(t)
	t.Setenv("BASETEN_API_KEY", "")
	t.Setenv("BASETEN_PROFILE", "")
	return h
}

// pointManagementAt routes management API calls (and OAuth endpoints) to urlStr
// and uses it as the login remote.
func pointManagementAt(t *testing.T, urlStr string) {
	t.Helper()
	t.Setenv("BASETEN_REMOTE_URL", urlStr)
	t.Setenv("BASETEN_MANAGEMENT_API_URL_OVERRIDE", urlStr)
}

// configDirStore returns a Store pointed at the harness's BASETEN_CONFIG_DIR.
func configDirStore(t *testing.T) *auth.Store {
	t.Helper()
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		t.Fatalf("resolving config dir: %v", err)
	}
	return auth.NewStore(auth.StoreOptions{Dir: dir})
}

// userInfoServer returns an httptest server that answers /v1/users/me. Every
// request path and auth header is captured for assertions.
type userInfoServer struct {
	*httptest.Server
	LastAuthHeader string
	Paths          []string
}

func newUserInfoServer(t *testing.T) *userInfoServer {
	t.Helper()
	s := &userInfoServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.LastAuthHeader = r.Header.Get("Authorization")
		s.Paths = append(s.Paths, r.URL.Path)
		if r.URL.Path == "/v1/users/me" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"user_id":        "user-abc",
				"email":          "user@example.com",
				"name":           "Test User",
				"workspace_name": "my-workspace",
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func Test_Auth_Status_NotLoggedIn(t *testing.T) {
	h := newAuthHarness(t)
	h.Require.Error(h.Execute("auth", "status"))
	h.Require.Equal(1, h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "not logged in")
}

func Test_Auth_Status_APIKey(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-xyz", true, nil))

	h.Require.NoError(h.Execute("auth", "status"))
	out := h.Stdout.String()
	h.Require.Contains(out, "alice")
	h.Require.Contains(out, "https://app.example.com")
	h.Require.Contains(out, "api_key")
}

func Test_Auth_Status_JSON(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-xyz", true, nil))

	h.Require.NoError(h.Execute("auth", "status", "--output", "json"))
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal(cmd.AuthStatusResult{
		Profile:   "alice",
		RemoteURL: "https://app.example.com",
		AuthType:  "api_key",
		Source:    "profile",
	}, got)
}

func Test_Auth_Status_EphemeralEnvAPIKey(t *testing.T) {
	h := newAuthHarness(t)
	t.Setenv("BASETEN_API_KEY", "env-key")

	h.Require.NoError(h.Execute("auth", "status"))
	h.Require.Contains(h.Stdout.String(), "BASETEN_API_KEY")
}

func Test_Auth_Status_ProfileFlagSelects(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.other.example.com", "key-b", false, nil))

	h.Require.NoError(h.Execute("auth", "status", "--profile", "bob", "--output", "json"))
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal("bob", got.Profile)
}

func Test_Auth_Status_MissingProfileSuggestsAdding(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))

	err := h.Execute("auth", "status", "--profile", "ghost")
	h.Require.Error(err)
	h.Require.Equal(1, h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "baseten auth login --profile ghost --no-switch")
	h.Require.Contains(h.Stderr.String(), "existing profiles: alice")
}

// authListLine returns the text-table line for the named profile.
func authListLine(h *CommandHarness, name string) string {
	for line := range strings.Lines(h.Stdout.String()) {
		if strings.Contains(line, " "+name+" ") {
			return line
		}
	}
	h.Require.Failf("profile not listed", "no line for %q in:\n%s", name, h.Stdout.String())
	return ""
}

// authListCurrent runs `auth list` as JSON and returns the current profile
// names.
func authListCurrent(h *CommandHarness, args ...string) []string {
	h.Require.NoError(h.Execute(append([]string{"auth", "list", "--output", "json"}, args...)...))
	var got cmd.AuthListResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	var current []string
	for _, p := range got.Profiles {
		if p.Current {
			current = append(current, p.Profile)
		}
	}
	return current
}

func Test_Auth_List_Empty(t *testing.T) {
	h := newAuthHarness(t)
	h.Require.NoError(h.Execute("auth", "list"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No profiles found.")
}

func Test_Auth_List_DefaultRemote(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.baseten.co", "key-b", false, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.baseten.co", "key-a", true, nil))

	h.Require.NoError(h.Execute("auth", "list"))
	out := h.Stdout.String()
	h.Require.NotContains(out, "REMOTE")
	h.Require.Less(strings.Index(out, "alice"), strings.Index(out, "bob"))
	h.Require.True(strings.HasPrefix(authListLine(h, "alice"), "*"))
	h.Require.False(strings.HasPrefix(authListLine(h, "bob"), "*"))
}

func Test_Auth_List_MixedRemotes(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.baseten.co", "key-a", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.example.com", "key-b", false, nil))

	h.Require.NoError(h.Execute("auth", "list"))
	h.Require.Contains(h.Stdout.String(), "REMOTE")
	h.Require.Contains(authListLine(h, "bob"), "https://app.example.com")
}

func Test_Auth_List_JSON(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))

	h.Require.NoError(h.Execute("auth", "list", "--output", "json"))
	var got cmd.AuthListResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal([]cmd.AuthListProfile{{
		Profile:   "alice",
		RemoteURL: "https://app.example.com",
		AuthType:  "api_key",
		Current:   true,
	}}, got.Profiles)
}

func Test_Auth_List_EnvProfileMarksCurrent(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.baseten.co", "key-a", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.baseten.co", "key-b", false, nil))
	t.Setenv("BASETEN_PROFILE", "bob")

	h.Require.Equal([]string{"bob"}, authListCurrent(h))
}

func Test_Auth_List_ProfileFlagMarksCurrent(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.baseten.co", "key-a", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.baseten.co", "key-b", false, nil))

	h.Require.Equal([]string{"bob"}, authListCurrent(h, "--profile", "bob"))
}

func Test_Auth_List_EphemeralEnvAPIKey(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.baseten.co", "key-a", true, nil))
	t.Setenv("BASETEN_API_KEY", "env-key")

	h.Require.Empty(authListCurrent(h))
}

func Test_Auth_Logout_NoCurrentProfile(t *testing.T) {
	h := newAuthHarness(t)
	h.Require.Error(h.Execute("auth", "logout"))
	h.Require.Equal(1, h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "no current profile")
}

func Test_Auth_Logout_RemovesCurrentProfile(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-xyz", true, nil))

	h.Require.NoError(h.Execute("auth", "logout"))
	h.Require.Contains(h.Stdout.String(), "alice")

	_, _, ok, err := configDirStore(t).CurrentProfile()
	h.Require.NoError(err)
	h.Require.False(ok, "profile should be removed")
}

func Test_Auth_Logout_ProfileFlagSelects(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.example.com", "key-b", false, nil))

	h.Require.NoError(h.Execute("auth", "logout", "--profile", "bob"))

	_, ok := configDirStore(t).GetProfile("bob")
	h.Require.False(ok, "named profile should be removed")
	name, _, ok, err := configDirStore(t).CurrentProfile()
	h.Require.NoError(err)
	h.Require.True(ok, "current profile must be untouched")
	h.Require.Equal("alice", name)
}

func Test_Auth_Logout_APIKey_SkipsServerCall(t *testing.T) {
	h := newAuthHarness(t)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	pointManagementAt(t, srv.URL)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", srv.URL, "key-xyz", true, nil))

	h.Require.NoError(h.Execute("auth", "logout"))
	h.Require.Equal(0, calls, "API key logout should not call server")
}

func Test_Auth_Logout_OAuth_CallsRevokeEndpoint(t *testing.T) {
	h := newAuthHarness(t)
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	pointManagementAt(t, srv.URL)

	store := configDirStore(t)
	cred := auth.OAuthCredential{AccessToken: "at_abc", RefreshToken: "rt_abc"}
	h.Require.NoError(store.SetOAuthProfile(t.Context(), auth.SetOAuthProfileOptions{
		ProfileName: "alice", RemoteURL: srv.URL, ClientID: cmd.OAuthClientIDDefault, Credential: cred, SwitchCurrent: true,
	}))

	h.Require.NoError(h.Execute("auth", "logout"))
	h.Require.Equal("/v1/users/auth/logout", gotPath)
	h.Require.Equal("Bearer at_abc", gotAuth)

	_, _, ok, err := configDirStore(t).CurrentProfile()
	h.Require.NoError(err)
	h.Require.False(ok, "profile should be removed")
}

func Test_Auth_Logout_OAuth_WarnsOnServerFailureButStillRemoves(t *testing.T) {
	h := newAuthHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"VALIDATION_ERROR","message":"nope"}`, http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	pointManagementAt(t, srv.URL)

	store := configDirStore(t)
	cred := auth.OAuthCredential{AccessToken: "at_abc", RefreshToken: "rt_abc"}
	h.Require.NoError(store.SetOAuthProfile(t.Context(), auth.SetOAuthProfileOptions{
		ProfileName: "alice", RemoteURL: srv.URL, ClientID: cmd.OAuthClientIDDefault, Credential: cred, SwitchCurrent: true,
	}))

	h.Require.NoError(h.Execute("auth", "logout"))
	h.Require.Contains(h.Stderr.String(), "warning")

	_, _, ok, err := configDirStore(t).CurrentProfile()
	h.Require.NoError(err)
	h.Require.False(ok, "profile should still be removed after server failure")
}

func Test_Auth_Switch_RequiresProfileNonInteractive(t *testing.T) {
	h := newAuthHarness(t)
	err := h.Execute("auth", "switch")
	h.Require.ErrorContains(err, "--profile")
}

func Test_Auth_Switch_UpdatesCurrentProfile(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-alice", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.example.com", "key-bob", true, nil))

	h.Require.NoError(h.Execute("auth", "switch", "--profile", "alice"))

	name, _, _, err := configDirStore(t).CurrentProfile()
	h.Require.NoError(err)
	h.Require.Equal("alice", name)
}

func Test_Auth_Switch_UnknownProfileFails(t *testing.T) {
	h := newAuthHarness(t)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-alice", true, nil))

	h.Require.Error(h.Execute("auth", "switch", "--profile", "ghost"))
	h.Require.Equal(1, h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "not found")
}

func Test_Auth_Login_APIKey_Stdin(t *testing.T) {
	h := newAuthHarness(t)
	srv := newUserInfoServer(t)
	pointManagementAt(t, srv.URL)

	h.Stdin.WriteString("secret-api-key\n")
	h.Require.NoError(h.Execute("auth", "login", "--with-api-key", "--profile", "my-laptop"))

	h.Require.Equal("Api-Key secret-api-key", srv.LastAuthHeader)
	h.Require.Contains(h.Stdout.String(), "user@example.com")
	h.Require.Contains(h.Stdout.String(), "my-laptop")

	store := configDirStore(t)
	name, profile, ok, err := store.CurrentProfile()
	h.Require.NoError(err)
	h.Require.True(ok)
	h.Require.Equal("my-laptop", name)
	h.Require.Equal(auth.AuthTypeAPIKey, profile.AuthType)

	got, err := store.GetAPIKey(t.Context(), "my-laptop")
	h.Require.NoError(err)
	h.Require.Equal("secret-api-key", got)
}

func Test_Auth_Login_APIKey_EmptyEmail(t *testing.T) {
	h := newAuthHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"user_id": "team-abc", "email": "", "workspace_name": "Test Workspace",
		})
	}))
	t.Cleanup(srv.Close)
	pointManagementAt(t, srv.URL)

	h.Stdin.WriteString("test-team-key\n")
	h.Require.NoError(h.Execute("auth", "login", "--with-api-key", "--profile", "qa"))
	h.Require.Equal("Logged in to workspace Test Workspace as profile qa\n", h.Stdout.String())
}

func Test_Auth_Login_APIKey_NoSwitchKeepsCurrent(t *testing.T) {
	h := newAuthHarness(t)
	srv := newUserInfoServer(t)
	pointManagementAt(t, srv.URL)

	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "existing", srv.URL, "key-existing", true, nil))

	h.Stdin.WriteString("secret-api-key\n")
	h.Require.NoError(h.Execute("auth", "login", "--with-api-key", "--profile", "my-laptop", "--no-switch"))

	name, _, ok, err := configDirStore(t).CurrentProfile()
	h.Require.NoError(err)
	h.Require.True(ok)
	h.Require.Equal("existing", name, "--no-switch must not move the current pointer")
}

// devNullStdin points the harness at /dev/null, as cron and CI do. It is a
// character device without being a terminal, so it must take the
// non-interactive branch rather than trying to prompt.
func devNullStdin(t *testing.T, h *CommandHarness) {
	f, err := os.Open(os.DevNull)
	h.Require.NoError(err)
	t.Cleanup(func() { _ = f.Close() })
	h.StdinReader = f
}

func Test_Auth_Login_DevNullStdinRequiresMethodFlag(t *testing.T) {
	h := newAuthHarness(t)
	pointManagementAt(t, "http://127.0.0.1:1")
	devNullStdin(t, h)

	err := h.Execute("auth", "login")
	h.Require.ErrorContains(err, "must specify --web or --with-api-key when not interactive")
}

func Test_Auth_Login_APIKey_DevNullStdinEmptyFails(t *testing.T) {
	h := newAuthHarness(t)
	pointManagementAt(t, "http://127.0.0.1:1")
	devNullStdin(t, h)

	// Reads stdin, hits EOF immediately, and reports the empty key rather
	// than prompting.
	err := h.Execute("auth", "login", "--with-api-key", "--profile", "my-laptop")
	h.Require.ErrorContains(err, "empty")
}

func Test_Auth_Login_APIKey_EmptyFails(t *testing.T) {
	h := newAuthHarness(t)
	pointManagementAt(t, "http://127.0.0.1:1")

	h.Stdin.WriteString("\n")
	err := h.Execute("auth", "login", "--with-api-key", "--profile", "my-laptop")
	h.Require.ErrorContains(err, "empty")
}

func Test_Auth_Login_APIKey_RequiresProfileNonInteractive(t *testing.T) {
	h := newAuthHarness(t)
	srv := newUserInfoServer(t)
	pointManagementAt(t, srv.URL)

	h.Stdin.WriteString("secret-api-key\n")
	err := h.Execute("auth", "login", "--with-api-key")
	h.Require.ErrorContains(err, "--profile")
}

func Test_Auth_Login_RejectsWebAndKeyFlags(t *testing.T) {
	h := newAuthHarness(t)
	err := h.Execute("auth", "login", "--web", "--with-api-key", "--profile", "x")
	h.Require.ErrorContains(err, "mutually exclusive")
}

// deviceAuthServer mocks the device flow endpoints plus /v1/users/me.
type deviceAuthServer struct {
	*httptest.Server
	DeviceAuthCalls  int
	DeviceTokenCalls int
}

func newDeviceAuthServer(t *testing.T) *deviceAuthServer {
	t.Helper()
	s := &deviceAuthServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/users/auth/device/authorize":
			s.DeviceAuthCalls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "dev-code-xyz",
				"user_code":                 "ABCD-EFGH",
				"verification_uri":          "https://auth.example.com/device",
				"verification_uri_complete": "https://auth.example.com/device?user_code=ABCD-EFGH",
				"expires_in":                300,
				"interval":                  1,
			})
		case "/v1/users/auth/device/token":
			s.DeviceTokenCalls++
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if r.Form.Get("device_code") != "dev-code-xyz" {
				http.Error(w, "bad device code", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "access-xyz",
				"refresh_token": "refresh-xyz",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		case "/v1/users/me":
			if r.Header.Get("Authorization") != "Bearer access-xyz" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"user_id":        "user-abc",
				"email":          "user@example.com",
				"name":           "Test User",
				"workspace_name": "my-workspace",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func Test_Auth_Login_Web_DeviceFlow(t *testing.T) {
	h := newAuthHarness(t)
	srv := newDeviceAuthServer(t)
	pointManagementAt(t, srv.URL)

	h.Require.NoError(h.Execute("auth", "login", "--web"))
	h.Require.Equal([]string{"https://auth.example.com/device?user_code=ABCD-EFGH"}, h.OpenedURLs)

	h.Require.Equal(1, srv.DeviceAuthCalls)
	h.Require.GreaterOrEqual(srv.DeviceTokenCalls, 1)
	h.Require.Contains(h.Stderr.String(), "ABCD-EFGH")
	h.Require.Contains(h.Stdout.String(), "user@example.com")

	store := configDirStore(t)
	name, profile, ok, err := store.CurrentProfile()
	h.Require.NoError(err)
	h.Require.True(ok)
	h.Require.Contains(name, "user@example.com", "profile is named after the email")
	h.Require.Equal(auth.AuthTypeOAuth, profile.AuthType)

	cred, err := store.GetOAuthCredential(t.Context(), name, cmd.OAuthClientIDDefault)
	h.Require.NoError(err)
	h.Require.Equal("access-xyz", cred.AccessToken)
	h.Require.Equal("refresh-xyz", cred.RefreshToken)
}

func Test_Auth_Login_Web_CancelDuringDeviceAuth(t *testing.T) {
	h := newAuthHarness(t)
	ctx, cancel := context.WithCancel(h.Context)
	h.Context = ctx
	// The device authorization request never gets a response. Once it arrives,
	// the command is cancelled as Ctrl-C would, and the request must be aborted
	// rather than left waiting.
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		cancel()
		<-release
	}))
	t.Cleanup(srv.Close)
	// Registered after srv.Close so it runs first, letting Close finish.
	t.Cleanup(func() { close(release) })
	pointManagementAt(t, srv.URL)

	h.Require.Error(h.Execute("auth", "login", "--web"))
	h.Require.Equal(int(cmd.ExitInterrupted), h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "Canceled.")
	h.Require.Empty(h.OpenedURLs)
}

func Test_Auth_Login_Web_ProfileFlagOverridesName(t *testing.T) {
	h := newAuthHarness(t)
	srv := newDeviceAuthServer(t)
	pointManagementAt(t, srv.URL)

	h.Require.NoError(h.Execute("auth", "login", "--web", "--profile", "work"))
	h.Require.Equal([]string{"https://auth.example.com/device?user_code=ABCD-EFGH"}, h.OpenedURLs)

	name, _, ok, err := configDirStore(t).CurrentProfile()
	h.Require.NoError(err)
	h.Require.True(ok)
	h.Require.Equal("work", name)
}

// setWorkloadIdentityEnv clears BASETEN_API_KEY and configures workload
// identity with an identity token file, returning its path.
func setWorkloadIdentityEnv(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("identity-jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASETEN_API_KEY", "")
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TOKEN_FILE", file)
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID", "rule-1")
	return file
}

// setInlineWorkloadIdentityEnv clears BASETEN_API_KEY and configures workload
// identity with the identity token itself.
func setInlineWorkloadIdentityEnv(t *testing.T) {
	t.Helper()
	t.Setenv("BASETEN_API_KEY", "")
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TOKEN", "identity-jwt")
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID", "rule-1")
}

// serveTokenExchange answers the workload identity token exchange on the
// harness's management API, refusing it with invalid_grant when refuse is set.
func serveTokenExchange(h *CommandHarness, refuse bool) {
	h.MockManagementAPI().SetRouteFunc("POST", "/v1/auth/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if refuse {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "wif-access", "token_type": "Bearer", "expires_in": 3600})
	})
}

func Test_Auth_Status_WorkloadIdentity(t *testing.T) {
	h := newAuthHarness(t)
	file := setWorkloadIdentityEnv(t)
	t.Setenv("BASETEN_REMOTE_URL", "https://app.example.com")

	h.Require.NoError(h.Execute("auth", "status"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Using workload identity")
	h.Require.Contains(out, "Trust rule: rule-1")
	h.Require.Contains(out, "Identity token file: "+file)
	h.Require.Contains(out, "https://app.example.com")

	h.Require.NoError(h.Execute("auth", "status", "--output", "json"))
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal(cmd.AuthStatusResult{
		RemoteURL:         "https://app.example.com",
		AuthType:          "workload_identity",
		Source:            "workload_identity",
		TrustRuleID:       "rule-1",
		IdentityTokenFile: file,
	}, got)
}

func Test_Auth_Status_WorkloadIdentityInlineToken(t *testing.T) {
	h := newAuthHarness(t)
	setInlineWorkloadIdentityEnv(t)

	h.Require.NoError(h.Execute("auth", "status"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Identity token: from BASETEN_WORKLOAD_IDENTITY_TOKEN")
	h.Require.NotContains(out, "identity-jwt")

	h.Require.NoError(h.Execute("auth", "status", "--output", "json"))
	h.Require.NotContains(h.Stdout.String(), "identity-jwt")
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal("rule-1", got.TrustRuleID)
	h.Require.True(got.IdentityTokenInline)
	h.Require.Empty(got.IdentityTokenFile)
}

func Test_Auth_Status_APIKeyWithWorkloadIdentityIsError(t *testing.T) {
	h := newAuthHarness(t)
	setWorkloadIdentityEnv(t)
	t.Setenv("BASETEN_API_KEY", "env-key")

	h.Require.Error(h.Execute("auth", "status"))
	h.Require.Contains(h.Stderr.String(), "both BASETEN_API_KEY and workload identity")
	h.Require.NotContains(h.Stderr.String(), "env-key")
}

func Test_Auth_Status_ProfileSource(t *testing.T) {
	h := newAuthHarness(t)
	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-xyz", true, nil))

	h.Require.NoError(h.Execute("auth", "status", "--output", "json"))
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal("profile", got.Source)
}

func Test_Auth_Status_WorkloadIdentityHalfConfigured(t *testing.T) {
	h := newAuthHarness(t)
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID", "rule-1")

	h.Require.Error(h.Execute("auth", "status"))
	h.Require.Contains(h.Stderr.String(), "BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID is set but neither "+
		"BASETEN_WORKLOAD_IDENTITY_TOKEN_FILE nor BASETEN_WORKLOAD_IDENTITY_TOKEN is")
}

func Test_Auth_WorkloadIdentityToken_PrintsToken(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"file", func(t *testing.T) { setWorkloadIdentityEnv(t) }},
		{"inline", setInlineWorkloadIdentityEnv},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAuthHarness(t)
			tc.setup(t)
			serveTokenExchange(h, false)

			h.Require.NoError(h.Execute("auth", "workload-identity-token"))
			h.Require.Equal("wif-access\n", h.Stdout.String())

			h.Require.NoError(h.Execute("auth", "workload-identity-token", "--output", "json"))
			var got cmd.AuthWorkloadIdentityTokenResult
			h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
			h.Require.Equal("wif-access", got.Token)
			h.Require.NotNil(got.ExpiresAt)
			h.Require.WithinDuration(time.Now().Add(time.Hour), *got.ExpiresAt, time.Minute)
		})
	}
}

func Test_Auth_WorkloadIdentityToken_InvalidGrant(t *testing.T) {
	h := newAuthHarness(t)
	setWorkloadIdentityEnv(t)
	serveTokenExchange(h, true)

	h.Require.Error(h.Execute("auth", "workload-identity-token"))
	h.Require.Equal(int(cmd.ExitAuth), h.ExitCode)
	h.Require.Empty(h.Stdout.String())
	h.Require.Contains(h.Stderr.String(),
		"workload identity (BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID=rule-1, BASETEN_WORKLOAD_IDENTITY_TOKEN_FILE=")
	h.Require.Contains(h.Stderr.String(), "refused for trust rule rule-1")
}

func Test_Auth_WorkloadIdentityToken_NotConfigured(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"none", func(t *testing.T) {}},
		{"api key env", func(t *testing.T) { t.Setenv("BASETEN_API_KEY", "env-key") }},
		{"oauth profile", func(t *testing.T) {
			if err := configDirStore(t).SetOAuthProfile(t.Context(), auth.SetOAuthProfileOptions{
				ProfileName: "alice", RemoteURL: "https://app.example.com", ClientID: cmd.OAuthClientIDDefault, SwitchCurrent: true,
				Credential: auth.OAuthCredential{AccessToken: "oauth-access", RefreshToken: "refresh", Expiry: time.Now().Add(time.Hour)},
			}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAuthHarness(t)
			tc.setup(t)
			h.Require.Error(h.Execute("auth", "workload-identity-token"))
			h.Require.Empty(h.Stdout.String())
			h.Require.Contains(h.Stderr.String(), "workload identity is not configured")
			h.Require.NotContains(h.Stderr.String(), "env-key")
			h.Require.NotContains(h.Stderr.String(), "oauth-access")
		})
	}
}

func Test_Auth_List_WorkloadIdentityMarksNoProfile(t *testing.T) {
	h := newAuthHarness(t)
	h.Require.NoError(configDirStore(t).SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))
	setWorkloadIdentityEnv(t)

	h.Require.Empty(authListCurrent(h))
}

// newExplicitProfileHarness returns an auth harness with profiles alice
// (current) and bob stored, then explicit profile selection enabled.
func newExplicitProfileHarness(t *testing.T) *CommandHarness {
	h := newAuthHarness(t)
	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "bob", "https://app.example.com", "key-b", false, nil))
	h.Require.NoError(store.SetRequireExplicitProfile(true))
	return h
}

func Test_Auth_Config_Update_RequireExplicitProfile(t *testing.T) {
	h := newAuthHarness(t)
	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))

	h.Require.NoError(h.Execute("auth", "config", "update", "--require-explicit-profile"))
	h.Require.Equal("Require explicit profile: true\n", h.Stdout.String())
	h.Require.NoError(h.Execute("auth", "config", "describe", "--output", "json"))
	var got cmd.AuthConfigResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.True(got.RequireExplicitProfile)
	_, _, _, err := configDirStore(t).CurrentProfile()
	var required *auth.ErrExplicitProfileRequired
	h.Require.ErrorAs(err, &required)

	h.Require.NoError(h.Execute("auth", "config", "update", "--require-explicit-profile=false"))
	h.Require.Contains(h.Stderr.String(), "select one with `baseten auth switch --profile <profile>`")
	h.Require.NoError(h.Execute("auth", "config", "describe"))
	h.Require.Equal("Require explicit profile: false\n", h.Stdout.String())
}

func Test_Auth_Config_Update_DisableWithCurrentProfileNoHint(t *testing.T) {
	h := newAuthHarness(t)
	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "alice", "https://app.example.com", "key-a", true, nil))

	h.Require.NoError(h.Execute("auth", "config", "update", "--require-explicit-profile=false"))
	h.Require.NotContains(h.Stderr.String(), "auth switch")
}

func Test_Auth_Config_Update_RequiresSetting(t *testing.T) {
	h := newAuthHarness(t)
	h.Require.ErrorContains(h.Execute("auth", "config", "update"), "no settings to update")
}

func Test_Auth_Status_ExplicitProfileNonInteractiveErrors(t *testing.T) {
	h := newExplicitProfileHarness(t)
	h.Require.Error(h.Execute("auth", "status"))
	h.Require.Contains(h.Stderr.String(), "explicit profile selection is required (2 profiles exist)")
	h.Require.Contains(h.Stderr.String(), "--profile alice")
	h.Require.Contains(h.Stderr.String(), "--profile bob")
}

func Test_Auth_Status_ExplicitProfilePrompts(t *testing.T) {
	h := newExplicitProfileHarness(t)
	h.Context = internalcmd.WithPromptAnswers(h.Context, "2")
	h.Require.NoError(h.Execute("auth", "status"))
	h.Require.Contains(h.Stderr.String(), "Use which profile?")
	h.Require.Contains(h.Stdout.String(), "bob\n")
	h.Require.Contains(h.Stdout.String(), "Explicit profile selection: required")
}

func Test_Auth_Status_ExplicitProfileAccessiblePromptKeepsJSONClean(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("accessible prompt is tested through a Unix pseudo-terminal")
	}
	h := newExplicitProfileHarness(t)
	// TERM=dumb puts huh in accessible mode, whose output defaults to stdout.
	t.Setenv("TERM", "dumb")
	control, terminal, err := pty.Open()
	h.Require.NoError(err)
	t.Cleanup(func() {
		_ = control.Close()
		_ = terminal.Close()
	})
	_, err = control.WriteString("2\n")
	h.Require.NoError(err)
	h.StdinReader = terminal
	h.Require.NoError(h.Execute("auth", "status", "--output", "json"))
	h.Require.Contains(h.Stderr.String(), "Use which profile?")
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal("bob", got.Profile)
}

func Test_Auth_Status_ExplicitProfileFromEnv(t *testing.T) {
	h := newExplicitProfileHarness(t)
	t.Setenv("BASETEN_PROFILE", "bob")
	h.Require.NoError(h.Execute("auth", "status", "--output", "json"))
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal("bob", got.Profile)
	h.Require.True(got.RequireExplicitProfile)
}

func Test_Auth_Status_ExplicitProfileWithWorkloadIdentity(t *testing.T) {
	h := newExplicitProfileHarness(t)
	file := setWorkloadIdentityEnv(t)
	h.Require.NoError(h.Execute("auth", "status", "--output", "json"))
	var got cmd.AuthStatusResult
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &got))
	h.Require.Equal("workload_identity", got.Source)
	h.Require.Equal(file, got.IdentityTokenFile)
	h.Require.True(got.RequireExplicitProfile)
}

func Test_Auth_List_ExplicitProfileMarksSelected(t *testing.T) {
	h := newExplicitProfileHarness(t)
	h.Context = internalcmd.WithPromptAnswers(h.Context, "1")
	h.Require.Empty(authListCurrent(h), "nothing is marked or prompted for without a selection")
	h.Require.Equal([]string{"bob"}, authListCurrent(h, "--profile", "bob"))
}

func Test_Auth_Logout_ExplicitProfileNonInteractiveErrors(t *testing.T) {
	h := newExplicitProfileHarness(t)
	h.Require.Error(h.Execute("auth", "logout"))
	h.Require.Contains(h.Stderr.String(), "explicit profile selection is required")
	names, err := configDirStore(t).ProfileNames()
	h.Require.NoError(err)
	h.Require.Equal([]string{"alice", "bob"}, names)
}

func Test_Auth_Logout_ExplicitProfilePrompts(t *testing.T) {
	h := newExplicitProfileHarness(t)
	h.Context = internalcmd.WithPromptAnswers(h.Context, "2")
	h.Require.NoError(h.Execute("auth", "logout"))
	h.Require.Equal("Logged out bob\n", h.Stdout.String())
	names, err := configDirStore(t).ProfileNames()
	h.Require.NoError(err)
	h.Require.Equal([]string{"alice"}, names)
}

func Test_Auth_Logout_ExplicitProfileFromEnv(t *testing.T) {
	h := newExplicitProfileHarness(t)
	t.Setenv("BASETEN_PROFILE", "bob")
	h.Require.NoError(h.Execute("auth", "logout"))
	h.Require.Equal("Logged out bob\n", h.Stdout.String())
	names, err := configDirStore(t).ProfileNames()
	h.Require.NoError(err)
	h.Require.Equal([]string{"alice"}, names)
}

func Test_Auth_Switch_ExplicitProfileErrors(t *testing.T) {
	h := newExplicitProfileHarness(t)
	err := h.Execute("auth", "switch", "--profile", "bob")
	h.Require.ErrorContains(err, "there is no current profile")
	h.Require.ErrorContains(err, "and then rerun this command")
}

func Test_Auth_Login_ExplicitProfileNeverSwitches(t *testing.T) {
	h := newExplicitProfileHarness(t)
	srv := newUserInfoServer(t)
	pointManagementAt(t, srv.URL)

	h.Stdin.WriteString("secret-api-key\n")
	h.Require.NoError(h.Execute("auth", "login", "--with-api-key", "--profile", "my-laptop"))
	_, _, ok, err := configDirStore(t).CurrentProfile()
	h.Require.False(ok)
	var required *auth.ErrExplicitProfileRequired
	h.Require.ErrorAs(err, &required)

	h.Stdin.WriteString("secret-api-key\n")
	err = h.Execute("auth", "login", "--with-api-key", "--profile", "my-laptop", "--no-switch=false")
	h.Require.ErrorContains(err, "--no-switch=false cannot be used when explicit profile selection is required")
}

func Test_Auth_Logout_RevokesEveryLogin(t *testing.T) {
	h := newAuthHarness(t)
	api := h.MockManagementAPI()
	var revoked []string
	api.SetRouteFunc("POST", "/v1/users/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		revoked = append(revoked, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	})
	setOAuthLogin(t, "alice", api.URL, "user-a", cmd.OAuthLoginDefault, "standard-access")
	setOAuthLogin(t, "alice", api.URL, "user-a", cmd.OAuthLoginGrid, "grid-access")

	h.Require.NoError(h.Execute("auth", "logout", "--profile", "alice"))
	h.Require.ElementsMatch([]string{"Bearer standard-access", "Bearer grid-access"}, revoked)
	_, ok := configDirStore(t).GetProfile("alice")
	h.Require.False(ok)
	_, err := configDirStore(t).GetOAuthCredential(t.Context(), "alice", cmd.OAuthLoginGrid.ClientID)
	h.Require.Error(err)
}

func Test_Auth_Status_List_Logins(t *testing.T) {
	h := newAuthHarness(t)
	api := h.MockManagementAPI()
	setOAuthLogin(t, "alice", api.URL, "user-a", cmd.OAuthLoginDefault, "standard-access")
	logins := func(args ...string) []string {
		t.Helper()
		h.Require.NoError(h.Execute(append(args, "--output", "json")...))
		var status cmd.AuthStatusResult
		var list cmd.AuthListResult
		if args[1] == "status" {
			h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &status))
			return status.Logins
		}
		h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &list))
		return list.Profiles[0].Logins
	}

	// JSON always names the logins; text leaves out the standard login alone.
	h.Require.Equal([]string{"standard"}, logins("auth", "status"))
	h.Require.Equal([]string{"standard"}, logins("auth", "list"))
	h.Require.NoError(h.Execute("auth", "status"))
	h.Require.NotContains(h.Stdout.String(), "Logins:")
	h.Require.NoError(h.Execute("auth", "list"))
	h.Require.NotContains(h.Stdout.String(), "LOGINS")

	setOAuthLogin(t, "alice", api.URL, "user-a", cmd.OAuthLoginGrid, "grid-access")
	h.Require.Equal([]string{"standard", "grid"}, logins("auth", "status"))
	h.Require.Equal([]string{"standard", "grid"}, logins("auth", "list"))
	h.Require.NoError(h.Execute("auth", "status"))
	h.Require.Contains(h.Stdout.String(), "  Logins: standard, grid\n")
	h.Require.NoError(h.Execute("auth", "list"))
	h.Require.Contains(h.Stdout.String(), "LOGINS")
	h.Require.Contains(h.Stdout.String(), "standard, grid")
}
