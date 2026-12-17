package auth_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"golang.org/x/oauth2"
)

func newOAuthConfig(tokenURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: "baseten-cli",
		Endpoint: oauth2.Endpoint{TokenURL: tokenURL},
	}
}

// storeWithConfigDir points BASETEN_CONFIG_DIR at a temp dir and clears the
// env credential vars so ResolveSession reads the returned store.
func storeWithConfigDir(t *testing.T) *auth.Store {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BASETEN_CONFIG_DIR", dir)
	t.Setenv("BASETEN_API_KEY", "")
	t.Setenv("BASETEN_PROFILE", "")
	t.Setenv("BASETEN_REMOTE_URL", "")
	t.Setenv(auth.WorkloadIdentityTokenFileEnv, "")
	t.Setenv(auth.WorkloadIdentityTokenEnv, "")
	t.Setenv(auth.WorkloadIdentityTrustRuleIDEnv, "")
	t.Setenv("BASETEN_CLI_ERROR_LOGIN_COMMAND", "")
	return auth.NewStore(auth.StoreOptions{Dir: dir})
}

func mustResolve(t *testing.T, profileFlag string) *auth.Session {
	t.Helper()
	session, err := auth.ResolveSession(profileFlag, "")
	require.NoError(t, err)
	return session
}

// echoServer captures the last request and replies with an empty 200.
type echoServer struct {
	*httptest.Server
	LastAuthHeader string
}

func newEchoServer(t *testing.T) *echoServer {
	t.Helper()
	es := &echoServer{}
	es.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		es.LastAuthHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(es.Close)
	return es
}

func mustRequest(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	return req
}

func TestTransport_EphemeralAPIKeyWinsOverCurrentProfile(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, "stored-key", true, nil))
	t.Setenv("BASETEN_API_KEY", "env-key")

	es := newEchoServer(t)
	tr := &auth.Transport{Session: mustResolve(t, "")}

	resp, err := tr.Do(mustRequest(t, es.URL))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, "Bearer env-key", es.LastAuthHeader)
}

func TestTransport_APIKeyInjected(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))

	es := newEchoServer(t)
	tr := &auth.Transport{Session: mustResolve(t, profileA)}

	resp, err := tr.Do(mustRequest(t, es.URL))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, "Bearer "+apiKeyA, es.LastAuthHeader)
}

func TestTransport_OAuthBearerInjected(t *testing.T) {
	s := storeWithConfigDir(t)
	cred := auth.OAuthCredential{AccessToken: accessToken, RefreshToken: refreshToken}
	require.NoError(t, s.SetOAuthProfile(t.Context(), auth.SetOAuthProfileOptions{
		ProfileName: profileA, RemoteURL: remoteURL, ClientID: cmd.OAuthClientIDDefault, Credential: cred, SwitchCurrent: true,
	}))

	es := newEchoServer(t)
	tr := &auth.Transport{
		Session:     mustResolve(t, profileA),
		OAuthConfig: newOAuthConfig("http://unused/token"),
	}

	resp, err := tr.Do(mustRequest(t, es.URL))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, "Bearer "+accessToken, es.LastAuthHeader)
}

func TestTransport_NotLoggedInErrors(t *testing.T) {
	storeWithConfigDir(t)
	tr := &auth.Transport{Session: mustResolve(t, "")}
	_, err := tr.Do(mustRequest(t, "http://127.0.0.1:1"))
	require.ErrorContains(t, err, "not logged in; run `baseten auth login` or set BASETEN_API_KEY")

	t.Setenv("BASETEN_CLI_ERROR_LOGIN_COMMAND", "baseten-internal grid login")
	_, err = tr.Do(mustRequest(t, "http://127.0.0.1:1"))
	require.EqualError(t, err, "not logged in; run `baseten-internal grid login`")
}

func TestTransport_MissingProfileSuggestsAddingProfile(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileB, remoteURL, "key-bob", false, nil))
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))

	tr := &auth.Transport{Session: mustResolve(t, "ghost")}
	_, err := tr.Credential(t.Context())
	require.ErrorContains(t, err, "profile \"ghost\" not found; add it with")
	require.ErrorContains(t, err, "baseten auth login --profile ghost --no-switch")
	require.ErrorContains(t, err, "(existing profiles: alice@example.com, bob@example.com)")

	t.Setenv("BASETEN_CLI_ERROR_LOGIN_COMMAND", "baseten-internal grid login")
	_, err = tr.Credential(t.Context())
	require.EqualError(t, err, "profile \"ghost\" not found; add it with `baseten-internal grid login` (existing profiles: alice@example.com, bob@example.com)")
}

