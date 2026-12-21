package harness

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

type openCodeHarness struct{}

//go:embed opencode-served-model
var openCodeServedModelSource embed.FS

//go:embed opencode_git_context.js
var openCodeGitContextSource []byte

const (
	openCodeServedModelSourceDir = "opencode-served-model"
	openCodeServedModelRoutes    = "routes.json"
	openCodeServedModelOwner     = "baseten grid setup"
)

type openCodeServedModelConfig struct {
	ManagedBy         string            `json:"managedBy"`
	Provider          string            `json:"provider"`
	IntelligentRoutes map[string]string `json:"intelligentRoutes"`
	// Routers mirrors IntelligentRoutes for older server.js; drop once released builds read intelligentRoutes.
	Routers map[string]string `json:"routers"`
}

var (
	openCodeVersionPattern = regexp.MustCompile(`(\d+)\.\d+`)
	openCodeSemverPattern  = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)(-[0-9A-Za-z.-]+)?`)
)

type openCodeFormat int

const (
	openCodeV1 openCodeFormat = iota + 1
	openCodeV2
)

var (
	openCodeV1Keys = []string{"provider", "agent", "permission", "plugin", "command", "small_model", "mode"}
	openCodeV2Keys = []string{"providers", "agents", "permissions", "plugins", "commands", "identities"}
)

const (
	openCodeIdentityID   = "baseten-grid"
	openCodeIdentityName = "Baseten Grid"
)

var (
	openCodeIdentityPath             = []string{"identities", openCodeIdentityID}
	openCodeExperimentalIdentityPath = []string{"experimental", "identities"}
)

func openCodeFormatOf(data map[string]any, installs []Install) openCodeFormat {
	for _, key := range openCodeV2Keys {
		if _, ok := data[key]; ok {
			return openCodeV2
		}
	}
	if allOpenCodeAtLeast(installs, 2, 0, 0) {
		for _, key := range openCodeV1Keys {
			if _, ok := data[key]; ok {
				return openCodeV1
			}
		}
		return openCodeV2
	}
	return openCodeV1
}

var (
	openCodeV1ProviderPath = []string{"provider", providerID}
	openCodeV2ProviderPath = []string{"providers", providerID}
)

// Subagent and background model settings, per format. V2 has no small_model;
// the title agent is what OpenCode 2 maps it to.
var (
	openCodeV1SubagentPaths  = [][]string{{"agent", "general", "model"}, {"agent", "explore", "model"}}
	openCodeV2SubagentPaths  = [][]string{{"agents", "general", "model"}, {"agents", "explore", "model"}}
	openCodeV1BackgroundPath = []string{"small_model"}
	openCodeV2BackgroundPath = []string{"agents", "title", "model"}
)

// openCodeModelPackages maps the API a route serves to the AI SDK package
// that speaks it. Routes called with Chat Completions use the provider's.
var openCodeModelPackages = map[TargetAPI]string{
	TargetAPIMessages:  "@ai-sdk/anthropic",
	TargetAPIResponses: "@ai-sdk/openai",
	TargetAPIGemini:    "@ai-sdk/google",
}

// openCodeV2Packages maps the AI SDK packages V1 names to OpenCode 2's
// built-in provider packages.
var openCodeV2Packages = map[string]string{
	"@ai-sdk/openai-compatible": "@opencode/ai/providers/openai-compatible",
	"@ai-sdk/anthropic":         "@opencode/ai/providers/anthropic",
	"@ai-sdk/openai":            "@opencode/ai/providers/openai",
	"@ai-sdk/google":            "@opencode/ai/providers/google",
}

var (
	openCodeV1CredentialPath = []string{"provider", providerID, "options", "apiKey"}
	openCodeV2CredentialPath = []string{"providers", providerID, "settings", "apiKey"}
)

// The bearer paths repeat the credential as a header because the Anthropic
// package sends apiKey as x-api-key, and Baseten authenticates only Authorization.
var (
	openCodeV1BearerPath = []string{"provider", providerID, "options", "headers", "Authorization"}
	openCodeV2BearerPath = []string{"providers", providerID, "headers", "Authorization"}
)

func (openCodeHarness) Credential(path string) (string, error) {
	_, data, err := readConfig(path)
	if err != nil {
		return "", err
	}
	// A file can hold both formats while one setup replaces the other, but
	// the credential is the same key in each.
	for _, key := range [][]string{openCodeV2CredentialPath, openCodeV1CredentialPath} {
		if token, _ := get(data, key).Data.(string); token != "" {
			return token, nil
		}
	}
	return "", nil
}

func (openCodeHarness) Name() string { return OpenCode }

func (h openCodeHarness) Detect(ctx context.Context, execer Execer, dir string) (Detection, error) {
	if dir == "" {
		base, err := configDir("", "XDG_CONFIG_HOME", ".config")
		if err != nil {
			return Detection{}, err
		}
		dir = filepath.Join(base, "opencode")
	}
	// OpenCode reads opencode.jsonc in preference to opencode.json.
	path := filepath.Join(dir, "opencode.jsonc")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		path = filepath.Join(dir, "opencode.json")
	} else if err != nil {
		return Detection{}, err
	}
	return detect(ctx, execer, h.Name(), openCodeCandidates(), path)
}

// openCodeCandidates lists the CLI on PATH, then desktop app bundles, then
// the CLI copy the desktop app's installer leaves in ~/.opencode/bin, which
// is a CLI whether or not it is on PATH.
func openCodeCandidates() []candidate {
	candidates := append([]candidate{cliCandidate("opencode")}, desktopCandidates(desktopOpenCodeBinaries()...)...)
	if home, err := os.UserHomeDir(); err == nil {
		binary := "opencode"
		if runtime.GOOS == "windows" {
			binary = "opencode.exe"
		}
		candidates = append(candidates, cliCandidate(filepath.Join(home, ".opencode", "bin", binary)))
	}
	return candidates
}

// linuxDesktopOpenCode is where OpenCode Desktop's Linux packages install the
// CLI they bundle.
const linuxDesktopOpenCode = "/opt/OpenCode/resources/opencode-cli"

// OpenCodeDesktopLocations describes where Detect looks for a desktop-bundled
// OpenCode on this platform, or "" if it looks only on PATH.
func OpenCodeDesktopLocations() string {
	switch runtime.GOOS {
	case "darwin":
		return "OpenCode.app or ~/.opencode/bin"
	case "linux":
		return filepath.Dir(filepath.Dir(linuxDesktopOpenCode)) + " or ~/.opencode/bin"
	case "windows":
		return `%LOCALAPPDATA%\Programs\ai.opencode.desktop, %LOCALAPPDATA%\Programs\@opencodedesktop or ~\.opencode\bin`
	}
	return ""
}

func desktopOpenCodeBinaries() []string {
	switch runtime.GOOS {
	case "darwin":
		roots := []string{"/Applications"}
		if home, err := os.UserHomeDir(); err == nil {
			roots = append(roots, filepath.Join(home, "Applications"))
		}
		var binaries []string
		for _, root := range roots {
			for _, app := range []string{"OpenCode.app", "OpenCode Beta.app"} {
				binaries = append(binaries, filepath.Join(root, app, "Contents", "Resources", "opencode-cli"))
			}
		}
		return binaries
	case "linux":
		return []string{linuxDesktopOpenCode}
	case "windows":
		if local := windowsLocalAppData(); local != "" {
			return []string{
				filepath.Join(local, "Programs", "ai.opencode.desktop", "opencode-cli.exe"),
				filepath.Join(local, "Programs", "ai.opencode.desktop", "resources", "opencode-cli.exe"),
				filepath.Join(local, "Programs", "@opencodedesktop", "resources", "opencode-cli.exe"),
				filepath.Join(local, "Programs", "OpenCode", "resources", "opencode-cli.exe"),
			}
		}
		return nil
	}
	return nil
}

func (openCodeHarness) HasBackgroundRole() bool { return true }

func (openCodeHarness) BackgroundRoute(s Selection) RouteName {
	// Unset, OpenCode titles with the primary model; on an intelligent route SEG sends those side requests to its background target.
	return cmp.Or(s.Background, s.Primary)
}

// openCodeBackgroundSetting leaves the title model to OpenCode unless a background route was chosen.
func openCodeBackgroundSetting(path []string, s Selection) setting {
	if s.Background == "" {
		return setting{Path: path}
	}
	return desired(path, providerID+"/"+string(s.Background))
}

// Routes returns every route, since OpenCode picks each route's API by its target.
func (openCodeHarness) Routes(routes []Route) []Route { return routes }

func (openCodeHarness) SupportsSubagent() bool { return true }

func (openCodeHarness) SupportsHelper(d Detection) bool {
	// NB(nikhil): Opencode 2.5.1 was the earliest release that supported experimental identities.
	if !allOpenCodeAtLeast(d.Installs, 2, 5, 1) {
		return false
	}
	_, data, err := readConfig(d.Path)
	if err != nil {
		return false
	}
	return openCodeFormatOf(data, d.Installs) == openCodeV2
}

func (openCodeHarness) Prepare(path string, routes []Route, opts PrepareOptions) ([]*Plan, error) {
	s, endpoint := opts.Selection, opts.Endpoint
	if s.Fallback != "" {
		return nil, errors.New("--fallback-route-id is supported only for Claude Code")
	}
	explicitSubagent := s.Subagent != ""
	s, err := s.Resolve(routes)
	if err != nil {
		return nil, err
	}
	_, current, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	format := openCodeFormatOf(current, opts.Installs)
	if opts.Helper != nil {
		format = openCodeV2
	}
	var credentialPath, bearerPath []string
	if opts.Helper == nil {
		credentialPath, bearerPath = openCodeV1CredentialPath, openCodeV1BearerPath
		if format == openCodeV2 {
			credentialPath, bearerPath = openCodeV2CredentialPath, openCodeV2BearerPath
		}
	}
	p, err := prepareSettings(path, credentialPath, func(current map[string]any) ([]setting, error) {
		var bearer string
		if len(bearerPath) > 0 {
			bearer, _ = get(current, bearerPath).Data.(string)
		}
		var values []setting
		if format == openCodeV2 {
			values = openCodeV2Settings(routes, s, endpoint, bearer, opts.Helper)
		} else {
			values = openCodeV1Settings(routes, s, endpoint, bearer)
		}
		if opts.Helper == nil {
			for _, key := range openCodeIdentityTeardownPaths(current) {
				values = append(values, setting{Path: key})
			}
		}
		subagentPaths := openCodeV1SubagentPaths
		if format == openCodeV2 {
			subagentPaths = openCodeV2SubagentPaths
		}
		if explicitSubagent {
			for _, path := range subagentPaths {
				values = append(values, desired(path, providerID+"/"+string(s.Subagent)))
			}
		} else {
			for _, key := range subagentPaths {
				model, _ := get(current, key).Data.(string)
				route, ours := strings.CutPrefix(model, providerID+"/")
				if ours && !slices.ContainsFunc(routes, func(r Route) bool { return r.Name == RouteName(route) }) {
					values = append(values, setting{Path: key})
				}
			}
		}
		if format == openCodeV2 {
			for _, key := range openCodeOwnedPaths(current, openCodeV1) {
				values = append(values, setting{Path: key})
			}
		}
		return values, nil
	})
	if err != nil {
		return nil, err
	}
	p.bearerPath = bearerPath
	plans, err := withOpenCodeServedModel(p, routes, opts.NoOpenCodeServedModel)
	if err != nil {
		return nil, err
	}
	var gitContext []*Plan
	if opts.GitContext {
		gitContext, err = prepareSealedFile(openCodeGitContextPath(path), openCodeGitContextSource, "OpenCode sessions will not include the git repository, branch, and commit")
	} else {
		gitContext, err = prepareSealedFileRemoval(openCodeGitContextPath(path))
	}
	if err != nil {
		return nil, err
	}
	return append(plans, gitContext...), nil
}

func HasOpenCode2(d Detection) bool {
	return slices.ContainsFunc(d.Installs, func(i Install) bool { return openCodeMajorVersion(i.Version) >= 2 })
}

func openCodeMajorVersion(version string) int {
	match := openCodeVersionPattern.FindStringSubmatch(version)
	if match == nil {
		return 0
	}
	major, _ := strconv.Atoi(match[1])
	return major
}

func openCodeVersionAtLeast(version string, minMajor, minMinor, minPatch int) bool {
	match := openCodeSemverPattern.FindStringSubmatch(version)
	if match == nil {
		return false
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	patch, _ := strconv.Atoi(match[3])
	if major != minMajor {
		return major > minMajor
	}
	if minor != minMinor {
		return minor > minMinor
	}
	if patch != minPatch {
		return patch > minPatch
	}
	return match[4] == ""
}

func allOpenCodeAtLeast(installs []Install, major, minor, patch int) bool {
	if len(installs) == 0 {
		return false
	}
	for _, i := range installs {
		if !openCodeVersionAtLeast(i.Version, major, minor, patch) {
			return false
		}
	}
	return true
}

func openCodeServedModelDir(path string) string {
	return filepath.Join(filepath.Dir(path), "plugins", "baseten-served-model")
}

func openCodeGitContextPath(path string) string {
	return filepath.Join(filepath.Dir(path), "plugins", "baseten-git-context.js")
}

func withOpenCodeServedModel(p *Plan, routes []Route, off bool) ([]*Plan, error) {
	dir := openCodeServedModelDir(p.Path)
	intelligentRoutes := openCodeIntelligentRouteLabels(routes)
	files, err := openCodeServedModelFiles(intelligentRoutes)
	if err != nil {
		return nil, err
	}
	free, owned := openCodeServedModelOwnership(dir)
	switch show := !off && len(intelligentRoutes) > 0; {
	case show && (free || owned):
		return []*Plan{p, prepareFiles(dir, files)}, nil
	case show:
		p.Warnings = append(p.Warnings, "left "+dir+" unchanged because Grid didn't create it; OpenCode won't show the serving model for auto routes")
	case owned:
		return []*Plan{p, prepareFilesRemoval(dir, files)}, nil
	}
	return []*Plan{p}, nil
}

func openCodeServedModelOwnership(dir string) (free, owned bool) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return errors.Is(err, os.ErrNotExist), false
	}
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 0 {
		return true, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, openCodeServedModelRoutes))
	var config openCodeServedModelConfig
	return false, err == nil && json.Unmarshal(raw, &config) == nil && config.ManagedBy == openCodeServedModelOwner
}

func openCodeIntelligentRouteLabels(routes []Route) map[string]string {
	labels := map[string]string{}
	for _, r := range routes {
		if r.IntelligentRoute {
			labels[string(r.Name)] = cmp.Or(r.DisplayName, string(r.Name))
		}
	}
	return labels
}

func openCodeServedModelFiles(intelligentRoutes map[string]string) ([]ownedFile, error) {
	config, err := encode(openCodeServedModelConfig{ManagedBy: openCodeServedModelOwner, Provider: providerID, IntelligentRoutes: intelligentRoutes, Routers: intelligentRoutes})
	if err != nil {
		return nil, err
	}
	files := []ownedFile{{openCodeServedModelRoutes, config}}
	entries, err := openCodeServedModelSource.ReadDir(openCodeServedModelSourceDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		data, err := openCodeServedModelSource.ReadFile(openCodeServedModelSourceDir + "/" + entry.Name())
		if err != nil {
			return nil, err
		}
		files = append(files, ownedFile{entry.Name(), data})
	}
	return files, nil
}

func openCodeGeminiBaseURL(endpoint string) string {
	return strings.TrimRight(endpoint, "/") + "/v1beta"
}

// openCodeV1Settings builds the original settings format.
func openCodeV1Settings(routes []Route, s Selection, endpoint, bearer string) []setting {
	models := map[string]any{}
	for _, r := range routes {
		variants := map[string]any{}
		for _, level := range xhighReasoningLevels(r.ReasoningLevels) {
			if settings := openCodeVariantSettings(r, level); settings != nil {
				variants[level] = settings
			}
		}
		model := map[string]any{
			"name":       r.DisplayName,
			"limit":      map[string]any{"context": r.ContextWindow, "output": r.OutputLimit},
			"tool_call":  r.Tools,
			"modalities": map[string]any{"input": r.InputModalities, "output": []string{"text"}},
			"reasoning":  len(r.ReasoningLevels) > 0,
			"variants":   variants,
		}
		if r.Cost != nil {
			model["cost"] = openCodeV1Cost(*r.Cost)
		}
		// A model's npm overrides the provider's, so a route is called with the
		// API its supported formats advertise, at the same base URL.
		if npm, ok := openCodeModelPackages[r.TargetAPI]; ok {
			provider := map[string]any{"npm": npm}
			if r.TargetAPI == TargetAPIGemini {
				provider["api"] = openCodeGeminiBaseURL(endpoint)
			}
			model["provider"] = provider
		}
		models[string(r.Name)] = model
	}
	return []setting{
		desired([]string{"model"}, providerID+"/"+string(s.Primary)),
		openCodeBackgroundSetting(openCodeV1BackgroundPath, s),
		desired(openCodeV1ProviderPath, map[string]any{
			"npm":  "@ai-sdk/openai-compatible",
			"name": "Baseten",
			"api":  strings.TrimRight(endpoint, "/") + "/v1",
			"options": map[string]any{
				"apiKey":  "",
				"headers": map[string]any{"Authorization": bearer, clientHeader: OpenCode},
			},
			"models": models,
		}),
	}
}

func openCodeV2Settings(routes []Route, s Selection, endpoint, bearer string, helper *Helper) []setting {
	models := map[string]any{}
	for _, r := range routes {
		variants := []any{}
		for _, level := range xhighReasoningLevels(r.ReasoningLevels) {
			if settings := openCodeVariantSettings(r, level); settings != nil {
				variants = append(variants, map[string]any{"id": level, "settings": settings})
			}
		}
		model := map[string]any{
			"name":         r.DisplayName,
			"limit":        map[string]any{"context": r.ContextWindow, "output": r.OutputLimit},
			"capabilities": map[string]any{"tools": r.Tools, "input": r.InputModalities, "output": []string{"text"}},
			"variants":     variants,
		}
		if r.Cost != nil {
			model["cost"] = openCodeV2Cost(*r.Cost)
		}
		if npm, ok := openCodeModelPackages[r.TargetAPI]; ok {
			model["package"] = openCodeV2Packages[npm]
			if r.TargetAPI == TargetAPIGemini {
				model["settings"] = map[string]any{"baseURL": openCodeGeminiBaseURL(endpoint)}
			}
		}
		models[string(r.Name)] = model
	}
	providerSettings := map[string]any{"baseURL": strings.TrimRight(endpoint, "/") + "/v1"}
	headers := map[string]any{clientHeader: OpenCode}
	provider := map[string]any{
		"name":     "Baseten",
		"package":  openCodeV2Packages["@ai-sdk/openai-compatible"],
		"settings": providerSettings,
		"headers":  headers,
		"models":   models,
	}
	if helper != nil {
		provider["identity"] = openCodeIdentityID
	} else {
		providerSettings["apiKey"] = ""
		headers["Authorization"] = bearer
	}
	values := []setting{
		desired([]string{"model"}, providerID+"/"+string(s.Primary)),
		openCodeBackgroundSetting(openCodeV2BackgroundPath, s),
		desired(openCodeV2ProviderPath, provider),
	}
	if helper != nil {
		values = append(values,
			desired(openCodeExperimentalIdentityPath, true),
			desired(openCodeIdentityPath, map[string]any{
				"type":    "command",
				"name":    openCodeIdentityName,
				"command": append([]string{helper.Path}, helper.args(OpenCode)...),
			}),
		)
	}
	return values
}

func openCodeVariantSettings(r Route, level string) map[string]any {
	if r.TargetAPI == TargetAPIMessages && piAdaptiveThinking(r.UpstreamModel) {
		if level == "none" {
			return nil
		}
		return map[string]any{"thinking": map[string]any{"type": "adaptive", "display": "summarized"}, "effort": level}
	}
	if r.TargetAPI == TargetAPIGemini {
		// NB(nikhil): Gemini doesn't support thinking level none, so we explicitly set the budget to 0.
		if level == "none" {
			return map[string]any{"thinkingConfig": map[string]any{"includeThoughts": false, "thinkingBudget": 0}}
		}
		return map[string]any{"thinkingConfig": map[string]any{"includeThoughts": true, "thinkingLevel": level}}
	}
	return map[string]any{"reasoningEffort": level}
}

// openCodeV1Cost is OpenCode's per-model price, in USD per 1M tokens.
func openCodeV1Cost(c Cost) map[string]any {
	cost := map[string]any{"input": c.Input, "output": c.Output}
	if c.CacheRead != nil {
		cost["cache_read"] = *c.CacheRead
	}
	if c.CacheWrite != nil {
		cost["cache_write"] = *c.CacheWrite
	}
	if c.LongContext != nil {
		cost["context_over_200k"] = openCodeV1Cost(*c.LongContext)
	}
	return cost
}

// openCodeV2Cost is OpenCode 2's per-model price list: a base price, then a
// long-context tier when the provider has one.
func openCodeV2Cost(c Cost) []any {
	tier := func(c Cost) map[string]any {
		cost := map[string]any{"input": c.Input, "output": c.Output}
		cache := map[string]any{}
		if c.CacheRead != nil {
			cache["read"] = *c.CacheRead
		}
		if c.CacheWrite != nil {
			cache["write"] = *c.CacheWrite
		}
		if len(cache) > 0 {
			cost["cache"] = cache
		}
		return cost
	}
	costs := []any{tier(c)}
	if c.LongContext != nil {
		long := tier(*c.LongContext)
		long["tier"] = map[string]any{"type": "context", "size": longContextTokens}
		costs = append(costs, long)
	}
	return costs
}

// openCodeOwnedPaths lists Baseten's settings in one format: the provider, and
// any model selection that points at it. A model the user pointed at another
// provider is theirs.
func openCodeOwnedPaths(data map[string]any, format openCodeFormat) [][]string {
	provider, background, subagents := openCodeV1ProviderPath, openCodeV1BackgroundPath, openCodeV1SubagentPaths
	if format == openCodeV2 {
		provider, background, subagents = openCodeV2ProviderPath, openCodeV2BackgroundPath, openCodeV2SubagentPaths
	}
	var paths [][]string
	if get(data, provider).Exists {
		paths = append(paths, provider)
	}
	for _, key := range append([][]string{background}, subagents...) {
		if model, _ := get(data, key).Data.(string); strings.HasPrefix(model, providerID+"/") {
			paths = append(paths, key)
		}
	}
	return paths
}

func openCodeIdentityTeardownPaths(data map[string]any) [][]string {
	if !get(data, openCodeIdentityPath).Exists {
		return nil
	}
	paths := [][]string{openCodeIdentityPath}
	if identities, ok := data["identities"].(map[string]any); ok && len(identities) == 1 {
		if get(data, openCodeExperimentalIdentityPath).Exists {
			paths = append(paths, openCodeExperimentalIdentityPath)
		}
	}
	return paths
}

func openCodeTeardownPaths(data map[string]any) [][]string {
	paths := [][]string{openCodeV1ProviderPath, openCodeV2ProviderPath}
	paths = append(paths, openCodeIdentityTeardownPaths(data)...)
	if model, _ := data["model"].(string); strings.HasPrefix(model, providerID+"/") {
		paths = append(paths, []string{"model"})
	}
	for _, format := range []openCodeFormat{openCodeV1, openCodeV2} {
		for _, key := range openCodeOwnedPaths(data, format) {
			if !slices.ContainsFunc(paths, func(p []string) bool { return slices.Equal(p, key) }) {
				paths = append(paths, key)
			}
		}
	}
	return paths
}

func (openCodeHarness) Teardown(path string) ([]*Plan, error) {
	p, err := prepareTeardown(path, openCodeTeardownPaths)
	if err != nil {
		return nil, err
	}
	plans, err := withOpenCodeServedModel(p, nil, true)
	if err != nil {
		return nil, err
	}
	gitContext, err := prepareSealedFileRemoval(openCodeGitContextPath(path))
	if err != nil {
		return nil, err
	}
	return append(plans, gitContext...), nil
}

func (openCodeHarness) Inspect(d Detection) (Status, error) {
	r, data, err := inspectConfig(d)
	if err != nil {
		return r, err
	}
	r.managed(data, openCodeTeardownPaths(data))
	if r.State == StateNotConfigured {
		return r, nil
	}
	// Prefer the native format: OpenCode 2 does, when a file has both.
	providerPath, backgroundPath := openCodeV2ProviderPath, openCodeV2BackgroundPath
	if !get(data, providerPath).Exists {
		providerPath, backgroundPath = openCodeV1ProviderPath, openCodeV1BackgroundPath
	}
	if !get(data, providerPath).Exists {
		r.State = StateIncomplete
	} else if !strings.HasPrefix(string(r.DefaultRoute), providerID+"/") {
		r.State = StateInactive
	}
	r.DefaultRoute = RouteName(strings.TrimPrefix(string(r.DefaultRoute), providerID+"/"))
	small, _ := get(data, backgroundPath).Data.(string)
	r.BackgroundRoute = RouteName(strings.TrimPrefix(small, providerID+"/"))
	labels := map[string]string{}
	models, _ := get(data, append(slices.Clone(providerPath), "models")).Data.(map[string]any)
	for name, model := range models {
		if row, ok := model.(map[string]any); ok {
			labels[name], _ = row["name"].(string)
		}
	}
	r.addRoutes(labels)
	return r, nil
}
