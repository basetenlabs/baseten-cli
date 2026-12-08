package cmd_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	public "github.com/basetenlabs/baseten-cli/cmd"
	internalcmd "github.com/basetenlabs/baseten-cli/internal/cmd"
)

// driveTestRecord is a control plane drive record.
func driveTestRecord(status string) map[string]any {
	return map[string]any{
		"name": "drv", "region": "us-was-1", "status": status,
		"labels": map[string]string{"b": "2", "a": "1"}, "created_at": sandboxTestTime, "created_by": "me",
	}
}

// driveTestTokenAPI returns the mock management API minting tok-1, tok-2, and
// so on, each expiring after expiresIn, and serving one drive whose requests'
// tokens go to getTokens. revokedToken, if set, is rejected as revoked.
func driveTestTokenAPI(h *CommandHarness, expiresIn time.Duration, revokedToken string, getTokens *[]string) *MockManagementAPI {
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
	m.SetRouteFunc("GET", "/v1/drives/instances/drv", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		*getTokens = append(*getTokens, token)
		mu.Unlock()
		if token == revokedToken {
			w.Header().Set("x-blaxel-error-code", "TOKEN_REVOKED")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(driveTestRecord("DEPLOYED"))
	})
	return m
}

func Test_Drive_TokenCachedAcrossInvocations(t *testing.T) {
	h := NewCommandHarness(t)
	var getTokens []string
	m := driveTestTokenAPI(h, time.Hour, "", &getTokens)

	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	h.Require.Len(sandboxTestCalls(m, "POST", "/v1/token"), 1)
	h.Require.Equal([]string{"tok-1", "tok-1"}, getTokens)
}

func Test_Drive_TokenNearExpiryRemints(t *testing.T) {
	h := NewCommandHarness(t)
	var getTokens []string
	// Inside the expiry leeway, so never reused.
	m := driveTestTokenAPI(h, 30*time.Second, "", &getTokens)

	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	h.Require.Len(sandboxTestCalls(m, "POST", "/v1/token"), 2)
	h.Require.Equal([]string{"tok-1", "tok-2"}, getTokens)
}

func Test_Drive_TokenRevokedRemintsAndReplacesCache(t *testing.T) {
	h := NewCommandHarness(t)
	var getTokens []string
	m := driveTestTokenAPI(h, time.Hour, "tok-1", &getTokens)

	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	// The cached replacement serves the next invocation.
	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	h.Require.Len(sandboxTestCalls(m, "POST", "/v1/token"), 2)
	h.Require.Equal([]string{"tok-1", "tok-2", "tok-2"}, getTokens)
}

func Test_Drive_List_FiltersAndTable(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	other := driveTestRecord("DEPLOYED")
	other["name"] = "other"
	m.SetRoute("GET", "/v1/drives/instances", 200, sandboxTestPage("", driveTestRecord("DEPLOYING"), other))

	h.Require.NoError(h.Execute("drive", "list", "--query", "dr", "--status", "deployed", "--status", "failed"))
	query := sandboxTestCalls(m, "GET", "/v1/drives/instances")[0].Query()
	h.Require.Equal("dr", query.Get("q"))
	h.Require.Equal([]string{"DEPLOYED", "FAILED"}, query["status"])
	out := h.Stdout.String()
	h.Require.Regexp(`NAME\s+STATUS\s+REGION\s+CREATED`, out)
	h.Require.Regexp(`drv\s+DEPLOYING\s+us-was-1`, out)
	h.Require.Regexp(`other\s+DEPLOYED\s+us-was-1`, out)
}

func Test_Drive_List_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/drives/instances", 200, sandboxTestPage(""))

	h.Require.NoError(h.Execute("drive", "list"))
	h.Require.Contains(h.Stderr.String(), "No drives found.")

	h.Require.NoError(h.Execute("drive", "list", "--output", "json"))
	var listed map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &listed))
	h.Require.Equal(map[string]any{"items": []any{}}, listed)
}

func Test_Drive_Describe_Text(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/drives/instances/drv", 200, driveTestRecord("DEPLOYED"))

	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Name:         drv\nStatus:       DEPLOYED\nRegion:       us-was-1\n")
	h.Require.Contains(out, "Labels:       a=1, b=2\n")
	h.Require.Contains(out, "Created by:   me\n")
	// Empty fields are left out.
	h.Require.NotContains(out, "Updated")
}

