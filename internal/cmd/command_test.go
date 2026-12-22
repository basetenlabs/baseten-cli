package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/basetenlabs/baseten-cli/internal/cmd"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestMain(m *testing.M) {
	// Neither the tests nor the CLI helpers spawned by installed harnesses
	// should touch the developer's real system keychain.
	keyring.MockInit()
	if os.Getenv("BASETEN_TEST_RUN_CLI") == "1" && len(os.Args) > 1 && os.Args[1] == "grid" {
		cmd.VerifyRunners()
		if cmd.Execute(context.Background(), cmd.ExecuteOptions{}) != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// CommandHarness runs CLI commands and captures output for testing.
type CommandHarness struct {
	T       *testing.T
	Require *require.Assertions
	Context context.Context
	Stdin   bytes.Buffer
	Stdout  bytes.Buffer
	Stderr  bytes.Buffer

	// StdinReader replaces the Stdin buffer when non-nil. Needed to reach the
	// terminal-detection paths, which only inspect an *os.File.
	StdinReader io.Reader

	OpenedURLs []string
	ExitCode   int
	exited     bool

	mockManagementAPI *MockManagementAPI
}

// NewCommandHarness sets sensible env defaults and returns a fresh harness.
// Tests can override any of these with a subsequent t.Setenv before Execute.
func NewCommandHarness(t *testing.T) *CommandHarness {
	t.Setenv("BASETEN_API_KEY", "test-key")
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TOKEN_FILE", "")
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TOKEN", "")
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID", "")
	t.Setenv("BASETEN_REMOTE_URL", "http://127.0.0.1:1")
	t.Setenv("BASETEN_MANAGEMENT_API_URL_OVERRIDE", "http://127.0.0.1:1")
	t.Setenv("BASETEN_CONFIG_DIR", t.TempDir())
	return &CommandHarness{T: t, Require: require.New(t), Context: t.Context()}
}

func (h *CommandHarness) Execute(args ...string) error {
	h.Stdout.Reset()
	h.Stderr.Reset()
	h.ExitCode = 0
	h.OpenedURLs = nil
	h.exited = false
	cmd.VerifyRunners()
	var stdin io.Reader = &h.Stdin
	if h.StdinReader != nil {
		stdin = h.StdinReader
	}
	err := cmd.Execute(h.Context, cmd.ExecuteOptions{
		Args:   args,
		Stdin:  stdin,
		Stdout: &h.Stdout,
		Stderr: &h.Stderr,
		ExitWithCode: func(code int) {
			h.ExitCode = code
			h.exited = true
		},
		OpenURL: func(url string) error {
			h.OpenedURLs = append(h.OpenedURLs, url)
			return nil
		},
		StrictOutputChecks: true,
	})
	if err != nil && !h.exited {
		h.ExitCode = 1
	}
	if err == nil && h.exited && h.ExitCode != 0 {
		return fmt.Errorf("command exited with code %d: %s", h.ExitCode, h.Stderr.String())
	}
	return err
}

func (h *CommandHarness) Exited() bool {
	return h.exited
}

// MockManagementAPI returns a lazily created fake management API server
// wired into the harness. The server is closed via t.Cleanup. Successive
// calls return the same instance.
func (h *CommandHarness) MockManagementAPI() *MockManagementAPI {
	if h.mockManagementAPI != nil {
		return h.mockManagementAPI
	}
	m := &MockManagementAPI{routes: map[string]http.HandlerFunc{}}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	m.URL = m.server.URL
	h.T.Cleanup(m.server.Close)
	h.T.Setenv("BASETEN_MANAGEMENT_API_URL_OVERRIDE", m.URL)
	h.Context = cmd.WithHTTPClient(h.Context, m.server.Client())
	h.mockManagementAPI = m
	return m
}

// MockAPICall captures a single request received by MockManagementAPI.
type MockAPICall struct {
	Method   string
	Path     string
	RawQuery string
	Body     string
}

// Query parses RawQuery into url.Values.
func (c *MockAPICall) Query() url.Values {
	v, _ := url.ParseQuery(c.RawQuery)
	return v
}

// BodyJSON parses Body as a JSON object. Returns an empty map if Body is empty.
func (c *MockAPICall) BodyJSON(t *testing.T) map[string]any {
	t.Helper()
	if c.Body == "" {
		return map[string]any{}
	}
	out := map[string]any{}
	if err := json.Unmarshal([]byte(c.Body), &out); err != nil {
		t.Fatalf("decode body for %s %s: %v", c.Method, c.Path, err)
	}
	return out
}

// MockManagementAPI is a fake management API backed by httptest.Server.
// Register specific routes via SetRoute or SetRouteFunc; use SetHandler to
// supply a fallthrough for any request that no route matches. Without a
// fallthrough, unrouted requests return 404.
type MockManagementAPI struct {
	URL    string
	server *httptest.Server

	mu       sync.Mutex
	calls    []MockAPICall
	routes   map[string]http.HandlerFunc
	fallback http.HandlerFunc
}

func (m *MockManagementAPI) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(raw))

	m.mu.Lock()
	m.calls = append(m.calls, MockAPICall{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Body: string(raw)})
	handler, ok := m.routes[r.Method+" "+r.URL.Path]
	if !ok {
		handler = m.fallback
	}
	m.mu.Unlock()

	if handler == nil {
		http.Error(w, "no route for "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		return
	}
	handler(w, r)
}

// SetRouteFunc registers a handler for the given method+path. Replaces any
// previously registered handler for the same key.
func (m *MockManagementAPI) SetRouteFunc(method, path string, h http.HandlerFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.routes[method+" "+path] = h
}

