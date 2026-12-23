package e2etests

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hinshun/vt10x"
)

// Every grid harness test runs a real harness binary against routes that
// `grid setup`, run by the built CLI, configured in a home of its own. Live
// tests use the e2e account's routes. Fake tests use a local management API and
// gateway, so they can script responses and see every request.

// gridProfile is the profile each harness's CLI logs in to. Each harness has
// its own config dir, so the name never collides.
const gridProfile = "e2e"

// gridCommandContext makes the command that runs a harness. Windows replaces
// it, since npm installs harnesses there as `.cmd` shims.
var gridCommandContext = exec.CommandContext

// gridHarnessTimeout bounds one harness run.
func gridHarnessTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 5 * time.Minute
	}
	return 150 * time.Second
}

// requireHarnessBinary returns the named harness from PATH, failing the test
// when it is not installed.
func (e *e2eEnv) requireHarnessBinary(name string) string {
	e.T.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		e.T.Fatalf("%s is not on PATH, and the grid e2e tests need it: %v", name, err)
	}
	return path
}

// requireOpenCode2Binary returns the OpenCode 2 executable named by
// BASETEN_TEST_OPENCODE2. OpenCode 1 and 2 both install `opencode`, so OpenCode
// 2 lives outside PATH.
func (e *e2eEnv) requireOpenCode2Binary() string {
	e.T.Helper()
	binary := os.Getenv("BASETEN_TEST_OPENCODE2")
	if binary == "" {
		e.T.Fatal("BASETEN_TEST_OPENCODE2 must name the OpenCode 2 executable")
	}
	_, err := os.Stat(binary)
	e.NoError(err, "BASETEN_TEST_OPENCODE2")
	return binary
}

// gridHarness is one harness set up by `grid setup` in a home of its own.
type gridHarness struct {
	e      *e2eEnv
	name   string
	binary string
	// prefix starts every run's arguments.
	prefix    []string
	home      string
	configDir string
	// models are the routes setup configured, for live tests to pick from.
	models []gridModel
	// fake is the fake grid it was set up with, or nil for the e2e account.
	fake *fakeGrid
}

// gridSetup configures [newGridHarness].
type gridSetup struct {
	// binary is the harness executable. Its directory leads PATH, so setup
	// detects this install.
	binary string
	prefix []string
	// seed is files written into the config dir before setup, by name.
	seed map[string]string
	// args are added to `grid setup`.
	args []string
	// fake, when set, is the management API and gateway in place of the e2e
	// account's.
	fake *fakeGrid
}

// gridConfigDir is where a harness keeps its settings under home.
func gridConfigDir(name, home string) string {
	switch name {
	case "claude":
		return filepath.Join(home, ".claude")
	case "codex":
		return filepath.Join(home, ".codex")
	case "opencode":
		return filepath.Join(home, ".config", "opencode")
	case "pi":
		return filepath.Join(home, ".pi", "agent")
	case "omp":
		return filepath.Join(home, ".omp", "agent")
	}
	panic("unknown harness " + name)
}

