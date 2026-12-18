package cmd_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/internal/cmd"
)

const gridSessionsPath = "/v1/grid/sessions"
const gridSessionPath = gridSessionsPath + "/abc1234"
const gridSessionSandbox = "/v1/sandboxes/instances/review"
const gridSessionLink = "https://p.example/auth/connect/abc123"

func gridSessionAPI(t *testing.T) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h := NewCommandHarness(t)
	api := h.MockManagementAPI()
	api.SetRoute("GET", "/v1/teams", 200, gridTwoTeams)
	record := map[string]any{"id": "abc1234", "name": "review", "team_id": "team-a", "team_name": "Engineering", "status": "RUNNING", "expires_at": sandboxTestTime}
	api.SetRoute("POST", gridSessionsPath, 200, record)
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": []any{record}})
	api.SetRoute("POST", gridSessionPath+"/pair", 200, map[string]any{"pairing_url": gridSessionLink, "expires_in": 300})
	return h, api
}

func Test_Grid_Session_Create_JSON(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "create"), "--yes")
	h.Require.Nil(api.FindCall("POST", gridSessionsPath))
	h.Require.NoError(h.Execute("grid", "session", "create", "--team", "Engineering", "--name", "review", "--yes",
		"--github-repo", "owner/a", "--github-repo", "owner/b", "--mcp-url", "https://example.com/mcp", "-o", "json"))
	h.Require.JSONEq(`{"team_id":"team-a","name":"review","github_repos":["owner/a","owner/b"],"mcp_url":"https://example.com/mcp"}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.JSONEq(`{"id":"abc1234","team_id":"team-a","team_name":"Engineering","name":"review","status":"RUNNING","expires_at":"2026-09-30T22:00:00Z"}`, h.Stdout.String())
	h.Require.Nil(api.FindCall("POST", gridSessionPath+"/pair"))
	h.Require.Empty(h.OpenedURLs)
}

func Test_Grid_Session_Create_GitHub(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Context = cmd.WithPromptAnswers(cmd.WithTerminalWidth(h.Context, 100))
	h.Context = cmd.WithSleep(h.Context, func(context.Context, time.Duration) error { return nil })
	session := map[string]any{"id": "abc1234", "name": "review", "team_id": "team-a", "status": "STARTING"}
	api.SetRoute("POST", gridSessionsPath, 200, session)
	api.SetRouteFunc("GET", gridSessionPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if countCalls(api, "GET", gridSessionPath) <= 2 {
			session["github_device_code"] = "ABCD-1234"
		} else {
			session["status"] = "RUNNING"
			delete(session, "github_device_code")
		}
		_ = json.NewEncoder(w).Encode(session)
	})
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--github-repo", "owner/a"))
	h.Require.Equal(1, strings.Count(h.Stderr.String(), "ABCD-1234"))
	h.Require.NotContains(h.Stdout.String(), "ABCD-1234")
	h.Require.Contains(h.Stdout.String(), "grid session connect --name review --team team-a")
	h.Require.Contains(h.Stdout.String(), gridSessionLink)
}

func Test_Grid_Session_List(t *testing.T) {
	h, _ := gridSessionAPI(t)
	h.Require.NoError(h.Execute("grid", "session", "list"))
	h.Require.Contains(h.Stdout.String(), "review")
	h.Require.Contains(h.Stdout.String(), "RUNNING")
}

func Test_Grid_Session_Delete(t *testing.T) {
	h, api := gridSessionAPI(t)
	api.SetRoute("DELETE", gridSessionPath, 200, map[string]string{"id": "abc1234"})
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "re", "--yes"), "exact match")
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "review"), "--yes")
	h.Require.Nil(api.FindCall("DELETE", gridSessionPath))
	h.Require.NoError(h.Execute("grid", "session", "delete", "--name", "review", "--yes", "-o", "json"))
	h.Require.JSONEq(`{"id":"abc1234"}`, h.Stdout.String())
}

func Test_Grid_Session_Pair(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.NoError(h.Execute("grid", "session", "pair", "--name", "review"))
	h.Require.Equal("review", api.FindCall("GET", gridSessionsPath).Query().Get("name"))
	h.Require.Equal(gridSessionLink+"\n", h.Stdout.String())
	h.Require.NotContains(h.Stderr.String(), "abc123")
}

func gridSessionTerminalAPI(t *testing.T) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h, api := gridSessionAPI(t)
	api.SetRoute("POST", "/v1/token", 200, map[string]any{"token": "sandbox-token", "expires_at": time.Now().Add(time.Hour)})
	box := sandboxTestRecord(api, "review", "DEPLOYED")
	box["external_id"] = "grid-session-abc1234"
	api.SetRoute("GET", gridSessionSandbox, 200, box)
	api.SetRoute("POST", "/process", 200, sandboxTestProcess("8", "completed", 0))
	api.SetHandlerFallback(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/filesystem//dev/shm/pair-") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"content":"{\"code\":\"login-code\",\"expires_in\":300}"}`)
	})
	api.SetRoute("GET", "/port/4096/auth/connect/login-code", 200, map[string]string{"token": "test-session-secret"})
	h.Context = cmd.WithPromptAnswers(cmd.WithTerminalWidth(h.Context, 100))
	return h, api
}

type gridSessionTUIExecer struct {
	fakeHarnessExecer
	h *CommandHarness
}

