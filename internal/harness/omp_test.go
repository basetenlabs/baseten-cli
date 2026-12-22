package harness

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOMPRouteMetadata(t *testing.T) {
	h := ompHarness{}
	path := settingsPath(t, h)
	routes := testRoutes()
	routes[0].TargetAPI = TargetAPIResponses
	routes[0].ReasoningLevels = []string{"max", "low", "high"}
	routes[0].InputModalities = []string{"text", "image"}
	readPrice := 0.25
	routes[0].Cost = &Cost{Input: 1.5, Output: 3, CacheRead: &readPrice}
	routes[1].TargetAPI = TargetAPIGemini
	routes[1].ReasoningLevels = []string{"low", "medium", "high", "xhigh"}
	routes[2].TargetAPI = TargetAPIMessages
	routes[2].ReasoningLevels = []string{"low", "max"}
	routes[3].ReasoningLevels = []string{"none", "low", "medium", "high", "max"}
	setup(t, h, path, routes, Selection{})
	provider := get(load(t, path), piProviderPath).Data.(map[string]any)
	require.Equal(t, testEndpoint+"/v1", provider["baseUrl"])
	require.Equal(t, "apiKey", provider["auth"])
	require.Equal(t, true, provider["authHeader"])
	models := provider["models"].([]any)
	responses := models[0].(map[string]any)
	require.Equal(t, "openai-responses", responses["api"])
	require.Equal(t, []any{"text", "image"}, responses["input"])
	require.Equal(t, routes[0].ContextWindow, responses["contextWindow"])
	require.Equal(t, routes[0].OutputLimit, responses["maxTokens"])
	require.Equal(t, readPrice, get(responses, []string{"cost", "cacheRead"}).Data)
	require.Equal(t, map[string]any{"mode": "effort", "efforts": []any{"low", "high", "max"}, "requiresEffort": true}, responses["thinking"])
	gemini := models[1].(map[string]any)
	require.Equal(t, "google-generative-ai", gemini["api"])
	require.Equal(t, testEndpoint+"/v1beta", gemini["baseUrl"])
	require.Equal(t, "google-level", get(gemini, []string{"thinking", "mode"}).Data)
	messages := models[2].(map[string]any)
	require.Equal(t, "anthropic-messages", messages["api"])
	require.Equal(t, testEndpoint, messages["baseUrl"])
	require.Equal(t, "anthropic-adaptive", get(messages, []string{"thinking", "mode"}).Data)
	chat := models[3].(map[string]any)
	require.Equal(t, "openai-completions", provider["api"])
	require.Equal(t, false, get(chat, []string{"thinking", "requiresEffort"}).Data)
	require.Equal(t, "medium", get(chat, []string{"compat", "reasoningEffortMap", "medium"}).Data)
	require.Equal(t, "none-effort", get(chat, []string{"compat", "reasoningDisableMode"}).Data)

	routes[2].UpstreamModel = "claude-sonnet-4-5"
	require.Equal(t, "budget", get(ompModel(routes[2], testEndpoint), []string{"thinking", "mode"}).Data)
	routes[3].ReasoningLevels = []string{"none"}
	plain := ompModel(routes[3], testEndpoint)
	require.Equal(t, false, plain["reasoning"])
	require.NotContains(t, plain, "thinking")
}

