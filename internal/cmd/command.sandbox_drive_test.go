package cmd_test

import (
	"encoding/json"
	"testing"
)

func Test_Sandbox_Drive_Mount_SendsOptions(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/drives/mount", 200, map[string]any{
		"success": true, "driveName": "drv", "drivePath": "/data", "mountPath": "/mnt/data", "readOnly": true,
	})

	h.Require.NoError(h.Execute("sandbox", "drive", "mount", "--name", "sbx-1", "--drive-name", "drv",
		"--mount-path", "/mnt/data", "--drive-path", "/data", "--read-only"))
	h.Require.Equal(map[string]any{
		"driveName": "drv", "mountPath": "/mnt/data", "drivePath": "/data", "readOnly": true,
	}, sandboxTestCalls(m, "POST", "/drives/mount")[0].BodyJSON(t))
	h.Require.Equal("Drive:        drv\nDrive path:   /data\nMount path:   /mnt/data\nRead only:    true\n", h.Stdout.String())

	// Unset options are left out.
	h.Require.NoError(h.Execute("sandbox", "drive", "mount", "--name", "sbx-1", "--drive-name", "drv", "--mount-path", "/mnt/data"))
	h.Require.Equal(map[string]any{"driveName": "drv", "mountPath": "/mnt/data"},
		sandboxTestCalls(m, "POST", "/drives/mount")[1].BodyJSON(t))
}

func Test_Sandbox_Drive_Mount_Failure(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/drives/mount", 200, map[string]any{"success": false, "message": "already mounted"})

	h.Require.ErrorContains(h.Execute("sandbox", "drive", "mount", "--name", "sbx-1", "--drive-name", "drv",
		"--mount-path", "/mnt/data"), "already mounted")
}

func Test_Sandbox_Drive_List_TableAndJSON(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("GET", "/drives/mount", 200, map[string]any{"mounts": []any{
		map[string]any{"driveName": "drv", "drivePath": "/", "mountPath": "/mnt/data", "readOnly": false},
	}})

	h.Require.NoError(h.Execute("sandbox", "drive", "list", "--name", "sbx-1"))
	out := h.Stdout.String()
	h.Require.Regexp(`DRIVE\s+DRIVE PATH\s+MOUNT PATH\s+READ ONLY`, out)
	h.Require.Regexp(`drv\s+/\s+/mnt/data\s+false`, out)

	h.Require.NoError(h.Execute("sandbox", "drive", "list", "--name", "sbx-1", "--output", "json"))
	var listed map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &listed))
	h.Require.Equal(map[string]any{"items": []any{
		map[string]any{"driveName": "drv", "drivePath": "/", "mountPath": "/mnt/data", "readOnly": false},
	}}, listed)
}

func Test_Sandbox_Drive_List_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("GET", "/drives/mount", 200, map[string]any{})

	h.Require.NoError(h.Execute("sandbox", "drive", "list", "--name", "sbx-1"))
	h.Require.Contains(h.Stderr.String(), "No drives mounted.")

	h.Require.NoError(h.Execute("sandbox", "drive", "list", "--name", "sbx-1", "--output", "json"))
	var listed map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &listed))
	h.Require.Equal(map[string]any{"items": []any{}}, listed)
}

func Test_Sandbox_Drive_Unmount_LogsToStderr(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("DELETE", "/drives/mount//mnt/data", 200, map[string]any{"success": true, "mountPath": "/mnt/data"})

	h.Require.NoError(h.Execute("sandbox", "drive", "unmount", "--name", "sbx-1", "--mount-path", "/mnt/data"))
	h.Require.Len(sandboxTestCalls(m, "DELETE", "/drives/mount//mnt/data"), 1)
	h.Require.Empty(h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Unmounted the drive at /mnt/data.")
}
