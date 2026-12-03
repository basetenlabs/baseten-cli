package auth_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestVolumeToken_UnreadableCacheIsEmpty(t *testing.T) {
	keyring.MockInitWithError(errors.New("no keyring"))
	t.Cleanup(keyring.MockInit)
	for _, content := range []string{"not json", "null"} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.volume.json"), []byte(content), 0o600))
		store := auth.NewStore(auth.StoreOptions{Dir: dir})
		scope := auth.VolumeTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
		tokens, err := store.GetVolumeTokens(t.Context(), scope)
		require.NoError(t, err, content)
		require.Empty(t, tokens, content)
		// Nor does failing to cache fail the caller.
		require.NoError(t, store.SetVolumeTokens(t.Context(), scope, []auth.VolumeToken{
			{Token: "tok", ExpiresAt: time.Now().Add(time.Hour)},
		}), content)
	}
}

func TestVolumeToken_ScopeIsolation(t *testing.T) {
	keyring.MockInit()
	store := auth.NewStore(auth.StoreOptions{Dir: t.TempDir()})
	scope := auth.VolumeTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	saved := []auth.VolumeToken{{
		Namespace: "models", Volume: "llama", Hosting: "SINGLE_TENANT", Scopes: []string{"PULL", "PUSH"},
		Token: "tok", Endpoint: "https://volumes.example.com",
		ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
	}}
	require.NoError(t, store.SetVolumeTokens(t.Context(), scope, saved))
	tokens, err := store.GetVolumeTokens(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, saved, tokens)
	for _, other := range []auth.VolumeTokenScope{
		{ManagementURL: "https://api.other.example.com", Identity: "profile-a"},
		{ManagementURL: "https://api.example.com", Identity: "profile-b"},
	} {
		tokens, err := store.GetVolumeTokens(t.Context(), other)
		require.NoError(t, err)
		require.Empty(t, tokens)
	}
}

func TestVolumeToken_DropsExpiredAndKeepsLatestTwenty(t *testing.T) {
	keyring.MockInit()
	store := auth.NewStore(auth.StoreOptions{Dir: t.TempDir()})
	scope := auth.VolumeTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	now := time.Now().UTC().Truncate(time.Second)
	saved := []auth.VolumeToken{{Volume: "expired", Token: "expired", ExpiresAt: now.Add(-time.Minute)}}
	for i := range 25 {
		saved = append(saved, auth.VolumeToken{
			Volume: fmt.Sprintf("v%d", i), Token: fmt.Sprintf("tok%d", i),
			ExpiresAt: now.Add(time.Duration(i+1) * time.Minute),
		})
	}
	require.NoError(t, store.SetVolumeTokens(t.Context(), scope, saved))
	tokens, err := store.GetVolumeTokens(t.Context(), scope)
	require.NoError(t, err)
	// The 20 expiring latest, latest first.
	require.Len(t, tokens, 20)
	require.Equal(t, "tok24", tokens[0].Token)
	require.Equal(t, "tok5", tokens[19].Token)
}

func TestVolumeToken_KeyringUnavailableFallsBackToPlaintext(t *testing.T) {
	keyring.MockInitWithError(errors.New("no keyring"))
	t.Cleanup(keyring.MockInit)
	dir := t.TempDir()
	store := auth.NewStore(auth.StoreOptions{Dir: dir})
	scope := auth.VolumeTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	saved := []auth.VolumeToken{{
		Namespace: "models", Volume: "llama", Scopes: []string{"PULL"},
		Token: "tok", Endpoint: "https://volumes.example.com",
		ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
	}}
	require.NoError(t, store.SetVolumeTokens(t.Context(), scope, saved))
	// Its own file, never auth.json.
	require.FileExists(t, filepath.Join(dir, "auth.volume.json"))
	require.NoFileExists(t, filepath.Join(dir, "auth.json"))
	tokens, err := store.GetVolumeTokens(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, saved, tokens)
}

func TestVolumeToken_ClearRemovesKeyringAndFileEntries(t *testing.T) {
	scope := auth.VolumeTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	saved := []auth.VolumeToken{{Volume: "llama", Token: "tok", ExpiresAt: time.Now().Add(time.Hour)}}
	for name, keyringErr := range map[string]error{"keyring": nil, "file": errors.New("no keyring")} {
		t.Run(name, func(t *testing.T) {
			if keyringErr == nil {
				keyring.MockInit()
			} else {
				keyring.MockInitWithError(keyringErr)
				t.Cleanup(keyring.MockInit)
			}
			store := auth.NewStore(auth.StoreOptions{Dir: t.TempDir()})
			require.NoError(t, store.SetVolumeTokens(t.Context(), scope, saved))
			require.NoError(t, store.ClearVolumeTokens(t.Context(), scope))
			tokens, err := store.GetVolumeTokens(t.Context(), scope)
			require.NoError(t, err)
			require.Empty(t, tokens)
		})
	}
}

func TestVolumeToken_TooBigForKeyringFallsBackToPlaintext(t *testing.T) {
	// Every write is refused as too big, so trimming runs down to nothing and
	// the full list goes to the file instead.
	keyring.MockInitWithError(keyring.ErrSetDataTooBig)
	t.Cleanup(keyring.MockInit)
	dir := t.TempDir()
	store := auth.NewStore(auth.StoreOptions{Dir: dir})
	scope := auth.VolumeTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	expiresAt := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	saved := []auth.VolumeToken{
		{Volume: "a", Token: "tok-a", ExpiresAt: expiresAt},
		{Volume: "b", Token: "tok-b", ExpiresAt: expiresAt},
	}
	require.NoError(t, store.SetVolumeTokens(t.Context(), scope, saved))
	require.FileExists(t, filepath.Join(dir, "auth.volume.json"))
	tokens, err := store.GetVolumeTokens(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, saved, tokens)
}
