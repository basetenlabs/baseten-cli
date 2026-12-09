package cmd_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
)

// sandboxTestTime is what every fixture record uses, so output assertions
// never compute a timestamp.
var sandboxTestTime = time.Date(2026, 9, 30, 22, 0, 0, 0, time.UTC)

// newSandboxTestAPI returns the mock management API with the token exchange
// served. The mock also serves a sandbox's own API for records from
// sandboxTestRecord, whose URL is the mock's.
func newSandboxTestAPI(h *CommandHarness) *MockManagementAPI {
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/token", 200, map[string]any{
		"token":      "tok-1",
		"expires_at": sandboxTestTime.Add(time.Hour).Format(time.RFC3339),
	})
	return m
}

// sandboxTestAmbiguousTeamRoute serves body with status for requests with a
// team_id, and otherwise the ambiguous-team error sandbox and drive routes
// send, which does not list the teams. Teams team-a and team-b, in that
// order, are served for the picker.
func sandboxTestAmbiguousTeamRoute(m *MockManagementAPI, method, path string, status int, body any) {
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []map[string]any{
		{"id": "team-a", "name": "Engineering"}, {"id": "team-b", "name": "Research"},
	}})
	m.SetRouteFunc(method, path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !r.URL.Query().Has("team_id") {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "INVALID_REQUEST", "message": "Multiple teams are available. Provide team_id to select a team.",
				"details": map[string]any{"reason": "AMBIGUOUS_TEAM"},
			})
			return
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	})
}

// sandboxTestTeamIDs returns the team_id of each call to method and path, in
// order, empty for calls without one.
func sandboxTestTeamIDs(m *MockManagementAPI, method, path string) []string {
	var teamIDs []string
	for _, c := range sandboxTestCalls(m, method, path) {
		teamIDs = append(teamIDs, c.Query().Get("team_id"))
	}
	return teamIDs
}

// sandboxTestRecord is a control plane sandbox record, with its URL pointed at
// the mock so its own API is served there too.
func sandboxTestRecord(m *MockManagementAPI, name, status string) map[string]any {
	return map[string]any{
		"name": name, "status": status, "url": m.URL,
		"image": "baseten/base-image:latest", "memory": 4096, "cpu": 2, "region": "us-was-1",
		"labels":     map[string]string{"b": "2", "a": "1"},
		"envs":       []any{map[string]any{"name": "TOKEN", "value": "****", "secret": true}},
		"created_at": sandboxTestTime,
	}
}

// sandboxTestProcess is a sandbox API process record.
func sandboxTestProcess(pid, status string, exitCode int) map[string]any {
	return map[string]any{
		"pid": pid, "name": "proc-" + pid, "command": "echo hi", "status": status,
		"exitCode": exitCode, "stdout": "hi\n", "stderr": "", "logs": "hi\n", "workingDir": "/",
		"startedAt": "2026-09-30T22:00:01Z", "completedAt": "2026-09-30T22:00:02Z",
	}
}

// sandboxTestCalls returns the recorded calls to method and path.
func sandboxTestCalls(m *MockManagementAPI, method, path string) []MockAPICall {
	var calls []MockAPICall
	for _, call := range m.Calls() {
		if call.Method == method && call.Path == path {
			calls = append(calls, call)
		}
	}
	return calls
}

// sandboxTestPage is one page of a sandbox API listing.
func sandboxTestPage(cursor string, items ...any) map[string]any {
	pagination := map[string]any{"has_more": cursor != ""}
	if cursor != "" {
		pagination["cursor"] = cursor
	}
	return map[string]any{"items": items, "pagination": pagination}
}