func (e gridSessionTUIExecer) Exec(child *exec.Cmd) error {
	h := e.h
	h.Require.Equal("--server", child.Args[1])
	h.Require.Regexp(`^http://127\.0\.0\.1:[0-9]+$`, child.Args[2])
	env := strings.Join(child.Env, "\n")
	h.Require.NotContains(env, "test-session-secret")
	h.Require.NotContains(env, "BASETEN_API_KEY")
	var password string
	for _, entry := range child.Env {
		if value, ok := strings.CutPrefix(entry, "OPENCODE_PASSWORD="); ok {
			password = value
		}
	}
	h.Require.NotEmpty(password)
	for _, tc := range []struct {
		path, password string
		status         int
	}{
		{"/api/info", "wrong", 401},
		{"/%2e%2e/process", password, 400},
		{"/api/info", password, 200},
	} {
		req, err := http.NewRequestWithContext(h.Context, "GET", child.Args[2]+tc.path, nil)
		h.Require.NoError(err)
		req.SetBasicAuth("opencode", tc.password)
		resp, err := http.DefaultClient.Do(req)
		h.Require.NoError(err)
		resp.Body.Close()
		h.Require.Equal(tc.status, resp.StatusCode)
	}
	return nil
}

func Test_Grid_Session_Connect(t *testing.T) {
	h, api := gridSessionTerminalAPI(t)
	h.Context = cmd.WithExecer(h.Context, gridSessionTUIExecer{h: h})
	api.SetRouteFunc("GET", "/port/4096/api/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sandbox-token" || r.Header.Get("Cookie") != "opencode_session=test-session-secret" {
			t.Error("missing sandbox or OpenCode credentials")
		}
	})
	h.Require.NoError(h.Execute("grid", "session", "connect", "--name", "review"))
	h.Require.Nil(api.FindCall("POST", gridSessionPath+"/pair"))

	api.SetRoute("GET", gridSessionSandbox, 200, sandboxTestRecord(api, "review", "DEPLOYED"))
	h.Require.ErrorContains(h.Execute("grid", "session", "connect", "--name", "review"), "does not match")
	h.Require.Equal(1, countCalls(api, "POST", "/process"))
}

const gridSessionMCPURL = "https://example.com/mcp"
const gridSessionMCPPath = "/port/4096/api/integration/remote/connect/oauth"

func gridSessionMCPAPI(t *testing.T, login string) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h, api := gridSessionTerminalAPI(t)
	api.SetRouteFunc("GET", "/port/4096/api/mcp", func(w http.ResponseWriter, r *http.Request) {
		status := "needs_auth"
		if api.FindCall("POST", gridSessionMCPPath+"/attempt/complete") != nil {
			status = "connected"
		}
		fmt.Fprintf(w, `{"data":[{"name":"remote","integrationID":"remote","status":{"status":%q}}]}`, status)
	})
	api.SetRoute("GET", "/port/4096/api/integration/remote", 200, map[string]any{"data": map[string]any{"methods": []any{map[string]string{"type": "oauth", "id": "browser"}}}})
	api.SetRoute("POST", gridSessionMCPPath, 200, map[string]any{"data": map[string]any{"url": login, "attemptID": "attempt", "paste": true}})
	api.SetRouteFunc("POST", gridSessionMCPPath+"/attempt/complete", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	api.SetRouteFunc("DELETE", gridSessionMCPPath+"/attempt", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return h, api
}

func Test_Grid_Session_Create_MCP(t *testing.T) {
	// OpenCode chooses the loopback port before the CLI listens on it.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	callback := "http://" + listener.Addr().String() + "/callback"
	login := "https://example.com/authorize?code_challenge_method=S256&code_challenge=challenge&state=pending&redirect_uri=" + url.QueryEscape(callback)
	h, api := gridSessionMCPAPI(t, login)
	redirect := callback + "?code=one-use&state=pending"
	h.OpenURL = func(raw string) error {
		h.Require.Equal(login, raw)
		client := http.Client{Timeout: 5 * time.Second}
		for _, state := range []string{"wrong", "pending"} {
			resp, err := client.Get(callback + "?code=one-use&state=" + state)
			h.Require.NoError(err)
			resp.Body.Close()
			if state == "wrong" {
				h.Require.Equal(404, resp.StatusCode)
			}
		}
		return nil
	}
	h.Require.NoError(listener.Close())
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--mcp-url", gridSessionMCPURL))
	h.Require.Equal(redirect, api.FindCall("POST", gridSessionMCPPath+"/attempt/complete").BodyJSON(t)["code"])
	h.Require.Contains(h.Stderr.String(), "MCP connected")
	h.Require.NotContains(h.Stdout.String()+h.Stderr.String(), "one-use")
}

func Test_Grid_Session_Create_UntrustedLogin(t *testing.T) {
	h, api := gridSessionMCPAPI(t, "https://other.example/authorize?code_challenge_method=S256&code_challenge=challenge&state=pending&redirect_uri=http://localhost:1234/callback")
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--mcp-url", gridSessionMCPURL))
	h.Require.Empty(h.OpenedURLs)
	h.Require.Contains(h.Stderr.String(), "MCP setup failed")
	h.Require.Contains(h.Stdout.String(), gridSessionLink)
	h.Require.Equal(1, countCalls(api, "POST", gridSessionsPath))
}