// newGridHarness logs the CLI in to a profile, as a user would, and runs `grid
// setup` for the named harness. The harness then gets its credential by
// running the CLI's `grid token` itself. Cleanup tears the setup down.
func newGridHarness(e *e2eEnv, name string, s gridSetup) *gridHarness {
	e.T.Helper()
	home := e.T.TempDir()
	h := &gridHarness{e: e, name: name, binary: s.binary, prefix: s.prefix, home: home, configDir: gridConfigDir(name, home), fake: s.fake}
	if name == "omp" {
		// omp's shell tool starts a daemon that outlives omp by several seconds.
		// Windows can't remove the files it has open until it exits.
		e.T.Cleanup(func() {
			deadline := time.Now().Add(time.Minute)
			for os.RemoveAll(filepath.Join(home, ".omp")) != nil && time.Now().Before(deadline) {
				time.Sleep(200 * time.Millisecond)
			}
		})
	}
	tmp := filepath.Join(home, "tmp")
	e.NoError(os.MkdirAll(tmp, 0o700))

	// A profile, not BASETEN_API_KEY, so setup installs the credential helper.
	e.unsetenv("BASETEN_API_KEY")
	e.configDir = e.T.TempDir()
	e.setenv("BASETEN_CONFIG_DIR", e.configDir)
	remote, apiKey := e2eRemoteURL, e2eAPIKey
	if s.fake != nil {
		remote, apiKey = s.fake.api.URL, fakeGridAPIKey
		e.setenv("BASETEN_MANAGEMENT_API_URL_OVERRIDE", s.fake.api.URL)
	}
	e.setenv("BASETEN_REMOTE_URL", remote)
	// omp reads Pi's variable too, but only for its default profile. Empty
	// leaves omp to find its own directory, as it does for a user.
	piDir := gridConfigDir("pi", home)
	if name == "omp" {
		piDir = ""
	}
	path := strings.Join([]string{filepath.Dir(e2eBinary), filepath.Dir(s.binary), os.Getenv("PATH")}, string(os.PathListSeparator))
	for key, value := range map[string]string{
		"PATH":                path,
		"HOME":                home,
		"USERPROFILE":         home,
		"CLAUDE_CONFIG_DIR":   gridConfigDir("claude", home),
		"CODEX_HOME":          gridConfigDir("codex", home),
		"PI_CODING_AGENT_DIR": piDir,
		"PI_CONFIG_DIR":       ".omp",
		"OMP_PROFILE":         "",
		"PI_PROFILE":          "",
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"XDG_DATA_HOME":       filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":      filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME":      filepath.Join(home, ".cache"),
		"APPDATA":             filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA":        filepath.Join(home, "AppData", "Local"),
		"TMPDIR":              tmp,
		"TEMP":                tmp,
		"TMP":                 tmp,
		"DISABLE_AUTOUPDATER": "1",
		"DISABLE_TELEMETRY":   "1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
	} {
		e.setenv(key, value)
	}
	for file, content := range s.seed {
		path := filepath.Join(h.configDir, file)
		e.NoError(os.MkdirAll(filepath.Dir(path), 0o700))
		e.NoError(os.WriteFile(path, []byte(content), 0o600))
	}

	e.mustCLIStdin(apiKey+"\n", "auth", "login", "--with-api-key", "--insecure-storage", "--profile", gridProfile, "--remote-url", remote)
	keyName := "cli-e2e-" + randomSuffix(e.T)[:8]
	e.T.Cleanup(func() { h.tearDown(keyName, s.fake == nil) })
	e.mustCLI(append([]string{"grid", "setup", "--harness", name, "--config-dir", h.configDir, "--key-name", keyName, "--yes"}, s.args...)...)
	e.step("%s set up in %s", name, h.configDir)
	return h
}

