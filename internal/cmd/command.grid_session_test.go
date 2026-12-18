package cmd_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	public "github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/cmd"
	"github.com/charmbracelet/x/ansi"
	"github.com/skip2/go-qrcode"
)

const gridSessionsPath = "/v1/grid/sessions"
const gridSessionPath = gridSessionsPath + "/abc1234"

func gridSessionAPI(t *testing.T) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h := NewCommandHarness(t)
	api := h.MockManagementAPI()
	api.SetRoute("GET", "/v1/teams", 200, gridTwoTeams)
	record := map[string]any{
		"id": "abc1234", "name": "review", "team_id": "team-a", "team_name": "Engineering",
		"status": "RUNNING", "expires_at": sandboxTestTime,
	}
	api.SetRoute("POST", gridSessionsPath, 200, record)
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": []any{record}})
	api.SetRoute("POST", gridSessionPath+"/pair", 200, map[string]any{"pairing_url": "https://p.example/auth/connect/abc123", "expires_in": 300})
	api.SetRoute("DELETE", gridSessionPath, 200, map[string]string{"id": "abc1234"})
	return h, api
}

func Test_Grid_Session_Create(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "create"), "--yes")
	h.Require.Nil(api.FindCall("POST", gridSessionsPath))
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--team", "Engineering", "--name", "review", "-o", "json"))
	h.Require.JSONEq(`{"team_id":"team-a","name":"review"}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.JSONEq(`{"id":"abc1234","team_id":"team-a","team_name":"Engineering","name":"review","status":"RUNNING","expires_at":"2026-09-30T22:00:00Z"}`, h.Stdout.String())
	h.Require.Nil(api.FindCall("POST", gridSessionPath+"/pair"))
}

func Test_Grid_Session_Create_GeneratedName(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes"))
	h.Require.JSONEq(`{}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.Equal("review\n", h.Stdout.String())
	h.Require.Nil(api.FindCall("GET", "/v1/teams"))
}

func Test_Grid_Session_List(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.NoError(h.Execute("grid", "session", "list"))
	h.Require.Contains(h.Stdout.String(), "review")
	h.Require.Contains(h.Stdout.String(), "RUNNING")
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": nil})
	h.Require.NoError(h.Execute("grid", "session", "list", "-o", "json"))
	h.Require.JSONEq(`{"items":[]}`, h.Stdout.String())
}

func Test_Grid_Session_List_AmbiguousTeam(t *testing.T) {
	h, api := gridSessionAPI(t)
	sandboxTestAmbiguousTeamRoute(api, "GET", gridSessionsPath, 200, map[string]any{"items": []any{}})
	h.Require.ErrorContains(h.Execute("grid", "session", "list"), "pass --team")
	h.Context = cmd.WithPromptAnswers(h.Context, "2")
	h.Require.NoError(h.Execute("grid", "session", "list"))
	h.Require.Equal([]string{"", "", "team-b"}, sandboxTestTeamIDs(api, "GET", gridSessionsPath))
}

func Test_Grid_Session_Delete(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "review", "--team", "team-a"), "--yes")
	h.Require.Nil(api.FindCall("DELETE", gridSessionPath))
	h.Require.NoError(h.Execute("grid", "session", "delete", "--name", "review", "--team", "Engineering", "--yes", "-o", "json"))
	h.Require.JSONEq(`{"id":"abc1234"}`, h.Stdout.String())
	h.Require.Equal(1, countCalls(api, "DELETE", gridSessionPath))
	for _, call := range sandboxTestCalls(api, "GET", gridSessionsPath) {
		h.Require.Equal("review", call.Query().Get("name"))
		h.Require.Equal("team-a", call.Query().Get("team_id"))
	}
}

func Test_Grid_Session_Delete_RequiresExactMatch(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "re", "--yes"), "exact match")
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": []any{}})
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "review", "--yes"), "not found")
	h.Require.Nil(api.FindCall("DELETE", gridSessionPath))
}