// sandboxTestTokenAPI returns the mock management API minting tok-1, tok-2,
// and so on, each expiring after expiresIn, and serving an empty sandbox list
// whose requests' tokens go to listTokens. revokedToken, if set, is rejected
// as revoked.
func sandboxTestTokenAPI(h *CommandHarness, expiresIn time.Duration, revokedToken string, listTokens *[]string) *MockManagementAPI {
	m := h.MockManagementAPI()
	var mu sync.Mutex
	mints := 0
	m.SetRouteFunc("POST", "/v1/token", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		mints++
		token := fmt.Sprintf("tok-%d", mints)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": time.Now().Add(expiresIn).Format(time.RFC3339)})
	})
	m.SetRouteFunc("GET", "/v1/sandboxes/instances", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		*listTokens = append(*listTokens, token)
		mu.Unlock()
		if token == revokedToken {
			w.Header().Set("x-blaxel-error-code", "TOKEN_REVOKED")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sandboxTestPage(""))
	})
	return m
}

func Test_Sandbox_TokenCachedAcrossInvocations(t *testing.T) {
	h := NewCommandHarness(t)
	var listTokens []string
	m := sandboxTestTokenAPI(h, time.Hour, "", &listTokens)

	h.Require.NoError(h.Execute("sandbox", "list"))
	h.Require.NoError(h.Execute("sandbox", "list"))
	h.Require.Len(sandboxTestCalls(m, "POST", "/v1/token"), 1)
	h.Require.Equal([]string{"tok-1", "tok-1"}, listTokens)
}

func Test_Sandbox_TokenNearExpiryRemints(t *testing.T) {
	h := NewCommandHarness(t)
	var listTokens []string
	// Inside the expiry leeway, so never reused.
	m := sandboxTestTokenAPI(h, 30*time.Second, "", &listTokens)

	h.Require.NoError(h.Execute("sandbox", "list"))
	h.Require.NoError(h.Execute("sandbox", "list"))
	h.Require.Len(sandboxTestCalls(m, "POST", "/v1/token"), 2)
	h.Require.Equal([]string{"tok-1", "tok-2"}, listTokens)
}

func Test_Sandbox_TokenRevokedRemintsAndReplacesCache(t *testing.T) {
	h := NewCommandHarness(t)
	var listTokens []string
	m := sandboxTestTokenAPI(h, time.Hour, "tok-1", &listTokens)

	h.Require.NoError(h.Execute("sandbox", "list"))
	// The cached replacement serves the next invocation.
	h.Require.NoError(h.Execute("sandbox", "list"))
	h.Require.Len(sandboxTestCalls(m, "POST", "/v1/token"), 2)
	h.Require.Equal([]string{"tok-1", "tok-2", "tok-2"}, listTokens)
}

func Test_Sandbox_List_WorkloadIdentityTokenNotCachedAcrossInvocations(t *testing.T) {
	h := NewCommandHarness(t)
	setWorkloadIdentityEnv(t)
	var listTokens []string
	m := sandboxTestTokenAPI(h, time.Hour, "", &listTokens)
	serveTokenExchange(h, false)
	session, err := auth.ResolveSession("", "")
	h.Require.NoError(err)
	scope := auth.SandboxTokenScope{ManagementURL: m.URL, Identity: session.CacheIdentity()}
	seeded := auth.SandboxToken{Token: "tok-seeded", ExpiresAt: time.Now().Add(time.Hour)}
	h.Require.NoError(configDirStore(t).SetSandboxToken(t.Context(), scope, seeded))

	h.Require.NoError(h.Execute("sandbox", "list"))
	h.Require.NoError(h.Execute("sandbox", "list"))
	h.Require.Len(sandboxTestCalls(m, "POST", "/v1/token"), 2)
	h.Require.Equal([]string{"tok-1", "tok-2"}, listTokens)
	stored, err := configDirStore(t).GetSandboxToken(t.Context(), scope)
	h.Require.NoError(err)
	h.Require.Equal("tok-seeded", stored.Token)
}

