package harness

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

type claudeHarness struct{}

// claudeMarker identifies Baseten's settings, since Claude Code has no named
// provider block to look for.
const claudeMarker = "BASETEN_HARNESS"

var claudeSubagentPath = []string{"env", "CLAUDE_CODE_SUBAGENT_MODEL"}

var claudeCredentialPath = []string{"env", "ANTHROPIC_AUTH_TOKEN"}

// claudeHelperPath is the credential command; a static ANTHROPIC_AUTH_TOKEN
// overrides it.
var claudeHelperPath = []string{"apiKeyHelper"}

var claudeStatusLinePath = []string{"statusLine"}

var claudeStopHooksPath = []string{"hooks", "Stop"}

var claudeSessionStartHooksPath = []string{"hooks", "SessionStart"}

const claudeSessionStartCommand = `if [ "$(git rev-parse --is-inside-work-tree 2>/dev/null)" = true ]; then
	url=$(git remote get-url origin 2>/dev/null)
	prefix=
	while :; do
		case $url in
		[A-Za-z0-9+.-]*::*) transport=${url%%::*} ;;
		*) break ;;
		esac
		case $transport in
		*[!A-Za-z0-9+.-]*) break ;;
		esac
		prefix=$prefix$transport::
		url=${url#*::}
	done
	if [ -n "$prefix" ]; then
		case $url in
		*[[:space:]]*) prefix= url= ;;
		esac
	fi
	case $url in
	*://*)
		scheme=${url%%://*}
		rest=${url#*://}
		authority=${rest%%[/?#]*}
		rest=${rest#"$authority"}
		case $authority in
		*@*)
			userinfo=${authority%@*}
			host=${authority##*@}
			case $scheme:${userinfo%%:*} in
			ssh:git | git+ssh:git | ssh+git:git) host=git@$host ;;
			esac
			authority=$host
			;;
		esac
		url=$scheme://$authority${rest%%[?#]*}
		;;
	*)
		userinfo=$(printf '%s\n' "$url" | sed -nE 's#^([^/]*@)(\[[^]@]*]|[^/:@]*):.*#\1#p')
		url=${url#"$userinfo"}
		case $userinfo in
		git@ | git:*) url=git@$url ;;
		esac
		;;
	esac
	printf 'repo=%s branch=%s commit=%s\n' "$prefix$url" "$(git branch --show-current 2>/dev/null)" "$(git rev-parse --verify HEAD 2>/dev/null)"
fi`

const claudeServedModelCommand = " grid claude-served-model"

// NB(nikhil): A path with only characters that neither Git Bash nor PowerShell treat specially, so it can be
// written unquoted.
const claudeBarePath = `[A-Za-z0-9/._:-][A-Za-z0-9/._:~-]*`

// NB(nikhil): A single-quoted POSIX word. An embedded quote closes the quote, adds an escaped quote, and reopens.
const claudeQuotedArg = `'(?:[^']|'\\'')*'`

var claudeBareCommandPattern = regexp.MustCompile(`^` + claudeBarePath + `$`)

// NB(nikhil): Recognizes the served-model command setup wrote, so setup, sync and teardown can replace or
// remove it without touching a status line or hook the user wrote.
var claudeServedModelPattern = regexp.MustCompile(`^(?:` + claudeQuotedArg + `|` + claudeBarePath + `)` + claudeServedModelCommand +
	`(?: --(?:intelligent-route|router) ` + claudeQuotedArg + `)+(?: --hook)?$`)

const claudeTranscriptWindow = 64 << 10

// extendedContextWindow is the smallest context window Claude Code is told is
// 1M, via a [1m] model ID suffix. Smaller windows get its 200K default.
const extendedContextWindow = 500000

var claudeTierModelKeys = []string{
	"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_FABLE_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
}

var claudeCacheTTLs = [][2]string{
	{"CLAUDE_CODE_PROMPT_CACHE_TTL", "1h"},
	{"CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL", "5m"},
}

