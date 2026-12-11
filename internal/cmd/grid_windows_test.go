package cmd_test

import (
	"os"
	"path/filepath"
	"testing"
)

func Test_Grid_WindowsRejectsShellExpansion(t *testing.T) {
	h, api := fakeGridAPI(t)
	const profile = "grid-%USERNAME%"
	dir := t.TempDir()
	h.Require.NoError(configDirStore(t).SetAPIKeyProfile(t.Context(), profile, api.URL, "test-key", false, nil))
	setup := func(name, profile, dir string) error {
		return h.Execute("grid", "setup", "--harness", name, "--profile", profile, "--config-dir", dir, "--yes")
	}
	h.Require.ErrorContains(setup("claude", profile, dir), "profile name cannot contain")
	h.Require.ErrorContains(setup("claude", "alice", filepath.Join(dir, "bad!dir")), "--config-dir cannot contain")
	t.Setenv("BASETEN_GRID_CLI_WRAPPER", filepath.Join(dir, "%USERNAME%", "baseten.exe"))
	h.Require.ErrorContains(setup("pi", "alice", dir), "Grid helper path cannot contain")
	entries, err := os.ReadDir(dir)
	h.Require.NoError(err)
	h.Require.Empty(entries)
}
