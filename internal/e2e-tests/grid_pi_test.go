package e2etests

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
)

// TestE2EGridPi covers Pi set up by `grid setup`.
func TestE2EGridPi(t *testing.T) {
	e := newE2E(t)
	e.requireHarnessBinary("pi")
	e.run("SwitchBasetenToAnthropic", gridDirection{gridBaseten, gridAnthropic}.piSwitch)
	e.run("SwitchBasetenToOpenAI", gridDirection{gridBaseten, gridOpenAI}.piSwitch)
	e.run("SwitchAnthropicToBaseten", gridDirection{gridAnthropic, gridBaseten}.piSwitch)
	e.run("SwitchOpenAIToBaseten", gridDirection{gridOpenAI, gridBaseten}.piSwitch)
	e.run("Request", piRequest)
	e.run("GitContext", piGitContext)
	e.run("ServedModel", piServedModel)
}

// piSwitch switches routes within one Pi session.
func (d gridDirection) piSwitch(e *e2eEnv) {
	e.T.Parallel()
	h := newGridHarness(e, "pi", gridSetup{binary: e.requireHarnessBinary("pi")})
	h.piLogHelper()

	// The models setup put in models.json, with the thinking levels it mapped
	// for each.
	data := e.gridReadJSON(filepath.Join(h.configDir, "models.json"))
	providers, _ := data["providers"].(map[string]any)
	provider, _ := providers["baseten-harness"].(map[string]any)
	e.NotNil(provider, "models.json has no baseten-harness provider")
	entries, _ := provider["models"].([]any)
	var models []gridModel
	for _, entry := range entries {
		row, _ := entry.(map[string]any)
		id, _ := row["id"].(string)
		if id == "" {
			continue
		}
		var levels []string
		thinking, _ := row["thinkingLevelMap"].(map[string]any)
		for level, value := range thinking {
			if value != nil {
				levels = append(levels, level)
			}
		}
		models = append(models, gridModel{id: id, route: id, levels: gridLevels(levels...)})
	}
	h.classify(models)

	gridSwitch{h: h, need: gridReasoning, turn: h.piTurn}.run(d)
}

// piTurn runs one turn of a switch in Pi, or in omp, which takes the same
// arguments and reports the same events. It continues the session in session, a
// session dir, unless it is empty. It asserts the turn ran a tool and did not
// end in an error. Neither is asked to search the web.
func (h *gridHarness) piTurn(dir string, model gridModel, session string, _ bool, prompt string) string {
	e := h.e
	e.T.Helper()
	args := []string{"-p", "--mode", "json", "--offline"}
	if session == "" {
		session = e.T.TempDir()
	} else {
		args = append(args, "--continue")
	}
	args = append(args, "--session-dir", session, "--thinking", gridLevel(model), "--model", model.id, prompt)
	stdout, stderr := h.run(dir, args...)
	e.gridAssertNoAPIError(stdout + stderr)
	objects := gridJSONObjects(stdout)
	thinking := false
	gridWalkObjects(objects, func(object map[string]any) {
		kind, _ := object["type"].(string)
		thinking = thinking || kind == "thinking" || kind == "reasoning"
	})
	// Both retry a request that failed, such as on a reset connection, so only
	// the last response ending in an error fails the turn.
	retried, last := 0, ""
	for _, event := range gridEventsOf(objects, "message_end") {
		message, _ := event["message"].(map[string]any)
		if message["role"] != "assistant" {
			continue
		}
		if last == "error" {
			retried++
		}
		last, _ = message["stopReason"].(string)
	}
	// The arguments show where a file went when it isn't in the workspace.
	var tools []string
	for _, event := range gridEventsOf(objects, "tool_execution_start") {
		args, _ := json.Marshal(event["args"])
		tools = append(tools, fmt.Sprintf("%v %.300s", event["toolName"], args))
	}
	toolErrors := 0
	for _, event := range gridEventsOf(objects, "tool_execution_end") {
		if failed, _ := event["isError"].(bool); failed {
			toolErrors++
		}
	}
	// A model's own checks, such as cmp, can fail before it fixes its work, so
	// tool errors are logged rather than failing the turn.
	e.step("%s %s: tools %q, thinking %v, tool errors %d, errors retried %d", h.name, model.id, tools, thinking, toolErrors, retried)
	e.NotEmpty(last, "%s emitted no assistant stop reason\nstdout:\n%s", h.name, stdout)
	e.NotEqual("error", last, "%s ended the turn in an error\nstdout:\n%s\nstderr:\n%s", h.name, stdout, stderr)
	e.NotEmpty(tools, "%s ran no tool\nstdout:\n%s", h.name, stdout)
	return session
}