func Test_Grid_Session_Create_PrintsConnectCommand(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Context = cmd.WithExecer(cmd.WithPromptAnswers(cmd.WithTerminalWidth(h.Context, 100)), missingHarnessExecer{})
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes"))
	h.Require.Contains(h.Stdout.String(), "grid session connect --name review --team team-a\n")
	h.Require.Contains(h.Stdout.String(), "grid session pair --name review --team team-a\n")
	h.Require.Contains(h.Stdout.String(), "https://p.example/auth/connect/abc123\n")
	h.Require.NotContains(h.Stderr.String(), "abc123")
	h.Require.Equal(1, countCalls(api, "POST", gridSessionPath+"/pair"))
	h.Require.Nil(api.FindCall("GET", gridSessionSandbox))
}

const gridSessionSandbox = "/v1/sandboxes/instances/review"

func gridSessionTerminalAPI(t *testing.T) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h, api := gridSessionAPI(t)
	api.SetRoute("POST", "/v1/token", 200, map[string]any{"token": "sandbox-token", "expires_at": time.Now().Add(time.Hour)})
	box := sandboxTestRecord(api, "review", "DEPLOYED")
	box["external_id"] = "grid-session-abc1234"
	api.SetRoute("GET", gridSessionSandbox, 200, box)
	api.SetRouteFunc("POST", "/process", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Command string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		_, path, ok := strings.Cut(body.Command, "POST /api/pair > ")
		if !ok || !strings.HasPrefix(path, "/dev/shm/") {
			t.Error("unexpected pairing command")
			return
		}
		api.SetRoute("GET", "/filesystem/"+path, 200, map[string]string{"content": `{"code":"login-code","expires_in":300}`})
		api.SetRoute("DELETE", "/filesystem/"+path, 200, map[string]string{"message": "ok"})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sandboxTestProcess("8", "completed", 0))
	})
	api.SetRoute("GET", "/port/4096/auth/connect/login-code", 200, map[string]string{"token": "test-session-secret"})
	h.Context = cmd.WithPromptAnswers(cmd.WithTerminalWidth(h.Context, 100))
	return h, api
}
func Test_Grid_Session_Connect_RequiresTerminal(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Context = cmd.WithExecer(h.Context, fakeHarnessExecer{})
	h.Require.ErrorContains(h.Execute("grid", "session", "connect", "--name", "review"), "terminal")
	h.Require.Nil(api.FindCall("POST", "/process"))
}

type gridSessionTUIExecer struct {
	fakeHarnessExecer
	h *CommandHarness
}

func (e gridSessionTUIExecer) Exec(child *exec.Cmd) error {
	h := e.h
	h.Require.Len(child.Args, 4)
	h.Require.Equal("--continue", child.Args[3])
	h.Require.Equal([]string{"/fake/opencode", "--server"}, child.Args[:2])
	h.Require.Regexp(`^http://127\.0\.0\.1:[0-9]+$`, child.Args[2])
	h.Require.Same(&h.Stdin, child.Stdin)
	h.Require.Same(&h.Stdout, child.Stdout)
	h.Require.Same(&h.Stderr, child.Stderr)
	env := strings.Join(child.Env, "\n")
	for _, secret := range []string{"ambient-secret", "BASETEN_", "sandbox-token", "test-session-secret", "login-code"} {
		h.Require.NotContains(env, secret)
	}
	var token string
	for _, entry := range child.Env {
		if value, ok := strings.CutPrefix(entry, "OPENCODE_PASSWORD="); ok {
			token = value
		}
	}
	h.Require.NotEmpty(token)
	h.Require.NotContains(h.Stderr.String()+h.Stdout.String(), token)

	get := func(path, host, origin, password string, status int) *http.Response {
		req, err := http.NewRequestWithContext(h.Context, http.MethodGet, child.Args[2]+path, nil)
		h.Require.NoError(err)
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.SetBasicAuth("opencode", password)
		req.AddCookie(&http.Cookie{Name: "other", Value: "private"})
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		h.Require.NoError(err)
		h.Require.Equal(status, resp.StatusCode)
		return resp
	}
	get("/api/info", "", "", "wrong", 401).Body.Close()
	get("/api/info", "example.com", "", token, 403).Body.Close()
	get("/api/info", "", "https://example.com", token, 403).Body.Close()
	get("/%2e%2e/%2e%2e/process", "", "", token, 400).Body.Close()
	get("/%252e%252e/process", "", "", token, 400).Body.Close()
	resp := get("/api/info", "", child.Args[2], token, 200)
	h.Require.Empty(resp.Cookies())
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	h.Require.NoError(err)
	h.Require.Equal(http.StatusOK, resp.StatusCode)
	h.Require.JSONEq(`{"version":"2.5.1"}`, string(b))
	return nil
}

