package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

const authFileName = "auth.json"

// keyringServiceName namespaces CLI profile secrets in the system keyring,
// keyed by profile name.
const (
	keyringServiceName     = "baseten-profile"
	gridKeyringServiceName = "baseten-grid-oauth"
)

const defaultOAuthClientID = "baseten-cli"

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
	ClientID     string    `json:"client_id,omitempty"`
}

// Profile is a single named, self-contained credential: a remote URL plus the
// auth used against it. The profile name is the keyring account and the
// auth.json map key.
type Profile struct {
	RemoteURL string   `json:"remote_url"`
	AuthType  AuthType `json:"auth_type"`

	// InsecureOAuthCredential and InsecureAPIKey are only populated when the
	// keyring is unavailable or --insecure-storage was used.
	InsecureOAuthCredential     *OAuthCredential `json:"oauth_credential,omitempty"`
	InsecureGridOAuthCredential *OAuthCredential `json:"grid_oauth_credential,omitempty"`
	InsecureAPIKey              string           `json:"api_key,omitempty"`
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
	return &Store{dir: opts.Dir, insecureStorage: opts.InsecureStorage}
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
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SetOAuthProfile stores an OAuth credential under name. When switchCurrent is
// true and explicit profile selection is not required, the profile also becomes
// the current profile. Tries the keyring first;
// falls back to plaintext in auth.json with a warning written to warnWriter
// (if non-nil).
func (s *Store) SetOAuthProfile(ctx context.Context, profileName, remoteURL string, cred OAuthCredential, switchCurrent bool, warnWriter func(string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}

	profile := Profile{RemoteURL: remoteURL, AuthType: AuthTypeOAuth}
	if err := preserveGridOAuthSlot(ctx, af, profileName, remoteURL, &profile); err != nil {
		return err
	}
	fallback, err := s.storeOAuthInKeyring(ctx, keyringServiceName, profileName, cred, warnWriter)
	if err != nil {
		return err
	}
	profile.InsecureOAuthCredential = fallback
	return s.saveProfileLocked(af, profileName, profile, switchCurrent)
}

// SetGridOAuthProfile stores a Grid-scoped OAuth credential under profileName.
// If profileName already exists for the same remote URL, its primary credential
// is preserved alongside the Grid credential.
func (s *Store) SetGridOAuthProfile(ctx context.Context, profileName, remoteURL string, cred OAuthCredential, switchCurrent bool, warnWriter func(string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	af, err := s.loadLocked()
	if err != nil {
		return err
	}

	profile := Profile{RemoteURL: remoteURL, AuthType: AuthTypeOAuth}
	if existing, ok := af.Profiles[profileName]; ok && existing.RemoteURL == remoteURL {
		profile = existing
	} else if ok {
		_ = keyringDo(ctx, func() error { return keyring.Delete(keyringServiceName, profileName) })
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	fallback, err := s.storeOAuthInKeyring(ctx, gridKeyringServiceName, profileName, cred, warnWriter)
	if err != nil {
		return err
	}
	profile.InsecureGridOAuthCredential = fallback
	return s.saveProfileLocked(af, profileName, profile, switchCurrent)
}

func (s *Store) storeOAuthInKeyring(ctx context.Context, service, profileName string, cred OAuthCredential, warnWriter func(string)) (*OAuthCredential, error) {
	if s.insecureStorage {
		return &cred, nil
	}
	secretJSON, err := json.Marshal(cred)
	if err != nil {
		return nil, fmt.Errorf("marshaling credential: %w", err)
	}
	keyringErr := keyringDo(ctx, func() error { return keyring.Set(service, profileName, string(secretJSON)) })
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if keyringErr != nil {
		if warnWriter != nil {
			warnWriter("could not store credentials in system keyring, storing in plain text")
		}
		return &cred, nil
	}
	return nil, nil
}

func (s *Store) saveProfileLocked(af *AuthFile, profileName string, profile Profile, switchCurrent bool) error {
	af.Profiles[profileName] = profile
	if switchCurrent && !af.RequireExplicitProfile {
		af.Current = profileName
	}
	return s.saveLocked(af)
}

func preserveGridOAuthSlot(ctx context.Context, af *AuthFile, profileName, remoteURL string, dst *Profile) error {
	existing, ok := af.Profiles[profileName]
	if !ok {
		return nil
	}
	if existing.RemoteURL == remoteURL {
		dst.InsecureGridOAuthCredential = existing.InsecureGridOAuthCredential
		return nil
	}
	_ = keyringDo(ctx, func() error { return keyring.Delete(gridKeyringServiceName, profileName) })
	return ctx.Err()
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

	profile := Profile{RemoteURL: remoteURL, AuthType: AuthTypeAPIKey}
	if err := preserveGridOAuthSlot(ctx, af, profileName, remoteURL, &profile); err != nil {
		return err
	}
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

	return s.saveProfileLocked(af, profileName, profile, switchCurrent)
}

func readKeyringOAuthCredential(ctx context.Context, service, profileName string) (*OAuthCredential, error) {
	var secret string
	keyringErr := keyringDo(ctx, func() (err error) {
		secret, err = keyring.Get(service, profileName)
		return err
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if keyringErr != nil {
		return nil, nil
	}
	var cred OAuthCredential
	if err := json.Unmarshal([]byte(secret), &cred); err != nil {
		return nil, fmt.Errorf("parsing keyring credential: %w", err)
	}
	return &cred, nil
}

// GetOAuthCredential retrieves the OAuth credential for a profile, trying the
// keyring first, then falling back to the auth.json plaintext field.
func (s *Store) GetOAuthCredential(ctx context.Context, profileName string) (*OAuthCredential, error) {
	if cred, err := readKeyringOAuthCredential(ctx, keyringServiceName, profileName); err != nil || cred != nil {
		return cred, err
	}

	af, err := s.Load()
	if err != nil {
		return nil, err
	}
	profile, ok := af.Profiles[profileName]
	if !ok {
		return nil, fmt.Errorf("no profile named %q", profileName)
	}
	if profile.InsecureOAuthCredential == nil {
		return nil, fmt.Errorf("no OAuth credential found for profile %q", profileName)
	}
	return profile.InsecureOAuthCredential, nil
}

// GetGridOAuthCredential retrieves the Grid-scoped OAuth credential for a
// profile, trying the keyring first and falling back to auth.json. Returns
// (nil, nil) when no Grid credential is stored for the profile.
func (s *Store) GetGridOAuthCredential(ctx context.Context, profileName string) (*OAuthCredential, error) {
	if cred, err := readKeyringOAuthCredential(ctx, gridKeyringServiceName, profileName); err != nil || cred != nil {
		return cred, err
	}

	af, err := s.Load()
	if err != nil {
		return nil, err
	}
	profile, ok := af.Profiles[profileName]
	if !ok {
		return nil, nil
	}
	return profile.InsecureGridOAuthCredential, nil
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

// RemoveProfile removes a profile and deletes its keyring entry. If the removed
// profile was current, the current pointer is cleared.
func (s *Store) RemoveProfile(ctx context.Context, profileName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_ = keyringDo(ctx, func() error { return keyring.Delete(keyringServiceName, profileName) })
	if err := ctx.Err(); err != nil {
		return err
	}
	_ = keyringDo(ctx, func() error { return keyring.Delete(gridKeyringServiceName, profileName) })
	if err := ctx.Err(); err != nil {
		return err
	}

	af, err := s.loadLocked()
	if err != nil {
		return err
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