// tearDown runs `grid teardown`, which deletes the Grid API key setup created
// for a harness that cannot run the credential helper. On the e2e account it
// also fails the test, and deletes the key, if teardown left one.
func (h *gridHarness) tearDown(keyName string, live bool) {
	e := h.e
	ctx, cancel := e.cleanupTimeout(time.Minute)
	defer cancel()
	if _, errOut, err := e.cliRetryOn500(ctx, "grid", "teardown", "--harness", h.name, "--config-dir", h.configDir, "--yes"); err != nil {
		e.T.Errorf("%v\nstderr: %s", err, errOut)
	}
	if !live {
		return
	}
	out, errOut, err := e.cliCtx(ctx, "org", "api-key", "list", "--output", "json")
	if err != nil {
		e.T.Errorf("%v\nstderr: %s", err, errOut)
		return
	}
	var listed struct {
		Keys []struct {
			Name *string `json:"name"`
		} `json:"keys"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		e.T.Errorf("parsing the API key list: %v", err)
		return
	}
	if slices.ContainsFunc(listed.Keys, func(key struct {
		Name *string `json:"name"`
	}) bool {
		return key.Name != nil && *key.Name == keyName
	}) {
		e.T.Errorf("grid teardown left Grid API key %s", keyName)
		if _, errOut, err := e.cliRetryOn500(ctx, "org", "api-key", "delete", "--name", keyName); err != nil {
			e.T.Errorf("%v\nstderr: %s", err, errOut)
		}
	}
}

// environ is what the harness runs with. It is built from scratch rather than
// inherited, so a provider credential in this process's environment cannot
// make a harness pass for the wrong reason.
func (h *gridHarness) environ() []string {
	var env []string
	for _, name := range []string{"PATHEXT", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PROGRAMFILES", "PROGRAMDATA"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(h.e.env)) {
		env = append(env, key+"="+h.e.env[key])
	}
	return env
}

// run runs the harness in dir until it exits, failing the test unless it
// exits cleanly, and returns its output.
func (h *gridHarness) run(dir string, args ...string) (stdout, stderr string) {
	h.e.T.Helper()
	stdout, stderr, err := h.runUntil(dir, nil, args...)
	if err != nil {
		h.e.T.Fatalf("%s: %v\nstdout:\n%s\nstderr:\n%s", h.name, err, stdout, stderr)
	}
	return stdout, stderr
}

// runUntil runs the harness in dir until it exits or, when until is set, until
// it reports true, and then stops the harness. Stopping it that way is not an
// error.
//
// omp gives its credential helper a fixed 10 seconds, which just starting the
// CLI can outlast on a busy Windows runner, and then exits before calling a
// model. It runs once more when that happens, and the fake grid forgets the
// first run's requests, which carry no credential.
func (h *gridHarness) runUntil(dir string, until func() bool, args ...string) (stdout, stderr string, err error) {
	h.e.T.Helper()
	var before int
	if h.fake != nil {
		before = len(h.fake.received())
	}
	stdout, stderr, err = h.runOnce(dir, until, args...)
	if err != nil && h.name == "omp" && strings.Contains(stderr, "No API key found for baseten-harness") {
		h.e.T.Logf("running omp again after its credential helper gave it no token")
		if h.fake != nil {
			h.fake.forgetAfter(before)
		}
		stdout, stderr, err = h.runOnce(dir, until, args...)
	}
	return stdout, stderr, err
}

// runOnce is runUntil without the second run.
func (h *gridHarness) runOnce(dir string, until func() bool, args ...string) (stdout, stderr string, err error) {
	h.e.T.Helper()
	ctx, cancel := h.e.timeout(gridHarnessTimeout())
	defer cancel()
	args = append(slices.Clone(h.prefix), args...)
	command := gridCommandContext(ctx, h.binary, args...)
	command.Dir = dir
	command.Env = h.environ()
	command.Stdin = strings.NewReader("")
	var out, errOut syncBuffer
	command.Stdout, command.Stderr = &out, &errOut
	command.Cancel = func() error {
		// Windows has no interrupt to send.
		if err := command.Process.Signal(os.Interrupt); err != nil {
			return command.Process.Kill()
		}
		return nil
	}
	command.WaitDelay = 10 * time.Second
	line := h.name + " " + strings.Join(args, " ")
	start := time.Now()
	if err := command.Start(); err != nil {
		return "", "", fmt.Errorf("%s: %w", line, err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	stopped := false
	if until != nil {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
	poll:
		for {
			select {
			case err = <-done:
				break poll
			case <-ticker.C:
				if until() {
					stopped = true
					cancel()
					err = <-done
					break poll
				}
			}
		}
	} else {
		err = <-done
	}
	elapsed := time.Since(start).Round(time.Millisecond)
	switch {
	case stopped:
		err = nil
		h.e.T.Logf("%s: stopped after %s", line, elapsed)
	case errors.Is(err, exec.ErrWaitDelay):
		// The harness exited cleanly, but a process it started, such as a
		// Windows shell, still held its output open.
		err = nil
		h.e.T.Logf("%s: ok in %s, output held open after exit", line, elapsed)
	case err != nil:
		err = fmt.Errorf("%s: %w after %s", line, err, elapsed)
		h.e.T.Log(err)
	default:
		h.e.T.Logf("%s: ok in %s", line, elapsed)
	}
	return out.String(), errOut.String(), err
}

// gridJSONObjects decodes each line of out that is a JSON object.
func gridJSONObjects(out string) []map[string]any {
	var objects []map[string]any
	for _, line := range strings.Split(out, "\n") {
		var object map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &object) == nil && object != nil {
			objects = append(objects, object)
		}
	}
	return objects
}

// gridWalkObjects visits every JSON object in objects, at any depth.
func gridWalkObjects(objects []map[string]any, visit func(map[string]any)) {
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			visit(value)
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	for _, object := range objects {
		walk(object)
	}
}

// gridEventsOf returns the top-level objects whose type is kind.
func gridEventsOf(objects []map[string]any, kind string) []map[string]any {
	var events []map[string]any
	for _, object := range objects {
		if event, _ := object["type"].(string); event == kind {
			events = append(events, object)
		}
	}
	return events
}

// gridAssertNoAPIError fails on the errors a route that rejected the
// harness's request returns, such as the one thinking broke with in #175.
func (e *e2eEnv) gridAssertNoAPIError(output string) {
	e.T.Helper()
	for _, marker := range []string{"invalid_request_error", "not supported for this model"} {
		e.NotContains(output, marker, "harness hit an API contract error")
	}
}

// gridScreen renders what a TUI writes to its terminal. A TUI repaints only
// the cells that change, so the raw stream with its escape sequences stripped
// drops the cells a repaint skipped. It also keeps every line it has shown,
// for what a TUI shows only briefly, such as a toast.
type gridScreen struct {
	mu       sync.Mutex
	terminal vt10x.Terminal
	// partial is the start of a character a read split, held until the next
	// read completes it. The terminal reports a short write for it, which
	// would stop the copy feeding the screen.
	partial []byte
	seen    []string
	known   map[string]bool
}

func newGridScreen(cols, rows int) *gridScreen {
	return &gridScreen{terminal: vt10x.New(vt10x.WithSize(cols, rows)), known: map[string]bool{}}
}

func (s *gridScreen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := append(s.partial, p...)
	// A character is at most utf8.UTFMax bytes, so only the last few can be
	// the start of one a read split.
	complete := len(data)
	for i := len(data) - 1; i >= 0 && i >= len(data)-utf8.UTFMax; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				complete = i
			}
			break
		}
	}
	s.partial = slices.Clone(data[complete:])
	if _, err := s.terminal.Write(data[:complete]); err != nil {
		return 0, err
	}
	for line := range strings.Lines(s.terminal.String()) {
		line = strings.TrimRight(line, " \n")
		if line != "" && !s.known[line] {
			s.known[line] = true
			s.seen = append(s.seen, line)
		}
	}
	return len(p), nil
}

// String is the screen as it is now.
func (s *gridScreen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminal.String()
}

// Seen is every line the screen has shown, in the order each first showed.
func (s *gridScreen) Seen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.seen, "\n")
}

// gridReadJSON decodes a JSON settings file setup wrote.
func (e *e2eEnv) gridReadJSON(path string) map[string]any {
	e.T.Helper()
	data, err := os.ReadFile(path)
	e.NoError(err)
	parsed := map[string]any{}
	e.NoError(json.Unmarshal(data, &parsed), "parsing %s", path)
	return parsed
}

// gridReadWorkspaceFile returns a file the harness was asked to write,
// without a leading byte order mark or trailing newlines. On Windows a model
// may write the file through PowerShell, which can add the mark.
func (e *e2eEnv) gridReadWorkspaceFile(dir, name string) string {
	e.T.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	e.NoError(err, "reading %s, which the harness was asked to write", name)
	return strings.TrimRight(strings.TrimPrefix(string(data), string(rune(0xFEFF))), "\r\n")
}

// initGitRepo makes dir a git repository with a commit and an origin whose URL
// carries credentials, and returns the git context line the harness should
// send, credentials stripped.
func (h *gridHarness) initGitRepo(dir string) string {
	h.e.T.Helper()
	git := func(args ...string) string {
		command := exec.Command("git", args...)
		command.Dir = dir
		command.Env = h.environ()
		out, err := command.CombinedOutput()
		h.e.NoError(err, "git %s: %s", strings.Join(args, " "), out)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "init")
	git("remote", "add", "origin", "https://user:secret@example.com/org/repo.git")
	return "repo=https://example.com/org/repo.git branch=main commit=" + git("rev-parse", "HEAD")
}

// The classes of route a live test picks from, by what serves them.
const (
	gridBaseten   = "baseten"
	gridAnthropic = "anthropic"
	gridOpenAI    = "openai"
	gridRouter    = "router"
	gridOther     = "other"
)

// gridTargetClasses maps a route's target type, or its connection's provider,
// to a class.
var gridTargetClasses = map[string]string{
	"BASETEN_MODEL_API": gridBaseten,
	"CLASSIFIER":        gridRouter,
	"INTELLIGENT":       gridRouter,
	"ANTHROPIC":         gridAnthropic,
	"OPENAI":            gridOpenAI,
}

// gridEffortLevels orders reasoning efforts from most to least.
var gridEffortLevels = []string{"max", "xhigh", "high", "medium", "low", "minimal"}

// gridModel is a route as one harness's settings name it.
type gridModel struct {
	id    string
	route string
	class string
	// levels are the reasoning efforts the harness offers for it, most first.
	levels []string
}

// gridNeed is what a test needs of a model.
type gridNeed struct {
	name string
	ok   func(gridModel) bool
}

var (
	gridReasoning  = gridNeed{"reasoning levels", func(model gridModel) bool { return len(model.levels) > 0 }}
	gridHighEffort = gridNeed{"effort high", func(model gridModel) bool { return slices.Contains(model.levels, "high") }}
)

// gridLevels orders levels from most to least effort, dropping unknown ones.
func gridLevels(levels ...string) []string {
	return slices.DeleteFunc(slices.Clone(gridEffortLevels), func(level string) bool {
		return !slices.Contains(levels, level)
	})
}

// gridLevel is the effort a thinking turn asks for. Baseten routes get at
// least high, so they reliably reason. First-party routes, which cost more,
// get medium when they offer it.
func gridLevel(model gridModel) string {
	if model.class != gridBaseten && slices.Contains(model.levels, "medium") {
		return "medium"
	}
	high := slices.Index(gridEffortLevels, "high")
	for _, level := range model.levels {
		if slices.Index(gridEffortLevels, level) >= high {
			return level
		}
	}
	return model.levels[0]
}

// classify records the models setup configured, classed by what serves each
// route on the e2e account. Only the route to [e2eModelAPI] is a Baseten route.
// Routers are their own class and never picked, since they resolve to a
// different model per request.
func (h *gridHarness) classify(models []gridModel) {
	h.e.T.Helper()
	providers := map[string]string{}
	for _, connection := range h.listItems("grid", "connection", "list") {
		id, _ := connection["id"].(string)
		config, _ := connection["config"].(map[string]any)
		providers[id], _ = config["provider"].(string)
	}
	classes := map[string]string{}
	for _, route := range h.listItems("grid", "route", "list") {
		name, _ := route["name"].(string)
		target, _ := route["target"].(map[string]any)
		kind, _ := target["type"].(string)
		if connection, ok := target["connection_id"].(string); ok {
			kind = providers[connection]
		}
		class := gridTargetClasses[kind]
		if model, _ := target["model"].(string); class == gridBaseten && model != e2eModelAPI {
			class = gridOther
		}
		classes[name] = class
	}
	for _, model := range models {
		if model.class = classes[model.route]; model.class == "" {
			model.class = gridOther
		}
		h.models = append(h.models, model)
	}
	h.e.NotEmpty(h.models, "setup configured no models for %s", h.name)
}

func (h *gridHarness) listItems(args ...string) []map[string]any {
	h.e.T.Helper()
	var list struct {
		Items []map[string]any `json:"items"`
	}
	out := h.e.mustCLI(append(args, "--output", "json")...)
	h.e.NoError(json.Unmarshal([]byte(out), &list), "stdout: %s", out)
	return list.Items
}

// pickModel returns the first model of the class that meets need, failing the
// test when the e2e account has none.
func (h *gridHarness) pickModel(class string, need gridNeed) gridModel {
	h.e.T.Helper()
	for _, model := range h.models {
		if model.class == class && need.ok(model) {
			h.e.step("%s picked %s model %s (%s)", h.name, class, model.id, need.name)
			return model
		}
	}
	var names []string
	for _, model := range h.models {
		names = append(names, model.id+" ("+model.class+")")
	}
	h.e.T.Fatalf("the e2e team has no %s route %s can use with %s, among %s", class, h.name, need.name, strings.Join(names, ", "))
	return gridModel{}
}

// gridDirection is a model switch within one session, from a route of one
// class to a route of another.
type gridDirection struct{ from, to string }

func (d gridDirection) String() string { return d.from + "-to-" + d.to }

// gridAllDirections switches between Baseten and each first-party provider,
// both ways.
var gridAllDirections = []gridDirection{
	{gridBaseten, gridAnthropic},
	{gridBaseten, gridOpenAI},
	{gridAnthropic, gridBaseten},
	{gridOpenAI, gridBaseten},
}

// gridTurn runs one turn of a switch, resuming session unless it is empty, and
// asserts what every turn must show. search is whether the prompt asks for a
// web search. It returns the session to resume.
type gridTurn func(workspace string, model gridModel, session string, search bool, prompt string) string

// gridSwitch is how a harness takes part in [gridSwitch.run].
type gridSwitch struct {
	h *gridHarness
	// need is what a model must offer to show thinking in this harness.
	need gridNeed
	// searchClass is the class of route whose turn also searches the web, empty
	// for none.
	searchClass string
	// searchFirst and searchSecond tell the harness to search, in its own
	// terms, for each phase.
	searchFirst, searchSecond string
	turn                      gridTurn
}

// run runs one session that switches routes between two turns. Each turn is
// asked to reason, since a switch carries the first route's reasoning into the
// second's history, which is where thinking has broken before. Whether a model
// actually reasons is its own choice, so only the API errors a broken switch
// causes fail the turn. Each makes one tool call, writing a file, and the
// second writes a word the first was told, which proves the session carried
// over. The turn whose route is of the search class also searches the web.
func (s gridSwitch) run(d gridDirection) {
	e := s.h.e
	e.T.Helper()
	first, second := s.h.pickModel(d.from, s.need), s.h.pickModel(d.to, s.need)
	// Plain words, since a model can drop or swap a character of a random
	// string it copies.
	written, recall := "maple-harbor", "cobalt-meadow"
	workspace := e.T.TempDir()
	search := func(class, instruction string) string {
		if class != s.searchClass {
			return ""
		}
		return instruction
	}
	session := s.turn(workspace, first, "", d.from == s.searchClass, "Do all of the following."+search(d.from, s.searchFirst)+
		" Think it through carefully: how many positive integers below 1000 are divisible by 7 or by 11, but not by both?"+
		" Then use your file writing tool to create a file named stage1.txt in the current working directory containing exactly "+written+" and nothing else."+
		" Do not just say you created it: the file must exist when you finish."+
		" Also remember the codeword "+recall+", since I will ask you to write it later.")
	e.Equal(written, e.gridReadWorkspaceFile(workspace, "stage1.txt"))
	e.step("%s resuming %s on %s", s.h.name, session, second.id)
	s.turn(workspace, second, session, d.to == s.searchClass, "Do all of the following."+search(d.to, s.searchSecond)+
		" Think it through carefully: how many positive integers below 2000 are divisible by 9 or by 13, but not by both?"+
		" Then use your file writing tool to create a file named stage2.txt in the current working directory containing exactly the codeword I asked you to remember, spelled the same way, and nothing else."+
		" Do not just say you created it: the file must exist when you finish.")
	e.Equal(recall, e.gridReadWorkspaceFile(workspace, "stage2.txt"))
}

// fakeGridAPIKey is the API key the CLI logs in with against a fake grid.
const fakeGridAPIKey = "fake-e2e-api-key"

// fakeGridKey is the Grid API key a fake grid creates for a harness that
// cannot run the credential helper.
const fakeGridKey = "fake-e2e-grid-key"

// fakeGridTeam is the team a fake grid's routes are in by default.
var fakeGridTeam = map[string]any{"id": "team-e2e", "name": "E2E", "default": true}

// fakeGridRouteMetadata describes a route every harness can use.
var fakeGridRouteMetadata = map[string]any{
	"context_window": 128000, "max_output_tokens": 4096, "input_modalities": []string{"text"}, "tools": true,
	"supported_api_formats":   map[string]any{"messages": true, "responses": true, "chat_completions": true},
	"api_formats":             []any{"chat_completions", "messages", "responses"},
	"reasoning_effort_levels": []any{"low", "medium", "high"},
}

// fakeGridMessagesFirstMetadata is fakeGridRouteMetadata preferring the
// Messages API, as Claude Code's intelligent routes do.
var fakeGridMessagesFirstMetadata = map[string]any{
	"context_window": 128000, "max_output_tokens": 4096, "input_modalities": []string{"text"}, "tools": true,
	"supported_api_formats": map[string]any{"messages": true, "responses": true, "chat_completions": true},
	"api_formats":           []any{"messages", "responses", "chat_completions"},
}

// fakeGridRequest is a request the fake gateway received.
type fakeGridRequest struct {
	Path   string
	Header http.Header
	Body   string
	// Model is the body's model, empty when it names none.
	Model string
}

// fakeGrid is a local management API and gateway for the harness behaviors a
// live account cannot show, such as headers, prompts, and which model served a
// response. Routes invoke the gateway, which records every request and answers
// with respond.
type fakeGrid struct {
	e       *e2eEnv
	api     *httptest.Server
	gateway *httptest.Server
	respond func(w http.ResponseWriter, r *http.Request, body []byte)

	mu sync.Mutex
	// teams are the teams the API lists, the default first. Every team has the
	// same routes.
	teams    []map[string]any
	routes   []map[string]any
	tokens   []string
	requests []fakeGridRequest
}

// newFakeGrid starts a fake grid with one Baseten route, e2e/primary. A nil
// respond refuses every gateway request.
func newFakeGrid(e *e2eEnv, respond func(w http.ResponseWriter, r *http.Request, body []byte)) *fakeGrid {
	e.T.Helper()
	if respond == nil {
		respond = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"fake grid gateway"}}`))
		}
	}
	f := &fakeGrid{e: e, respond: respond, teams: []map[string]any{fakeGridTeam}}
	f.gateway = httptest.NewServer(http.HandlerFunc(f.serveGateway))
	e.T.Cleanup(f.gateway.Close)
	f.api = httptest.NewServer(http.HandlerFunc(f.serveAPI))
	e.T.Cleanup(f.api.Close)
	f.setRoutes(f.route("route-primary", "e2e/primary", "Primary", fakeGridRouteMetadata, map[string]any{"type": "BASETEN_MODEL_API", "model": "deepseek"}))
	return f
}