func Test_Sandbox_List_FollowsPages(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRouteFunc("GET", "/v1/sandboxes/instances", func(w http.ResponseWriter, r *http.Request) {
		page := sandboxTestPage("c1", sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
		if r.URL.Query().Get("cursor") == "c1" {
			page = sandboxTestPage("", sandboxTestRecord(m, "sbx-2", "DEPLOYING"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	})

	h.Require.NoError(h.Execute("sandbox", "list", "--limit", "0"))
	calls := sandboxTestCalls(m, "GET", "/v1/sandboxes/instances")
	h.Require.Len(calls, 2)
	h.Require.Equal("100", calls[0].Query().Get("limit"))
	h.Require.Empty(calls[0].Query().Get("team_id"))
	h.Require.Equal("c1", calls[1].Query().Get("cursor"))
	h.Require.Contains(h.Stdout.String(), "sbx-1")
	h.Require.Contains(h.Stdout.String(), "sbx-2")
	h.Require.Contains(h.Stdout.String(), "DEPLOYING")

	h.Require.NoError(h.Execute("sandbox", "list", "--limit", "0", "--output", "json"))
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &listed))
	h.Require.Len(listed.Items, 2)
	// The API's own record.
	h.Require.Equal(m.URL, listed.Items[0]["url"])
}

func Test_Sandbox_List_Limit(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances", 200, sandboxTestPage("c1", sandboxTestRecord(m, "sbx-1", "DEPLOYED")))

	h.Require.NoError(h.Execute("sandbox", "list", "--limit", "1"))
	calls := sandboxTestCalls(m, "GET", "/v1/sandboxes/instances")
	h.Require.Len(calls, 1)
	h.Require.Equal("1", calls[0].Query().Get("limit"))
	h.Require.Contains(h.Stderr.String(), "Reached the --limit of 1")
}

func Test_Sandbox_List_RepeatedCursorFails(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances", 200, sandboxTestPage("same", sandboxTestRecord(m, "sbx-1", "DEPLOYED")))

	h.Require.ErrorContains(h.Execute("sandbox", "list", "--limit", "0"), "cursor")
}

func Test_Sandbox_List_StatusAndTeam(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []any{map[string]any{"id": "team-9", "name": "nine"}}})
	m.SetRoute("GET", "/v1/sandboxes/instances", 200, sandboxTestPage(""))

	h.Require.NoError(h.Execute("sandbox", "list", "--team", "nine", "--status", "deployed", "--status", "failed"))
	calls := sandboxTestCalls(m, "GET", "/v1/sandboxes/instances")
	h.Require.Len(calls, 1)
	h.Require.Equal("team-9", calls[0].Query().Get("team_id"))
	h.Require.Equal([]string{"DEPLOYED", "FAILED"}, calls[0].Query()["status"])
	h.Require.Contains(h.Stderr.String(), "No sandboxes found.")
}

func Test_Sandbox_List_ExternalID(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances", 200, sandboxTestPage("", sandboxTestRecord(m, "sbx-1", "DEPLOYED")))

	h.Require.NoError(h.Execute("sandbox", "list", "--external-id", "job-42"))
	calls := sandboxTestCalls(m, "GET", "/v1/sandboxes/instances")
	h.Require.Len(calls, 1)
	h.Require.Equal("job-42", calls[0].Query().Get("external_id"))
	h.Require.Contains(h.Stdout.String(), "sbx-1")

	h.Require.ErrorContains(h.Execute("sandbox", "list", "--external-id", "job-42", "--status", "deployed"), "cannot be combined")
	h.Require.Equal(int(cmd.ExitUsage), h.ExitCode)
	h.Require.Len(sandboxTestCalls(m, "GET", "/v1/sandboxes/instances"), 1)
}

