package e2etests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
)

// TestE2EGridOpenCode covers OpenCode 1 and 2 set up by `grid setup`.
func TestE2EGridOpenCode(t *testing.T) {
	e := newE2E(t)
	e.requireHarnessBinary("opencode")
	e.requireOpenCode2Binary()
	e.run("V1", openCode1.test)
	e.run("V2WithV1Config", openCode2WithV1Config.test)
	e.run("V2WithV2Config", openCode2WithV2Config.test)
	e.run("ServedModel", openCodeServedModel)
}

// openCodeVariant is an OpenCode version and the settings format setup keeps
// for it.
type openCodeVariant struct {
	opencode2 bool
	// seed is opencode.json before setup, which decides the format. Automatic
	// compaction and snapshots are off, so OpenCode makes no requests the test
	// did not ask for.
	seed string
}

var (
	openCode1             = openCodeVariant{seed: `{"compaction": {"auto": false}, "snapshot": false}`}
	openCode2WithV1Config = openCodeVariant{opencode2: true, seed: `{"compaction": {"auto": false}, "provider": {}, "snapshot": false}`}
	openCode2WithV2Config = openCodeVariant{opencode2: true, seed: `{"compaction": {"auto": false}, "providers": {}, "snapshot": false}`}
)

func (v openCodeVariant) test(e *e2eEnv) {
	e.T.Parallel()
	// One OpenCode 2 settings format is enough for switches.
	if v != openCode2WithV2Config {
		e.run("SwitchBasetenToAnthropic", openCodeSwitch{variant: v, direction: gridDirection{gridBaseten, gridAnthropic}}.test)
		e.run("SwitchBasetenToOpenAI", openCodeSwitch{variant: v, direction: gridDirection{gridBaseten, gridOpenAI}}.test)
		e.run("SwitchAnthropicToBaseten", openCodeSwitch{variant: v, direction: gridDirection{gridAnthropic, gridBaseten}}.test)
		e.run("SwitchOpenAIToBaseten", openCodeSwitch{variant: v, direction: gridDirection{gridOpenAI, gridBaseten}}.test)
	}
	e.run("Request", v.request)
}

// setUp sets this OpenCode version up, against fake when it is set. OpenCode 2
// runs with a server of its own, rather than the user's shared one.
func (v openCodeVariant) setUp(e *e2eEnv, fake *fakeGrid, args []string) *gridHarness {
	e.T.Helper()
	// Before its first request, OpenCode 1 installs @opencode-ai/plugin into
	// the config dir with an npm built into it, which takes minutes on CI. It
	// skips that when node_modules exists and package-lock.json already lists
	// the package. Setup's plugins don't import it, so an empty node_modules
	// is enough.
	s := gridSetup{seed: map[string]string{
		"opencode.json":      v.seed,
		"node_modules/.keep": "",
		"package-lock.json":  `{"lockfileVersion": 3, "packages": {"": {"dependencies": {"@opencode-ai/plugin": "*"}}}}`,
	}, fake: fake, args: args}
	if v.opencode2 {
		s.binary, s.prefix = e.requireOpenCode2Binary(), []string{"--standalone"}
	} else {
		s.binary = e.requireHarnessBinary("opencode")
		ctx, cancel := e.timeout(defaultCLITimeout)
		defer cancel()
		version, err := gridCommandContext(ctx, s.binary, "--version").Output()
		e.NoError(err)
		e.True(strings.HasPrefix(strings.TrimSpace(string(version)), "1."), "the opencode on PATH is %s, not OpenCode 1", version)
	}
	h := newGridHarness(e, "opencode", s)
	e.setenv("OPENCODE_DISABLE_FREE_MODELS", "1")
	return h
}

// request checks what this OpenCode version sends a route.
func (v openCodeVariant) request(e *e2eEnv) {
	e.T.Parallel()
	f := newFakeGrid(e, nil)
	h := v.setUp(e, f, []string{"--git-context"})
	h.checkRequest(f, "opencode", true, "run", "Reply with OK.")
}

// openCodeSwitch switches routes within one session of an OpenCode version.
type openCodeSwitch struct {
	variant   openCodeVariant
	direction gridDirection
	h         *gridHarness
}

