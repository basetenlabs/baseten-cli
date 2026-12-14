package auth

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestGridTokenCacheKeyring(t *testing.T) {
	keyring.MockInit()
	store := NewStore(StoreOptions{Dir: t.TempDir()})
	scope := GridTokenScope{ManagementURL: "https://api.example.com", Identity: "user-a"}
	want := GridToken{Token: "tok-1", ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}

	require.NoError(t, store.SetGridToken(t.Context(), scope, "team-a", want, nil))
	got, err := store.GetGridToken(t.Context(), scope, "team-a")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, want, *got)
	require.NoFileExists(t, filepath.Join(store.dir, gridTokenFileName))

	require.NoError(t, store.ClearGridTokens(t.Context(), scope))
	got, err = store.GetGridToken(t.Context(), scope, "team-a")
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestGridTokenCacheFallsBackToFile(t *testing.T) {
	for name, keyringErr := range map[string]error{
		"unavailable": errors.New("no keyring"),
		"too big":     keyring.ErrSetDataTooBig,
	} {
		t.Run(name, func(t *testing.T) {
			keyring.MockInitWithError(keyringErr)
			t.Cleanup(keyring.MockInit)
			store := NewStore(StoreOptions{Dir: t.TempDir()})
			scope := GridTokenScope{ManagementURL: "https://api.example.com", Identity: "user-a"}
			want := GridToken{Token: "tok-fallback", ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}

			var warnings []string
			require.NoError(t, store.SetGridToken(t.Context(), scope, "team-a", want, func(w string) { warnings = append(warnings, w) }))
			require.Empty(t, warnings)
			require.FileExists(t, filepath.Join(store.dir, gridTokenFileName))

			got, err := store.GetGridToken(t.Context(), scope, "team-a")
			require.NoError(t, err)
			require.NotNil(t, got)
			require.Equal(t, want, *got)

			require.NoError(t, store.ClearGridTokens(t.Context(), scope))
			got, err = store.GetGridToken(t.Context(), scope, "team-a")
			require.NoError(t, err)
			require.Nil(t, got)
		})
	}
}