// piRequest checks what Pi sends a route.
func piRequest(e *e2eEnv) {
	e.T.Parallel()
	f := newFakeGrid(e, nil)
	h := newGridHarness(e, "pi", gridSetup{binary: e.requireHarnessBinary("pi"), fake: f, args: []string{"--git-context"}})
	h.setPiEnv()
	h.checkRequest(f, "pi", true, "--print", "--no-session", "--thinking", "high", "Reply with OK.")
}

// piGitContext checks the git context Pi's extension adds to the system
// prompt in each state a working directory can be in, and that teardown
// removes the extension.
func piGitContext(e *e2eEnv) {
	e.T.Parallel()
	var mu sync.Mutex
	var systems []string
	f := newFakeGrid(e, func(w http.ResponseWriter, _ *http.Request, raw []byte) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		if len(body.Messages) > 0 && body.Messages[0].Role == "system" {
			mu.Lock()
			systems = append(systems, body.Messages[0].Content)
			mu.Unlock()
		}
		fakeGridChatStream(w, "e2e/primary", map[string]any{"role": "assistant", "content": "OK."}, "stop")
	})
	h := newGridHarness(e, "pi", gridSetup{binary: e.requireHarnessBinary("pi"), fake: f, args: []string{"--hide-served-model-indicator", "--git-context"}})
	h.setPiEnv()
	extension := filepath.Join(h.configDir, "extensions", "baseten-git-context.ts")
	e.FileExists(extension)
	e.NoFileExists(filepath.Join(h.configDir, "extensions", "baseten-served-model.ts"))
	prompt := func(dir string) string {
		stdout, _ := h.run(dir, "--print", "--no-session", "Reply with OK.")
		e.Equal("OK.", strings.TrimSpace(stdout))
		mu.Lock()
		defer mu.Unlock()
		e.NotEmpty(systems, "pi sent no system prompt")
		return systems[len(systems)-1]
	}
	git := func(dir string, args ...string) {
		command := exec.Command("git", args...)
		command.Dir = dir
		command.Env = h.environ()
		out, err := command.CombinedOutput()
		e.NoError(err, "git %s: %s", strings.Join(args, " "), out)
	}

	e.NotContains(prompt(e.T.TempDir()), "repo=", "outside a repository")
	fresh := e.T.TempDir()
	git(fresh, "init", "-q", "-b", "main")
	e.Contains(prompt(fresh), "<baseten_git_context>\nrepo= branch=main commit=\n</baseten_git_context>", "a repository without commits or an origin")
	full := e.T.TempDir()
	want := h.initGitRepo(full)
	shown := prompt(full)
	e.Contains(shown, "<baseten_git_context>\n"+want+"\n</baseten_git_context>")
	e.NotContains(shown, "secret", "the origin's credentials reach the model")

	ctx, cancel := e.timeout(defaultCLITimeout)
	defer cancel()
	_, errOut, err := e.cliRetryOn500(ctx, "grid", "teardown", "--harness", "pi", "--config-dir", h.configDir, "--yes")
	e.NoError(err, "stderr: %s", errOut)
	e.NoFileExists(extension)
}

