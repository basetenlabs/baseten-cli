package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"
)

const gridTokenService = "baseten-grid-token"

const gridTokenFileName = "auth.grid.json"

type GridTokenScope struct {
	ManagementURL string `json:"management_url"`
	Identity      string `json:"identity"`
}

func (s GridTokenScope) account() string {
	data, _ := json.Marshal(s)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type GridToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Store) gridTokens(ctx context.Context, scope GridTokenScope) (map[string]GridToken, error) {
	if !s.insecureStorage {
		var secret string
		keyringErr := keyringDo(ctx, func() (err error) {
			secret, err = keyring.Get(gridTokenService, scope.account())
			return err
		})
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if keyringErr == nil {
			tokens := map[string]GridToken{}
			if json.Unmarshal([]byte(secret), &tokens) == nil && tokens != nil {
				return tokens, nil
			}
			return map[string]GridToken{}, nil
		}
	}
	if tokens := s.loadGridTokens()[scope.account()]; tokens != nil {
		return tokens, nil
	}
	return map[string]GridToken{}, nil
}

func (s *Store) GetGridToken(ctx context.Context, scope GridTokenScope, teamID string) (*GridToken, error) {
	tokens, err := s.gridTokens(ctx, scope)
	if err != nil {
		return nil, err
	}
	token, ok := tokens[teamID]
	if !ok {
		return nil, nil
	}
	return &token, nil
}

func (s *Store) SetGridToken(ctx context.Context, scope GridTokenScope, teamID string, token GridToken, warnWriter func(string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tokens, err := s.gridTokens(ctx, scope)
	if err != nil {
		return err
	}
	tokens[teamID] = token

	if !s.insecureStorage {
		secret, _ := json.Marshal(tokens)
		keyringErr := keyringDo(ctx, func() error { return keyring.Set(gridTokenService, scope.account(), string(secret)) })
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if keyringErr == nil {
			return nil
		}
		_ = keyringDo(ctx, func() error { return keyring.Delete(gridTokenService, scope.account()) })
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
	}
	all := s.loadGridTokens()
	all[scope.account()] = tokens
	if err := s.saveGridTokens(all); err != nil && warnWriter != nil {
		warnWriter(fmt.Sprintf("could not cache the Grid token: %v", err))
	}
	return nil
}

func (s *Store) ClearGridTokens(ctx context.Context, scope GridTokenScope) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_ = keyringDo(ctx, func() error { return keyring.Delete(gridTokenService, scope.account()) })
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	all := s.loadGridTokens()
	if _, ok := all[scope.account()]; !ok {
		return nil
	}
	delete(all, scope.account())
	return s.saveGridTokens(all)
}

func (s *Store) loadGridTokens() map[string]map[string]GridToken {
	data, err := os.ReadFile(filepath.Join(s.dir, gridTokenFileName))
	if err != nil {
		return map[string]map[string]GridToken{}
	}
	tokens := map[string]map[string]GridToken{}
	if json.Unmarshal(data, &tokens) != nil || tokens == nil {
		return map[string]map[string]GridToken{}
	}
	return tokens
}

func (s *Store) saveGridTokens(tokens map[string]map[string]GridToken) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(tokens)
	file, err := os.CreateTemp(s.dir, gridTokenFileName+".*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.dir, gridTokenFileName))
}
