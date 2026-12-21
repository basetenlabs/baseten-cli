package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/zalando/go-keyring"
)

const authFileName = "auth.json"

// keyringServiceName namespaces CLI profile secrets in the system keyring,
// keyed by profile name.
const keyringServiceName = "baseten-profile"

// ErrNoOAuthCredential reports a profile that holds no credential for the
// requested OAuth client.
var ErrNoOAuthCredential = errors.New("no OAuth credential")

// oauthKeyringService is the keyring service holding clientID's credentials,
// keyed by profile name. The default client keeps the service it always had.
func oauthKeyringService(clientID string) string {
	if clientID == cmd.OAuthClientIDDefault {
		return keyringServiceName
	}
	return keyringServiceName + ":" + clientID
}

// AuthType identifies how a credential was obtained.
type AuthType string

const (
	AuthTypeOAuth  AuthType = "oauth"
	AuthTypeAPIKey AuthType = "api_key"
)

// OAuthCredential holds an OAuth access and refresh token pair, along with
// the access token's absolute expiry. Expiry is what golang.org/x/oauth2 uses
// to decide whether to refresh; persisting it lets refresh work across CLI
// invocations.
type OAuthCredential struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry,omitempty"`
}

// Profile is a single named, self-contained credential: a remote URL plus the
// auth used against it. The profile name is the keyring account and the
// auth.json map key.
type Profile struct {
	RemoteURL string   `json:"remote_url"`
	AuthType  AuthType `json:"auth_type"`
	// UserID is the user an OAuth profile's credentials belong to. Every
	// credential on a profile is the same user's.
	UserID string `json:"user_id,omitempty"`
	// OAuthClients lists the OAuth clients the profile holds a credential for,
	// unless that is the default client alone. It is kept outside the keyring
	// so a credential is only read for a client that has one. Use
	// [Profile.OAuthClientIDs] to read it.
	OAuthClients []string `json:"oauth_clients,omitempty"`

	// InsecureOAuthCredential, InsecureOAuthClientCredentials and
	// InsecureAPIKey are only populated when the keyring is unavailable or
	// --insecure-storage was used. InsecureOAuthCredential is the default
	// client's; InsecureOAuthClientCredentials holds other clients' by client
	// ID.
	InsecureOAuthCredential        *OAuthCredential           `json:"oauth_credential,omitempty"`
	InsecureOAuthClientCredentials map[string]OAuthCredential `json:"oauth_client_credentials,omitempty"`
	InsecureAPIKey                 string                     `json:"api_key,omitempty"`
}

// OAuthClientIDs returns the OAuth clients the profile holds a credential for,
// or nil when it does not authenticate with OAuth.
func (p Profile) OAuthClientIDs() []string {
	switch {
	case p.AuthType != AuthTypeOAuth:
		return nil
	case len(p.OAuthClients) == 0:
		return []string{cmd.OAuthClientIDDefault}
	default:
		return p.OAuthClients
	}
}

// HasOAuthCredential reports whether the profile holds a credential for
// clientID.
func (p Profile) HasOAuthCredential(clientID string) bool {
	return slices.Contains(p.OAuthClientIDs(), clientID)
}

// setOAuthClients records the clients the profile holds a credential for.
func (p *Profile) setOAuthClients(clientIDs []string) {
	if len(clientIDs) == 1 && clientIDs[0] == cmd.OAuthClientIDDefault {
		clientIDs = nil
	}
	p.OAuthClients = clientIDs
}

func (p Profile) insecureOAuthCredential(clientID string) *OAuthCredential {
	if clientID == cmd.OAuthClientIDDefault {
		return p.InsecureOAuthCredential
	}
	if cred, ok := p.InsecureOAuthClientCredentials[clientID]; ok {
		return &cred
	}
	return nil
}

// setInsecureOAuthCredential stores clientID's plaintext credential, or
// removes it when cred is nil.
func (p *Profile) setInsecureOAuthCredential(clientID string, cred *OAuthCredential) {
	switch {
	case clientID == cmd.OAuthClientIDDefault:
		p.InsecureOAuthCredential = cred
	case cred != nil:
		if p.InsecureOAuthClientCredentials == nil {
			p.InsecureOAuthClientCredentials = map[string]OAuthCredential{}
		}
		p.InsecureOAuthClientCredentials[clientID] = *cred
	default:
		delete(p.InsecureOAuthClientCredentials, clientID)
		if len(p.InsecureOAuthClientCredentials) == 0 {
			p.InsecureOAuthClientCredentials = nil
		}
	}
}