func Test_Sandbox_Create_SendsOnlySetFields(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("POST", "/v1/sandboxes/instances", 201, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))

	h.Require.NoError(h.Execute("sandbox", "create"))
	h.Require.Equal(map[string]any{}, sandboxTestCalls(m, "POST", "/v1/sandboxes/instances")[0].BodyJSON(t))

	h.Require.NoError(h.Execute("sandbox", "create", "--name", "sbx-1", "--if-not-exists",
		"--region", "us-was-1", "--memory", "8192", "--cpu", "4", "--image", "img:latest",
		"--env", "TOKEN=s3cret", "--plain-env", "WORKERS=4", "--label", "team=cli",
		"--idle-ttl", "30m", "--max-age", "2d", "--expires-at", "2026-11-01T12:00:00Z",
		"--terminated-retention", "1h", "--external-id", "job-42"))
	body := sandboxTestCalls(m, "POST", "/v1/sandboxes/instances")[1].BodyJSON(t)
	h.Require.Equal(map[string]any{
		"name": "sbx-1", "create_if_not_exists": true, "region": "us-was-1", "memory": float64(8192),
		"cpu": float64(4), "image": "img:latest", "labels": map[string]any{"team": "cli"}, "external_id": "job-42",
		// --env leaves secret to the server's default.
		"envs": []any{
			map[string]any{"name": "TOKEN", "value": "s3cret"},
			map[string]any{"name": "WORKERS", "value": "4", "secret": false},
		},
		"lifecycle": map[string]any{
			"expiration_policies": []any{
				map[string]any{"type": "TTL_IDLE", "value": "30m0s", "action": "DELETE"},
				map[string]any{"type": "TTL_MAX_AGE", "value": "48h0m0s", "action": "DELETE"},
				map[string]any{"type": "DATE", "value": "2026-11-01T12:00:00Z", "action": "DELETE"},
			},
			"terminated_retention": "1h0m0s",
		},
	}, body)
	h.Require.Contains(h.Stdout.String(), "Name:         sbx-1")
	h.Require.Contains(h.Stdout.String(), "Labels:       a=1, b=2")

	// A passed 0 is sent for the server to reject, not dropped as unset.
	h.Require.NoError(h.Execute("sandbox", "create", "--memory", "0", "--cpu", "0"))
	h.Require.Equal(map[string]any{"memory": float64(0), "cpu": float64(0)},
		sandboxTestCalls(m, "POST", "/v1/sandboxes/instances")[2].BodyJSON(t))
}

func Test_Sandbox_Create_FilesystemMaxMemoryUsage(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	record := sandboxTestRecord(m, "sbx-1", "DEPLOYED")
	record["filesystem"] = map[string]any{"max_memory_usage": "80%"}
	m.SetRoute("POST", "/v1/sandboxes/instances", 201, record)

	h.Require.NoError(h.Execute("sandbox", "create", "--filesystem-max-memory-usage", "80%"))
	h.Require.Equal(map[string]any{"filesystem": map[string]any{"max_memory_usage": "80%"}},
		sandboxTestCalls(m, "POST", "/v1/sandboxes/instances")[0].BodyJSON(t))
	h.Require.Contains(h.Stdout.String(), "FS mem usage: 80%")

	// A bare integer is sent as a number of Mi.
	record["filesystem"] = map[string]any{"max_memory_usage": 2048}
	m.SetRoute("POST", "/v1/sandboxes/instances", 201, record)
	h.Require.NoError(h.Execute("sandbox", "create", "--filesystem-max-memory-usage", "2048"))
	h.Require.Equal(map[string]any{"filesystem": map[string]any{"max_memory_usage": float64(2048)}},
		sandboxTestCalls(m, "POST", "/v1/sandboxes/instances")[1].BodyJSON(t))
	h.Require.Contains(h.Stdout.String(), "FS mem usage: 2048Mi")
}

func Test_Sandbox_Create_Volume(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	record := sandboxTestRecord(m, "sbx-1", "DEPLOYED")
	record["volumes"] = []any{map[string]any{"name": "data", "mount_path": "/mnt/a:b", "read_only": true}}
	m.SetRoute("POST", "/v1/sandboxes/instances", 201, record)

	// Only the first colon ends the name, and a trailing :ro is read-only.
	h.Require.NoError(h.Execute("sandbox", "create", "--volume", "data:/mnt/a:b:ro", "--volume", "other:/other"))
	h.Require.Equal(map[string]any{"volumes": []any{
		map[string]any{"name": "data", "mount_path": "/mnt/a:b", "read_only": true},
		map[string]any{"name": "other", "mount_path": "/other"},
	}}, sandboxTestCalls(m, "POST", "/v1/sandboxes/instances")[0].BodyJSON(t))
	h.Require.Contains(h.Stdout.String(), "Volume:       data at /mnt/a:b (read-only)\n")
}