func Test_Grid_Session_Connect_TUI(t *testing.T) {
	h, api := gridSessionTerminalAPI(t)
	h.Context = cmd.WithExecer(h.Context, gridSessionTUIExecer{h: h})
	for _, name := range []string{"OPENCODE_PASSWORD", "OPENCODE_SERVER_PASSWORD", "GH_TOKEN"} {
		t.Setenv(name, "ambient-secret")
	}
	api.SetRouteFunc("GET", "/port/4096/auth/connect/login-code", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Authorization") != "Bearer sandbox-token" {
			t.Error("unexpected pairing request")
		}
		fmt.Fprint(w, `{"token":"test-session-secret"}`)
	})
	api.SetRouteFunc("GET", "/port/4096/api/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sandbox-token" || r.Header.Get("Cookie") != "opencode_session=test-session-secret" || r.Header.Get("Origin") != "" {
			t.Error("missing sandbox or OpenCode credentials")
		}
		w.Header().Set("Set-Cookie", "unexpected=cookie")
		fmt.Fprint(w, `{"version":"2.5.1"}`)
	})

	h.Require.NoError(h.Execute("grid", "session", "connect", "--name", "review", "--verbose"))
	h.Require.Equal(1, countCalls(api, "GET", "/port/4096/api/info"))
	h.Require.Nil(api.FindCall("POST", gridSessionSandbox+"/previews"))
	h.Require.Nil(api.FindCall("GET", gridSessionSandbox+"/previews/opencode"))
	h.Require.Nil(api.FindCall("DELETE", gridSessionSandbox))
	for _, secret := range []string{"login-code", "test-session-secret", "sandbox-token"} {
		h.Require.NotContains(h.Stdout.String()+h.Stderr.String(), secret)
	}
}

func Test_Grid_Session_Connect_RejectsReusedSandbox(t *testing.T) {
	h, api := gridSessionTerminalAPI(t)
	h.Context = cmd.WithExecer(h.Context, fakeHarnessExecer{})
	api.SetRoute("GET", gridSessionSandbox, 200, sandboxTestRecord(api, "review", "DEPLOYED"))
	h.Require.ErrorContains(h.Execute("grid", "session", "connect", "--name", "review"), "does not match")
	h.Require.Nil(api.FindCall("POST", "/process"))
}

func Test_Grid_Session_Connect_WaitsForSession(t *testing.T) {
	h, api := gridSessionTerminalAPI(t)
	h.Context = cmd.WithExecer(h.Context, fakeHarnessExecer{})
	record := map[string]any{"id": "abc1234", "name": "review", "team_id": "team-a", "status": "STARTING"}
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": []any{record}})
	api.SetRoute("GET", gridSessionPath, 200, map[string]any{"id": "abc1234", "name": "review", "team_id": "team-a", "status": "FAILED"})
	h.Require.ErrorContains(h.Execute("grid", "session", "connect", "--name", "review"), "FAILED")
	h.Require.Nil(api.FindCall("POST", "/process"))
}