var claudePaths = [][]string{
	{"model"}, {"fallbackModel"}, {"modelPicker", "options"},
	{"modelPicker", "replaceBuiltInOptions"}, {"availableModels"},
	{"modelOverrides"}, {"modelSettings"}, claudeHelperPath,
	{"env", claudeMarker}, {"env", "ANTHROPIC_BASE_URL"},
	{"env", "ANTHROPIC_AUTH_TOKEN"}, {"env", "ANTHROPIC_MODEL"},
	{"env", "ANTHROPIC_DEFAULT_SONNET_MODEL"},
	{"env", "ANTHROPIC_DEFAULT_OPUS_MODEL"}, {"env", "ANTHROPIC_DEFAULT_FABLE_MODEL"},
	{"env", "ANTHROPIC_DEFAULT_HAIKU_MODEL"}, {"env", "ANTHROPIC_SMALL_FAST_MODEL"},
	{"env", "CLAUDE_CODE_AUTO_MODE_MODEL"},
	{"env", "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"}, {"env", "ANTHROPIC_CUSTOM_HEADERS"},
	{"env", "CLAUDE_CODE_GATEWAY_HINT_HEADERS"}, {"env", "ENABLE_TOOL_SEARCH"},
	{"env", "CLAUDE_CODE_SIMPLE_SYSTEM_PROMPT"},
	{"env", "CLAUDE_CODE_TETHER_LIVE"},
	{"env", "CLAUDE_CODE_MAX_OUTPUT_TOKENS"},
}

func (claudeHarness) Name() string { return Claude }

// Detect finds Claude Code's settings file and the Claude Code CLI, and looks
// for the Claude Desktop app without running it, since running the app opens
// it rather than printing a version.
func (h claudeHarness) Detect(ctx context.Context, execer Execer, dir string) (Detection, error) {
	dir, err := configDir(dir, "CLAUDE_CONFIG_DIR", ".claude")
	if err != nil {
		return Detection{}, err
	}
	d, err := detect(ctx, execer, h.Name(), claudeCLICandidates(execer), filepath.Join(dir, "settings.json"))
	if err != nil {
		return d, err
	}
	for _, binary := range claudeDesktopBinaries() {
		if bin, err := execer.LookPath(binary); err == nil {
			install := Install{Kind: InstallDesktop, Binary: bin}
			switch runtime.GOOS {
			case "darwin":
				install.Version = claudeDesktopVersion(ctx, execer, bin)
			case "linux":
				install.Version = claudeDesktopLinuxVersion(ctx, execer, bin)
			case "windows":
				install.Version = claudeDesktopWindowsVersion(ctx, execer, bin)
			}
			d.Installs = append(d.Installs, install)
		}
	}
	d.Installed = len(d.Installs) > 0
	return d, nil
}

