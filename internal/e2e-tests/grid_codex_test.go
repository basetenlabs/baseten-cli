package e2etests

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// TestE2EGridCodex covers Codex set up by `grid setup`.
func TestE2EGridCodex(t *testing.T) {
	e := newE2E(t)
	e.requireHarnessBinary("codex")
	// Codex calls only Responses API routes, so it switches between Baseten
	// and OpenAI.
	e.run("SwitchBasetenToOpenAI", gridDirection{gridBaseten, gridOpenAI}.codexSwitch)
	e.run("SwitchOpenAIToBaseten", gridDirection{gridOpenAI, gridBaseten}.codexSwitch)
	e.run("Request", codexRequest)
}

// codexSwitch switches routes within one Codex session.
func (d gridDirection) codexSwitch(e *e2eEnv) {
	e.T.Parallel()
	h := newGridHarness(e, "codex", gridSetup{binary: e.requireHarnessBinary("codex")})

	// The models setup put in the catalog config.toml points at, with the
	// reasoning efforts it offers for each.
	data, err := os.ReadFile(filepath.Join(h.configDir, "config.toml"))
	e.NoError(err)
	var config struct {
		ModelCatalogJSON string `toml:"model_catalog_json"`
	}
	e.NoError(toml.Unmarshal(data, &config))
	e.NotEmpty(config.ModelCatalogJSON, "config.toml has no model_catalog_json")
	catalog := e.gridReadJSON(config.ModelCatalogJSON)
	entries, _ := catalog["models"].([]any)
	var models []gridModel
	for _, entry := range entries {
		row, _ := entry.(map[string]any)
		slug, _ := row["slug"].(string)
		if slug == "" {
			continue
		}
		var efforts []string
		levels, _ := row["supported_reasoning_levels"].([]any)
		for _, level := range levels {
			option, _ := level.(map[string]any)
			effort, _ := option["effort"].(string)
			efforts = append(efforts, effort)
		}
		models = append(models, gridModel{id: slug, route: slug, levels: gridLevels(efforts...)})
	}
	h.classify(models)

	// Codex reports reasoning only at high effort on some routes.
	gridSwitch{
		h:            h,
		need:         gridHighEffort,
		searchClass:  gridBaseten,
		searchFirst:  " First, use web search to look up the version number of the latest stable release of Python. Do not answer it from memory.",
		searchSecond: " First, use web search to look up the latest stable major version of Node.js. Do not answer it from memory.",
		turn:         h.codexTurn,
	}.run(d)
}

// codexTurn runs one Codex turn of a switch, resuming session unless it is
// empty, and asserts it reasoned, ran a tool, and searched when asked to.
func (h *gridHarness) codexTurn(dir string, model gridModel, session string, search bool, prompt string) string {
	e := h.e
	e.T.Helper()
	args := []string{"exec"}
	if session != "" {
		args = append(args, "resume", session)
	}
	args = append(args, "--json", "--skip-git-repo-check", "-c", "sandbox_mode=danger-full-access",
		"-m", model.id, "-c", "model_reasoning_effort="+gridLevel(model))
	if search {
		args = append(args, "-c", "web_search=live")
	}
	stdout, stderr := h.run(dir, append(args, prompt)...)
	e.gridAssertNoAPIError(stdout + stderr)
	objects := gridJSONObjects(stdout)
	var items []string
	for _, event := range gridEventsOf(objects, "item.completed") {
		item, _ := event["item"].(map[string]any)
		kind, _ := item["type"].(string)
		items = append(items, kind)
	}
	reasoning := 0.0
	for _, event := range gridEventsOf(objects, "turn.completed") {
		usage, _ := event["usage"].(map[string]any)
		tokens, _ := usage["reasoning_output_tokens"].(float64)
		reasoning += tokens
	}
	e.step("codex %s: completed items %v, reasoning tokens %v", model.id, items, reasoning)
	e.Positive(reasoning, "codex reported no reasoning tokens on %s\nstdout:\n%s", model.id, stdout)
	e.True(slices.ContainsFunc(items, func(kind string) bool { return kind == "command_execution" || kind == "file_change" }),
		"codex completed no tool call\nstdout:\n%s", stdout)
	if search {
		searched := false
		gridWalkObjects(objects, func(object map[string]any) {
			kind, _ := object["type"].(string)
			searched = searched || strings.Contains(kind, "web_search")
		})
		e.True(searched, "codex never searched the web\nstdout:\n%s", stdout)
	}
	thread := ""
	gridWalkObjects(objects, func(object map[string]any) {
		if id, _ := object["thread_id"].(string); thread == "" {
			thread = id
		}
	})
	thread = cmp.Or(session, thread)
	e.NotEmpty(thread, "codex reported no thread_id\nstdout:\n%s", stdout)
	return thread
}

// codexRequest checks what Codex sends a route.
func codexRequest(e *e2eEnv) {
	e.T.Parallel()
	f := newFakeGrid(e, nil)
	h := newGridHarness(e, "codex", gridSetup{binary: e.requireHarnessBinary("codex"), fake: f})
	h.checkRequest(f, "codex", false, "exec", "--skip-git-repo-check", "Reply with OK.")
}