func TestTransport_CorruptAuthFileSurfacesLoadError(t *testing.T) {
	storeWithConfigDir(t)
	dir, err := auth.DefaultConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{"), 0o600))

	tr := &auth.Transport{Session: mustResolve(t, "ghost")}
	_, err = tr.Credential(t.Context())
	require.ErrorContains(t, err, "parsing")
	require.ErrorContains(t, err, "auth.json")
	require.NotContains(t, err.Error(), "not found")
}

func TestTransport_OAuthRefreshRotatesStoredToken(t *testing.T) {
	s := storeWithConfigDir(t)
	// Blank access token with a refresh token forces oauth2 to refresh
	// immediately: the library treats a missing access token as invalid.
	require.NoError(t, s.SetOAuthProfile(t.Context(), auth.SetOAuthProfileOptions{
		ProfileName: profileA, RemoteURL: remoteURL, ClientID: cmd.OAuthClientIDDefault, SwitchCurrent: true,
		Credential: auth.OAuthCredential{AccessToken: "", RefreshToken: "old-refresh"},
	}))

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		require.Equal(t, "refresh_token", r.Form.Get("grant_type"))
		require.Equal(t, "old-refresh", r.Form.Get("refresh_token"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "new-access",
			"refresh_token": "new-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer tokenSrv.Close()

	es := newEchoServer(t)
	tr := &auth.Transport{Session: mustResolve(t, profileA), OAuthConfig: newOAuthConfig(tokenSrv.URL)}

	resp, err := tr.Do(mustRequest(t, es.URL))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, "Bearer new-access", es.LastAuthHeader)

	stored, err := s.GetOAuthCredential(t.Context(), profileA, cmd.OAuthClientIDDefault)
	require.NoError(t, err)
	require.Equal(t, "new-access", stored.AccessToken)
	require.Equal(t, "new-refresh", stored.RefreshToken)
}

func TestTransport_OAuthRefreshFailureSurfacesError(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetOAuthProfile(t.Context(), auth.SetOAuthProfileOptions{
		ProfileName: profileA, RemoteURL: remoteURL, ClientID: cmd.OAuthClientIDDefault, SwitchCurrent: true,
		Credential: auth.OAuthCredential{AccessToken: "", RefreshToken: "bad-refresh"},
	}))

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	}))
	defer tokenSrv.Close()

	tr := &auth.Transport{
		Session:     mustResolve(t, profileA),
		OAuthConfig: newOAuthConfig(tokenSrv.URL),
	}
	_, err := tr.Do(mustRequest(t, "http://127.0.0.1:1"))
	require.ErrorContains(t, err, "refresh failed")
	require.ErrorContains(t, err, "run `baseten auth login` to re-authenticate")

	t.Setenv("BASETEN_CLI_ERROR_LOGIN_COMMAND", "baseten-internal grid login")
	_, err = tr.Do(mustRequest(t, "http://127.0.0.1:1"))
	require.ErrorContains(t, err, "run `baseten-internal grid login` to re-authenticate")
}

func TestTransport_CustomBaseUsed(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))

	called := false
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		called = true
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     http.Header{},
			Request:    r,
		}, nil
	})
	tr := &auth.Transport{Session: mustResolve(t, profileA), Base: base}
	req := mustRequest(t, "http://example.invalid/")
	resp, err := tr.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.True(t, called, "custom Base RoundTripper must be used")
}

func TestSession_CacheIdentity(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileB, remoteURL, "api-key-bob", false, nil))

	alice := mustResolve(t, profileA).CacheIdentity()
	bob := mustResolve(t, profileB).CacheIdentity()

	// Distinct credentials never share an identity, and the raw profile name (an
	// email) does not appear in it, since it is used as a path segment.
	require.NotEqual(t, alice, bob)
	require.NotContains(t, alice, profileA)
	require.Regexp(t, `^profile-[0-9a-f]{16}$`, alice)

	// Stable across resolutions, so sign and proxy agree.
	require.Equal(t, alice, mustResolve(t, profileA).CacheIdentity())
}