func Test_Sandbox_Create_RejectsMalformedVolume(t *testing.T) {
	for _, value := range []string{"data", ":/data", "data:", "data::ro"} {
		h := NewCommandHarness(t)
		h.Require.ErrorContains(h.Execute("sandbox", "create", "--volume", value), "NAME:MOUNT_PATH", value)
	}
}

func Test_Sandbox_Create_RejectsMalformedKeyValues(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.ErrorContains(h.Execute("sandbox", "create", "--env", "NOEQUALS"), "KEY=VALUE")
	h.Require.ErrorContains(h.Execute("sandbox", "create", "--label", "=value"), "KEY=VALUE")
	h.Require.ErrorContains(h.Execute("sandbox", "create", "--env", "A=1", "--plain-env", "A=2"), "both")
}

func Test_Sandbox_Describe_Text(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	record := sandboxTestRecord(m, "sbx-1", "DEPLOYED")
	record["lifecycle"] = map[string]any{"expiration_policies": []any{
		map[string]any{"type": "TTL_IDLE", "value": "30m", "action": "DELETE"},
		map[string]any{"type": "TTL_MAX_AGE", "value": "2d", "action": "DELETE"},
		map[string]any{"type": "DATE", "value": "2026-11-01T12:00:00Z", "action": "DELETE"},
		map[string]any{"type": "SOMETHING_NEW", "action": "DELETE"},
	}}
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, record)

	h.Require.NoError(h.Execute("sandbox", "describe", "--name", "sbx-1"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Status:       DEPLOYED")
	h.Require.Contains(out, "Memory:       4096 MB\nCPU:          2 vCPU\n")
	h.Require.Contains(out, "Envs:         TOKEN=****")
	h.Require.Contains(out, "Idle TTL:     30m\nMax age:      2d\nExpires at:   2026-11-01T12:00:00Z\n"+
		"Expiry:       SOMETHING_NEW\n")
	// Empty fields are left out.
	h.Require.NotContains(out, "External ID")
}

func Test_Sandbox_Update_SendsOnlySetFields(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("PATCH", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))

	h.Require.NoError(h.Execute("sandbox", "update", "--name", "sbx-1", "--label", "env=dev"))
	// Without --env, environment variables are left alone, not cleared.
	h.Require.Equal(map[string]any{"labels": map[string]any{"env": "dev"}},
		sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1")[0].BodyJSON(t))

	// One lifecycle flag sends only what is set, so the server keeps the rest.
	h.Require.NoError(h.Execute("sandbox", "update", "--name", "sbx-1", "--terminated-retention", "7d"))
	h.Require.Equal(map[string]any{"lifecycle": map[string]any{"terminated_retention": "168h0m0s"}},
		sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1")[1].BodyJSON(t))

	h.Require.NoError(h.Execute("sandbox", "update", "--name", "sbx-1", "--external-id", "job-43"))
	h.Require.Equal(map[string]any{"external_id": "job-43"},
		sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1")[2].BodyJSON(t))
}

func Test_Sandbox_Update_ClearExpiration(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("PATCH", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))

	h.Require.NoError(h.Execute("sandbox", "update", "--name", "sbx-1", "--clear-expiration"))
	h.Require.Equal(map[string]any{"lifecycle": map[string]any{"expiration_policies": []any{}}},
		sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1")[0].BodyJSON(t))

	h.Require.NoError(h.Execute("sandbox", "update", "--name", "sbx-1", "--clear-expiration", "--terminated-retention", "1h"))
	h.Require.Equal(map[string]any{"lifecycle": map[string]any{"expiration_policies": []any{}, "terminated_retention": "1h0m0s"}},
		sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1")[1].BodyJSON(t))

	for _, flag := range []string{"--idle-ttl=1h", "--max-age=1h", "--expires-at=2026-11-01T12:00:00Z", "--idle-ttl=0s", "--max-age=0s"} {
		h.Require.ErrorContains(h.Execute("sandbox", "update", "--name", "sbx-1", "--clear-expiration", flag), "cannot be combined", flag)
		h.Require.Equal(int(cmd.ExitUsage), h.ExitCode)
	}
	h.Require.Len(sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1"), 2)
}

func Test_Sandbox_Update_ClearLabels(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("PATCH", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))

	h.Require.NoError(h.Execute("sandbox", "update", "--name", "sbx-1", "--clear-labels"))
	// Sent empty, not left out, so the server removes them all.
	h.Require.Equal(map[string]any{"labels": map[string]any{}},
		sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1")[0].BodyJSON(t))

	h.Require.ErrorContains(h.Execute("sandbox", "update", "--name", "sbx-1", "--clear-labels", "--label", "a=1"), "cannot be combined")
	h.Require.Len(sandboxTestCalls(m, "PATCH", "/v1/sandboxes/instances/sbx-1"), 1)
}

func Test_Sandbox_Delete_ConfirmsAndLogsToStderr(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("DELETE", "/v1/sandboxes/instances/sbx-1", 202, sandboxTestRecord(m, "sbx-1", "DELETING"))

	// The harness stdin is not a terminal, so the prompt refuses.
	h.Require.ErrorContains(h.Execute("sandbox", "delete", "--name", "sbx-1"), "--yes")
	h.Require.Empty(sandboxTestCalls(m, "DELETE", "/v1/sandboxes/instances/sbx-1"))

	h.Require.NoError(h.Execute("sandbox", "delete", "--name", "sbx-1", "--yes"))
	h.Require.Empty(h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Deleting sandbox sbx-1.")
}

func Test_Sandbox_Exec_StreamsAndPassesExitCode(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
	m.SetRouteFunc("GET", "/process/9/logs/stream", func(w http.ResponseWriter, r *http.Request) {
		h.Require.Equal("application/x-ndjson", r.Header.Get("Accept"))
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"keepalive"}`+"\n"+
			`{"type":"stdout","data":"hello "}`+"\n"+
			`{"type":"stderr","data":"oops\n"}`+"\n"+
			`{"type":"stdout","data":"world\n"}`+"\n")
	})
	m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "completed", 7))

	err := h.Execute("sandbox", "exec", "--name", "sbx-1", "--working-dir", "/app", "--env", "A=1", "--timeout", "90s",
		"--process-name", "job", "--", "make", "test")
	h.Require.ErrorContains(err, "code 7")
	h.Require.Equal(7, h.ExitCode)
	h.Require.Equal("hello world\n", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "oops\n")
	body := sandboxTestCalls(m, "POST", "/process")[0].BodyJSON(t)
	h.Require.Equal("make test", body["command"])
	h.Require.Equal("/app", body["workingDir"])
	h.Require.Equal("job", body["name"])
	h.Require.Equal(float64(90), body["timeout"])
	h.Require.Equal(map[string]any{"A": "1"}, body["env"])
	h.Require.NotContains(body, "stdin")
}

func Test_Sandbox_Exec_OutputIsByteExact(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
	stdout := make([]byte, 256)
	for i := range stdout {
		stdout[i] = byte(i)
	}
	stderr := []byte("caf\xc3")
	m.SetRouteFunc("GET", "/process/9/logs/stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, record := range []map[string]string{
			{"type": "stdout", "data": base64.StdEncoding.EncodeToString(stdout[:200]), "encoding": "base64"},
			{"type": "stderr", "data": base64.StdEncoding.EncodeToString(stderr), "encoding": "base64"},
			{"type": "stdout", "data": base64.StdEncoding.EncodeToString(stdout[200:]), "encoding": "base64"},
		} {
			h.Require.NoError(json.NewEncoder(w).Encode(record))
		}
	})
	m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "completed", 0))

	h.Require.NoError(h.Execute("sandbox", "exec", "--name", "sbx-1", "--", "cat", "data.bin"))
	h.Require.Equal(stdout, h.Stdout.Bytes())
	h.Require.Equal(stderr, h.Stderr.Bytes())
}

func Test_Sandbox_Exec_ReportsTruncatedAndFailedStreams(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
	m.SetRouteFunc("GET", "/process/9/logs/stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"stdout","data":"a"}`+"\n"+
			`{"type":"truncated","data":"Output is incomplete"}`+"\n"+
			`{"type":"error","data":"log collector stopped"}`+"\n")
	})

	err := h.Execute("sandbox", "exec", "--name", "sbx-1", "--", "yes")
	h.Require.ErrorContains(err, "log collector stopped")
	h.Require.Equal("a", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "[Output is incomplete]")
	h.Require.Empty(sandboxTestCalls(m, "GET", "/process/9"))
}

func Test_Sandbox_Exec_FailsWhenOutputIsIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exitCode int
		wantErr  string
	}{
		{"command succeeded", 0, "output is incomplete"},
		{"command failed", 4, "code 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewCommandHarness(t)
			m := newSandboxTestAPI(h)
			m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
			m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
			m.SetRouteFunc("GET", "/process/9/logs/stream", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = io.WriteString(w, `{"type":"stdout","data":"a"}`+"\n"+
					`{"type":"truncated","data":"Output is incomplete"}`+"\n"+
					`{"type":"stdout","data":"z"}`+"\n")
			})
			m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "completed", tc.exitCode))

			err := h.Execute("sandbox", "exec", "--name", "sbx-1", "--", "cat", "data.bin")
			h.Require.ErrorContains(err, tc.wantErr)
			h.Require.NotEqual(0, h.ExitCode)
			h.Require.Equal("az", h.Stdout.String())
			h.Require.Contains(h.Stderr.String(), "[Output is incomplete]")
		})
	}
}