// SetHandlerFallback registers a handler invoked when no SetRoute /
// SetRouteFunc entry matches the incoming request. Without a fallback,
// unmatched requests return 404.
func (m *MockManagementAPI) SetHandlerFallback(h http.HandlerFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fallback = h
}

// SetRoute is sugar over SetRouteFunc that responds with the given status and
// a JSON-encoded payload.
func (m *MockManagementAPI) SetRoute(method, path string, status int, payload any) {
	m.SetRouteFunc(method, path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(payload)
	})
}

// Calls returns a snapshot of every request received so far.
func (m *MockManagementAPI) Calls() []MockAPICall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]MockAPICall, len(m.calls))
	copy(out, m.calls)
	return out
}

// FindCall returns a pointer to the first recorded call matching method+path,
// or nil if none. The returned pointer references a copy; mutations do not
// affect the recorded history.
func (m *MockManagementAPI) FindCall(method, path string) *MockAPICall {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.calls {
		if c.Method == method && c.Path == path {
			out := c
			return &out
		}
	}
	return nil
}

func TestVerifyRunners(t *testing.T) {
	cmd.VerifyRunners()
}

func TestHelpOutput(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("--help")
	h.Require.NoError(err)
	h.Require.Contains(h.Stdout.String(), "COMMANDS")
}

func TestHelpOutputRootShowsExitCodes(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("--help-output"))
	out := h.Stdout.String()
	h.Require.Contains(out, "EXIT CODES")
	h.Require.Contains(out, "ErrGeneric")
	h.Require.Contains(out, "ErrServer")
}

func TestHelpOutputLeafShowsSchemaAndPointer(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("model", "push", "--help-output"))
	out := h.Stdout.String()
	h.Require.Contains(out, "EXIT CODES")
	h.Require.Contains(out, "baseten --help-output")
	h.Require.Contains(out, "TEXT OUTPUT")
	h.Require.Contains(out, "JSON OUTPUT")
	h.Require.Contains(out, "\"$schema\"")
	h.Require.NotContains(out, "additionalProperties")
}

func TestHelpFooterMentionsHelpOutput(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("model", "push", "--help"))
	h.Require.Contains(h.Stdout.String(), "--help-output")
}

func TestHelpFooterMentionsHelpTreeOnlyAtRoot(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("--help"))
	h.Require.Contains(h.Stdout.String(), "--help-tree")

	h = NewCommandHarness(t)
	h.Require.NoError(h.Execute("model", "push", "--help"))
	h.Require.NotContains(h.Stdout.String(), "--help-tree")
}

func TestHelpTreeRoot(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("--help-tree"))
	out := h.Stdout.String()
	h.Require.Contains(out, "COMMANDS")
	h.Require.Contains(out, "COMMAND TREE")
	// Match structure without depending on sibling order or position.
	h.Require.Regexp(`(?m)^ +[├└]── auth: .*\blogin\b`, out)
	h.Require.Regexp(`(?m)^ +│   [├└]── config: .*\bdescribe\b`, out)
	// Hidden commands are left out.
	h.Require.NotContains(out, "claude-served-model")
}

func TestHelpTreeSubtree(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("model", "deployment", "--help-tree"))
	out := h.Stdout.String()
	h.Require.Contains(out, "baseten model deployment: activate, config,")
	h.Require.Contains(out, "└── replica: terminate")
	h.Require.NotContains(out, "environment:")
}

func TestHelpTreeWithHelpOutput(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("--help-output", "--help-tree"))
	out := h.Stdout.String()
	h.Require.Contains(out, "EXIT CODES")
	h.Require.Contains(out, "COMMAND TREE")
	h.Require.Less(strings.Index(out, "EXIT CODES"), strings.Index(out, "COMMAND TREE"))
}

func TestParentWithHoistedRequiredFlagShowsHelp(t *testing.T) {
	h := NewCommandHarness(t)
	// replica's only child requires --replica-id, which is hoisted onto replica.
	h.Require.NoError(h.Execute("model", "deployment", "replica"))
	h.Require.Contains(h.Stdout.String(), "terminate")
	h.Require.ErrorContains(h.Execute("model", "deployment", "replica", "terminate",
		"--model-id", "m", "--deployment-id", "d"), "replica-id")
}

func TestHelpFlagGroupsHeaders(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.NoError(h.Execute("model", "push", "--help"))
	out := h.Stdout.String()
	h.Require.Contains(out, "COMMAND FLAGS")
	h.Require.Contains(out, "COMMON FLAGS")
	h.Require.Less(
		bytes.Index(h.Stdout.Bytes(), []byte("COMMAND FLAGS")),
		bytes.Index(h.Stdout.Bytes(), []byte("COMMON FLAGS")),
		"COMMAND FLAGS should render before COMMON FLAGS",
	)
}

func TestOutputEnumValidation(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("api", "management", "--output", "invalid", "some/path")
	h.Require.ErrorContains(err, "must be one of")
}

func TestIsInteractiveDevNullIsNotATerminal(t *testing.T) {
	f, err := os.Open(os.DevNull)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	// /dev/null is a character device but not a terminal, and redirecting
	// stdin from it is how cron and CI usually run.
	require.False(t, (&cmd.CommandContext{Stdin: f}).IsInteractive())
}

func TestIsInteractiveRegularFileIsNotATerminal(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stdin"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	require.False(t, (&cmd.CommandContext{Stdin: f}).IsInteractive())
}

func TestIsInteractiveNonFileIsNotATerminal(t *testing.T) {
	require.False(t, (&cmd.CommandContext{Stdin: &bytes.Buffer{}}).IsInteractive())
}