func (s openCodeSwitch) test(e *e2eEnv) {
	e.T.Parallel()
	s.h = s.variant.setUp(e, nil, nil)

	// The models setup put in opencode.json, with the variants it offers for
	// each.
	data := e.gridReadJSON(filepath.Join(s.h.configDir, "opencode.json"))
	providers, v2 := data["providers"].(map[string]any)
	if !v2 {
		providers, _ = data["provider"].(map[string]any)
	}
	provider, _ := providers["baseten-harness"].(map[string]any)
	e.NotNil(provider, "opencode.json has no baseten-harness provider")
	entries, _ := provider["models"].(map[string]any)
	var models []gridModel
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		row, _ := entries[key].(map[string]any)
		var levels []string
		if v2 {
			variants, _ := row["variants"].([]any)
			for _, variant := range variants {
				option, _ := variant.(map[string]any)
				id, _ := option["id"].(string)
				levels = append(levels, id)
			}
		} else {
			variants, _ := row["variants"].(map[string]any)
			levels = slices.Collect(maps.Keys(variants))
		}
		models = append(models, gridModel{id: "baseten-harness/" + key, route: key, levels: gridLevels(levels...)})
	}
	s.h.classify(models)

	gridSwitch{h: s.h, need: gridReasoning, turn: s.turn}.run(s.direction)
}

// turn runs one OpenCode turn of a switch, resuming session unless it is
// empty, and asserts it reasoned, ran a tool, and reported no error. OpenCode
// has no web search tool on a grid route, so it never searches.
func (s openCodeSwitch) turn(dir string, model gridModel, session string, _ bool, prompt string) string {
	h, e := s.h, s.h.e
	e.T.Helper()
	args := []string{"run", "--format", "json", "--auto", "--thinking"}
	if s.variant.opencode2 {
		args = append(args, "-m", model.id+"#"+gridLevel(model))
	} else {
		args = append(args, "--variant", gridLevel(model), "-m", model.id)
	}
	if session != "" {
		args = append(args, "-s", session)
	}
	stdout, stderr := h.run(dir, append(args, prompt)...)
	e.gridAssertNoAPIError(stdout + stderr)
	objects := gridJSONObjects(stdout)
	e.Empty(gridEventsOf(objects, "error"), "opencode reported errors\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	part := func(event map[string]any) map[string]any {
		part, _ := event["part"].(map[string]any)
		return part
	}
	var tools []string
	for _, event := range gridEventsOf(objects, "tool_use") {
		state, _ := part(event)["state"].(map[string]any)
		if state["status"] == "completed" {
			tool, _ := part(event)["tool"].(string)
			tools = append(tools, tool)
		}
	}
	var reasoning strings.Builder
	for _, event := range gridEventsOf(objects, "reasoning") {
		text, _ := part(event)["text"].(string)
		reasoning.WriteString(text)
	}
	tokens := 0.0
	for _, event := range gridEventsOf(objects, "step_finish") {
		usage, _ := part(event)["tokens"].(map[string]any)
		count, _ := usage["reasoning"].(float64)
		tokens += count
	}
	e.step("opencode %s: tools %v, reasoning text %d chars, reasoning tokens %v", model.id, tools, reasoning.Len(), tokens)
	// Setup asks OpenAI routes for no reasoning summary, so they report
	// reasoning only as tokens.
	if model.class == gridOpenAI {
		e.Positive(tokens, "opencode reported no reasoning tokens on %s\nstdout:\n%s", model.id, stdout)
	} else {
		e.NotEmpty(reasoning.String(), "opencode streamed no reasoning on %s\nstdout:\n%s", model.id, stdout)
	}
	e.NotEmpty(tools, "opencode completed no tool call\nstdout:\n%s", stdout)
	for _, object := range objects {
		if id, _ := object["sessionID"].(string); session == "" && id != "" {
			session = id
		}
	}
	e.NotEmpty(session, "opencode reported no sessionID\nstdout:\n%s", stdout)
	return session
}

