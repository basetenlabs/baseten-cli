package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/basetenlabs/baseten-go/client"
	"github.com/zalando/go-keyring"
	"golang.org/x/oauth2"
)

// longLivedCredentialService namespaces long-lived OAuth credentials in the
// system keyring, keyed by [LongLivedCredentialScope].
const longLivedCredentialService = "baseten-long-lived-oauth"

// ErrLongLivedLoginExpired reports a stored long-lived credential that could
// not be refreshed, so its login has to be repeated.
var ErrLongLivedLoginExpired = errors.New("token expired and refresh failed")

// LongLivedCredentialScope identifies a long-lived OAuth credential by issuing
// endpoint and profile. It is stored apart from the profile's own credential,
// which it neither replaces nor depends on.
type LongLivedCredentialScope struct {
	ManagementURL string `json:"management_url"`
	Profile       string `json:"profile"`
}

func (s LongLivedCredentialScope) account() string {
	data, _ := json.Marshal(s)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// GetLongLivedCredential returns the credential saved for scope, or nil if
// there is none. Tries the keyring first, then falls back to the auth.json
// plaintext field.
func (s *Store) GetLongLivedCredential(ctx context.Context, scope LongLivedCredentialScope) (*OAuthCredential, error) {
	var secret string
	keyringErr := keyringDo(ctx, func() (err error) {
		secret, err = keyring.Get(longLivedCredentialService, scope.account())
		return err
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if keyringErr == nil {
		var cred OAuthCredential
		if err := json.Unmarshal([]byte(secret), &cred); err != nil {
			return nil, fmt.Errorf("parsing keyring credential: %w", err)
		}
		return &cred, nil
	}
	af, err := s.Load()
	if err != nil {
		return nil, err
	}
	cred, ok := af.InsecureLongLivedCredentials[scope.account()]
	if !ok {
		return nil, nil
	}
	return &cred, nil
}

// SetLongLivedCredential saves cred for scope. Tries the keyring first; falls
// back to plaintext in auth.json with a warning written to warnWriter (if
// non-nil).
func (s *Store) SetLongLivedCredential(ctx context.Context, scope LongLivedCredentialScope, cred OAuthCredential, warnWriter func(string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	inKeyring := false
	if !s.insecureStorage {
		secret, err := json.Marshal(cred)
		if err != nil {
			return fmt.Errorf("marshaling credential: %w", err)
		}
		keyringErr := keyringDo(ctx, func() error { return keyring.Set(longLivedCredentialService, scope.account(), string(secret)) })
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		inKeyring = keyringErr == nil
		if !inKeyring && warnWriter != nil {
			warnWriter("could not store credentials in system keyring, storing in plain text")
		}
	}
	_, hadPlaintext := af.InsecureLongLivedCredentials[scope.account()]
	if inKeyring {
		if !hadPlaintext {
			return nil
		}
		delete(af.InsecureLongLivedCredentials, scope.account())
		return s.saveLocked(af)
	}
	if af.InsecureLongLivedCredentials == nil {
		af.InsecureLongLivedCredentials = map[string]OAuthCredential{}
	}
	af.InsecureLongLivedCredentials[scope.account()] = cred
	return s.saveLocked(af)
}

// ClearLongLivedCredential forgets the credential saved for scope.
func (s *Store) ClearLongLivedCredential(ctx context.Context, scope LongLivedCredentialScope) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_ = keyringDo(ctx, func() error { return keyring.Delete(longLivedCredentialService, scope.account()) })
	if err := ctx.Err(); err != nil {
		return err
	}
	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	if _, ok := af.InsecureLongLivedCredentials[scope.account()]; !ok {
		return nil
	}
	delete(af.InsecureLongLivedCredentials, scope.account())
	return s.saveLocked(af)
}

// AddLongLivedProfile makes profileName selectable for a long-lived login. A
// profile already stored for remoteURL keeps its own credential; otherwise the
// profile is stored with none, so only commands that accept the long-lived
// login can use it. When switchCurrent is true and explicit profile selection
// is not required, the profile also becomes the current profile.
func (s *Store) AddLongLivedProfile(ctx context.Context, profileName, remoteURL string, switchCurrent bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	if existing, ok := af.Profiles[profileName]; !ok || existing.RemoteURL != remoteURL {
		if ok {
			// The stored credential was issued by another remote.
			_ = keyringDo(ctx, func() error { return keyring.Delete(keyringServiceName, profileName) })
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		af.Profiles[profileName] = Profile{RemoteURL: remoteURL, AuthType: AuthTypeOAuth}
	}
	if switchCurrent && !af.RequireExplicitProfile {
		af.Current = profileName
	}
	return s.saveLocked(af)
}

// LongLivedAccessToken returns a current access token for the credential saved
// for scope, refreshed at cfg's token endpoint and persisted when it has
// expired. It returns nil when no credential is saved, and an error wrapping
// [ErrLongLivedLoginExpired] when the refresh is refused.
func (s *Store) LongLivedAccessToken(ctx context.Context, scope LongLivedCredentialScope, cfg *oauth2.Config, base http.RoundTripper) (*client.AccessToken, error) {
	cred, err := s.GetLongLivedCredential(ctx, scope)
	if err != nil || cred == nil {
		return nil, err
	}
	updated, err := refreshOAuthCredential(ctx, cfg, base, *cred)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: %w", ErrLongLivedLoginExpired, err)
	}
	if updated.AccessToken != cred.AccessToken {
		if err := s.SetLongLivedCredential(ctx, scope, updated, nil); err != nil {
			return nil, fmt.Errorf("storing refreshed credential: %w", err)
		}
	}
	return &client.AccessToken{Token: updated.AccessToken, ExpiresAt: updated.Expiry}, nil
}

// LongLivedTransport is an HTTP client that authenticates each request with
// the long-lived credential saved for Scope, refreshing it as it expires.
type LongLivedTransport struct {
	Store *Store
	Scope LongLivedCredentialScope
	// OAuthConfig is the OAuth2 configuration used for token refresh.
	OAuthConfig *oauth2.Config
	// LoginCommand is the command that signs in, named in errors.
	LoginCommand string
	Base         http.RoundTripper
}

func (t *LongLivedTransport) Do(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	token, err := t.Store.LongLivedAccessToken(req.Context(), t.Scope, t.OAuthConfig, base)
	loginCommand, overridden := errorLoginCommand(t.LoginCommand)
	switch {
	case errors.Is(err, ErrLongLivedLoginExpired):
		return nil, fmt.Errorf("%w (run `%s` to re-authenticate)", err, loginCommand)
	case err != nil:
		return nil, err
	case token == nil && overridden:
		return nil, fmt.Errorf("not logged in; run `%s`", loginCommand)
	case token == nil:
		return nil, fmt.Errorf("not logged in; run `%s` or set BASETEN_API_KEY", loginCommand)
	}
	req = req.Clone(req.Context())
	client.ApplyUserAgentHeader(req.Header)
	req.Header.Set("Authorization", "Bearer "+token.Token)
	return base.RoundTrip(req)
}