func Test_Grid_Session_Connect_RestoresTabsOnlyForSameSandbox(t *testing.T) {
	h, api := gridSessionTerminalAPI(t)
	connect := func() string {
		fake := newTrussFakeExecer("opencode")
		h.Context = cmd.WithExecer(cmd.WithPromptAnswers(cmd.WithTerminalWidth(h.Context, 100)), fake)
		h.Require.NoError(h.Execute("grid", "session", "connect", "--name", "review"))
		child := fake.only(t)
		for _, entry := range child.Env {
			if state, ok := strings.CutPrefix(entry, "XDG_STATE_HOME="); ok {
				h.Require.Equal(state, child.Dir)
				return state
			}
		}
		t.Fatal("missing OpenCode state directory")
		return ""
	}
	state := connect()
	h.Require.NoError(os.WriteFile(filepath.Join(state, "tabs"), []byte("one two three"), 0o600))
	tabs, err := os.ReadFile(filepath.Join(connect(), "tabs"))
	h.Require.NoError(err)
	h.Require.Equal("one two three", string(tabs))

	replacement := sandboxTestRecord(api, "review", "DEPLOYED")
	replacement["external_id"] = "grid-session-def5678"
	api.SetRoute("GET", gridSessionSandbox, 200, replacement)
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": []map[string]any{{"id": "def5678", "name": "review", "team_id": "team-a", "status": "RUNNING"}}})
	h.Require.NotEqual(state, connect())
}

func Test_Grid_Session_Create_KeepsSessionOnPreviewFailure(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Context = cmd.WithPromptAnswers(cmd.WithTerminalWidth(h.Context, 100))
	api.SetRoute("POST", gridSessionPath+"/pair", 403, map[string]string{"error": "unavailable"})
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes"))
	h.Require.Contains(h.Stdout.String(), "grid session connect --name review")
	h.Require.Contains(h.Stdout.String(), "grid session pair --name review")
	h.Require.Contains(h.Stderr.String(), "Could not create a browser link")
	h.Require.Nil(api.FindCall("DELETE", gridSessionPath))
}

func Test_Grid_Session_Pair_RejectsInvalidLink(t *testing.T) {
	h, api := gridSessionAPI(t)
	api.SetRoute("POST", gridSessionPath+"/pair", 200, map[string]any{"pairing_url": "http://p.example/auth/connect/abc123", "expires_in": 300})
	h.Require.ErrorContains(h.Execute("grid", "session", "pair", "--name", "review"), "invalid pairing link")
	h.Require.NotContains(h.Stdout.String()+h.Stderr.String(), "abc123")
}

func Test_Grid_Session_Pair_MobileQR(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	h, _ := gridSessionAPI(t)
	h.Context = cmd.WithTerminalWidth(h.Context, 224)
	h.Require.NoError(h.Execute("grid", "session", "pair", "--name", "review"))

	want, err := qrcode.New("https://p.example/auth/connect/abc123", qrcode.Low)
	h.Require.NoError(err)
	linkLine, qr, _ := strings.Cut(h.Stdout.String(), "\n")
	h.Require.Equal("https://p.example/auth/connect/abc123", linkLine)
	rows := strings.Split(strings.TrimSuffix(qr, "\n"), "\n")
	bitmap := want.Bitmap()
	h.Require.Len(rows, len(bitmap))
	for y, row := range bitmap {
		line := rows[y]
		var background string
		for x, black := range row {
			if strings.HasPrefix(line, "\x1b[") {
				background, line, _ = strings.Cut(line, "m")
			}
			wantColor := "\x1b[107"
			if black {
				wantColor = "\x1b[40"
			}
			h.Require.Equal(wantColor, background, "module (%d, %d)", x, y)
			h.Require.True(strings.HasPrefix(line, "  "))
			line = line[2:]
		}
		h.Require.Equal(ansi.ResetStyle, line)
	}
	h.Require.NotContains(h.Stderr.String(), "abc123")

	h.Require.NoError(h.Execute("grid", "session", "pair", "--name", "review", "-o", "json"))
	var link public.GridSessionLink
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &link))
	h.Require.Equal("https://p.example/auth/connect/abc123", link.PairingURL)
}