// route is a route on the fake grid, invoking its gateway.
func (f *fakeGrid) route(id, name, display string, metadata, target map[string]any) map[string]any {
	return map[string]any{"id": id, "name": name, "display_name": display, "invoke_url": f.gateway.URL,
		"metadata": metadata, "target": target}
}

// setRoutes replaces the routes the fake grid lists.
func (f *fakeGrid) setRoutes(routes ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = routes
}

// addTeam adds a team to the ones the fake grid lists.
func (f *fakeGrid) addTeam(id, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.teams = append(f.teams, map[string]any{"id": id, "name": name, "default": false})
}

// team is the team with the given ID, or the default when id is empty. The
// caller holds mu.
func (f *fakeGrid) team(id string) map[string]any {
	if id == "" {
		return f.teams[0]
	}
	for _, team := range f.teams {
		if team["id"] == id {
			return team
		}
	}
	f.e.T.Errorf("the CLI asked the fake grid for unknown team %q", id)
	return f.teams[0]
}

func (f *fakeGrid) serveAPI(w http.ResponseWriter, r *http.Request) {
	reply := func(body any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
	page := map[string]any{"has_more": false}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/users/me":
		reply(map[string]any{"user_id": "user-e2e", "email": "e2e@example.com", "name": "E2E", "workspace_name": "E2E"})
	case "GET /v1/teams":
		reply(map[string]any{"teams": f.teams})
	case "GET /v1/grid/routes":
		team := f.team(r.URL.Query().Get("team_id"))
		var items []map[string]any
		for _, route := range f.routes {
			route = maps.Clone(route)
			route["team_id"], route["team_name"] = team["id"], team["name"]
			items = append(items, route)
		}
		reply(map[string]any{"items": items, "pagination": page})
	case "GET /v1/grid/connections":
		reply(map[string]any{"items": []any{}, "pagination": page})
	case "POST /v1/grid/token":
		var request struct {
			TeamID string `json:"team_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		team := f.team(request.TeamID)
		token := fmt.Sprintf("%s%d", fakeGridTokenPrefix(team["id"].(string)), len(f.tokens)+1)
		f.tokens = append(f.tokens, token)
		reply(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"team_id": team["id"], "team_name": team["name"]})
	case "POST /v1/teams/" + fakeGridTeam["id"].(string) + "/api_keys":
		reply(map[string]any{"api_key": fakeGridKey})
	case "GET /v1/api_keys":
		reply(map[string]any{"keys": []any{map[string]any{"prefix": fakeGridKey, "type": "GRID", "name": "fake", "team_name": fakeGridTeam["name"], "created_at": "2026-12-01T00:00:00Z"}}})
	case "DELETE /v1/api_keys/" + fakeGridKey:
		reply(map[string]any{"prefix": fakeGridKey})
	default:
		f.e.T.Logf("fake grid API has no handler for %s %s", r.Method, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"fake grid API"}`))
	}
}