func claudeCLICandidates(execer Execer) []candidate {
	if runtime.GOOS != "windows" {
		return []candidate{cliCandidate("claude")}
	}
	var candidates []candidate
	if bin, err := execer.LookPath("claude"); err != nil || !slices.ContainsFunc(claudeDesktopWindowsAliases(), func(alias string) bool { return SamePath(bin, alias) }) {
		candidates = append(candidates, cliCandidate("claude"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, cliCandidate(filepath.Join(home, ".local", "bin", "claude.exe")))
	}
	if local := windowsLocalAppData(); local != "" {
		candidates = append(candidates, cliCandidate(filepath.Join(local, "Microsoft", "WinGet", "Links", "claude.exe")))
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		candidates = append(candidates, cliCandidate(filepath.Join(appData, "npm", "claude.cmd")))
	}
	return candidates
}

func (claudeHarness) HasBackgroundRole() bool { return true }

func (claudeHarness) BackgroundRoute(s Selection) RouteName {
	return cmp.Or(s.Background, s.Primary)
}

// Routes keeps the routes that serve the Anthropic Messages API, which Claude
// Code uses for every route.
func (claudeHarness) Routes(routes []Route) []Route {
	return slices.DeleteFunc(slices.Clone(routes), func(r Route) bool { return !r.Messages })
}

func (h claudeHarness) Prepare(path string, routes []Route, opts PrepareOptions) ([]*Plan, error) {
	s, endpoint, helper, cli := opts.Selection, opts.Endpoint, opts.Helper, opts.CLI
	credentialPath := claudeCredentialPath
	if helper != nil {
		credentialPath = nil
	}
	p, err := prepareSettings(path, credentialPath, func(data map[string]any) ([]setting, error) {
		return claudeSettings(routes, s, endpoint, data, helper, cli, opts.NoClaudeServedModel, opts.GitContext, opts.ClaudeExtendedPromptCache)
	})
	if err != nil {
		return nil, err
	}
	p.Replaced = slices.DeleteFunc(p.Replaced, func(key string) bool {
		return key == pathKey(claudeStopHooksPath) || key == pathKey(claudeSessionStartHooksPath)
	})
	plans := []*Plan{p}
	if HasClaudeDesktop(opts.Installs) {
		desktop, err := claudeDesktopPrepare(claudeDesktopConfig(path), routes, s, endpoint, helper)
		if err != nil {
			return nil, err
		}
		plans = append(plans, desktop...)
	}
	return plans, nil
}

func claudeSettings(routes []Route, selection Selection, endpoint string, current map[string]any, helper *Helper, cli string, noServedModel, gitContext, extendedPromptCache bool) ([]setting, error) {
	s, err := selection.Resolve(routes)
	if err != nil {
		return nil, err
	}
	background := claudeHarness{}.BackgroundRoute(s)
	// Claude Code sizes the context window from the model ID, and
	// modelOverrides sends the plain route name.
	modelID := func(name RouteName) string {
		if r, ok := routeByName(routes, name); ok && r.ContextWindow >= extendedContextWindow {
			return string(name) + "[1m]"
		}
		return string(name)
	}
	options := []any{}
	allowed := []any{}
	allow := func(id string) {
		if !slices.Contains(allowed, any(id)) {
			allowed = append(allowed, id)
		}
	}
	overrides := map[string]any{}
	effort := map[string]any{}
	for _, r := range routes {
		id := modelID(r.Name)
		options = append(options, map[string]any{"model": id, "label": r.DisplayName})
		allow(id)
		// Claude Code checks a tier alias such as fable against the allowlist by its
		// built-in model ID, which the gateway serves through a route alias.
		for _, alias := range r.Aliases {
			allow(string(alias))
		}
		if id != string(r.Name) {
			overrides[id] = string(r.Name)
		}
		// Only the ceiling: a default effort would override Claude Code's own.
		if _, high := reasoningBounds(r.ReasoningLevels); high != nil {
			effort[id] = map[string]any{"maxEffortLevel": high}
		}
	}
	allow(modelID(background))
	values := []setting{
		desired([]string{"model"}, modelID(s.Primary)),
		desired([]string{"fallbackModel"}, []string{modelID(s.Fallback)}),
		desired([]string{"modelPicker", "options"}, options),
		desired([]string{"modelPicker", "replaceBuiltInOptions"}, true),
		desired([]string{"availableModels"}, allowed),
		desired([]string{"modelOverrides"}, overrides),
		desired([]string{"modelSettings"}, effort),
	}
	for _, kv := range [][2]string{
		{claudeMarker, "1"},
		{"ANTHROPIC_BASE_URL", endpoint},
		{"ANTHROPIC_MODEL", modelID(s.Primary)},
		{"CLAUDE_CODE_AUTO_MODE_MODEL", modelID(background)},
		{"ANTHROPIC_SMALL_FAST_MODEL", modelID(background)},
		{"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY", "0"},
		{"ANTHROPIC_CUSTOM_HEADERS", clientHeader + ": " + ClaudeCode},
		{"CLAUDE_CODE_GATEWAY_HINT_HEADERS", "1"},
		{"ENABLE_TOOL_SEARCH", "true"},
		{"CLAUDE_CODE_SIMPLE_SYSTEM_PROMPT", "0"},
		{"CLAUDE_CODE_TETHER_LIVE", "0"},
	} {
		values = append(values, desired([]string{"env", kv[0]}, kv[1]))
	}
	for _, kv := range claudeCacheTTLs {
		if extendedPromptCache {
			values = append(values, desired([]string{"env", kv[0]}, kv[1]))
		} else if get(current, []string{"env", kv[0]}).Data == kv[1] {
			values = append(values, setting{Path: []string{"env", kv[0]}})
		}
	}
	// Claude Code's built-in tier aliases keep their own model IDs; the gateway maps them to routes.
	for _, key := range claudeTierModelKeys {
		values = append(values, setting{Path: []string{"env", key}})
	}
	if helper != nil {
		// Removed, not blanked: a static token overrides the helper.
		command, err := helper.shellCommand(ClaudeCode)
		if err != nil {
			return nil, err
		}
		values = append(values, setting{Path: claudeCredentialPath}, desired(claudeHelperPath, command))
	} else {
		// The helper is removed like teardown removes it; a static token
		// overrides it anyway.
		values = append(values, desired(claudeCredentialPath, ""), setting{Path: claudeHelperPath})
	}
	// Output limits have no per-model setting, so the primary route's applies
	// after a /model switch too.
	primary, _ := routeByName(routes, s.Primary)
	values = append(values, desired([]string{"env", "CLAUDE_CODE_MAX_OUTPUT_TOKENS"}, strconv.Itoa(primary.OutputLimit)))
	if selection.Subagent != "" {
		values = append(values, desired(claudeSubagentPath, modelID(s.Subagent)))
	} else if get(current, []string{"env", claudeMarker}).Data == "1" {
		// A refresh may retire the route an earlier --subagent-route-id selected.
		previous, _ := get(current, claudeSubagentPath).Data.(string)
		if _, owned := claudeRoutes(current)[previous]; owned && !slices.Contains(allowed, any(previous)) {
			values = append(values, setting{Path: claudeSubagentPath})
		}
	}
	var own map[string]any
	if gitContext {
		own = map[string]any{"type": "command", "command": claudeSessionStartCommand, "shell": "bash"}
	}
	if start, ok := claudeHooksSetting(claudeSessionStartHooksPath, claudeSessionStartOwned, current, own); ok {
		values = append(values, start)
	}
	served := routes
	if noServedModel {
		served = nil
	}
	return append(values, claudeServedModelSettings(served, current, cli)...), nil
}

// claudeServedModelSettings plans how Claude Code shows which model served an
// intelligent route. With no intelligent routes, it removes whatever setup added before.
// Otherwise, if the status line is unset or already setup's, it writes setup's
// status line there and drops any Stop hook setup added. If the user configured
// their own status line, it leaves that line untouched and keeps exactly one
// Stop hook of setup's instead.
func claudeServedModelSettings(routes []Route, current map[string]any, cli string) []setting {
	intelligentRoutes := claudeIntelligentRouteFlagValues(routes)
	if len(intelligentRoutes) == 0 {
		return claudeServedModelRemoval(current)
	}
	if command, ok := claudeServedModelCommandLine(cli, intelligentRoutes); ok && claudeStatusLineAvailable(current) {
		return append([]setting{desired(claudeStatusLinePath, claudeCommandEntry(command))}, claudeStopHookRemoval(current)...)
	}
	values := claudeStopHookInstall(current, claudeServedModelHook(cli, intelligentRoutes))
	if claudeServedModelOwned(get(current, claudeStatusLinePath).Data) {
		values = append(values, setting{Path: claudeStatusLinePath})
	}
	return values
}

func claudeIntelligentRouteFlagValues(routes []Route) []string {
	var values []string
	for _, r := range routes {
		switch {
		case r.IntelligentRoute && r.DisplayName != "":
			values = append(values, string(r.Name)+"="+r.DisplayName)
		case r.IntelligentRoute:
			values = append(values, string(r.Name))
		}
	}
	return values
}

// NB(nikhil): On Windows, Claude Code runs the status line in Git Bash if it's installed, else PowerShell.
// PowerShell won't run a quoted first word, so we write the path unquoted with forward slashes, which
// both shells accept. If that isn't safe, we return false and fall back to the Stop hook.
func claudeServedModelCommandLine(cli string, intelligentRoutes []string) (string, bool) {
	command := shellQuote(cli)
	if runtime.GOOS == "windows" {
		command = filepath.ToSlash(cli)
		if !claudeBareCommandPattern.MatchString(command) || slices.ContainsFunc(intelligentRoutes, func(r string) bool { return strings.Contains(r, "'") }) {
			return "", false
		}
	}
	command += claudeServedModelCommand
	for _, intelligentRoute := range intelligentRoutes {
		command += " --intelligent-route " + shellQuote(intelligentRoute)
	}
	return command, true
}

// NB(nikhil): Uses Claude Code's exec form (`command` + `args`), which skips the shell entirely.
// no quoting on any OS.
func claudeServedModelHook(cli string, intelligentRoutes []string) map[string]any {
	args := []any{"grid", "claude-served-model"}
	for _, intelligentRoute := range intelligentRoutes {
		args = append(args, "--intelligent-route", intelligentRoute)
	}
	return map[string]any{"type": "command", "command": cli, "args": append(args, "--hook")}
}

func claudeCommandEntry(command string) map[string]any {
	return map[string]any{"type": "command", "command": command}
}

func claudeStatusLineAvailable(current map[string]any) bool {
	statusLine := get(current, claudeStatusLinePath)
	return !statusLine.Exists || claudeServedModelOwned(statusLine.Data)
}

func claudeServedModelRemoval(current map[string]any) []setting {
	var values []setting
	if claudeServedModelOwned(get(current, claudeStatusLinePath).Data) {
		values = append(values, setting{Path: claudeStatusLinePath})
	}
	return append(values, claudeStopHookRemoval(current)...)
}

func claudeStopHookInstall(current map[string]any, hook map[string]any) []setting {
	if stop, ok := claudeHooksSetting(claudeStopHooksPath, claudeServedModelOwned, current, hook); ok {
		return []setting{stop}
	}
	return nil
}

func claudeStopHookRemoval(current map[string]any) []setting {
	if stop, ok := claudeHooksSetting(claudeStopHooksPath, claudeServedModelOwned, current, nil); ok {
		return []setting{stop}
	}
	return nil
}

func claudeHooksSetting(path []string, owned func(any) bool, current, own map[string]any) (setting, bool) {
	hooks := get(current, path)
	existing, ok := hooks.Data.([]any)
	if (hooks.Exists && !ok) || (own == nil && !slices.ContainsFunc(existing, claudeOwnedHookGroup(owned))) {
		return setting{}, false
	}
	var entries []any
	for _, entry := range existing {
		if !claudeOwnedHookGroup(owned)(entry) {
			entries = append(entries, entry)
			continue
		}
		group, placed := claudeRewrittenHookGroup(owned, entry, own)
		if placed {
			own = nil
		}
		if group != nil {
			entries = append(entries, group)
		}
	}
	if own != nil {
		entries = append(entries, map[string]any{"hooks": []any{own}})
	}
	if len(entries) == 0 {
		return setting{Path: path}, true
	}
	return desired(path, entries), true
}

func claudeRewrittenHookGroup(owned func(any) bool, entry any, own map[string]any) (map[string]any, bool) {
	group, _ := entry.(map[string]any)
	hooks, _ := group["hooks"].([]any)
	var kept []any
	placed := false
	for _, hook := range hooks {
		switch {
		case !owned(hook):
			kept = append(kept, hook)
		case own != nil && !placed:
			kept, placed = append(kept, own), true
		}
	}
	if len(kept) == 0 {
		return nil, placed
	}
	group = maps.Clone(group)
	group["hooks"] = kept
	return group, placed
}

func claudeServedModelOwned(v any) bool {
	entry, _ := v.(map[string]any)
	if args, ok := entry["args"].([]any); ok {
		return claudeServedModelArgs(args)
	}
	command, _ := entry["command"].(string)
	return claudeServedModelPattern.MatchString(command)
}

func claudeServedModelArgs(args []any) bool {
	if len(args) > 0 && args[len(args)-1] == "--hook" {
		args = args[:len(args)-1]
	}
	if len(args) < 4 || len(args)%2 != 0 || args[0] != "grid" || args[1] != "claude-served-model" {
		return false
	}
	for i := 2; i < len(args); i += 2 {
		if _, ok := args[i+1].(string); !ok || (args[i] != "--intelligent-route" && args[i] != "--router") {
			return false
		}
	}
	return true
}

func claudeSessionStartOwned(v any) bool {
	entry, _ := v.(map[string]any)
	command, _ := entry["command"].(string)
	return command == claudeSessionStartCommand
}

func claudeOwnedHookGroup(owned func(any) bool) func(any) bool {
	return func(entry any) bool {
		group, _ := entry.(map[string]any)
		hooks, _ := group["hooks"].([]any)
		return slices.ContainsFunc(hooks, owned)
	}
}

func claudeHasServedModelHook(data map[string]any) bool {
	stop, _ := get(data, claudeStopHooksPath).Data.([]any)
	return slices.ContainsFunc(stop, claudeOwnedHookGroup(claudeServedModelOwned))
}

func ClaudeServedModel(transcript, message, prompt string) (requested, served string) {
	message = strings.TrimSpace(message)
	if message == "" {
		prompt = ""
	}
	f, err := os.Open(transcript)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", ""
	}
	size := info.Size()
	for window := min(claudeTranscriptWindow, size); ; window = min(window*4, size) {
		buf := make([]byte, window)
		if _, err := f.ReadAt(buf, size-window); err != nil {
			return "", ""
		}
		var done bool
		if requested, served, done = claudeLastServed(buf, window < size, message, prompt); done || window == size {
			return requested, served
		}
	}
}

