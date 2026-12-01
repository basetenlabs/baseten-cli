package harness

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func conductorTestRoutes() []Route {
	routes := testRoutes()
	for i := range routes {
		routes[i].Messages = true
	}
	return routes
}

func TestConductorWritesManagedEnvironment(t *testing.T) {
	h := conductorHarness{}
	path := settingsPath(t, h)
	original := map[string]any{
		"$schema":                 "https://conductor.build/schemas/settings.toml.json",
		"enterprise_data_privacy": true,
		"environmentVariables": map[string]any{
			"local": map[string]any{"ORG_VARIABLE": "kept"},
			"cloud": map[string]any{"OPENAI_BASE_URL": "https://openai.example.com"},
		},
	}
	save(t, path, original)

	setup(t, h, path, conductorTestRoutes(), Selection{Primary: "acme/primary", Background: "acme/background", Subagent: "acme/subagent"})
	data := load(t, path)
	env := get(data, []string{"environmentVariables", "local"}).Data.(map[string]any)
	for key, want := range map[string]string{
		"ORG_VARIABLE":                   "kept",
		claudeMarker:                     "1",
		"ANTHROPIC_BASE_URL":             testEndpoint,
		"ANTHROPIC_AUTH_TOKEN":           testToken,
		"ANTHROPIC_API_KEY":              "",
		"ANTHROPIC_MODEL":                "acme/primary",
		"ANTHROPIC_DEFAULT_OPUS_MODEL":   "acme/primary",
		"ANTHROPIC_DEFAULT_SONNET_MODEL": "acme/primary",
		"ANTHROPIC_DEFAULT_FABLE_MODEL":  "acme/primary",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "acme/background",
		"ANTHROPIC_SMALL_FAST_MODEL":     "acme/background",
		"CLAUDE_CODE_AUTO_MODE_MODEL":    "acme/background",
		"CLAUDE_CODE_SUBAGENT_MODEL":     "acme/subagent",
		"ANTHROPIC_CUSTOM_HEADERS":       clientHeader + ": " + ClaudeCode,
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS":  "4096",
	} {
		require.Equal(t, want, env[key], key)
	}
	require.Equal(t, original["$schema"], data["$schema"])
	require.Equal(t, true, data["enterprise_data_privacy"])
	require.Equal(t, "https://openai.example.com", get(data, []string{"environmentVariables", "cloud", "OPENAI_BASE_URL"}).Data)

	status, err := h.Inspect(Detection{Name: Conductor, Path: path})
	require.NoError(t, err)
	require.Equal(t, StateConfigured, status.State)
	require.Equal(t, "acme/primary", status.DefaultRoute)
	require.Equal(t, "acme/background", status.BackgroundRoute)
	require.ElementsMatch(t, []Route{
		{Name: "acme/primary", DisplayName: "Opus, Sonnet, Fable"},
		{Name: "acme/background", DisplayName: "Haiku"},
		{Name: "acme/subagent", DisplayName: "Subagents"},
	}, status.Routes)

	setup(t, h, path, conductorTestRoutes(), Selection{Primary: "acme/primary"})
	require.False(t, get(load(t, path), conductorSubagentPath).Exists, "a refresh without a subagent route drops the one setup wrote")
	require.Equal(t, defaultBackgroundRoute, get(load(t, path), conductorEnv("ANTHROPIC_DEFAULT_HAIKU_MODEL")).Data)

	teardown(t, h, path)
	require.Equal(t, original, load(t, path))
}

func TestConductorTeardownKeepsAnOrganizationGateway(t *testing.T) {
	h := conductorHarness{}
	path := settingsPath(t, h)
	original := map[string]any{"environmentVariables": map[string]any{"local": map[string]any{
		"ANTHROPIC_BASE_URL":   "https://gateway.example.com",
		"ANTHROPIC_AUTH_TOKEN": "organization-token",
	}}}
	save(t, path, original)
	status, err := h.Inspect(Detection{Name: Conductor, Path: path})
	require.NoError(t, err)
	require.Equal(t, StateNotConfigured, status.State)
	for _, p := range teardown(t, h, path) {
		require.False(t, p.Changed)
	}
	require.Equal(t, original, load(t, path))
	token, err := h.Credential(path)
	require.NoError(t, err)
	require.Equal(t, "organization-token", token)
}

func TestConductorIncomplete(t *testing.T) {
	h := conductorHarness{}
	path := settingsPath(t, h)
	setup(t, h, path, conductorTestRoutes(), Selection{})
	data := load(t, path)
	require.NoError(t, put(data, conductorEnv("ANTHROPIC_BASE_URL"), value{}))
	save(t, path, data)
	status, err := h.Inspect(Detection{Name: Conductor, Path: path})
	require.NoError(t, err)
	require.Equal(t, StateIncomplete, status.State)
}

func TestConductorNeedsAStoredKey(t *testing.T) {
	h := conductorHarness{}
	require.False(t, h.SupportsHelper())
	_, err := h.Prepare(settingsPath(t, h), conductorTestRoutes(), PrepareOptions{Endpoint: testEndpoint, Helper: &Helper{Path: "/bin/baseten", Profile: "default"}})
	require.Error(t, err)
	_, err = h.Prepare(settingsPath(t, h), conductorTestRoutes(), PrepareOptions{Endpoint: testEndpoint, Selection: Selection{Fallback: "acme/fallback"}})
	require.Error(t, err)
}

func TestConductorCallsMessagesRoutesOnly(t *testing.T) {
	routes := conductorTestRoutes()
	routes[1].Messages = false
	require.Equal(t, []string{"acme/primary", "acme/subagent", "acme/fallback"}, func() []string {
		var names []string
		for _, r := range (conductorHarness{}).Routes(routes) {
			names = append(names, r.Name)
		}
		return names
	}())
}

func TestConductorDetect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	d, err := conductorHarness{}.Detect(t.Context(), fakeExecer{}, "")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, ".conductor", "settings.managed.toml"), d.Path)
	if runtime.GOOS != "darwin" {
		require.False(t, d.Installed)
		return
	}
	app := filepath.Join(home, "Applications", "Conductor.app")
	require.NoError(t, os.MkdirAll(filepath.Join(app, "Contents"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), nil, 0o600))
	d, err = conductorHarness{}.Detect(t.Context(), fakeExecer{}, "")
	require.NoError(t, err)
	require.True(t, d.Installed)
	require.Contains(t, d.Installs, desktop(app, "1.2.3"))
}