func Test_Sandbox_Exec_FallsBackToTextLogsOnOlderSandboxes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ndjson func(http.ResponseWriter)
	}{
		{"conflict", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"structured history unavailable"}`)
		}},
		{"plain text", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, "stdout:ignored\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewCommandHarness(t)
			m := newSandboxTestAPI(h)
			m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
			m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
			m.SetRouteFunc("GET", "/process/9/logs/stream", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Accept") == "application/x-ndjson" {
					tc.ndjson(w)
					return
				}
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = io.WriteString(w, "stdout:hello\nstderr:oops\n")
			})
			m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "completed", 0))

			h.Require.NoError(h.Execute("sandbox", "exec", "--name", "sbx-1", "--", "echo", "hello"))
			h.Require.Equal("hello\n", h.Stdout.String())
			h.Require.Equal("oops\n", h.Stderr.String())
			h.Require.Len(sandboxTestCalls(m, "GET", "/process/9/logs/stream"), 2)
		})
	}
}

func Test_Sandbox_Exec_JSONPrintsFinalRecord(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "completed", 3))

	err := h.Execute("sandbox", "exec", "--name", "sbx-1", "--output", "json", "--", "false")
	h.Require.Error(err)
	h.Require.Equal(3, h.ExitCode)
	h.Require.Equal(true, sandboxTestCalls(m, "POST", "/process")[0].BodyJSON(t)["waitForCompletion"])
	// The record reports the failure itself, so no error envelope follows it.
	var record map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &record))
	h.Require.Equal(float64(3), record["exitCode"])
	h.Require.Equal("hi\n", record["stdout"])
}

func Test_Sandbox_Exec_QuotesArguments(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "completed", 0))

	h.Require.NoError(h.Execute("sandbox", "exec", "--name", "sbx-1", "-o", "json", "--", "printf", `%s\n`, "it's here", ""))
	h.Require.Equal(`printf '%s\n' 'it'\''s here' ''`, sandboxTestCalls(m, "POST", "/process")[0].BodyJSON(t)["command"])
	// One argument is the whole command line, for the sandbox's shell.
	h.Require.NoError(h.Execute("sandbox", "exec", "--name", "sbx-1", "-o", "json", "--", "echo $HOME | wc -c"))
	h.Require.Equal("echo $HOME | wc -c", sandboxTestCalls(m, "POST", "/process")[1].BodyJSON(t)["command"])
	h.Require.ErrorContains(h.Execute("sandbox", "exec", "--name", "sbx-1"), "a command is required")
}