func TestSession_CacheIdentityEphemeralKey(t *testing.T) {
	storeWithConfigDir(t)
	t.Setenv("BASETEN_API_KEY", "env-key")
	first := mustResolve(t, "").CacheIdentity()
	require.Regexp(t, `^key-[0-9a-f]{16}$`, first)
	require.NotContains(t, first, "env-key")

	// A different key is a different identity: ephemeral sessions carry no
	// profile name to distinguish them.
	t.Setenv("BASETEN_API_KEY", "other-key")
	require.NotEqual(t, first, mustResolve(t, "").CacheIdentity())
}

func TestSession_CacheIdentityUnauthenticated(t *testing.T) {
	storeWithConfigDir(t)
	require.Equal(t, "anonymous", mustResolve(t, "").CacheIdentity())
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSession_UsesAPIKey(t *testing.T) {
	s := storeWithConfigDir(t)
	require.False(t, mustResolve(t, "").UsesAPIKey(), "unauthenticated")

	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))
	require.NoError(t, s.SetOAuthProfile(t.Context(), auth.SetOAuthProfileOptions{
		ProfileName: profileB, RemoteURL: remoteURL, ClientID: cmd.OAuthClientIDDefault, Credential: auth.OAuthCredential{AccessToken: "token"},
	}))
	require.True(t, mustResolve(t, profileA).UsesAPIKey())
	require.False(t, mustResolve(t, profileB).UsesAPIKey())

	t.Setenv("BASETEN_API_KEY", "env-key")
	require.True(t, mustResolve(t, "").UsesAPIKey())
}

// setWorkloadIdentityEnv writes an identity token file and sets both workload
// identity variables, returning the token file path.
func setWorkloadIdentityEnv(t *testing.T, trustRuleID string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte("identity-jwt\n"), 0o600))
	t.Setenv(auth.WorkloadIdentityTokenFileEnv, file)
	t.Setenv(auth.WorkloadIdentityTrustRuleIDEnv, trustRuleID)
	return file
}

// tokenExchangeServer answers the workload identity token exchange with
// access-<n> tokens, or with invalid_grant when refuse is set.
type tokenExchangeServer struct {
	*httptest.Server
	Exchanges  int
	Assertions []string
	refuse     bool
}

func newTokenExchangeServer(t *testing.T, refuse bool) *tokenExchangeServer {
	t.Helper()
	s := &tokenExchangeServer{refuse: refuse}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/auth/token", r.URL.Path)
		var body map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		s.Assertions = append(s.Assertions, body["subject_token"])
		w.Header().Set("Content-Type", "application/json")
		if s.refuse {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		s.Exchanges++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-" + strconv.Itoa(s.Exchanges),
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	}))
	t.Cleanup(s.Close)
	return s
}

func TestResolveSession_WorkloadIdentityPrecedence(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileB, remoteURL, "key-bob", false, nil))
	file := setWorkloadIdentityEnv(t, "rule-1")
	t.Setenv("BASETEN_REMOTE_URL", "https://app.example.com")

	// Workload identity wins over BASETEN_PROFILE and the current profile.
	t.Setenv("BASETEN_PROFILE", profileB)
	session := mustResolve(t, "")
	require.Equal(t, &auth.WorkloadIdentity{IdentityTokenFile: file, TrustRuleID: "rule-1"}, session.WorkloadIdentity())
	require.True(t, session.IsEphemeral())
	require.False(t, session.UsesAPIKey())
	require.Empty(t, session.ProfileName())
	require.Equal(t, "https://app.example.com", session.RemoteURL())

	// --profile wins over workload identity.
	session = mustResolve(t, profileA)
	require.Nil(t, session.WorkloadIdentity())
	require.Equal(t, profileA, session.ProfileName())

	// BASETEN_API_KEY with workload identity is ambiguous, so neither wins.
	t.Setenv("BASETEN_API_KEY", "env-key")
	_, err := auth.ResolveSession("", "")
	require.ErrorContains(t, err, "both BASETEN_API_KEY and workload identity")
	require.Equal(t, profileA, mustResolve(t, profileA).ProfileName())
}

