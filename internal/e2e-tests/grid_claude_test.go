package e2etests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestE2EGridClaude covers Claude Code set up by `grid setup`.
func TestE2EGridClaude(t *testing.T) {
	e := newE2E(t)
	e.requireHarnessBinary("claude")
	// Claude Code calls only Messages API routes, so it switches between
	// Baseten and Anthropic.
	e.run("SwitchBasetenToAnthropic", gridDirection{gridBaseten, gridAnthropic}.claudeSwitch)
	e.run("SwitchAnthropicToBaseten", gridDirection{gridAnthropic, gridBaseten}.claudeSwitch)
	e.run("Request", claudeRequest)
	e.run("ServedModel", claudeServedModel)
}

// claudeSwitch switches routes within one Claude Code session.
func (d gridDirection) claudeSwitch(e *e2eEnv) {
	e.T.Parallel()
	h := newGridHarness(e, "claude", gridSetup{binary: e.requireHarnessBinary("claude")})

	// The models setup offered in the model picker, with the effort ceiling it
	// set for each.
	data := e.gridReadJSON(filepath.Join(h.configDir, "settings.json"))
	settings, _ := data["modelSettings"].(map[string]any)
	picker, _ := data["modelPicker"].(map[string]any)
	options, _ := picker["options"].([]any)
	var models []gridModel
	for _, option := range options {
		row, _ := option.(map[string]any)
		id, _ := row["model"].(string)
		if id == "" {
			continue
		}
		effort, _ := settings[id].(map[string]any)
		ceiling, _ := effort["maxEffortLevel"].(string)
		models = append(models, gridModel{id: id, route: strings.TrimSuffix(id, "[1m]"), levels: gridLevels(ceiling)})
	}
	h.classify(models)

	gridSwitch{
		h:            h,
		need:         gridReasoning,
		searchClass:  gridBaseten,
		searchFirst:  " First, use the WebSearch tool to look up the version number of the latest stable release of Python. Do not answer it from memory.",
		searchSecond: " First, use the WebSearch tool to look up the latest stable major version of Node.js. Do not answer it from memory.",
		turn:         h.claudeTurn,
	}.run(d)
}

// claudeTurn runs one Claude Code turn of a switch, resuming session unless
// it is empty, and asserts it reasoned, ran a tool besides WebSearch, and
// searched when asked to.
func (h *gridHarness) claudeTurn(dir string, model gridModel, session string, search bool, prompt string) string {
	e := h.e
	e.T.Helper()
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "acceptEdits", "--allowedTools", "WebSearch", "--model", model.id}
	if session != "" {
		args = append(args, "--resume", session)
	}
	stdout, stderr := h.run(dir, append(args, prompt)...)
	e.gridAssertNoAPIError(stdout + stderr)
	objects := gridJSONObjects(stdout)
	results := gridEventsOf(objects, "result")
	e.NotEmpty(results, "claude wrote no result event\nstdout:\n%s", stdout)
	result := results[len(results)-1]
	e.Equal(false, result["is_error"], "claude's result is an error\nstdout:\n%s", stdout)
	var tools []string
	thinking := 0
	for _, event := range gridEventsOf(objects, "assistant") {
		message, _ := event["message"].(map[string]any)
		content, _ := message["content"].([]any)
		for _, item := range content {
			block, _ := item.(map[string]any)
			switch block["type"] {
			case "tool_use":
				name, _ := block["name"].(string)
				tools = append(tools, name)
			case "thinking":
				thinking++
			}
		}
	}
	e.step("claude %s: tools %v, thinking blocks %d", model.id, tools, thinking)
	e.Positive(thinking, "claude showed no thinking on %s\nstdout:\n%s", model.id, stdout)
	e.True(slices.ContainsFunc(tools, func(tool string) bool { return tool != "WebSearch" }), "claude ran no tool besides WebSearch\nstdout:\n%s", stdout)
	if search {
		e.Contains(tools, "WebSearch", "claude never searched the web\nstdout:\n%s", stdout)
	}
	sessionID, _ := result["session_id"].(string)
	e.NotEmpty(sessionID, "claude's result has no session_id\nstdout:\n%s", stdout)
	return sessionID
}

// claudeRequest checks what Claude Code sends a route. Beyond what every
// harness sends, it marks each request's class and carries the git context.
func claudeRequest(e *e2eEnv) {
	e.T.Parallel()
	f := newFakeGrid(e, nil)
	h := newGridHarness(e, "claude", gridSetup{binary: e.requireHarnessBinary("claude"), fake: f, args: []string{"--git-context"}})
	requests := h.checkRequest(f, "claude-code", true, "-p", "Reply with OK.")
	e.True(slices.ContainsFunc(requests, func(r fakeGridRequest) bool { return r.Header.Get("x-claude-code-request-class") != "" }),
		"no request carried x-claude-code-request-class")
}

