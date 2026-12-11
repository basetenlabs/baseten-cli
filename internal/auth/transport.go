package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/client/managementapi"
	"golang.org/x/oauth2"
)

// Environment variables that select workload identity federation: the CLI
// exchanges an identity token, read from WorkloadIdentityTokenFileEnv or given
// inline in WorkloadIdentityTokenEnv, for a short-lived Baseten access token
// under the trust rule in WorkloadIdentityTrustRuleIDEnv.
const (
	WorkloadIdentityTokenFileEnv   = "BASETEN_WORKLOAD_IDENTITY_TOKEN_FILE"
	WorkloadIdentityTokenEnv       = "BASETEN_WORKLOAD_IDENTITY_TOKEN"
	WorkloadIdentityTrustRuleIDEnv = "BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID"
)

// WorkloadIdentity is the workload identity federation configuration read
// from the environment. Exactly one of IdentityTokenFile and IdentityToken is
// set.
type WorkloadIdentity struct {
	IdentityTokenFile string
	// IdentityToken is the identity token itself. Unlike a file, it cannot be
	// replaced while the CLI runs, so exchanges fail once it expires.
	IdentityToken string
	TrustRuleID   string
}

// Session is the auth context resolved once per invocation. Exactly one of the
// credential paths applies: a stored profile (ProfileName set), an ephemeral
// API key from the environment (ephemeralAPIKey set), or workload identity
// from the environment (workloadIdentity set).
type Session struct {
	store            *Store
	profileName      string
	ephemeralAPIKey  string
	workloadIdentity *WorkloadIdentity
	remoteURL        string
}

// ResolveSession determines the effective auth for this invocation, most
// specific source first:
//
//  1. profileFlag (the --profile flag)
//  2. BASETEN_API_KEY (+ optional BASETEN_REMOTE_URL), ephemeral
//  3. BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID with
//     BASETEN_WORKLOAD_IDENTITY_TOKEN_FILE or BASETEN_WORKLOAD_IDENTITY_TOKEN
//     (+ optional BASETEN_REMOTE_URL), ephemeral workload identity. Setting
//     these and BASETEN_API_KEY together is an error.
//  4. BASETEN_PROFILE
//  5. defaultProfile (a baked-in fallback, e.g. from the SSH config)
//  6. the current profile in auth.json, or an *ErrExplicitProfileRequired when
//     explicit profile selection is required
//
// defaultProfile is "" for most commands; the SSH sign/proxy commands pass
// their --default-profile so a pinned profile is used only when nothing more
// specific selects one.
//
// A named profile that does not exist is not an error here; the failure
// surfaces when a credential is actually needed (or in the auth commands that
// manage profiles directly).
func ResolveSession(profileFlag, defaultProfile string) (*Session, error) {
	dir, err := DefaultConfigDir()
	if err != nil {
		return nil, err
	}
	store := NewStore(StoreOptions{Dir: dir})
	s := &Session{store: store}

	if profileFlag != "" {
		s.profileName = profileFlag
		if p, ok := store.GetProfile(profileFlag); ok {
			s.remoteURL = p.RemoteURL
		}
		return s, nil
	}

	wi, err := workloadIdentityFromEnv()
	if err != nil {
		return nil, err
	}
	if key := os.Getenv("BASETEN_API_KEY"); key != "" {
		// Two environment variables naming different identities are ambiguous,
		// so neither silently wins.
		if wi != nil {
			return nil, fmt.Errorf("both BASETEN_API_KEY and workload identity (%s) are set; unset one", WorkloadIdentityTrustRuleIDEnv)
		}
		s.ephemeralAPIKey = key
		s.remoteURL = os.Getenv("BASETEN_REMOTE_URL")
		return s, nil
	}
	if wi != nil {
		s.workloadIdentity = wi
		s.remoteURL = os.Getenv("BASETEN_REMOTE_URL")
		return s, nil
	}

	if envProfile := os.Getenv("BASETEN_PROFILE"); envProfile != "" {
		s.profileName = envProfile
		if p, ok := store.GetProfile(envProfile); ok {
			s.remoteURL = p.RemoteURL
		}
		return s, nil
	}

	if defaultProfile != "" {
		s.profileName = defaultProfile
		if p, ok := store.GetProfile(defaultProfile); ok {
			s.remoteURL = p.RemoteURL
		}
		return s, nil
	}

	name, p, ok, err := store.CurrentProfile()
	if err != nil {
		return nil, err
	}
	if ok {
		s.profileName = name
		s.remoteURL = p.RemoteURL
	}
	return s, nil
}