func TestResolveSession_WorkloadIdentityInlineToken(t *testing.T) {
	storeWithConfigDir(t)
	t.Setenv(auth.WorkloadIdentityTokenEnv, "identity-jwt")
	t.Setenv(auth.WorkloadIdentityTrustRuleIDEnv, "rule-1")
	session := mustResolve(t, "")
	require.Equal(t, &auth.WorkloadIdentity{IdentityToken: "identity-jwt", TrustRuleID: "rule-1"}, session.WorkloadIdentity())

	// The file and the inline token together are ambiguous.
	t.Setenv(auth.WorkloadIdentityTokenFileEnv, "/token")
	_, err := auth.ResolveSession("", "")
	require.ErrorContains(t, err, "both "+auth.WorkloadIdentityTokenFileEnv+" and "+auth.WorkloadIdentityTokenEnv+" are set")
}

func TestResolveSession_WorkloadIdentityUnsetKeepsProfileOrder(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))
	session := mustResolve(t, "")
	require.Nil(t, session.WorkloadIdentity())
	require.Equal(t, profileA, session.ProfileName())

	t.Setenv("BASETEN_API_KEY", "env-key")
	require.True(t, mustResolve(t, "").UsesAPIKey())
}

func TestResolveSession_WorkloadIdentityHalfConfigured(t *testing.T) {
	for _, tc := range []struct {
		set, missing string
	}{
		{auth.WorkloadIdentityTokenFileEnv, auth.WorkloadIdentityTrustRuleIDEnv},
		{auth.WorkloadIdentityTokenEnv, auth.WorkloadIdentityTrustRuleIDEnv},
		{auth.WorkloadIdentityTrustRuleIDEnv, auth.WorkloadIdentityTokenFileEnv},
	} {
		t.Run(tc.set, func(t *testing.T) {
			s := storeWithConfigDir(t)
			require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))
			t.Setenv(tc.set, "value")

			// Falling through to the current profile would silently run as a
			// different identity.
			_, err := auth.ResolveSession("", "")
			require.ErrorContains(t, err, tc.set+" is set but ")
			require.ErrorContains(t, err, tc.missing)

			// --profile still resolves.
			require.Equal(t, profileA, mustResolve(t, profileA).ProfileName())
		})
	}
}

func TestTransport_WorkloadIdentityBearerInjected(t *testing.T) {
	storeWithConfigDir(t)
	setWorkloadIdentityEnv(t, "rule-1")
	exchange := newTokenExchangeServer(t, false)
	session := mustResolve(t, "")
	creds, err := session.NewWorkloadIdentityCredentials(exchange.URL, nil)
	require.NoError(t, err)
	assertWorkloadIdentityBearer(t, session, creds, exchange)
}

func TestTransport_WorkloadIdentityInlineTokenBearerInjected(t *testing.T) {
	storeWithConfigDir(t)
	t.Setenv(auth.WorkloadIdentityTokenEnv, "identity-jwt")
	t.Setenv(auth.WorkloadIdentityTrustRuleIDEnv, "rule-1")
	exchange := newTokenExchangeServer(t, false)
	session := mustResolve(t, "")
	creds, err := session.NewWorkloadIdentityCredentials(exchange.URL, nil)
	require.NoError(t, err)
	assertWorkloadIdentityBearer(t, session, creds, exchange)
}

func assertWorkloadIdentityBearer(t *testing.T, session *auth.Session, creds client.Credentials, exchange *tokenExchangeServer) {
	t.Helper()
	es := newEchoServer(t)
	tr := &auth.Transport{Session: session, WorkloadIdentity: creds}
	for range 2 {
		resp, err := tr.Do(mustRequest(t, es.URL))
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, "Bearer access-1", es.LastAuthHeader)
	}
	// The cached access token is reused across requests.
	require.Equal(t, 1, exchange.Exchanges)
	require.Equal(t, []string{"identity-jwt"}, exchange.Assertions)
}