// claudeServedModel checks that Claude Code names the model an intelligent
// route served, in the Stop hook and the status line setup installed.
func claudeServedModel(e *e2eEnv) {
	e.T.Parallel()
	f := newFakeGrid(e, claudeServedModelGateway)
	metadata := map[string]any{"context_window": 1000000}
	for key, value := range fakeGridMessagesFirstMetadata {
		if _, ok := metadata[key]; !ok {
			metadata[key] = value
		}
	}
	f.setRoutes(f.route("route-auto", "e2e/auto", "Auto", metadata,
		map[string]any{"type": "INTELLIGENT", "route_classifier": map[string]any{"id": "general-v1", "display_name": "General"}, "tradeoff": "balanced"}))
	h := newGridHarness(e, "claude", gridSetup{binary: e.requireHarnessBinary("claude"), fake: f})
	work := e.T.TempDir()
	// Each turn returns the stream and the systemMessage of every Stop hook
	// response, which --include-hook-events puts in it.
	turn := func(args ...string) (string, []string) {
		stdout, _ := h.run(work, append([]string{"-p", "--output-format", "stream-json", "--verbose", "--include-hook-events"}, args...)...)
		var messages []string
		gridWalkObjects(gridJSONObjects(stdout), func(object map[string]any) {
			if kind, _ := object["subtype"].(string); kind != "hook_response" {
				return
			}
			text, _ := object["stdout"].(string)
			for _, line := range strings.Split(text, "\n") {
				var output struct {
					SystemMessage string `json:"systemMessage"`
				}
				if json.Unmarshal([]byte(strings.TrimSpace(line)), &output) == nil && output.SystemMessage != "" {
					messages = append(messages, output.SystemMessage)
				}
			}
		})
		return stdout, messages
	}

	// Setup names the served model in a status line. Windows runs status lines
	// without a shell, so when the CLI's path needs quoting, as this one's
	// space does, setup uses a Stop hook there instead.
	settingsPath := filepath.Join(h.configDir, "settings.json")
	settings := e.gridReadJSON(settingsPath)
	statusLine, _ := settings["statusLine"].(map[string]any)
	if runtime.GOOS == "windows" {
		e.Nil(statusLine, "setup wrote a status line that Windows cannot run")
		stdout, messages := turn("Reply with OK.")
		e.Equal([]string{"Served by e2e/served-x via Auto"}, messages, "stdout:\n%s", stdout)
		stdout, messages = turn("--continue", "Reply again.")
		e.Equal([]string{"Served by e2e/served-y via Auto"}, messages, "stdout:\n%s", stdout)

		// BASETEN_CLAUDE_SERVED_MODEL=0 turns the indicator off.
		env, _ := settings["env"].(map[string]any)
		e.NotNil(env, "setup wrote no env")
		env["BASETEN_CLAUDE_SERVED_MODEL"] = "0"
		raw, err := json.Marshal(settings)
		e.NoError(err)
		e.NoError(os.WriteFile(settingsPath, raw, 0o600))
		stdout, messages = turn("--continue", "Reply once more.")
		e.Empty(messages, "stdout:\n%s", stdout)
	} else {
		command, _ := statusLine["command"].(string)
		e.NotEmpty(command, "setup wrote no status line command")
		// show runs the status line as Claude Code does, for the session's
		// transcript.
		show := func(env []string) string {
			transcripts, err := filepath.Glob(filepath.Join(h.configDir, "projects", "*", "*.jsonl"))
			e.NoError(err)
			e.Len(transcripts, 1)
			input, err := json.Marshal(map[string]any{"transcript_path": transcripts[0]})
			e.NoError(err)
			run := exec.Command("sh", "-c", command)
			run.Env = append(h.environ(), env...)
			run.Stdin = bytes.NewReader(input)
			out, err := run.CombinedOutput()
			e.NoError(err, "status line %s: %s", command, out)
			return string(out)
		}
		stdout, messages := turn("Reply with OK.")
		e.Empty(messages, "setup left a Stop hook beside its status line\nstdout:\n%s", stdout)
		e.Equal("Auto → e2e/served-x\n", show(nil))
		stdout, messages = turn("--continue", "Reply again.")
		e.Empty(messages, "setup left a Stop hook beside its status line\nstdout:\n%s", stdout)
		e.Equal("Auto → e2e/served-y\n", show(nil))

		// BASETEN_CLAUDE_SERVED_MODEL=0 turns the indicator off.
		e.Empty(show([]string{"BASETEN_CLAUDE_SERVED_MODEL=0"}))
	}
	e.True(slices.ContainsFunc(f.received(), func(r fakeGridRequest) bool { return r.Model == "e2e/auto" }), "claude never asked for e2e/auto")
}

// claudeServedModelGateway answers Claude Code as an intelligent route would,
// naming e2e/served-x as the model that served it, or e2e/served-y once asked
// to reply again.
func claudeServedModelGateway(w http.ResponseWriter, r *http.Request, raw []byte) {
	var body struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(raw, &body)
	texts, model := []string{"Checking.", "Done."}, "e2e/served-x"
	if bytes.Contains(raw, []byte("Reply again.")) {
		model = "e2e/served-y"
	}
	message := map[string]any{"id": "msg_served", "type": "message", "role": "assistant", "model": model,
		"stop_reason": "end_turn", "stop_sequence": nil, "usage": map[string]any{"input_tokens": 5, "output_tokens": 5}}
	switch {
	case r.URL.Path == "/v1/messages/count_tokens":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"input_tokens": 5})
	case r.URL.Path != "/v1/messages":
		http.NotFound(w, r)
	case !body.Stream:
		var content []any
		for _, text := range texts {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		message["content"] = content
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(message)
	default:
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(name string, data map[string]any) {
			raw, _ := json.Marshal(data)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
		}
		message["content"], message["stop_reason"] = []any{}, nil
		event("message_start", map[string]any{"type": "message_start", "message": message})
		for i, text := range texts {
			event("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": text}})
			event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
		}
		event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}})
		event("message_stop", map[string]any{"type": "message_stop"})
	}
}