// WorkloadIdentityEnvSet reports whether any workload identity variable is
// set, including in a combination that does not resolve.
func WorkloadIdentityEnvSet() bool {
	return os.Getenv(WorkloadIdentityTokenFileEnv) != "" || os.Getenv(WorkloadIdentityTokenEnv) != "" || os.Getenv(WorkloadIdentityTrustRuleIDEnv) != ""
}

// DefaultProfileOverridden reports whether [ResolveSession] would pick a
// credential from a source more specific than its defaultProfile (the
// --profile flag, BASETEN_API_KEY, workload identity, or BASETEN_PROFILE), so
// any defaultProfile passed to it is ignored.
func DefaultProfileOverridden(profileFlag string) bool {
	return profileFlag != "" ||
		os.Getenv("BASETEN_API_KEY") != "" ||
		WorkloadIdentityEnvSet() ||
		os.Getenv("BASETEN_PROFILE") != ""
}

// workloadIdentityFromEnv returns the workload identity configuration, nil
// when none of its variables is set, and an error when it is incomplete or
// gives the identity token twice: falling through to another credential would
// silently run as a different identity.
func workloadIdentityFromEnv() (*WorkloadIdentity, error) {
	file, token, rule := os.Getenv(WorkloadIdentityTokenFileEnv), os.Getenv(WorkloadIdentityTokenEnv), os.Getenv(WorkloadIdentityTrustRuleIDEnv)
	switch {
	case file == "" && token == "" && rule == "":
		return nil, nil
	case file != "" && token != "":
		return nil, fmt.Errorf("both %s and %s are set; set only one", WorkloadIdentityTokenFileEnv, WorkloadIdentityTokenEnv)
	case rule == "":
		set := WorkloadIdentityTokenFileEnv
		if token != "" {
			set = WorkloadIdentityTokenEnv
		}
		return nil, fmt.Errorf("%s is set but %s is not; workload identity needs both", set, WorkloadIdentityTrustRuleIDEnv)
	case file == "" && token == "":
		return nil, fmt.Errorf("%s is set but neither %s nor %s is; workload identity needs an identity token",
			WorkloadIdentityTrustRuleIDEnv, WorkloadIdentityTokenFileEnv, WorkloadIdentityTokenEnv)
	default:
		return &WorkloadIdentity{IdentityTokenFile: file, IdentityToken: token, TrustRuleID: rule}, nil
	}
}

// RemoteURL is the remote the resolved session targets. It may be empty, in
// which case the caller applies its own default.
func (s *Session) RemoteURL() string { return s.remoteURL }

// ProfileName is the stored profile this session uses, or "" when the session
// is ephemeral or unauthenticated.
func (s *Session) ProfileName() string { return s.profileName }

// IsEphemeral reports whether the session uses credentials from the
// environment (BASETEN_API_KEY or workload identity) rather than a stored
// profile.
func (s *Session) IsEphemeral() bool { return s.ephemeralAPIKey != "" || s.workloadIdentity != nil }

// WorkloadIdentity returns the session's workload identity configuration, or
// nil when the session does not authenticate with workload identity.
func (s *Session) WorkloadIdentity() *WorkloadIdentity { return s.workloadIdentity }