func TestOMPUserSettings(t *testing.T) {
	h := ompHarness{}
	dir := t.TempDir()
	models := filepath.Join(dir, "models.yaml")
	config := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(models, []byte(`# Personal providers
providers:
  local: &local
    baseUrl: http://localhost:4000
    apiKey: "!read-local-key"
  second:
    <<: *local
    baseUrl: http://localhost:5000
`), 0o600))
	require.NoError(t, os.WriteFile(config, []byte(`modelRoles:
  default: other/chat:high
  smol: local/fast
  slow: "@review"
`), 0o600))
	d, err := h.Detect(t.Context(), fakeExecer{}, dir)
	require.NoError(t, err)
	require.Equal(t, models, d.Path)
	providers, roles := load(t, models), load(t, config)
	setup(t, h, models, testRoutes(), Selection{Background: "acme/background"})
	status, err := h.Inspect(d)
	require.NoError(t, err)
	require.Equal(t, StateInactive, status.State)
	require.Equal(t, roles, load(t, config))
	require.NoFileExists(t, filepath.Join(dir, "models.yml"))
	require.NoFileExists(t, filepath.Join(dir, "config.yml"))

	// Selecting a managed model in omp can add a thinking suffix. Preserve it
	// on refresh, but report the actual route name in status.
	settings := load(t, config)
	settings["modelRoles"].(map[string]any)["default"] = providerID + "/acme/primary:high"
	save(t, config, settings)
	setup(t, h, models, testRoutes(), Selection{})
	require.Equal(t, settings, load(t, config))
	status, err = h.Inspect(d)
	require.NoError(t, err)
	require.Equal(t, StateConfigured, status.State)
	require.Equal(t, RouteName("acme/primary"), status.DefaultRoute)
	teardown(t, h, models)
	delete(roles["modelRoles"].(map[string]any), "default")
	require.Equal(t, roles, load(t, config))
	require.Equal(t, providers, load(t, models))
	data, err := os.ReadFile(models)
	require.NoError(t, err)
	require.Contains(t, string(data), "# Personal providers")
	require.Contains(t, string(data), "*local")
}

func TestOMPPreservesCommentOnlyFiles(t *testing.T) {
	h := ompHarness{}
	models := settingsPath(t, h)
	config := filepath.Join(filepath.Dir(models), "config.yml")
	comments := map[string]string{
		models: "# Personal providers\n# providers: {}", // No trailing newline.
		config: "# My notes\n# theme: dark\n",
	}
	for path, text := range comments {
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	}
	checkComments := func() {
		t.Helper()
		for path, text := range comments {
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Contains(t, string(data), text, path)
		}
	}
	setup(t, h, models, testRoutes(), Selection{})
	checkComments()
	// Refresh both files before removing the managed settings.
	setup(t, h, models, testRoutes()[:2], Selection{Background: "acme/background"})
	checkComments()
	teardown(t, h, models)
	checkComments()
	require.Empty(t, load(t, models))
	require.Empty(t, load(t, config))
}

func TestOMPPreservesYAMLOnlyValues(t *testing.T) {
	h := ompHarness{}
	path := settingsPath(t, h)
	require.NoError(t, os.WriteFile(path, []byte("custom: {1: keep}\nthreshold: .nan\n"), 0o600))
	check := func() {
		t.Helper()
		d := load(t, path)
		require.Equal(t, map[any]any{1: "keep"}, d["custom"])
		require.True(t, math.IsNaN(d["threshold"].(float64)))
	}
	setup(t, h, path, testRoutes(), Selection{})
	check()
	require.False(t, setup(t, h, path, testRoutes(), Selection{})[0].Changed)
	teardown(t, h, path)
	check()
}

func TestOMPRejectsAliasedProviderChanges(t *testing.T) {
	for _, tc := range []struct{ name, custom string }{
		{"numeric key", "{1: keep}"},
		{"NaN", ".nan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := ompHarness{}
			path := settingsPath(t, h)
			// The alias remains valid, but adding or removing a provider would
			// also change the unrelated mirror. Keep another provider in both cases.
			write := func(managed string) {
				t.Helper()
				data := "custom: " + tc.custom + "\nproviders: &all\n  local: {}\n" + managed + "mirror: *all\n"
				require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
			}
			write("")
			_, err := h.Prepare(path, testRoutes(), PrepareOptions{Endpoint: testEndpoint})
			require.ErrorContains(t, err, "without changing other settings")

			write("  baseten-harness: {}\n")
			_, err = h.Teardown(path)
			require.ErrorContains(t, err, "without changing other settings")
		})
	}
}