// piServedModel checks the entries Pi's extension adds to a session naming
// the model an intelligent route served, the variable that turns them off, and
// that hiding the indicator removes the extension.
func piServedModel(e *e2eEnv) {
	e.T.Parallel()
	f := newFakeGrid(e, piServedModelGateway)
	router := map[string]any{"type": "INTELLIGENT", "route_classifier": map[string]any{"id": "general-v1", "display_name": "General"}, "tradeoff": "balanced"}
	f.setRoutes(
		f.route("route-primary", "e2e/primary", "Primary", fakeGridRouteMetadata, map[string]any{"type": "BASETEN_MODEL_API", "model": "deepseek"}),
		f.route("route-auto", "e2e/auto", "Auto (Baseten Internal Dogfooding)", fakeGridMessagesFirstMetadata, router),
		// A display name the extension must escape.
		f.route("route-code", "e2e/code", `Code "beta" \ 'x' </script>`, fakeGridMessagesFirstMetadata, router),
	)
	setup := gridSetup{binary: e.requireHarnessBinary("pi"), fake: f, args: []string{"--primary-route-id", "route-auto"}}
	h := newGridHarness(e, "pi", setup)
	h.setPiEnv()
	h.piLogHelper()
	e.Equal(map[string]any{"defaultProvider": "baseten-harness", "defaultModel": "e2e/auto"}, e.gridReadJSON(filepath.Join(h.configDir, "settings.json")))
	extension := filepath.Join(h.configDir, "extensions", "baseten-served-model.ts")
	e.FileExists(extension)

	work := e.T.TempDir()
	e.NoError(os.WriteFile(filepath.Join(work, "notes.txt"), []byte("hello\n"), 0o600))
	type command struct {
		Type     string `json:"type"`
		Message  string `json:"message,omitempty"`
		Provider string `json:"provider,omitempty"`
		ModelID  string `json:"modelId,omitempty"`
	}
	prompt := func(message string) command { return command{Type: "prompt", Message: message} }
	use := func(model string) command {
		return command{Type: "set_model", Provider: "baseten-harness", ModelID: model}
	}
	// session drives Pi over RPC, waiting for each command to finish.
	session := func(env string, args []string, commands ...command) {
		ctx, cancel := e.timeout(gridHarnessTimeout())
		defer cancel()
		run := gridCommandContext(ctx, h.binary, append([]string{"--mode", "rpc"}, args...)...)
		run.Dir = work
		run.Env = append(h.environ(), env)
		var stderr syncBuffer
		run.Stderr = &stderr
		stdin, err := run.StdinPipe()
		e.NoError(err)
		stdout, err := run.StdoutPipe()
		e.NoError(err)
		e.NoError(run.Start())
		lines := bufio.NewReader(stdout)
		for _, c := range commands {
			raw, err := json.Marshal(c)
			e.NoError(err)
			_, err = stdin.Write(append(raw, '\n'))
			e.NoError(err)
			for done := false; !done; {
				line, err := lines.ReadBytes('\n')
				e.NoError(err, "pi stopped before finishing %s: %s", c.Type, stderr.String())
				var event struct {
					Type    string `json:"type"`
					Command string `json:"command"`
					Success bool   `json:"success"`
					Error   string `json:"error"`
				}
				if json.Unmarshal(line, &event) != nil {
					continue
				}
				e.NotEqual("extension_error", event.Type, string(line))
				e.False(event.Type == "response" && !event.Success, event.Error)
				done = (c.Type == "prompt" && event.Type == "agent_settled") || (c.Type != "prompt" && event.Type == "response" && event.Command == c.Type)
			}
		}
		e.NoError(stdin.Close())
		e.NoError(run.Wait(), stderr.String())
	}
	// transcript summarizes the session file, one string per entry.
	transcript := func() []string {
		files, err := filepath.Glob(filepath.Join(h.configDir, "sessions", "*", "*.jsonl"))
		e.NoError(err)
		e.Len(files, 1)
		raw, err := os.ReadFile(files[0])
		e.NoError(err)
		var entries []string
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var entry struct {
				Type       string `json:"type"`
				CustomType string `json:"customType"`
				Data       struct {
					Label string `json:"label"`
				} `json:"data"`
				Message struct {
					Role          string `json:"role"`
					ResponseModel string `json:"responseModel"`
				} `json:"message"`
			}
			e.NoError(json.Unmarshal([]byte(line), &entry))
			switch {
			case entry.Type == "custom":
				entries = append(entries, entry.CustomType+": "+entry.Data.Label)
			case entry.Type == "message" && entry.Message.Role != "system":
				entries = append(entries, strings.TrimSpace(entry.Message.Role+" "+entry.Message.ResponseModel))
			}
		}
		return entries
	}
	label := "Auto (Baseten Internal Dogfooding) → e2e/served-final"
	// render resumes the session in a terminal and returns the screen once the
	// response to last, and the label when shown is set, appear. Windows has no
	// pseudo-terminal to drive.
	render := func(last string, shown bool, env ...string) string {
		ctx, cancel := e.timeout(gridHarnessTimeout())
		defer cancel()
		run := gridCommandContext(ctx, h.binary, "--continue")
		run.Dir = work
		run.Env = append(h.environ(), append([]string{"TERM=xterm-256color"}, env...)...)
		terminal, err := pty.StartWithSize(run, &pty.Winsize{Rows: 60, Cols: 200})
		e.NoError(err)
		screen := newGridScreen(200, 60)
		go func() { _, _ = io.Copy(screen, terminal) }()
		ready := func() bool {
			text := screen.String()
			at := strings.LastIndex(text, last)
			return at >= 0 && strings.Contains(text[at:], "Done reading.") && (!shown || strings.Contains(text[at:], label))
		}
		e.EventuallyWithT(func(c *assert.CollectT) {
			assert.True(c, ready(), "pi never rendered the resumed session\n%s", screen)
		}, gridHarnessTimeout(), 100*time.Millisecond)
		_ = run.Process.Kill()
		_ = run.Wait()
		_ = terminal.Close()
		return screen.String()
	}
	served := "baseten-served-model: " + label
	routed := func(entries ...string) []string {
		return append([]string{"user", "assistant e2e/served-step", "toolResult", "assistant e2e/served-final"}, entries...)
	}
	primary := []string{"user", "assistant e2e/served-z", "toolResult", "assistant e2e/served-z"}

	// One entry per intelligent route prompt, after its final response, naming
	// the model that served that response.
	session("", nil, command{Type: "get_state"}, prompt("Summarize notes.txt."), use("e2e/primary"), prompt("Summarize notes.txt again."), use("e2e/auto"), prompt("Summarize notes.txt once more."))
	want := slices.Concat(routed(served), primary, routed(served))
	e.Equal(want, transcript())
	if runtime.GOOS != "windows" {
		e.Contains(render("Summarize notes.txt once more.", true), label, "a resumed session renders the entries")
	}

	for _, off := range []string{"0", "false"} {
		session("BASETEN_PI_SERVED_MODEL="+off, []string{"--continue"}, prompt("Summarize notes.txt with the display "+off+"."))
		want = append(want, routed()...)
		e.Equal(want, transcript(), "BASETEN_PI_SERVED_MODEL=%s adds no entry", off)
		if runtime.GOOS != "windows" {
			rendered := render("Summarize notes.txt with the display "+off+".", false, "BASETEN_PI_SERVED_MODEL="+off)
			e.NotContains(rendered[strings.LastIndex(rendered, "with the display "+off):], label, "BASETEN_PI_SERVED_MODEL=%s renders no entry", off)
		}
	}
	session("BASETEN_PI_SERVED_MODEL=1", []string{"--continue"}, prompt("Summarize notes.txt with the display on."))
	want = append(want, routed(served)...)
	e.Equal(want, transcript())

	e.mustCLI("grid", "setup", "--harness", "pi", "--config-dir", h.configDir, "--primary-route-id", "route-auto", "--yes", "--hide-served-model-indicator")
	e.NoFileExists(extension)
	session("", []string{"--continue"}, prompt("Summarize notes.txt without the extension."))
	want = append(want, routed()...)
	e.Equal(want, transcript())
	if runtime.GOOS != "windows" {
		orphaned := render("Summarize notes.txt without the extension.", false)
		e.NotContains(orphaned, label, "entries left by a removed extension are not shown")
		e.NotContains(orphaned, "baseten-served-model")
	}

	var models []string
	requests := f.received()
	for _, r := range requests {
		models = append(models, r.Model)
		for _, leak := range []string{"baseten-served-model", "→", `→`, "e2e/served"} {
			e.NotContains(r.Body, leak, "entries never reach the model")
		}
	}
	e.Equal(slices.Concat(slices.Repeat([]string{"e2e/auto"}, 2), slices.Repeat([]string{"e2e/primary"}, 2), slices.Repeat([]string{"e2e/auto"}, 10)), models)
	e.Contains(requests[len(requests)-1].Body, "Done reading.", "later requests carry the earlier responses")
}