// AuthFile is the on-disk auth.json structure. Unrecognized keys are ignored
// on read and dropped on the next write.
type AuthFile struct {
	Version int `json:"version"`
	// Current is the name of the profile used when no profile is selected via
	// flag or environment.
	Current string `json:"current,omitempty"`
	// RequireExplicitProfile disables the current profile: every command must
	// select a profile via flag or environment.
	RequireExplicitProfile bool               `json:"require_explicit_profile,omitempty"`
	Profiles               map[string]Profile `json:"profiles"`
	// InsecureRoutesKeys holds routes API keys by scope hash. Only populated
	// when the keyring is unavailable.
	InsecureRoutesKeys map[string]string `json:"routes_keys,omitempty"`
}

// Store manages reading and writing auth.json and keyring secrets.
type Store struct {
	dir             string
	insecureStorage bool
	mu              sync.Mutex
}

// StoreOptions configures a Store.
type StoreOptions struct {
	// Dir is the directory where auth.json is stored.
	Dir string

	// InsecureStorage, when true, stores secrets in auth.json instead of
	// the system keyring.
	InsecureStorage bool
}

// NewStore creates a Store from the given options.
func NewStore(opts StoreOptions) *Store {
	return &Store{dir: opts.Dir, insecureStorage: opts.InsecureStorage || keyringDisabled()}
}

func keyringDisabled() bool {
	return os.Getenv("BASETEN_AUTH_INSECURE_STORAGE") == "1"
}

// DefaultConfigDir returns the config directory:
// $BASETEN_CONFIG_DIR > os.UserConfigDir()/baseten
func DefaultConfigDir() (string, error) {
	if d := os.Getenv("BASETEN_CONFIG_DIR"); d != "" {
		return d, nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("determining config directory: %w", err)
	}
	return filepath.Join(d, "baseten"), nil
}

func (s *Store) path() string {
	return filepath.Join(s.dir, authFileName)
}

// Load reads auth.json from disk. Returns an empty AuthFile if it does not
// exist.
func (s *Store) Load() (*AuthFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *Store) loadLocked() (*AuthFile, error) {
	data, err := os.ReadFile(s.path())
	if os.IsNotExist(err) {
		return &AuthFile{Version: 1, Profiles: map[string]Profile{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", s.path(), err)
	}
	var af AuthFile
	if err := json.Unmarshal(data, &af); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", s.path(), err)
	}
	if af.Profiles == nil {
		af.Profiles = map[string]Profile{}
	}
	return &af, nil
}

func (s *Store) saveLocked(af *AuthFile) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	af.Version = 1
	data, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling auth file: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(s.path(), data, 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", s.path(), err)
	}
	return nil
}

// keyringDo runs fn, a system keyring operation, returning ctx's error if ctx
// is done first.
func keyringDo(ctx context.Context, fn func() error) error {
	// Keyring operations take no context and can block indefinitely on an OS
	// prompt, such as a macOS keychain access dialog. On cancellation fn is
	// abandoned rather than awaited, since the process exits shortly after.
	if err := ctx.Err(); err != nil {
		return err
	}
	if keyringDisabled() {
		return keyring.ErrNotFound
	}
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SetOAuthProfileOptions are the options for [Store.SetOAuthProfile].
type SetOAuthProfileOptions struct {
	ProfileName string
	RemoteURL   string
	// UserID is the user the credential belongs to.
	UserID string
	// ClientID is the OAuth client the credential was issued to.
	ClientID   string
	Credential OAuthCredential
	// SwitchCurrent makes the profile the current profile, unless explicit
	// profile selection is required.
	SwitchCurrent bool
	// WarnWriter, if set, is told when the credential is stored in plain text.
	WarnWriter func(string)
}

// SetOAuthProfile stores a freshly signed-in OAuth credential. The profile
// keeps its other clients' credentials only when it already belongs to the
// same user on the same remote; otherwise they are removed. A profile with no
// user ID counts as another user's; see [Store.SetProfileUserID]. Tries the
// keyring first; falls back to plaintext in auth.json with a warning.
func (s *Store) SetOAuthProfile(ctx context.Context, opts SetOAuthProfileOptions) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}

	existing, ok := af.Profiles[opts.ProfileName]
	profile := Profile{RemoteURL: opts.RemoteURL, AuthType: AuthTypeOAuth, UserID: opts.UserID}
	var clientIDs []string
	if ok && existing.AuthType == AuthTypeOAuth && existing.RemoteURL == opts.RemoteURL && existing.UserID != "" && existing.UserID == opts.UserID {
		profile = existing
		clientIDs = slices.Clone(existing.OAuthClientIDs())
	} else if ok {
		if err := s.deleteOtherOAuthCredentialsLocked(ctx, opts.ProfileName, existing, opts.ClientID); err != nil {
			return err
		}
	}
	if !slices.Contains(clientIDs, opts.ClientID) {
		clientIDs = append(clientIDs, opts.ClientID)
	}
	profile.setOAuthClients(clientIDs)
	if err := s.writeOAuthCredentialLocked(ctx, opts.ProfileName, &profile, opts.ClientID, opts.Credential, opts.WarnWriter); err != nil {
		return err
	}

	af.Profiles[opts.ProfileName] = profile
	if opts.SwitchCurrent && !af.RequireExplicitProfile {
		af.Current = opts.ProfileName
	}
	return s.saveLocked(af)
}