// openCodeServedModel checks the toast OpenCode 2's plugin shows naming the
// model an intelligent route served. Windows has no pseudo-terminal to drive
// the TUI with.
func openCodeServedModel(e *e2eEnv) {
	e.T.Parallel()
	if runtime.GOOS == "windows" {
		e.T.Skip("the TUI is driven through a Unix pseudo-terminal")
	}
	f := newFakeGrid(e, openCodeServedModelGateway)
	const auto, primary = "Auto (Baseten Internal Dogfooding)", "Primary"
	f.setRoutes(
		f.route("route-auto", "e2e/auto", auto, fakeGridMessagesFirstMetadata, map[string]any{"type": "INTELLIGENT", "route_classifier": map[string]any{"id": "general-v1", "display_name": "General"}, "tradeoff": "balanced"}),
		f.route("route-primary", "e2e/primary", primary, fakeGridRouteMetadata, map[string]any{"type": "BASETEN_MODEL_API", "model": "deepseek"}),
	)
	h := newGridHarness(e, "opencode", gridSetup{binary: e.requireOpenCode2Binary(), fake: f, args: []string{"--primary-route-id", "route-auto"}})
	e.setenv("OPENCODE_DISABLE_FREE_MODELS", "1")
	work, err := os.MkdirTemp("", "oc")
	e.NoError(err)
	e.T.Cleanup(func() { _ = os.RemoveAll(work) })
	e.NoError(os.WriteFile(filepath.Join(work, "notes.txt"), []byte("hello\n"), 0o600))

	// launch runs the TUI in a terminal, returning the terminal, its screen,
	// and a stop that ends it.
	launch := func(ctx context.Context, args []string, env ...string) (*os.File, *gridScreen, func()) {
		ctx, cancel := context.WithCancel(ctx)
		run := gridCommandContext(ctx, h.binary, args...)
		run.Cancel = func() error { return run.Process.Signal(syscall.SIGTERM) }
		run.WaitDelay = 10 * time.Second
		run.Dir = work
		run.Env = append(h.environ(), append([]string{"TERM=xterm-256color"}, env...)...)
		terminal, err := pty.StartWithSize(run, &pty.Winsize{Rows: 50, Cols: 260})
		e.NoError(err)
		screen := newGridScreen(260, 50)
		go func() { _, _ = io.Copy(screen, terminal) }()
		stopped := false
		return terminal, screen, func() {
			if !stopped {
				stopped = true
				cancel()
				_ = run.Wait()
				_ = terminal.Close()
			}
		}
	}
	// await waits until the screen has shown text.
	await := func(screen *gridScreen, text string) {
		e.T.Helper()
		e.EventuallyWithT(func(c *assert.CollectT) {
			assert.Contains(c, screen.Seen(), text, "the screen never showed %q\n%s", text, screen)
		}, gridHarnessTimeout(), 100*time.Millisecond)
	}
	submit := func(terminal *os.File, screen *gridScreen, model, prompt string) {
		e.T.Helper()
		await(screen, model)
		_, err := terminal.WriteString(prompt)
		e.NoError(err)
		await(screen, prompt)
		_, err = terminal.WriteString("\r")
		e.NoError(err)
	}
	toast := []string{"Served model", auto, "→ qwen/Qwen3.6-Coder"}
	// tui prompts a TUI of its own until it toasts or, once the route has
	// answered, asks nothing more for 3 seconds. It returns every line the
	// screen showed and the routes asked for meanwhile. The screen alone
	// cannot tell, since the TUI may reopen the last session, which already
	// shows the prompt and its reply.
	tui := func(model string, env ...string) (string, []string) {
		e.T.Helper()
		before := len(f.received())
		ctx, cancel := e.timeout(gridHarnessTimeout())
		defer cancel()
		terminal, screen, stop := launch(ctx, []string{"--standalone"}, env...)
		defer stop()
		submit(terminal, screen, model, "Read notes.txt and reply.")
		asked, askedAt := before, time.Now()
		e.EventuallyWithT(func(c *assert.CollectT) {
			if n := len(f.received()); n != asked {
				asked, askedAt = n, time.Now()
			}
			toasted := !slices.ContainsFunc(toast, func(part string) bool { return !strings.Contains(screen.Seen(), part) })
			settled := asked > before && time.Since(askedAt) > 3*time.Second
			assert.True(c, toasted || settled, "the route never answered\n%s", screen)
		}, gridHarnessTimeout(), 100*time.Millisecond)
		stop()
		var models []string
		for _, r := range f.received()[before:] {
			models = append(models, r.Model)
		}
		return screen.Seen(), models
	}

	screen, models := tui(auto)
	e.NotContains(screen, "zai-org/GLM-5.3-Flash", "the intermediate tool step does not toast")
	for _, part := range toast {
		e.Contains(screen, part, "the TUI toasts the intelligent route and the model that served the final response")
	}
	// Without a background route, OpenCode titles the session with the
	// primary route too.
	e.Equal([]string{"e2e/auto", "e2e/auto", "e2e/auto"}, slices.DeleteFunc(models, func(model string) bool { return model != "e2e/auto" }))

	screen, models = tui(auto, "BASETEN_OPENCODE_SERVED_MODEL=0")
	e.NotContains(screen, "Served model", "BASETEN_OPENCODE_SERVED_MODEL=0 turns the display off")
	e.NotContains(screen, "qwen/Qwen3.6-Coder", "BASETEN_OPENCODE_SERVED_MODEL=0 turns the display off")
	e.Contains(models, "e2e/auto")

	// A TUI on OpenCode 2's shared background server toasts only its own
	// session's responses. The server listens on a port of the test's own.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	e.NoError(err)
	port := listener.Addr().(*net.TCPAddr).Port
	e.NoError(listener.Close())
	e.NoError(os.WriteFile(filepath.Join(h.configDir, "service.json"), fmt.Appendf(nil, `{"port":%d}`, port), 0o600))
	e.T.Cleanup(func() {
		ctx, cancel := e.cleanupTimeout(time.Minute)
		defer cancel()
		service := gridCommandContext(ctx, h.binary, "service", "stop")
		service.Dir = work
		service.Env = h.environ()
		_ = service.Run()
	})
	ctx, cancel := e.timeout(gridHarnessTimeout())
	defer cancel()
	terminal, shared, stop := launch(ctx, nil)
	defer stop()
	submit(terminal, shared, auto, "Start quietly from notes.txt.")
	await(shared, "Served reply.")
	other := gridCommandContext(ctx, h.binary, "run", "Reply in another session.")
	other.Dir = work
	other.Env = h.environ()
	output, err := other.CombinedOutput()
	e.NoError(err, string(output))
	e.Contains(string(output), "Served reply.")
	// Toasts show in order, so once this one shows, any toast the responses
	// above caused would have too.
	submit(terminal, shared, auto, "Reply in this session again.")
	await(shared, "→ deepseek-ai/DeepSeek-V4.2")
	e.NotContains(shared.Seen(), "zai-org/GLM-5.3-Flash", "a run whose final response names no served model does not toast an earlier step's")
	e.NotContains(shared.Seen(), "moonshotai/Kimi-K2.6", "a response in another session on the same background server does not toast")
	stop()

	e.mustCLI("grid", "setup", "--harness", "opencode", "--config-dir", h.configDir, "--primary-route-id", "route-primary", "--yes")
	screen, models = tui(primary)
	e.NotContains(screen, "Served model", "a route that is not intelligent shows nothing")
	e.NotContains(screen, "qwen/Qwen3.6-Coder", "a route that is not intelligent shows nothing")
	e.Contains(models, "e2e/primary")
}