// setPiEnv keeps Pi from reaching anything but the routes.
func (h *gridHarness) setPiEnv() {
	h.e.setenv("PI_OFFLINE", "1")
	h.e.setenv("PI_TELEMETRY", "0")
}

// piLogHelper makes the credential helper setup gave Pi log each run's stderr,
// exit code and duration, and prints that log when the test fails. Windows
// only, where Pi intermittently fails to get a key from the helper, and Pi
// discards the helper's stderr.
// TODO: Remove once the Windows CI failure is understood.
func (h *gridHarness) piLogHelper() {
	if runtime.GOOS != "windows" {
		return
	}
	e := h.e
	models := filepath.Join(h.configDir, "models.json")
	config := e.gridReadJSON(models)
	providers, _ := config["providers"].(map[string]any)
	provider, _ := providers["baseten-harness"].(map[string]any)
	command, _ := provider["apiKey"].(string)
	e.True(strings.HasPrefix(command, "!"), "Pi's apiKey is not a helper command: %q", command)
	// Pi runs the helper with Git Bash, which reads forward-slash paths.
	log := filepath.ToSlash(filepath.Join(h.home, "pi-helper.log"))
	script := filepath.Join(h.home, "pi-helper.sh")
	e.NoError(os.WriteFile(script, []byte("start=$(date +%s%N)\n"+
		command[1:]+" 2>>'"+log+"'\n"+
		"code=$?\n"+
		"echo \"exit $code after $(( ($(date +%s%N) - start) / 1000000 ))ms\" >>'"+log+"'\n"+
		"exit $code\n"), 0o700))
	provider["apiKey"] = "!bash '" + filepath.ToSlash(script) + "'"
	raw, err := json.Marshal(config)
	e.NoError(err)
	e.NoError(os.WriteFile(models, raw, 0o600))
	e.T.Cleanup(func() {
		if e.T.Failed() {
			runs, _ := os.ReadFile(filepath.FromSlash(log))
			e.T.Logf("Pi credential helper runs:\n%s", runs)
		}
	})
}