// NewWorkloadIdentityCredentials builds the credentials that exchange the
// session's identity token at managementURL. Callers build them once per
// invocation and share them, so the access token is exchanged once and reused.
// A nil httpClient uses http.DefaultClient.
func (s *Session) NewWorkloadIdentityCredentials(managementURL string, httpClient *http.Client) (*client.WorkloadIdentityCredentials, error) {
	if s.workloadIdentity == nil {
		return nil, errors.New("the session does not use workload identity")
	}
	opts := client.WorkloadIdentityCredentialsOptions{
		IdentityTokenFile: s.workloadIdentity.IdentityTokenFile,
		TrustRuleID:       s.workloadIdentity.TrustRuleID,
		BaseURL:           managementURL,
	}
	if token := s.workloadIdentity.IdentityToken; token != "" {
		opts.IdentityToken = func(context.Context, client.IdentityTokenOptions) (string, error) { return token, nil }
	}
	// Assigned only when set: a nil *http.Client in the interface field would
	// not read as nil to the SDK's default.
	if httpClient != nil {
		opts.HTTPClient = httpClient
	}
	return client.NewWorkloadIdentityCredentials(opts)
}

// UsesAPIKey reports whether the session authenticates with an API key, from
// BASETEN_API_KEY or an API key profile, rather than OAuth.
func (s *Session) UsesAPIKey() bool {
	if s.ephemeralAPIKey != "" {
		return true
	}
	p, ok := s.store.GetProfile(s.profileName)
	return ok && p.AuthType == AuthTypeAPIKey
}

// APIKey returns the session's API key when it authenticates with one — the
// ephemeral BASETEN_API_KEY value, or the stored key of an API key profile —
// and "" for OAuth or unauthenticated sessions, which have no embeddable key.
func (s *Session) APIKey(ctx context.Context) (string, error) {
	if s.ephemeralAPIKey != "" {
		return s.ephemeralAPIKey, nil
	}
	if !s.UsesAPIKey() {
		return "", nil
	}
	return s.store.GetAPIKey(ctx, s.profileName)
}

// CachesCapabilityTokens reports whether sandbox and Grid tokens minted for
// the session may be cached across invocations. Not under workload identity:
// another workload can present a different identity through the same token
// file path, which no cache key derived from the session tells apart.
func (s *Session) CachesCapabilityTokens() bool { return s.workloadIdentity == nil }

// CacheIdentity returns a stable, filesystem-safe token for the resolved
// credential, scoping on-disk caches so an entry written under one credential is
// never read under another. Hashed to keep the profile name (an email by default)
// and the API key out of file paths.
func (s *Session) CacheIdentity() string {
	switch {
	case s.ephemeralAPIKey != "":
		sum := sha256.Sum256([]byte(s.ephemeralAPIKey))
		return "key-" + hex.EncodeToString(sum[:8])
	case s.workloadIdentity != nil:
		// The trust rule and identity token source together name the workload;
		// NUL separators keep distinct triples from hashing alike.
		wi := s.workloadIdentity
		sum := sha256.Sum256([]byte(wi.TrustRuleID + "\x00" + wi.IdentityTokenFile + "\x00" + wi.IdentityToken))
		return "wif-" + hex.EncodeToString(sum[:8])
	case s.profileName != "":
		sum := sha256.Sum256([]byte(s.profileName))
		return "profile-" + hex.EncodeToString(sum[:8])
	default:
		return "anonymous"
	}
}

// OAuthContext returns a context that carries an oauth2 HTTP client which
// stamps the Baseten User-Agent on every request, layered over base. Requests
// made through the client are bound to ctx, so cancelling ctx aborts them.
func OAuthContext(ctx context.Context, base http.RoundTripper) context.Context {
	if base == nil {
		base = http.DefaultTransport
	}
	c := &http.Client{Transport: oauthRoundTripper{ctx: ctx, base: base}}
	return context.WithValue(ctx, oauth2.HTTPClient, c)
}

