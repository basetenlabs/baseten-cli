package auth_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestDriveToken_ScopeIsolation(t *testing.T) {
	keyring.MockInit()
	store := auth.NewStore(auth.StoreOptions{Dir: t.TempDir()})
	scope := auth.DriveTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	saved := auth.DriveToken{Token: "tok", ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
	require.NoError(t, store.SetDriveToken(t.Context(), scope, saved))
	token, err := store.GetDriveToken(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, &saved, token)
	for _, other := range []auth.DriveTokenScope{
		{ManagementURL: "https://api.other.example.com", Identity: "profile-a"},
		{ManagementURL: "https://api.example.com", Identity: "profile-b"},
	} {
		token, err := store.GetDriveToken(t.Context(), other)
		require.NoError(t, err)
		require.Nil(t, token)
	}
	// Kept apart from sandbox tokens of the same scope.
	sandboxToken, err := store.GetSandboxToken(t.Context(), auth.SandboxTokenScope(scope))
	require.NoError(t, err)
	require.Nil(t, sandboxToken)
}

func TestDriveToken_KeyringUnavailableFallsBackToPlaintext(t *testing.T) {
	keyring.MockInitWithError(errors.New("no keyring"))
	t.Cleanup(keyring.MockInit)
	dir := t.TempDir()
	store := auth.NewStore(auth.StoreOptions{Dir: dir})
	scope := auth.DriveTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	saved := auth.DriveToken{Token: "tok", ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
	require.NoError(t, store.SetDriveToken(t.Context(), scope, saved))
	// Its own file, never auth.json.
	require.FileExists(t, filepath.Join(dir, "auth.drive.json"))
	require.NoFileExists(t, filepath.Join(dir, "auth.json"))
	token, err := store.GetDriveToken(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, &saved, token)

	require.NoError(t, store.ClearDriveToken(t.Context(), scope))
	token, err = store.GetDriveToken(t.Context(), scope)
	require.NoError(t, err)
	require.Nil(t, token)
}

func TestDriveToken_ClearRemovesKeyringEntry(t *testing.T) {
	keyring.MockInit()
	store := auth.NewStore(auth.StoreOptions{Dir: t.TempDir()})
	scope := auth.DriveTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
	require.NoError(t, store.SetDriveToken(t.Context(), scope, auth.DriveToken{Token: "tok"}))
	require.NoError(t, store.ClearDriveToken(t.Context(), scope))
	token, err := store.GetDriveToken(t.Context(), scope)
	require.NoError(t, err)
	require.Nil(t, token)
}

func TestDriveToken_UnreadableCacheIsAMiss(t *testing.T) {
	keyring.MockInitWithError(errors.New("no keyring"))
	t.Cleanup(keyring.MockInit)
	for _, content := range []string{"not json", "null"} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.drive.json"), []byte(content), 0o600))
		store := auth.NewStore(auth.StoreOptions{Dir: dir})
		scope := auth.DriveTokenScope{ManagementURL: "https://api.example.com", Identity: "profile-a"}
		token, err := store.GetDriveToken(t.Context(), scope)
		require.NoError(t, err, content)
		require.Nil(t, token, content)
		// Nor does failing to cache fail the caller.
		require.NoError(t, store.SetDriveToken(t.Context(), scope, auth.DriveToken{Token: "tok"}), content)
	}
}