// piServedModelGateway answers Pi as intelligent routes would. Each prompt
// first reads notes.txt with a tool, then answers. e2e/auto serves the step
// with e2e/served-step and the answer with e2e/served-final, and e2e/primary
// serves both with e2e/served-z.
func piServedModelGateway(w http.ResponseWriter, r *http.Request, raw []byte) {
	if r.URL.Path != "/v1/chat/completions" && r.URL.Path != "/v1/messages" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &body)
	final := len(body.Messages) > 0 && (body.Messages[len(body.Messages)-1].Role == "tool" || bytes.Contains(body.Messages[len(body.Messages)-1].Content, []byte(`"tool_result"`)))
	served := map[bool]map[string]string{
		false: {"e2e/auto": "e2e/served-step", "e2e/primary": "e2e/served-z"},
		true:  {"e2e/auto": "e2e/served-final", "e2e/primary": "e2e/served-z"},
	}[final][body.Model]
	if r.URL.Path == "/v1/messages" {
		text := "Reading notes."
		if final {
			text = "Done reading."
		}
		fakeGridMessagesStream(w, served, text, !final)
		return
	}
	if final {
		fakeGridChatStream(w, served, map[string]any{"role": "assistant", "content": "Done reading."}, "stop")
		return
	}
	fakeGridChatStream(w, served, map[string]any{"role": "assistant", "content": "Reading notes.", "tool_calls": []any{map[string]any{"index": 0, "id": "call_read", "type": "function",
		"function": map[string]any{"name": "read", "arguments": `{"path":"notes.txt"}`}}}}, "tool_calls")
}