func Test_Drive_Describe_AmbiguousTeam(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []map[string]any{
		{"id": "team-a", "name": "Engineering"}, {"id": "team-b", "name": "Research"},
	}})
	// Drive routes mark the error ambiguous without listing the teams.
	m.SetRouteFunc("GET", "/v1/drives/instances/drv", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !r.URL.Query().Has("team_id") {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "INVALID_REQUEST", "message": "Multiple teams are available. Provide team_id to select a team.", "details": map[string]any{"reason": "AMBIGUOUS_TEAM"}})
			return
		}
		_ = json.NewEncoder(w).Encode(driveTestRecord("DEPLOYED"))
	})

	// Off a terminal, the error says to pass --team without listing teams.
	h.Require.Error(h.Execute("drive", "describe", "--name", "drv", "--output", "json"))
	h.Require.Equal(int(public.ExitValidation), h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "you belong to multiple teams; pass --team")
	h.Require.Equal(400, decodeJSONErrorEnvelope(h).APIStatusCode)
	h.Require.Empty(sandboxTestCalls(m, "GET", "/v1/teams"))

	// On a terminal, the teams are listed for the pick and the call runs again with it.
	h.Context = internalcmd.WithPromptAnswers(h.Context, "2")
	h.Require.NoError(h.Execute("drive", "describe", "--name", "drv"))
	h.Require.Len(sandboxTestCalls(m, "GET", "/v1/teams"), 1)
	var teamIDs []string
	for _, c := range sandboxTestCalls(m, "GET", "/v1/drives/instances/drv") {
		teamIDs = append(teamIDs, c.Query().Get("team_id"))
	}
	h.Require.Equal([]string{"", "", "team-b"}, teamIDs)
	h.Require.Contains(h.Stdout.String(), "Name:         drv\n")
}

func Test_Drive_Create_SendsOnlySetFields(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("POST", "/v1/drives/instances", 201, driveTestRecord("DEPLOYING"))

	h.Require.NoError(h.Execute("drive", "create"))
	h.Require.Equal(map[string]any{}, sandboxTestCalls(m, "POST", "/v1/drives/instances")[0].BodyJSON(t))

	h.Require.NoError(h.Execute("drive", "create", "--name", "drv", "--region", "us-was-1", "--label", "team=cli"))
	h.Require.Equal(map[string]any{
		"name": "drv", "region": "us-was-1", "labels": map[string]any{"team": "cli"},
	}, sandboxTestCalls(m, "POST", "/v1/drives/instances")[1].BodyJSON(t))
}

func Test_Drive_Update_SendsLabels(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("PATCH", "/v1/drives/instances/drv", 200, driveTestRecord("DEPLOYED"))

	h.Require.NoError(h.Execute("drive", "update", "--name", "drv", "--label", "env=dev"))
	// Sent empty, not left out, so the server removes them all.
	h.Require.NoError(h.Execute("drive", "update", "--name", "drv", "--clear-labels"))
	calls := sandboxTestCalls(m, "PATCH", "/v1/drives/instances/drv")
	h.Require.Equal(map[string]any{"labels": map[string]any{"env": "dev"}}, calls[0].BodyJSON(t))
	h.Require.Equal(map[string]any{"labels": map[string]any{}}, calls[1].BodyJSON(t))

	h.Require.ErrorContains(h.Execute("drive", "update", "--name", "drv", "--clear-labels", "--label", "a=1"), "cannot be combined")
	h.Require.Len(sandboxTestCalls(m, "PATCH", "/v1/drives/instances/drv"), 2)
}

func Test_Drive_Delete_ConfirmsAndLogsToStderr(t *testing.T) {
	h := NewCommandHarness(t)
	m := newSandboxTestAPI(h)
	m.SetRoute("DELETE", "/v1/drives/instances/drv", 202, driveTestRecord("DELETING"))

	// The harness stdin is not a terminal, so the prompt refuses.
	h.Require.ErrorContains(h.Execute("drive", "delete", "--name", "drv"), "--yes")
	h.Require.Empty(sandboxTestCalls(m, "DELETE", "/v1/drives/instances/drv"))

	h.Require.NoError(h.Execute("drive", "delete", "--name", "drv", "--yes"))
	h.Require.Empty(h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Deleting drive drv.")
}
