package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"
)

// driveTokenService is the keyring service for cached drive tokens, one entry
// per [DriveTokenScope]. Without it, every drive command would mint a new
// token before its first call.
const driveTokenService = "baseten-drive-token"

// driveTokenFileName holds cached drive tokens by scope hash when the keyring
// is unavailable, kept apart from auth.json for the same reason sandbox tokens
// are.
const driveTokenFileName = "auth.drive.json"

// DriveTokenScope keys the cache by issuing endpoint and
// [Session.CacheIdentity].
type DriveTokenScope struct {
	ManagementURL string `json:"management_url"`
	Identity      string `json:"identity"`
}

func (s DriveTokenScope) account() string {
	data, _ := json.Marshal(s)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type DriveToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// GetDriveToken returns the token cached for scope, or nil. Tries the keyring
// first, then falls back to the plaintext file. Only ctx's error is returned:
// a cache that cannot be read is a miss.
func (s *Store) GetDriveToken(ctx context.Context, scope DriveTokenScope) (*DriveToken, error) {
	var secret string
	keyringErr := keyringDo(ctx, func() (err error) {
		secret, err = keyring.Get(driveTokenService, scope.account())
		return err
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if keyringErr == nil {
		var token DriveToken
		if json.Unmarshal([]byte(secret), &token) != nil {
			return nil, nil
		}
		return &token, nil
	}
	token, ok := s.loadDriveTokens()[scope.account()]
	if !ok {
		return nil, nil
	}
	return &token, nil
}

// SetDriveToken caches token. Tries the keyring first; falls back to the
// plaintext file. Only ctx's error is returned: failing to cache never fails
// the caller, which still has the token.
func (s *Store) SetDriveToken(ctx context.Context, scope DriveTokenScope, token DriveToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Silent fallback, as for sandbox tokens: a token is written on every
	// mint, so a warning would repeat on a machine without a keyring.
	if !s.insecureStorage {
		secret, _ := json.Marshal(token)
		keyringErr := keyringDo(ctx, func() error { return keyring.Set(driveTokenService, scope.account(), string(secret)) })
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if keyringErr == nil {
			return nil
		}
	}
	tokens := s.loadDriveTokens()
	tokens[scope.account()] = token
	_ = s.saveDriveTokens(tokens)
	return nil
}

// ClearDriveToken forgets the token cached for scope, in the keyring and in
// the plaintext file.
func (s *Store) ClearDriveToken(ctx context.Context, scope DriveTokenScope) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_ = keyringDo(ctx, func() error { return keyring.Delete(driveTokenService, scope.account()) })
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	tokens := s.loadDriveTokens()
	if _, ok := tokens[scope.account()]; !ok {
		return nil
	}
	delete(tokens, scope.account())
	return s.saveDriveTokens(tokens)
}

// loadDriveTokens reads the plaintext file. One that is missing or cannot be
// read is empty.
func (s *Store) loadDriveTokens() map[string]DriveToken {
	data, err := os.ReadFile(filepath.Join(s.dir, driveTokenFileName))
	if err != nil {
		return map[string]DriveToken{}
	}
	tokens := map[string]DriveToken{}
	// A file holding null decodes to a nil map.
	if json.Unmarshal(data, &tokens) != nil || tokens == nil {
		return map[string]DriveToken{}
	}
	return tokens
}

// saveDriveTokens replaces the plaintext file atomically, so a concurrent
// invocation never reads it half-written.
func (s *Store) saveDriveTokens(tokens map[string]DriveToken) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(tokens)
	// Created 0600, in the same directory so the rename stays on one
	// filesystem.
	file, err := os.CreateTemp(s.dir, driveTokenFileName+".*")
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
	return os.Rename(file.Name(), filepath.Join(s.dir, driveTokenFileName))
}