type oauthRoundTripper struct {
	// oauth2 builds its device auth and token requests without a context, so
	// the caller's context is applied here instead.
	ctx  context.Context
	base http.RoundTripper
}

func (r oauthRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(r.ctx)
	client.ApplyUserAgentHeader(req.Header)
	return r.base.RoundTrip(req)
}

// Transport is an HTTP client that injects the appropriate Authorization
// header for the resolved session. For OAuth credentials, it uses
// oauth2.TokenSource for transparent token refresh.
//
// It implements the Do(*http.Request) (*http.Response, error) interface
// expected by the baseten-go SDK clients.
type Transport struct {
	Session *Session

	// OAuthConfig is the OAuth2 configuration used for token refresh.
	OAuthConfig *oauth2.Config

	// PreferGridOAuth prefers the profile's long-lived Grid OAuth credential
	// before falling back to the profile's primary credential.
	PreferGridOAuth bool

	// WorkloadIdentity exchanges and caches access tokens for a workload
	// identity session. Required when the session uses workload identity.
	WorkloadIdentity client.Credentials

	Base http.RoundTripper

	// refused is the last workload identity token Baseten refused, passed to
	// the next exchange so the credentials replace it.
	refused atomic.Pointer[string]
}

func (t *Transport) base() http.RoundTripper {
	if t.Base != nil {
		return t.Base
	}
	return http.DefaultTransport
}

func (t *Transport) Do(req *http.Request) (*http.Response, error) {
	// SDK clients set the User-Agent themselves, but raw requests built by
	// commands do not.
	req = req.Clone(req.Context())
	client.ApplyUserAgentHeader(req.Header)
	// A request that already carries a credential keeps it: volume transfers
	// authenticate to the volume service with a capability token over this
	// same client, and the API key would not be read there.
	if req.Header.Get("Authorization") != "" {
		return t.base().RoundTrip(req)
	}
	token, err := t.Credential(req.Context())
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := t.base().RoundTrip(req)
	// The request is not sent again, since it may have side effects; only the
	// next request gets a new token.
	if err == nil && t.Session.workloadIdentity != nil && refusedByBaseten(resp) {
		t.refused.Store(&token)
	}
	return resp, err
}

// refusedByBaseten reports whether Baseten's auth layer refused the request's
// access token, which it signals with this challenge. A model's own error
// response cannot carry it, since its headers are not forwarded.
func refusedByBaseten(resp *http.Response) bool {
	if resp.StatusCode != http.StatusUnauthorized {
		return false
	}
	for _, challenge := range resp.Header.Values("WWW-Authenticate") {
		if strings.HasPrefix(challenge, "Bearer ") &&
			strings.Contains(challenge, `realm="baseten"`) &&
			strings.Contains(challenge, `error="invalid_token"`) {
			return true
		}
	}
	return false
}

// Credential resolves the session's credential as a bearer token: an API key
// verbatim, or an access token from [Transport.AccessToken]. The backend
// accepts either kind under the Bearer scheme, which is also the only shape the
// truss CLI's forwarded credential accepts.
func (t *Transport) Credential(ctx context.Context) (string, error) {
	if t.Session.ephemeralAPIKey != "" {
		return t.Session.APIKey(ctx)
	}
	if t.PreferGridOAuth && t.Session.UsesAPIKey() {
		if token, ok, err := t.gridAccessToken(ctx); err != nil {
			return "", err
		} else if ok {
			return token.Token, nil
		}
		return t.Session.APIKey(ctx)
	}
	if t.Session.UsesAPIKey() {
		return t.Session.APIKey(ctx)
	}
	token, err := t.AccessToken(ctx)
	if err != nil {
		return "", err
	}
	return token.Token, nil
}

