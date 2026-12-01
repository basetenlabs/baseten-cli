package harness

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

type conductorHarness struct{}

const conductorSettingsFile = "settings.managed.toml"

func conductorEnv(key string) []string {
	return []string{"environmentVariables", "local", key}
}

var conductorMarkerPath = conductorEnv(claudeMarker)

var conductorCredentialPath = conductorEnv("ANTHROPIC_AUTH_TOKEN")

var conductorSubagentPath = conductorEnv("CLAUDE_CODE_SUBAGENT_MODEL")

var conductorPrimaryKeys = []string{
	"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL",
}

var conductorBackgroundKeys = []string{
	"ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "CLAUDE_CODE_AUTO_MODE_MODEL",
}

var conductorSlotLabels = map[string]string{
	"ANTHROPIC_DEFAULT_OPUS_MODEL":   "Opus",
	"ANTHROPIC_DEFAULT_SONNET_MODEL": "Sonnet",
	"ANTHROPIC_DEFAULT_FABLE_MODEL":  "Fable",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "Haiku",
	"CLAUDE_CODE_SUBAGENT_MODEL":     "Subagents",
}

var conductorFixedEnv = [][2]string{
	{"ANTHROPIC_API_KEY", ""},
	{"ANTHROPIC_CUSTOM_HEADERS", clientHeader + ": " + ClaudeCode},
	{"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY", "0"},
	{"CLAUDE_CODE_GATEWAY_HINT_HEADERS", "1"},
	{"ENABLE_TOOL_SEARCH", "true"},
	{"CLAUDE_CODE_TETHER_LIVE", "0"},
}

func conductorPaths() [][]string {
	keys := []string{claudeMarker, "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_SUBAGENT_MODEL", "CLAUDE_CODE_MAX_OUTPUT_TOKENS"}
	keys = append(keys, conductorPrimaryKeys...)
	keys = append(keys, conductorBackgroundKeys...)
	for _, kv := range conductorFixedEnv {
		keys = append(keys, kv[0])
	}
	paths := make([][]string, 0, len(keys))
	for _, key := range keys {
		paths = append(paths, conductorEnv(key))
	}
	return paths
}

func conductorApps() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	apps := []string{"/Applications/Conductor.app"}
	if home, err := os.UserHomeDir(); err == nil {
		apps = append(apps, filepath.Join(home, "Applications", "Conductor.app"))
	}
	return apps
}

func ConductorLocations() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	return "/Applications or ~/Applications"
}

func (conductorHarness) Name() string { return Conductor }

func (h conductorHarness) Detect(ctx context.Context, execer Execer, dir string) (Detection, error) {
	dir, err := configDir(dir, "", ".conductor")
	if err != nil {
		return Detection{}, err
	}
	path, err := filepath.Abs(filepath.Join(dir, conductorSettingsFile))
	if err != nil {
		return Detection{}, err
	}
	d := Detection{Name: h.Name(), Path: path}
	for _, app := range conductorApps() {
		plist := filepath.Join(app, "Contents", "Info.plist")
		if _, err := os.Stat(plist); err != nil {
			continue
		}
		version := commandVersion(ctx, execer, "/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", plist)
		d.Installs = append(d.Installs, Install{Kind: InstallDesktop, Binary: app, Version: version})
	}
	d.Installed = len(d.Installs) > 0
	return d, nil
}

func (conductorHarness) BackgroundRoute(s Selection) string {
	return cmp.Or(s.Background, defaultBackgroundRoute)
}

func (conductorHarness) Routes(routes []Route) []Route {
	return slices.DeleteFunc(slices.Clone(routes), func(r Route) bool { return !r.Messages })
}

func (conductorHarness) SupportsSubagent() bool { return true }

func (conductorHarness) SupportsHelper() bool { return false }

func (conductorHarness) Credential(path string) (string, error) {
	return credential(path, conductorCredentialPath)
}

func (h conductorHarness) Prepare(path string, routes []Route, opts PrepareOptions) ([]*Plan, error) {
	if opts.Selection.Fallback != "" {
		return nil, errors.New("--fallback-route-id is supported only for Claude Code")
	}
	if opts.Helper != nil {
		return nil, errors.New("Conductor can't run a credential command; it needs a Grid API key")
	}
	p, err := prepareSettings(path, conductorCredentialPath, func(current map[string]any) ([]setting, error) {
		return conductorSettings(routes, opts.Selection, opts.Endpoint, current)
	})
	if err != nil {
		return nil, err
	}
	return []*Plan{p}, nil
}

func conductorSettings(routes []Route, selection Selection, endpoint string, current map[string]any) ([]setting, error) {
	s, err := selection.Resolve(routes)
	if err != nil {
		return nil, err
	}
	background := cmp.Or(s.Background, defaultBackgroundRoute)
	primary, _ := routeByName(routes, s.Primary)
	values := []setting{
		desired(conductorMarkerPath, "1"),
		desired(conductorEnv("ANTHROPIC_BASE_URL"), endpoint),
		desired(conductorEnv("CLAUDE_CODE_MAX_OUTPUT_TOKENS"), strconv.Itoa(primary.OutputLimit)),
	}
	for _, key := range conductorPrimaryKeys {
		values = append(values, desired(conductorEnv(key), s.Primary))
	}
	for _, key := range conductorBackgroundKeys {
		values = append(values, desired(conductorEnv(key), background))
	}
	for _, kv := range conductorFixedEnv {
		values = append(values, desired(conductorEnv(kv[0]), kv[1]))
	}
	switch {
	case selection.Subagent != "":
		values = append(values, desired(conductorSubagentPath, s.Subagent))
	case get(current, conductorMarkerPath).Data == "1":
		values = append(values, setting{Path: conductorSubagentPath})
	}
	return values, nil
}

func conductorOwned(data map[string]any) [][]string {
	if get(data, conductorMarkerPath).Data != "1" {
		return nil
	}
	return conductorPaths()
}

func (conductorHarness) Teardown(path string) ([]*Plan, error) {
	p, err := prepareTeardown(path, conductorOwned)
	if err != nil {
		return nil, err
	}
	return []*Plan{p}, nil
}

func (conductorHarness) Inspect(d Detection) (Status, error) {
	r := Status{Detection: d, State: StateNotConfigured}
	_, data, err := readConfig(d.Path)
	if err != nil {
		return r, err
	}
	r.managed(data, conductorOwned(data))
	if r.State == StateNotConfigured {
		return r, nil
	}
	if !get(data, conductorEnv("ANTHROPIC_BASE_URL")).Exists || !get(data, conductorCredentialPath).Exists {
		r.State = StateIncomplete
	}
	r.DefaultRoute, _ = get(data, conductorEnv("ANTHROPIC_MODEL")).Data.(string)
	r.BackgroundRoute, _ = get(data, conductorEnv("ANTHROPIC_DEFAULT_HAIKU_MODEL")).Data.(string)
	slots := map[string][]string{}
	for _, key := range []string{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "CLAUDE_CODE_SUBAGENT_MODEL"} {
		if name, ok := get(data, conductorEnv(key)).Data.(string); ok && name != "" {
			slots[name] = append(slots[name], conductorSlotLabels[key])
		}
	}
	labels := map[string]string{}
	for name, tiers := range slots {
		labels[name] = strings.Join(tiers, ", ")
	}
	r.addRoutes(labels)
	return r, nil
}