func Test_Grid_Session_Pair_LinkOnly(t *testing.T) {
	for _, tc := range []struct {
		name          string
		width         int
		term, noColor string
	}{
		{"redirected", 0, "xterm", ""},
		{"narrow", 74, "xterm", ""},
		{"no color", 80, "xterm", "1"},
		{"dumb", 80, "dumb", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", tc.noColor)
			t.Setenv("TERM", tc.term)
			h, _ := gridSessionAPI(t)
			if tc.width != 0 {
				h.Context = cmd.WithTerminalWidth(h.Context, tc.width)
			}
			h.Require.NoError(h.Execute("grid", "session", "pair", "--name", "review"))
			h.Require.Equal("https://p.example/auth/connect/abc123\n", h.Stdout.String())
			h.Require.NotContains(h.Stderr.String(), "abc123")
			if tc.name == "narrow" {
				h.Require.Contains(h.Stderr.String(), "at least 75 columns by 39 rows")
			} else {
				h.Require.NotContains(h.Stderr.String(), "QR code")
			}
		})
	}
}

func Test_Grid_Session_Create_GitHub(t *testing.T) {
	h, api := gridSessionAPI(t)
	t.Setenv("GH_TOKEN", "ambient-secret")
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
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--github-repo", "owner/a", "--github-repo", "other_owner/b"))
	h.Require.JSONEq(`{"github_repos":["owner/a","other_owner/b"]}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.Equal(1, strings.Count(h.Stderr.String(), "ABCD-1234"))
	h.Require.NotContains(h.Stdout.String(), "ABCD-1234")
	h.Require.Equal(3, countCalls(api, "GET", gridSessionPath))
	h.Require.Equal(1, countCalls(api, "POST", gridSessionPath+"/pair"))
}

func Test_Grid_Session_Create_InvalidGitHubRepo(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "create", "--yes", "--github-repo", "https://github.com/owner/repo"), "OWNER/REPO")
	h.Require.Nil(api.FindCall("POST", gridSessionsPath))
}

func Test_Grid_Session_Create_GitHubJSON(t *testing.T) {
	h, api := gridSessionAPI(t)
	api.SetRoute("POST", gridSessionsPath, 200, map[string]any{"id": "abc1234", "name": "review", "team_id": "team-a", "status": "STARTING"})
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--github-repo", "owner/a", "--jq", ".name"))
	h.Require.Contains(h.Stdout.String(), "review")
	h.Require.Contains(h.Stderr.String(), "grid session connect --name review")
	h.Require.Nil(api.FindCall("GET", gridSessionPath))
	h.Require.Nil(api.FindCall("POST", gridSessionPath+"/pair"))
}

func Test_Grid_Session_Create_InvalidMCP(t *testing.T) {
	h, api := gridSessionAPI(t)
	for _, endpoint := range []string{"http://example.com/mcp", "https://example.com:65536/mcp", "https://sensitive@example.com/mcp", "https://example.com/mcp?sensitive", "https://example.com/{env:HOME}"} {
		h.Require.ErrorContains(h.Execute("grid", "session", "create", "--yes", "--mcp-url", endpoint), "--mcp-url")
		h.Require.NotContains(h.Stderr.String(), "sensitive")
	}
	h.Require.Nil(api.FindCall("POST", gridSessionsPath))
}

const gridSessionMCPURL = "https://example.com/mcp"
const gridSessionMCPPath = "/port/4096/api/integration/remote/connect/oauth"

func gridSessionMCPAPI(t *testing.T, login string) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h, api := gridSessionTerminalAPI(t)
	api.SetRouteFunc("GET", "/port/4096/api/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sandbox-token" || r.Header.Get("Cookie") != "opencode_session=test-session-secret" {
			t.Error("missing private OpenCode credentials")
		}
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
		for _, test := range []struct {
			url    string
			status int
		}{
			{callback + "?code=ignore&state=wrong", 404},
			{callback + "/elsewhere?code=ignore&state=pending", 404},
			{redirect, 200},
		} {
			resp, err := client.Get(test.url)
			h.Require.NoError(err)
			resp.Body.Close()
			h.Require.Equal(test.status, resp.StatusCode)
		}
		return nil
	}
	h.Require.NoError(listener.Close())
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--mcp-url", gridSessionMCPURL, "--verbose"))
	h.Require.JSONEq(`{"mcp_url":"https://example.com/mcp"}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.JSONEq(`{"methodID":"browser"}`, api.FindCall("POST", gridSessionMCPPath).Body)
	h.Require.Equal(1, countCalls(api, "POST", gridSessionMCPPath+"/attempt/complete"))
	h.Require.Equal(redirect, api.FindCall("POST", gridSessionMCPPath+"/attempt/complete").BodyJSON(t)["code"])
	h.Require.Contains(h.Stderr.String(), "MCP connected")
	for _, s := range []string{"one-use", "pending", "test-session-secret", "sandbox-token"} {
		h.Require.NotContains(h.Stdout.String()+h.Stderr.String(), s)
	}
}

func Test_Grid_Session_Create_MCPRefusesUntrustedLogin(t *testing.T) {
	for _, login := range []string{
		"https://other.example/authorize",
		"https://example.com/authorize?state=pending",
		"https://example.com/authorize?code_challenge_method=plain&code_challenge=challenge&state=pending&redirect_uri=http://localhost:1234/callback",
		"https://example.com/authorize?code_challenge_method=S256&code_challenge=challenge&state=pending&redirect_uri=http://other.example:1234/callback",
	} {
		h, api := gridSessionMCPAPI(t, login)
		h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--mcp-url", gridSessionMCPURL))
		h.Require.Contains(h.Stderr.String(), "MCP setup failed")
		h.Require.Contains(h.Stderr.String(), "finish sign-in in OpenCode's MCP panel")
		h.Require.Contains(h.Stdout.String(), "grid session pair --name review")
		h.Require.Contains(h.Stdout.String(), "https://p.example/auth/connect/abc123")
		h.Require.Equal(1, countCalls(api, "POST", gridSessionsPath))
		h.Require.Equal(1, countCalls(api, "POST", gridSessionPath+"/pair"))
		h.Require.Empty(h.OpenedURLs)
		h.Require.Contains(h.Stdout.String(), "grid session connect --name review")
		h.Require.NotContains(h.Stderr.String(), "pending")
		h.Require.NotNil(api.FindCall("DELETE", gridSessionMCPPath+"/attempt"))
		h.Require.Nil(api.FindCall("DELETE", gridSessionPath))
		h.Require.Nil(api.FindCall("POST", gridSessionMCPPath+"/attempt/complete"))
	}
}

func Test_Grid_Session_Create_MCPJSON(t *testing.T) {
	h, api := gridSessionTerminalAPI(t)
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--mcp-url", gridSessionMCPURL, "-o", "json"))
	h.Require.JSONEq(`{"mcp_url":"https://example.com/mcp"}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.Empty(h.OpenedURLs)
	h.Require.Nil(api.FindCall("GET", gridSessionSandbox))
	h.Require.Nil(api.FindCall("POST", gridSessionPath+"/pair"))
}

func Test_Grid_Session_Create_MCPAlreadyConnected(t *testing.T) {
	h, api := gridSessionTerminalAPI(t)
	api.SetRoute("GET", "/port/4096/api/mcp", 200, map[string]any{"data": []any{map[string]any{"name": "remote", "status": map[string]string{"status": "connected"}}}})
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--mcp-url", gridSessionMCPURL))
	h.Require.Empty(h.OpenedURLs)
	h.Require.Nil(api.FindCall("POST", gridSessionMCPPath))
	h.Require.Contains(h.Stderr.String(), "MCP connected")
	h.Require.NotNil(api.FindCall("POST", gridSessionPath+"/pair"))
}