// gridAccessToken tries to obtain a token from the profile's Grid OAuth slot.
// It returns (token, true, nil) on success, (zero, false, nil) when no Grid
// slot is stored or its refresh failed, and a non-nil error only for context
// cancellation or storage errors.
func (t *Transport) gridAccessToken(ctx context.Context) (client.AccessToken, bool, error) {
	if t.Session.profileName == "" || t.OAuthConfig == nil {
		return client.AccessToken{}, false, nil
	}
	profileName := t.Session.profileName
	profile, ok := t.Session.store.GetProfile(profileName)
	if !ok {
		return client.AccessToken{}, false, nil
	}
	gridCred, err := t.Session.store.GetGridOAuthCredential(ctx, profileName)
	if err != nil {
		return client.AccessToken{}, false, err
	}
	if gridCred == nil {
		return client.AccessToken{}, false, nil
	}
	token, err := t.refreshOAuthCredential(ctx, profileName, profile, gridCred, true)
	if err != nil {
		return client.AccessToken{}, false, nil
	}
	return token, true, nil
}

// AccessToken returns a current access token for a workload identity or OAuth
// session: a workload identity token is exchanged, or reused while cached; an
// OAuth token is refreshed and persisted when it has expired. API key sessions
// have no access token and get an error.
func (t *Transport) AccessToken(ctx context.Context) (client.AccessToken, error) {
	if t.Session.ephemeralAPIKey != "" {
		return client.AccessToken{}, errors.New("the session authenticates with BASETEN_API_KEY, which is not an access token")
	}

	if wi := t.Session.workloadIdentity; wi != nil {
		if t.WorkloadIdentity == nil {
			return client.AccessToken{}, errors.New("workload identity session requires WorkloadIdentity to be set on Transport")
		}
		var opts client.AccessTokenOptions
		if refused := t.refused.Swap(nil); refused != nil {
			opts.RefusedToken = *refused
		}
		token, err := t.WorkloadIdentity.AccessToken(ctx, opts)
		if IsTokenExchangeRefused(err) {
			// The SDK's hint names the trust rule; this adds where it came from.
			source := WorkloadIdentityTokenFileEnv + "=" + wi.IdentityTokenFile
			if wi.IdentityToken != "" {
				source = WorkloadIdentityTokenEnv
			}
			return client.AccessToken{}, fmt.Errorf("workload identity (%s=%s, %s): %w",
				WorkloadIdentityTrustRuleIDEnv, wi.TrustRuleID, source, err)
		}
		return token, err
	}

	if t.Session.profileName == "" {
		loginCommand, overridden := errorLoginCommand("baseten auth login")
		if overridden {
			return client.AccessToken{}, fmt.Errorf("not logged in; run `%s`", loginCommand)
		}
		return client.AccessToken{}, fmt.Errorf("not logged in; run `%s` or set BASETEN_API_KEY", loginCommand)
	}

	profileName := t.Session.profileName
	profile, ok := t.Session.store.GetProfile(profileName)
	if !ok {
		names, err := t.Session.store.ProfileNames()
		if err != nil {
			return client.AccessToken{}, err
		}
		return client.AccessToken{}, NewErrProfileNotFound(names, profileName)
	}

	switch profile.AuthType {
	case AuthTypeAPIKey:
		return client.AccessToken{}, fmt.Errorf("profile %q authenticates with an API key, which is not an access token", profileName)

	case AuthTypeOAuth:
		if t.OAuthConfig == nil {
			return client.AccessToken{}, fmt.Errorf("OAuth credential requires OAuthConfig to be set on Transport")
		}
		if t.PreferGridOAuth {
			gridCred, err := t.Session.store.GetGridOAuthCredential(ctx, profileName)
			if err != nil {
				return client.AccessToken{}, err
			}
			var gridRefreshErr error
			if gridCred != nil {
				token, err := t.refreshOAuthCredential(ctx, profileName, profile, gridCred, true)
				if err == nil {
					return token, nil
				}
				gridRefreshErr = err
			}
			cred, primaryErr := t.Session.store.GetOAuthCredential(ctx, profileName)
			if primaryErr == nil {
				return t.refreshOAuthCredential(ctx, profileName, profile, cred, false)
			}
			if gridRefreshErr != nil {
				return client.AccessToken{}, gridRefreshErr
			}
			return client.AccessToken{}, primaryErr
		}
		cred, err := t.Session.store.GetOAuthCredential(ctx, profileName)
		if err != nil {
			if gridCred, gridErr := t.Session.store.GetGridOAuthCredential(ctx, profileName); gridErr == nil && gridCred != nil {
				loginCommand, overridden := errorLoginCommand("baseten auth login")
				if overridden {
					return client.AccessToken{}, fmt.Errorf("this command requires a full login; run `%s`", loginCommand)
				}
				return client.AccessToken{}, fmt.Errorf("this command requires a full login; run `%s` or set BASETEN_API_KEY", loginCommand)
			}
			return client.AccessToken{}, err
		}
		return t.refreshOAuthCredential(ctx, profileName, profile, cred, false)

	default:
		return client.AccessToken{}, fmt.Errorf("unknown auth type %q", profile.AuthType)
	}
}