// SetProfileUserID records the user an OAuth profile stored without one
// belongs to, so that a later login as the same user keeps its credentials.
func (s *Store) SetProfileUserID(profileName, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	profile, ok := af.Profiles[profileName]
	if !ok {
		return NewErrProfileNotFound(profileNames(af), profileName)
	}
	profile.UserID = userID
	af.Profiles[profileName] = profile
	return s.saveLocked(af)
}

// SetOAuthCredential replaces the credential an OAuth profile holds for
// clientID, such as after a refresh, leaving the rest of the profile as is.
func (s *Store) SetOAuthCredential(ctx context.Context, profileName, clientID string, cred OAuthCredential, warnWriter func(string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	profile, ok := af.Profiles[profileName]
	if !ok {
		return NewErrProfileNotFound(profileNames(af), profileName)
	}
	if !profile.HasOAuthCredential(clientID) {
		return fmt.Errorf("%w for client %q in profile %q", ErrNoOAuthCredential, clientID, profileName)
	}
	if err := s.writeOAuthCredentialLocked(ctx, profileName, &profile, clientID, cred, warnWriter); err != nil {
		return err
	}
	af.Profiles[profileName] = profile
	return s.saveLocked(af)
}

// writeOAuthCredentialLocked saves clientID's credential in the keyring, or in
// profile as plaintext when the keyring is unavailable or not used. The caller
// saves profile.
func (s *Store) writeOAuthCredentialLocked(ctx context.Context, profileName string, profile *Profile, clientID string, cred OAuthCredential, warnWriter func(string)) error {
	if s.insecureStorage {
		profile.setInsecureOAuthCredential(clientID, &cred)
		return nil
	}
	secretJSON, err := json.Marshal(cred)
	if err != nil {
		return fmt.Errorf("marshaling credential: %w", err)
	}
	keyringErr := keyringDo(ctx, func() error {
		return keyring.Set(oauthKeyringService(clientID), profileName, string(secretJSON))
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if keyringErr != nil {
		if warnWriter != nil {
			warnWriter("could not store credentials in system keyring, storing in plain text")
		}
		profile.setInsecureOAuthCredential(clientID, &cred)
		return nil
	}
	profile.setInsecureOAuthCredential(clientID, nil)
	return nil
}

// deleteOtherOAuthCredentialsLocked removes the keyring credentials profile
// holds for clients other than keep, whose entry the caller overwrites. Its
// plaintext credentials go with the profile the caller replaces.
func (s *Store) deleteOtherOAuthCredentialsLocked(ctx context.Context, profileName string, profile Profile, keep string) error {
	clientIDs := profile.OAuthClientIDs()
	// An API key is kept in the default client's keyring entry.
	if profile.AuthType == AuthTypeAPIKey {
		clientIDs = []string{cmd.OAuthClientIDDefault}
	}
	for _, clientID := range clientIDs {
		if clientID == keep {
			continue
		}
		_ = keyringDo(ctx, func() error { return keyring.Delete(oauthKeyringService(clientID), profileName) })
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// SetAPIKeyProfile stores an API key credential under name. When switchCurrent
// is true and explicit profile selection is not required, the profile also
// becomes the current profile.
func (s *Store) SetAPIKeyProfile(ctx context.Context, profileName, remoteURL, apiKey string, switchCurrent bool, warnWriter func(string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	// The API key takes over the default client's keyring entry.
	if existing, ok := af.Profiles[profileName]; ok {
		if err := s.deleteOtherOAuthCredentialsLocked(ctx, profileName, existing, cmd.OAuthClientIDDefault); err != nil {
			return err
		}
	}

	profile := Profile{RemoteURL: remoteURL, AuthType: AuthTypeAPIKey}
	if !s.insecureStorage {
		keyringErr := keyringDo(ctx, func() error { return keyring.Set(keyringServiceName, profileName, apiKey) })
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if keyringErr != nil {
			if warnWriter != nil {
				warnWriter("could not store credentials in system keyring, storing in plain text")
			}
			profile.InsecureAPIKey = apiKey
		}
	} else {
		profile.InsecureAPIKey = apiKey
	}

	af.Profiles[profileName] = profile
	if switchCurrent && !af.RequireExplicitProfile {
		af.Current = profileName
	}
	return s.saveLocked(af)
}

// GetOAuthCredential retrieves the credential a profile holds for the OAuth
// client clientID, trying the keyring first, then falling back to the
// auth.json plaintext field. It returns an error wrapping
// [ErrNoOAuthCredential] when the profile holds none.
func (s *Store) GetOAuthCredential(ctx context.Context, profileName, clientID string) (*OAuthCredential, error) {
	noCredential := fmt.Errorf("%w found for profile %q", ErrNoOAuthCredential, profileName)
	if clientID != cmd.OAuthClientIDDefault {
		noCredential = fmt.Errorf("%w found for client %q in profile %q", ErrNoOAuthCredential, clientID, profileName)
	}
	if profile, ok := s.GetProfile(profileName); ok {
		// A plaintext credential is the latest one saved, since saving one in
		// the keyring removes it, so it wins over a keyring entry left from
		// before.
		if cred := profile.insecureOAuthCredential(clientID); cred != nil {
			return cred, nil
		}
		// Only the default client's credential predates the recorded clients,
		// so other clients' are not looked up in the keyring unless recorded.
		if clientID != cmd.OAuthClientIDDefault && !profile.HasOAuthCredential(clientID) {
			return nil, noCredential
		}
	}
	var secret string
	keyringErr := keyringDo(ctx, func() (err error) {
		secret, err = keyring.Get(oauthKeyringService(clientID), profileName)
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
	if _, ok := af.Profiles[profileName]; !ok {
		return nil, fmt.Errorf("no profile named %q", profileName)
	}
	// Only a missing entry means there is no credential; a locked or
	// unavailable keyring may still hold one.
	if !errors.Is(keyringErr, keyring.ErrNotFound) {
		return nil, fmt.Errorf("reading the system keyring: %w", keyringErr)
	}
	return nil, noCredential
}

// GetAPIKey retrieves the API key for a profile, trying the keyring first, then
// falling back to the auth.json plaintext field.
func (s *Store) GetAPIKey(ctx context.Context, profileName string) (string, error) {
	var secret string
	keyringErr := keyringDo(ctx, func() (err error) {
		secret, err = keyring.Get(keyringServiceName, profileName)
		return err
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if keyringErr == nil {
		return secret, nil
	}

	af, err := s.Load()
	if err != nil {
		return "", err
	}
	profile, ok := af.Profiles[profileName]
	if !ok {
		return "", fmt.Errorf("no profile named %q", profileName)
	}
	if profile.InsecureAPIKey == "" {
		return "", fmt.Errorf("no API key found for profile %q", profileName)
	}
	return profile.InsecureAPIKey, nil
}

// RemoveProfile removes a profile and deletes its keyring entries. If the
// removed profile was current, the current pointer is cleared.
func (s *Store) RemoveProfile(ctx context.Context, profileName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_ = keyringDo(ctx, func() error { return keyring.Delete(keyringServiceName, profileName) })
	if err := ctx.Err(); err != nil {
		return err
	}

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	if profile, ok := af.Profiles[profileName]; ok {
		if err := s.deleteOtherOAuthCredentialsLocked(ctx, profileName, profile, cmd.OAuthClientIDDefault); err != nil {
			return err
		}
	}
	delete(af.Profiles, profileName)
	if af.Current == profileName {
		af.Current = ""
	}
	return s.saveLocked(af)
}

// SwitchProfile sets the current profile. Returns an error if it does not
// exist.
func (s *Store) SwitchProfile(profileName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	if _, ok := af.Profiles[profileName]; !ok {
		return NewErrProfileNotFound(profileNames(af), profileName)
	}
	af.Current = profileName
	return s.saveLocked(af)
}

// GetProfile returns the profile with the given name.
func (s *Store) GetProfile(profileName string) (Profile, bool) {
	af, err := s.Load()
	if err != nil {
		return Profile{}, false
	}
	profile, ok := af.Profiles[profileName]
	return profile, ok
}

// CurrentProfile returns the current profile name and entry. When explicit
// profile selection is required, it returns an *ErrExplicitProfileRequired
// instead.
func (s *Store) CurrentProfile() (name string, profile Profile, ok bool, err error) {
	af, err := s.Load()
	if err != nil {
		return "", Profile{}, false, err
	}
	if af.RequireExplicitProfile {
		return "", Profile{}, false, &ErrExplicitProfileRequired{Profiles: profileNames(af)}
	}
	if af.Current == "" {
		return "", Profile{}, false, nil
	}
	profile, ok = af.Profiles[af.Current]
	if !ok {
		return "", Profile{}, false, nil
	}
	return af.Current, profile, true, nil
}

// SetRequireExplicitProfile enables or disables explicit profile selection.
// Enabling clears the current profile so disabling later does not revive a
// stale one.
func (s *Store) SetRequireExplicitProfile(required bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}
	af.RequireExplicitProfile = required
	if required {
		af.Current = ""
	}
	return s.saveLocked(af)
}

// ErrExplicitProfileRequired is returned when explicit profile selection is
// required and nothing selected a profile.
type ErrExplicitProfileRequired struct {
	// Profiles are the stored profile names in sorted order.
	Profiles []string
}

// maxListedProfiles caps how many profiles ErrExplicitProfileRequired lists.
const maxListedProfiles = 5

func (e *ErrExplicitProfileRequired) Error() string {
	if len(e.Profiles) == 0 {
		loginCommand, _ := errorLoginCommand("baseten auth login --profile <profile>")
		return "no profile selected and explicit profile selection is required, but no profiles are stored\n" +
			"  Create one with `" + loginCommand + "`, or disable with " +
			"`baseten auth config update --require-explicit-profile=false`"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "no profile selected and explicit profile selection is required (%d ", len(e.Profiles))
	if len(e.Profiles) == 1 {
		b.WriteString("profile exists)\n")
	} else {
		b.WriteString("profiles exist)\n")
	}
	b.WriteString("  Pass one of:\n")
	for _, name := range e.Profiles[:min(len(e.Profiles), maxListedProfiles)] {
		fmt.Fprintf(&b, "    --profile %s\n", shellQuote(name))
	}
	if len(e.Profiles) > maxListedProfiles {
		fmt.Fprintf(&b, "    ...and %d more (see `baseten auth list`)\n", len(e.Profiles)-maxListedProfiles)
	}
	b.WriteString("  Or set BASETEN_PROFILE, or disable with `baseten auth config update --require-explicit-profile=false` " +
		"and then select a current profile with `baseten auth switch --profile <profile>`")
	return b.String()
}

// ProfileNames returns the stored profile names in sorted order.
func (s *Store) ProfileNames() ([]string, error) {
	af, err := s.Load()
	if err != nil {
		return nil, err
	}
	return profileNames(af), nil
}

func profileNames(af *AuthFile) []string {
	names := make([]string, 0, len(af.Profiles))
	for name := range af.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// NewErrProfileNotFound returns the error for a named profile that is not in the store, suggesting how to add it.
func NewErrProfileNotFound(names []string, profileName string) error {
	loginCommand, _ := errorLoginCommand(fmt.Sprintf("baseten auth login --profile %s --no-switch", shellQuote(profileName)))
	if len(names) == 0 {
		return fmt.Errorf("no profiles stored; create one with `%s`", loginCommand)
	}
	return fmt.Errorf("profile %q not found; add it with `%s` (existing profiles: %s)", profileName, loginCommand, strings.Join(names, ", "))
}

const shellSafeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789@%+=:,./_-"

func shellQuote(s string) string {
	if s != "" && s[0] != '-' && strings.IndexFunc(s, func(r rune) bool {
		return !strings.ContainsRune(shellSafeChars, r)
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