func TestTransport_WorkloadIdentityRefusedTokenIsReplaced(t *testing.T) {
	for _, tc := range []struct {
		name      string
		challenge string
		replaced  bool
	}{
		{"baseten refusal", `Bearer realm="baseten", error="invalid_token"`, true},
		// A model's own 401 is not Baseten refusing the token.
		{"other 401", `Bearer error="invalid_token"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeWithConfigDir(t)
			setWorkloadIdentityEnv(t, "rule-1")
			exchange := newTokenExchangeServer(t, false)
			session := mustResolve(t, "")
			creds, err := session.NewWorkloadIdentityCredentials(exchange.URL, nil)
			require.NoError(t, err)

			var seen []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = append(seen, r.Header.Get("Authorization"))
				if len(seen) == 1 {
					w.Header().Set("WWW-Authenticate", tc.challenge)
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(api.Close)

			tr := &auth.Transport{Session: session, WorkloadIdentity: creds}
			for range 2 {
				resp, err := tr.Do(mustRequest(t, api.URL))
				require.NoError(t, err)
				resp.Body.Close()
			}

			second := "Bearer access-1"
			if tc.replaced {
				second = "Bearer access-2"
			}
			// The refused request is not sent again; only the next one gets a new token.
			require.Equal(t, []string{"Bearer access-1", second}, seen)
		})
	}
}

func TestTransport_WorkloadIdentityInvalidGrant(t *testing.T) {
	storeWithConfigDir(t)
	file := setWorkloadIdentityEnv(t, "rule-1")
	exchange := newTokenExchangeServer(t, true)
	session := mustResolve(t, "")
	creds, err := session.NewWorkloadIdentityCredentials(exchange.URL, nil)
	require.NoError(t, err)

	_, err = (&auth.Transport{Session: session, WorkloadIdentity: creds}).Credential(t.Context())
	require.True(t, auth.IsTokenExchangeRefused(err))
	require.ErrorContains(t, err, "workload identity (BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID=rule-1, BASETEN_WORKLOAD_IDENTITY_TOKEN_FILE=")
	require.ErrorContains(t, err, file)
}

func TestTransport_AccessTokenRefusesAPIKey(t *testing.T) {
	s := storeWithConfigDir(t)
	require.NoError(t, s.SetAPIKeyProfile(t.Context(), profileA, remoteURL, apiKeyA, true, nil))
	_, err := (&auth.Transport{Session: mustResolve(t, profileA)}).AccessToken(t.Context())
	require.ErrorContains(t, err, "not an access token")
}

func TestSession_CacheIdentityWorkloadIdentity(t *testing.T) {
	storeWithConfigDir(t)
	setWorkloadIdentityEnv(t, "rule-1")
	first := mustResolve(t, "").CacheIdentity()
	require.Regexp(t, `^wif-[0-9a-f]{16}$`, first)

	t.Setenv(auth.WorkloadIdentityTrustRuleIDEnv, "rule-2")
	require.NotEqual(t, first, mustResolve(t, "").CacheIdentity())
}

func TestTransport_OAuthLogins(t *testing.T) {
	current := func(prefix string) *auth.OAuthCredential {
		return &auth.OAuthCredential{AccessToken: prefix + "-access", RefreshToken: prefix + "-refresh", Expiry: time.Now().Add(time.Hour)}
	}
	expired := func(prefix string) *auth.OAuthCredential {
		return &auth.OAuthCredential{AccessToken: prefix + "-old", RefreshToken: prefix + "-refresh", Expiry: time.Now().Add(-time.Hour)}
	}
	preferred := []cmd.OAuthLogin{cmd.OAuthLoginGrid, cmd.OAuthLoginDefault}
	for name, tc := range map[string]struct {
		standard, longLived *auth.OAuthCredential
		logins              []cmd.OAuthLogin
		wantToken           string
		wantRefreshClient   string
		wantErr             string
	}{
		"standard by default":                    {standard: current("standard"), longLived: current("long"), wantToken: "standard-access"},
		"standard refreshed as default client":   {standard: expired("standard"), wantToken: "refreshed-baseten-cli", wantRefreshClient: "baseten-cli"},
		"standard ignores long-lived":            {longLived: current("long"), wantErr: "profile \"alice@example.com\" has no login for this command; run `baseten auth login`"},
		"preferred uses current long-lived":      {standard: current("standard"), longLived: current("long"), logins: preferred, wantToken: "long-access"},
		"preferred uses current standard":        {standard: current("standard"), longLived: expired("long"), logins: preferred, wantToken: "standard-access"},
		"preferred refreshes long-lived first":   {standard: expired("standard"), longLived: expired("long"), logins: preferred, wantToken: "refreshed-baseten-cli-long-lived", wantRefreshClient: "baseten-cli-long-lived"},
		"preferred falls back to standard":       {standard: expired("standard"), logins: preferred, wantToken: "refreshed-baseten-cli", wantRefreshClient: "baseten-cli"},
		"preferred without either login":         {logins: preferred, wantErr: "run `baseten grid login`"},
		"long-lived only ignores standard":       {standard: current("standard"), logins: []cmd.OAuthLogin{cmd.OAuthLoginGrid}, wantErr: "profile \"alice@example.com\" has no login for this command; run `baseten grid login`"},
		"long-lived refresh failure names login": {longLived: &auth.OAuthCredential{RefreshToken: "revoked"}, logins: preferred, wantErr: "run `baseten grid login` to re-authenticate"},
		"preferred falls back after a refused refresh": {
			standard: expired("standard"), longLived: &auth.OAuthCredential{RefreshToken: "revoked"}, logins: preferred,
			wantToken: "refreshed-baseten-cli", wantRefreshClient: "baseten-cli",
		},
		"long-lived only does not fall back": {
			standard: expired("standard"), longLived: &auth.OAuthCredential{RefreshToken: "revoked"}, logins: []cmd.OAuthLogin{cmd.OAuthLoginGrid},
			wantErr: "run `baseten grid login` to re-authenticate",
		},
		"preferred does not fall back after a server error": {
			standard: expired("standard"), longLived: &auth.OAuthCredential{RefreshToken: "unavailable"}, logins: preferred,
			wantErr: "run `baseten grid login` to re-authenticate",
		},
		"preferred does not fall back after a rate limit": {
			standard: expired("standard"), longLived: &auth.OAuthCredential{RefreshToken: "limited"}, logins: preferred,
			wantErr: "run `baseten grid login` to re-authenticate",
		},
	} {
		t.Run(name, func(t *testing.T) {
			keyring.MockInit()
			s := storeWithConfigDir(t)
			if tc.longLived != nil {
				setOAuthLogin(t, s, remoteURL, "user-a", cmd.OAuthLoginGrid.ClientID, *tc.longLived)
			}
			if tc.standard != nil {
				setOAuthLogin(t, s, remoteURL, "user-a", cmd.OAuthClientIDDefault, *tc.standard)
			}
			if tc.longLived == nil && tc.standard == nil {
				// A long-lived login made the profile, then went missing.
				setOAuthLogin(t, s, remoteURL, "user-a", cmd.OAuthLoginGrid.ClientID, auth.OAuthCredential{})
				require.NoError(t, keyring.Delete(longLivedKeyringService, profileA))
			}

			var refreshClient string
			tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.NoError(t, r.ParseForm())
				refreshClient = r.Form.Get("client_id")
				if user, _, ok := r.BasicAuth(); ok {
					refreshClient = user
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.Form.Get("refresh_token") {
				case "revoked":
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
					return
				case "unavailable":
					w.WriteHeader(http.StatusInternalServerError)
					return
				case "limited":
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "refreshed-" + refreshClient, "refresh_token": "new-refresh", "token_type": "Bearer", "expires_in": 3600,
				})
			}))
			defer tokenSrv.Close()

			tr := &auth.Transport{Session: mustResolve(t, profileA), OAuthConfig: newOAuthConfig(tokenSrv.URL), OAuthLogins: tc.logins}
			token, err := tr.AccessToken(t.Context())
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantToken, token.Token)
			require.Equal(t, tc.wantRefreshClient, refreshClient)
			if tc.wantRefreshClient != "" {
				// The refreshed credential is saved for the client that refreshed it.
				stored, err := s.GetOAuthCredential(t.Context(), profileA, tc.wantRefreshClient)
				require.NoError(t, err)
				require.Equal(t, tc.wantToken, stored.AccessToken)
			}
		})
	}
}

func TestTransport_OAuthLogins_ErrorLoginCommandOverride(t *testing.T) {
	keyring.MockInit()
	s := storeWithConfigDir(t)
	setOAuthLogin(t, s, remoteURL, "user-a", cmd.OAuthClientIDDefault, auth.OAuthCredential{AccessToken: "standard-access"})
	t.Setenv("BASETEN_CLI_ERROR_LOGIN_COMMAND", "baseten-internal grid login")

	tr := &auth.Transport{Session: mustResolve(t, profileA), OAuthConfig: newOAuthConfig("http://unused/token"), OAuthLogins: []cmd.OAuthLogin{cmd.OAuthLoginGrid}}
	_, err := tr.AccessToken(t.Context())
	require.ErrorContains(t, err, "run `baseten-internal grid login`")

	require.NoError(t, s.RemoveProfile(t.Context(), profileA))
	tr = &auth.Transport{Session: mustResolve(t, ""), OAuthLogins: []cmd.OAuthLogin{cmd.OAuthLoginGrid}}
	_, err = tr.AccessToken(t.Context())
	require.EqualError(t, err, "not logged in; run `baseten-internal grid login`")
}