func (t *Transport) refreshOAuthCredential(ctx context.Context, profileName string, profile Profile, cred *OAuthCredential, isGrid bool) (client.AccessToken, error) {
	token := &oauth2.Token{
		AccessToken:  cred.AccessToken,
		RefreshToken: cred.RefreshToken,
		Expiry:       cred.Expiry,
		TokenType:    "Bearer",
	}
	// NB(nikhil): Continue to send the old client until a refresh explicitly happens with
	// the newer identity, so previous sessions work until expiration.
	clientID := cred.ClientID
	if clientID == "" {
		clientID = legacyOAuthClientID
	}
	cfg := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: t.OAuthConfig.ClientSecret,
		Endpoint:     t.OAuthConfig.Endpoint,
		RedirectURL:  t.OAuthConfig.RedirectURL,
		Scopes:       t.OAuthConfig.Scopes,
	}
	src := cfg.TokenSource(OAuthContext(ctx, t.base()), token)
	newToken, err := src.Token()
	if err != nil {
		fallback := "baseten auth login"
		if t.PreferGridOAuth || isGrid {
			fallback = "baseten grid setup"
		}
		loginCommand, _ := errorLoginCommand(fallback)
		return client.AccessToken{}, fmt.Errorf("token expired and refresh failed: %w (run `%s` to re-authenticate)", err, loginCommand)
	}
	if newToken.AccessToken != cred.AccessToken {
		updated := OAuthCredential{
			AccessToken:  newToken.AccessToken,
			RefreshToken: newToken.RefreshToken,
			Expiry:       newToken.Expiry,
			ClientID:     clientID,
		}
		var saveErr error
		if isGrid {
			saveErr = t.Session.store.SetGridOAuthProfile(ctx, profileName, profile.RemoteURL, updated, false, nil)
		} else {
			saveErr = t.Session.store.SetOAuthProfile(ctx, profileName, profile.RemoteURL, updated, false, nil)
		}
		if saveErr != nil {
			return client.AccessToken{}, fmt.Errorf("storing refreshed credential: %w", saveErr)
		}
	}
	return client.AccessToken{Token: newToken.AccessToken, ExpiresAt: newToken.Expiry}, nil
}

// IsTokenExchangeRefused reports whether err carries the token exchange's
// OAuth invalid_grant answer, which Baseten sends for every refused identity
// token.
func IsTokenExchangeRefused(err error) bool {
	var re *managementapi.ResponseError
	if !errors.As(err, &re) {
		return false
	}
	var body struct {
		Error string `json:"error"`
	}
	return json.Unmarshal([]byte(re.Body), &body) == nil && body.Error == "invalid_grant"
}

func errorLoginCommand(fallback string) (command string, overridden bool) {
	if command := os.Getenv("BASETEN_CLI_ERROR_LOGIN_COMMAND"); command != "" {
		return command, true
	}
	return fallback, false
}