func TestOMPRejectsUnsafeSettings(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"models.yml", "providers: {}\n---\nother: private-value\n"},
		{"models.yml", "providers:\n  baseten-harness: &owned {apiKey: private-value}\n  personal: *owned\n"},
		{"config.yml", "modelRoles: [private-value"},
		{"models.json", `{"providers":{"local":{}}}`},
		{"settings.json", `{"theme":"dark"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := ompHarness{}
			path := settingsPath(t, h)
			file := filepath.Join(filepath.Dir(path), tc.name)
			require.NoError(t, os.WriteFile(file, []byte(tc.data), 0o600))
			_, err := h.Prepare(path, testRoutes(), PrepareOptions{Endpoint: testEndpoint})
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-value")
		})
	}
}

func TestOMPNamedProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("PI_CONFIG_DIR", "")
	for _, profile := range []string{"work", "2.dev-test_1", "console", "com10", strings.Repeat("a", 64)} {
		t.Setenv("OMP_PROFILE", profile)
		d, err := (ompHarness{}).Detect(t.Context(), fakeExecer{}, "")
		require.NoError(t, err, profile)
		require.Equal(t, filepath.Join(home, ".omp", "profiles", profile, "agent", "models.yml"), d.Path)
	}
	for _, profile := range []string{"Work", ".work", "-work", "work.", "work/dev", "work dev", "con", "aux.log", "lpt0", "com9.txt", strings.Repeat("a", 65)} {
		t.Setenv("OMP_PROFILE", profile)
		_, err := OMPConfigPath("")
		require.ErrorContains(t, err, "invalid omp profile name", profile)
	}
}

func TestOMPDefaultProfileIgnoresInheritedNamedDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PI_CONFIG_DIR", "")
	t.Setenv("PI_PROFILE", "work")
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".omp", "profiles", "work", "agent"))
	t.Setenv("OMP_PROFILE", "default")
	path, err := OMPConfigPath("")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, ".omp", "agent", "models.yml"), path)
}

func TestOMPRouteSuffix(t *testing.T) {
	h := ompHarness{}
	path := settingsPath(t, h)
	config := filepath.Join(filepath.Dir(path), "config.yml")
	routes := []Route{
		{Name: "acme/gpt", DisplayName: "GPT", TargetAPI: TargetAPIChatCompletions},
		{Name: "acme/gpt:max", DisplayName: "GPT Max", TargetAPI: TargetAPIChatCompletions},
	}
	for _, tc := range []struct {
		selector string
		route    RouteName
	}{
		{"acme/gpt", "acme/gpt"},
		{"acme/gpt:med", "acme/gpt"},
		{"acme/gpt:max", "acme/gpt:max"},
		{"acme/gpt:max:lo", "acme/gpt:max"},
	} {
		t.Run(tc.selector, func(t *testing.T) {
			selector := "baseten-harness/" + tc.selector
			save(t, config, map[string]any{"modelRoles": map[string]any{"default": selector, "tiny": selector}})
			setup(t, h, path, routes, Selection{Primary: tc.route, Background: tc.route})
			require.Equal(t, map[string]any{"default": selector, "tiny": selector}, load(t, config)["modelRoles"])
			status, err := h.Inspect(Detection{Path: path, Installed: true})
			require.NoError(t, err)
			require.Equal(t, StateConfigured, status.State)
			require.Equal(t, tc.route, status.DefaultRoute)
			require.Equal(t, tc.route, status.BackgroundRoute)
		})
	}

	// acme/gpt:max is its own route here, not acme/gpt with max thinking.
	setup(t, h, path, routes, Selection{Primary: "acme/gpt"})
	require.Equal(t, "baseten-harness/acme/gpt", get(load(t, config), ompDefaultPath).Data)
}

func TestOMPTinyRefresh(t *testing.T) {
	h := ompHarness{}
	path := settingsPath(t, h)
	config := filepath.Join(filepath.Dir(path), "config.yml")
	s := Selection{Background: "acme/background"}
	for _, tc := range []struct {
		tiny    string
		managed bool
	}{
		{"baseten-harness/acme/background:low", true},
		{"other/tiny", false},
		{"baseten-harness/acme/background, other/backup", false},
	} {
		save(t, config, map[string]any{"modelRoles": map[string]any{"tiny": tc.tiny, "smol": "other/fast"}})
		setup(t, h, path, testRoutes(), s)
		require.Equal(t, tc.tiny, get(load(t, config), ompTinyPath).Data)
		setup(t, h, path, testRoutes(), Selection{})
		tiny := get(load(t, config), ompTinyPath)
		if tc.managed {
			require.False(t, tiny.Exists)
		} else {
			require.Equal(t, tc.tiny, tiny.Data)
		}
		teardown(t, h, path)
		require.Equal(t, "other/fast", get(load(t, config), []string{"modelRoles", "smol"}).Data)
	}
}
