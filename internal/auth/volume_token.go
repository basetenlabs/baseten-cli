package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zalando/go-keyring"
)

// volumeTokenService is the keyring service for cached volume tokens, one
// entry per [VolumeTokenScope] holding a list of tokens. Without it, every
// volume command would exchange a new token before its first request.
const volumeTokenService = "baseten-volume-token"

// volumeTokenFileName holds cached volume tokens by scope hash when the
// keyring is unavailable, kept apart from auth.json and auth.sandbox.json for
// the same reason sandbox tokens are.
const volumeTokenFileName = "auth.volume.json"

// maxVolumeTokens caps how many tokens are kept per scope. The keyrings with a
// size limit hold fewer; this bounds the ones without one, and the file.
const maxVolumeTokens = 20

// VolumeTokenScope keys the cache by issuing endpoint and
// [Session.CacheIdentity].
type VolumeTokenScope struct {
	ManagementURL string `json:"management_url"`
	Identity      string `json:"identity"`
}

func (s VolumeTokenScope) account() string {
	data, _ := json.Marshal(s)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// VolumeToken is a cached volume token and what it was requested for.
type VolumeToken struct {
	Namespace string   `json:"namespace"`
	Volume    string   `json:"volume"`
	Hosting   string   `json:"hosting,omitempty"`
	Scopes    []string `json:"scopes"`

	Token     string    `json:"token"`
	Endpoint  string    `json:"endpoint"`
	ExpiresAt time.Time `json:"expires_at"`
}

// GetVolumeTokens returns the tokens cached for scope. Tries the keyring
// first, then falls back to the plaintext file. Only ctx's error is returned:
// a cache that cannot be read is empty.
func (s *Store) GetVolumeTokens(ctx context.Context, scope VolumeTokenScope) ([]VolumeToken, error) {
	var secret string
	keyringErr := keyringDo(ctx, func() (err error) {
		secret, err = keyring.Get(volumeTokenService, scope.account())
		return err
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if keyringErr == nil {
		var tokens []VolumeToken
		if json.Unmarshal([]byte(secret), &tokens) != nil {
			return nil, nil
		}
		return tokens, nil
	}
	return s.loadVolumeTokens()[scope.account()], nil
}

// SetVolumeTokens replaces the tokens cached for scope. Expired tokens are
// dropped, then the soonest to expire beyond [maxVolumeTokens], then more of
// those for as long as the keyring refuses the entry as too big. Tries the
// keyring first; falls back to the plaintext file. Only ctx's error is
// returned: failing to cache never fails the caller, which still has its
// token.
func (s *Store) SetVolumeTokens(ctx context.Context, scope VolumeTokenScope, tokens []VolumeToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	tokens = slices.DeleteFunc(slices.Clone(tokens), func(t VolumeToken) bool { return !t.ExpiresAt.After(now) })
	// Latest expiry first, so trimming drops from the end.
	slices.SortStableFunc(tokens, func(a, b VolumeToken) int { return b.ExpiresAt.Compare(a.ExpiresAt) })
	if len(tokens) > maxVolumeTokens {
		tokens = tokens[:maxVolumeTokens]
	}

	// Silent fallback, as for sandbox tokens: a token is written on most
	// volume commands, so a warning would repeat on a machine without a
	// keyring.
	if !s.insecureStorage {
		// Trimmed only for the keyring; the file gets them all.
		fit := tokens
		for {
			secret, _ := json.Marshal(fit)
			keyringErr := keyringDo(ctx, func() error {
				return keyring.Set(volumeTokenService, scope.account(), string(secret))
			})
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if keyringErr == nil {
				return nil
			}
			if !errors.Is(keyringErr, keyring.ErrSetDataTooBig) {
				break
			}
			if len(fit) <= 1 {
				// Not even one fits. Forget the stale entry so reads miss the
				// keyring and fall back to the file, then write the file.
				_ = keyringDo(ctx, func() error { return keyring.Delete(volumeTokenService, scope.account()) })
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				break
			}
			fit = fit[:len(fit)-1]
		}
	}
	all := s.loadVolumeTokens()
	all[scope.account()] = tokens
	_ = s.saveVolumeTokens(all)
	return nil
}

// ClearVolumeTokens forgets the tokens cached for scope, in the keyring and in
// the plaintext file.
func (s *Store) ClearVolumeTokens(ctx context.Context, scope VolumeTokenScope) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_ = keyringDo(ctx, func() error { return keyring.Delete(volumeTokenService, scope.account()) })
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	tokens := s.loadVolumeTokens()
	if _, ok := tokens[scope.account()]; !ok {
		return nil
	}
	delete(tokens, scope.account())
	return s.saveVolumeTokens(tokens)
}

// loadVolumeTokens reads the plaintext file. One that is missing or cannot be
// read is empty.
func (s *Store) loadVolumeTokens() map[string][]VolumeToken {
	data, err := os.ReadFile(filepath.Join(s.dir, volumeTokenFileName))
	if err != nil {
		return map[string][]VolumeToken{}
	}
	tokens := map[string][]VolumeToken{}
	// A file holding null decodes to a nil map.
	if json.Unmarshal(data, &tokens) != nil || tokens == nil {
		return map[string][]VolumeToken{}
	}
	return tokens
}

// saveVolumeTokens replaces the plaintext file atomically, so a concurrent
// invocation never reads it half-written.
func (s *Store) saveVolumeTokens(tokens map[string][]VolumeToken) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(tokens)
	// Created 0600, in the same directory so the rename stays on one
	// filesystem.
	file, err := os.CreateTemp(s.dir, volumeTokenFileName+".*")
	if err != nil {
		return err
	}
	// A no-op once renamed.
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.dir, volumeTokenFileName))
}