func claudeLastServed(window []byte, partial bool, message, prompt string) (requested, served string, done bool) {
	if partial {
		_, window, _ = bytes.Cut(window, []byte("\n"))
	}
	found := false
	for len(window) > 0 {
		i := bytes.LastIndexByte(window, '\n')
		line := window[i+1:]
		window = window[:max(i, 0)]
		var entry struct {
			Type           string `json:"type"`
			IsSidechain    bool   `json:"isSidechain"`
			PromptID       string `json:"promptId"`
			RequestedModel any    `json:"requestedModel"`
			Message        struct {
				Model   string          `json:"model"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		relevant := bytes.Contains(line, []byte(`"assistant"`)) || (prompt != "" && bytes.Contains(line, []byte(prompt)))
		if !relevant || json.Unmarshal(line, &entry) != nil || entry.IsSidechain {
			continue
		}
		switch {
		case prompt != "" && entry.Type == "user" && entry.PromptID == prompt:
			return requested, served, true
		case found:
		case entry.Type == "assistant" && entry.Message.Model != "" && entry.Message.Model != "<synthetic>" &&
			(message == "" || claudeLastText(entry.Message.Content) == message):
			alias, _ := entry.RequestedModel.(string)
			requested, served, found = strings.TrimSuffix(alias, "[1m]"), entry.Message.Model, true
			if prompt == "" {
				return requested, served, true
			}
		}
	}
	return "", "", false
}

func claudeLastText(content json.RawMessage) string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	for _, block := range slices.Backward(blocks) {
		if block.Type == "text" {
			return strings.TrimSpace(block.Text)
		}
	}
	return ""
}

func claudeRoutes(data map[string]any) map[string]string {
	labels := map[string]string{}
	options, _ := get(data, []string{"modelPicker", "options"}).Data.([]any)
	for _, option := range options {
		if row, ok := option.(map[string]any); ok {
			name, _ := row["model"].(string)
			labels[name], _ = row["label"].(string)
		}
	}
	return labels
}

func claudeTeardownPaths(data map[string]any) [][]string {
	if get(data, []string{"env", claudeMarker}).Data != "1" {
		return nil
	}
	paths := slices.Clone(claudePaths)
	// A subagent setting is only Baseten's while it names a configured route.
	subagent, _ := get(data, claudeSubagentPath).Data.(string)
	if _, ok := claudeRoutes(data)[subagent]; ok {
		paths = append(paths, claudeSubagentPath)
	}
	if claudeServedModelOwned(get(data, claudeStatusLinePath).Data) {
		paths = append(paths, claudeStatusLinePath)
	}
	for _, kv := range claudeCacheTTLs {
		if get(data, []string{"env", kv[0]}).Data == kv[1] {
			paths = append(paths, []string{"env", kv[0]})
		}
	}
	return paths
}

func (claudeHarness) SupportsSubagent() bool { return true }

func (claudeHarness) SupportsHelper(Detection) bool { return true }

func (claudeHarness) Credential(path string) (string, error) {
	_, data, err := readConfig(path)
	if err != nil {
		return "", err
	}
	if get(data, []string{"env", claudeMarker}).Data == "1" {
		if token, _ := get(data, claudeCredentialPath).Data.(string); token != "" {
			return token, nil
		}
	}
	return claudeDesktopCredential(claudeDesktopConfig(path))
}

func (claudeHarness) Teardown(path string) ([]*Plan, error) {
	p, err := prepareTeardown(path, claudeTeardownPaths)
	if err != nil {
		return nil, err
	}
	if !p.Managed {
		return []*Plan{p}, nil
	}
	removals := claudeStopHookRemoval(p.config)
	if start, ok := claudeHooksSetting(claudeSessionStartHooksPath, claudeSessionStartOwned, p.config, nil); ok {
		removals = append(removals, start)
	}
	for _, hooks := range removals {
		if err := put(p.config, hooks.Path, hooks.Installed); err != nil {
			return nil, err
		}
		p.addKey(hooks.Path)
		if err := p.encode(); err != nil {
			return nil, err
		}
	}
	plans := []*Plan{p}
	if desktop := claudeDesktopConfig(path); fileExists(desktop) {
		more, err := claudeDesktopTeardown(desktop)
		if err != nil {
			return nil, err
		}
		plans = append(plans, more...)
	}
	return plans, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (claudeHarness) Inspect(d Detection) (Status, error) {
	r, data, err := inspectConfig(d)
	if err != nil {
		return r, err
	}
	r.managed(data, claudeTeardownPaths(data))
	if r.State != StateNotConfigured {
		if claudeHasServedModelHook(data) {
			r.Managed = append(r.Managed, pathKey(claudeStopHooksPath))
		}
		if _, ok := claudeHooksSetting(claudeSessionStartHooksPath, claudeSessionStartOwned, data, nil); ok {
			r.Managed = append(r.Managed, pathKey(claudeSessionStartHooksPath))
		}
		background, _ := get(data, []string{"env", "ANTHROPIC_SMALL_FAST_MODEL"}).Data.(string)
		r.BackgroundRoute = RouteName(background)
		r.addRoutes(claudeRoutes(data))
	}
	// Claude Desktop's files belong to the same harness; they describe it when
	// only the app is configured.
	desktop, err := claudeDesktopInspect(claudeDesktopConfig(d.Path))
	if err != nil || desktop.State == StateNotConfigured {
		return r, err
	}
	if r.State == StateNotConfigured {
		r.State, r.DefaultRoute, r.Routes = desktop.State, desktop.DefaultRoute, desktop.Routes
		r.NameColumnOverride = desktop.NameColumnOverride
	}
	r.Managed = append(r.Managed, desktop.Managed...)
	return r, nil
}