func (f *fakeGrid) serveGateway(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var parsed struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &parsed)
	f.mu.Lock()
	f.requests = append(f.requests, fakeGridRequest{Path: r.URL.Path, Header: r.Header.Clone(), Body: string(body), Model: parsed.Model})
	f.mu.Unlock()
	f.respond(w, r, body)
}

// fakeGridChatStream writes a Chat Completions stream of one delta, served by
// model.
func fakeGridChatStream(w http.ResponseWriter, model string, delta map[string]any, finish string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range []map[string]any{
		{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}},
		{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}},
		{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 1, "total_tokens": 6}},
	} {
		chunk["id"], chunk["object"], chunk["created"], chunk["model"] = "chatcmpl-e2e", "chat.completion.chunk", 1, model
		raw, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

// fakeGridMessagesStream writes a Messages API stream served by model, of text
// and, when readNotes is set, a tool call reading notes.txt.
func fakeGridMessagesStream(w http.ResponseWriter, model, text string, readNotes bool) {
	message := map[string]any{"id": "msg_e2e", "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 5, "output_tokens": 1}}
	events := []map[string]any{{"type": "message_start", "message": message}}
	index := 0
	block := func(start, delta map[string]any) {
		events = append(events,
			map[string]any{"type": "content_block_start", "index": index, "content_block": start},
			map[string]any{"type": "content_block_delta", "index": index, "delta": delta},
			map[string]any{"type": "content_block_stop", "index": index})
		index++
	}
	if text != "" {
		block(map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": text})
	}
	stop := "end_turn"
	if readNotes {
		stop = "tool_use"
		block(map[string]any{"type": "tool_use", "id": "toolu_read", "name": "read", "input": map[string]any{}}, map[string]any{"type": "input_json_delta", "partial_json": `{"path":"notes.txt"}`})
	}
	events = append(events, map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": 1}}, map[string]any{"type": "message_stop"})
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		raw, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], raw)
	}
}

// received returns the gateway requests so far.
func (f *fakeGrid) received() []fakeGridRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// forgetAfter drops every gateway request after the first n.
func (f *fakeGrid) forgetAfter(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = f.requests[:n]
}

// fakeGridTokenPrefix starts every token a fake grid mints for a team, so a
// request's credential shows which team it was made as.
func fakeGridTokenPrefix(teamID string) string {
	return "fake-e2e-grid-token-" + teamID + "-"
}

// minted returns the Grid tokens the API has handed out.
func (f *fakeGrid) minted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tokens)
}