// openCodeServedModelGateway answers OpenCode as an intelligent route would.
// A prompt about notes.txt first reads it with a tool, served by
// zai-org/GLM-5.3-Flash. Answers name the model that served them by what the
// prompt asked, and a quiet start names none.
func openCodeServedModelGateway(w http.ResponseWriter, r *http.Request, raw []byte) {
	if r.URL.Path != "/v1/chat/completions" && r.URL.Path != "/v1/messages" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Tools    []any `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &body)
	var last struct {
		Role    string
		Content json.RawMessage
	}
	if len(body.Messages) > 0 {
		last.Role, last.Content = body.Messages[len(body.Messages)-1].Role, body.Messages[len(body.Messages)-1].Content
	}
	step := len(body.Tools) > 0 && last.Role == "user" && bytes.Contains(last.Content, []byte("notes.txt")) && !bytes.Contains(last.Content, []byte(`"tool_result"`))
	served := "qwen/Qwen3.6-Coder"
	switch {
	case step:
		served = "zai-org/GLM-5.3-Flash"
	case bytes.Contains(raw, []byte("this session again")):
		served = "deepseek-ai/DeepSeek-V4.2"
	case bytes.Contains(raw, []byte("another session")):
		served = "moonshotai/Kimi-K2.6"
	case bytes.Contains(raw, []byte("Start quietly")):
		served = ""
	}
	if r.URL.Path == "/v1/messages" {
		text := "Served reply."
		if step {
			text = ""
		}
		fakeGridMessagesStream(w, served, text, step)
		return
	}
	if step {
		fakeGridChatStream(w, served, map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_read", "type": "function",
			"function": map[string]any{"name": "read", "arguments": `{"path":"notes.txt"}`}}}}, "tool_calls")
		return
	}
	fakeGridChatStream(w, served, map[string]any{"content": "Served reply."}, "stop")
}