func Test_Sandbox_Connect_RequiresTerminalBeforeConnecting(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)

	// The harness's stdin and stdout are buffers, not a terminal.
	h.Require.ErrorContains(h.Execute("sandbox", "connect", "--name", "sbx-1"), "interactive terminal")
	h.Require.Equal(int(cmd.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Sandbox_Exec_StdinStartsWritesAndWaits(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
	m.SetRoute("POST", "/process/9/stdin", 200, map[string]any{"message": "ok"})
	// Like wc, the process writes only once its stdin is closed.
	stdinClosed := make(chan struct{})
	m.SetRouteFunc("DELETE", "/process/9/stdin", func(w http.ResponseWriter, _ *http.Request) {
		close(stdinClosed)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"message":"ok"}`)
	})
	m.SetRouteFunc("GET", "/process/9/logs/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		select {
		case <-stdinClosed:
			_, _ = io.WriteString(w, `{"type":"stdout","data":"2 lines\n"}`+"\n")
		case <-r.Context().Done():
		}
	})
	m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "completed", 0))
	h.Stdin.WriteString("a\nb\n")

	h.Require.NoError(h.Execute("sandbox", "exec", "--name", "sbx-1", "--stdin", "--", "wc", "-l"))
	h.Require.Equal(true, sandboxTestCalls(m, "POST", "/process")[0].BodyJSON(t)["stdin"])
	writes := sandboxTestCalls(m, "POST", "/process/9/stdin")
	var written strings.Builder
	for _, write := range writes {
		written.WriteString(write.Body)
	}
	h.Require.Equal("a\nb\n", written.String())
	h.Require.Len(sandboxTestCalls(m, "DELETE", "/process/9/stdin"), 1)
	h.Require.Equal("2 lines\n", h.Stdout.String())
}

func Test_Sandbox_Exec_StdinFailureWhileRunningEndsFollowing(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
	m.SetRoute("POST", "/process/9/stdin", 500, map[string]any{"error": "write failed"})
	// The process waits for the rest of its input, so its output never ends.
	m.SetRouteFunc("GET", "/process/9/logs/stream", func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "running", 0))
	h.Stdin.WriteString("a\n")

	err := h.Execute("sandbox", "exec", "--name", "sbx-1", "--stdin", "--", "wc", "-l")
	h.Require.ErrorContains(err, "writing stdin to sandbox sbx-1")
	h.Require.ErrorContains(err, "write failed")
	// Its stdin is left open, since the input is incomplete.
	h.Require.Empty(sandboxTestCalls(m, "DELETE", "/process/9/stdin"))
}

func Test_Sandbox_Exec_StdinFailureWhileRunningEndsWaiting(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
	m.SetRoute("POST", "/process/9/stdin", 500, map[string]any{"error": "write failed"})
	// The process waits for the rest of its input, so it never ends.
	m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "running", 0))
	h.Stdin.WriteString("a\n")

	err := h.Execute("sandbox", "exec", "--name", "sbx-1", "--stdin", "--output", "json", "--", "wc", "-l")
	h.Require.ErrorContains(err, "writing stdin to sandbox sbx-1")
	h.Require.ErrorContains(err, "write failed")
}

func Test_Sandbox_Exec_StdinFailureAfterExitIsIgnored(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/sandboxes/instances/sbx-1", 200, sandboxTestRecord(m, "sbx-1", "DEPLOYED"))
	m.SetRoute("POST", "/process", 200, sandboxTestProcess("9", "running", 0))
	// Like head, the process exits without reading all of its input.
	m.SetRoute("POST", "/process/9/stdin", 409, map[string]any{"error": "process is not running"})
	m.SetRouteFunc("GET", "/process/9/logs/stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"stdout","data":"first\n"}`+"\n")
	})
	m.SetRoute("GET", "/process/9", 200, sandboxTestProcess("9", "completed", 2))
	h.Stdin.WriteString("a\n")

	err := h.Execute("sandbox", "exec", "--name", "sbx-1", "--stdin", "--", "head", "-c", "1")
	// The process's own exit code, not the copy's failure.
	h.Require.ErrorContains(err, "code 2")
	h.Require.NotContains(err.Error(), "writing stdin")
	h.Require.Equal(2, h.ExitCode)
	h.Require.Equal("first\n", h.Stdout.String())
}