// credential is the secret a request authenticated with.
func (r fakeGridRequest) credential() string {
	if key := r.Header.Get("x-api-key"); key != "" {
		return key
	}
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// checkRequest runs the harness, with args that ask for high effort, against
// the fake grid until it asks e2e/primary for reasoning, carrying the git
// context when gitContext is set, and asserts what every such request must
// carry. The harness names itself in
// X-Baseten-Grid-Client, and authenticates with a token the CLI minted when
// the harness ran it as the credential helper, or with the Grid API key setup
// created for one that cannot. It returns the requests the harness made.
func (h *gridHarness) checkRequest(f *fakeGrid, client string, gitContext bool, args ...string) []fakeGridRequest {
	e := h.e
	e.T.Helper()
	dir := e.T.TempDir()
	var context string
	if gitContext {
		context = h.initGitRepo(dir)
	}
	asked := func(r fakeGridRequest) bool {
		return r.Model == "e2e/primary" && strings.Contains(r.Body, context)
	}
	// The harness runs asking for high effort, so its request asks for
	// reasoning, in whichever way its API format does.
	reasons := func(r fakeGridRequest) bool {
		var body map[string]any
		if json.Unmarshal([]byte(r.Body), &body) != nil {
			return false
		}
		outputConfig, _ := body["output_config"].(map[string]any)
		reasoning, _ := body["reasoning"].(map[string]any)
		switch r.Path {
		case "/v1/messages":
			return body["thinking"] != nil || outputConfig["effort"] != nil
		case "/v1/responses":
			return reasoning["effort"] != nil
		case "/v1/chat/completions":
			return body["reasoning_effort"] != nil || body["reasoning"] != nil || body["thinking"] != nil
		}
		return false
	}
	reasoned := func(r fakeGridRequest) bool { return asked(r) && reasons(r) }
	stdout, stderr, err := h.runUntil(dir, func() bool { return slices.ContainsFunc(f.received(), reasoned) }, args...)
	requests := f.received()
	if !slices.ContainsFunc(requests, asked) {
		var models []string
		for _, r := range requests {
			models = append(models, r.Model)
		}
		e.T.Fatalf("%s never asked for e2e/primary with git context %q, asking for %v (exit %v)\nstdout:\n%s\nstderr:\n%s", h.name, context, models, err, stdout, stderr)
	}
	if !slices.ContainsFunc(requests, reasoned) {
		var bodies []string
		for _, r := range slices.DeleteFunc(slices.Clone(requests), func(r fakeGridRequest) bool { return !asked(r) }) {
			bodies = append(bodies, r.Path+" "+r.Body)
		}
		e.Failf("no reasoning", "%s never asked e2e/primary for reasoning\n%s", h.name, strings.Join(bodies, "\n"))
	}
	credentials := append(f.minted(), fakeGridKey)
	for _, r := range requests {
		e.Equal(client, r.Header.Get("X-Baseten-Grid-Client"), "X-Baseten-Grid-Client on %s", r.Path)
		e.Contains(credentials, r.credential(), "credential on %s", r.Path)
	}
	return requests
}
