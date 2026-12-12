package harness

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Oh My Pi shares Pi's route selection and !command credential convention,
// but not its configuration files, model capabilities, or extensions.
type ompHarness struct{ piHarness }

func (ompHarness) Name() string { return OMP }

func (h ompHarness) Detect(ctx context.Context, execer Execer, dir string) (Detection, error) {
	if dir == "" {
		var err error
		dir, err = ompAgentDir()
		if err != nil {
			return Detection{}, err
		}
	}
	return detect(ctx, execer, h.Name(), []candidate{cliCandidate("omp")}, ompYAMLPath(dir, "models"))
}

func ompAgentDir() (string, error) {
	profile, ok := os.LookupEnv("OMP_PROFILE")
	if !ok {
		profile = os.Getenv("PI_PROFILE")
	}
	profile = strings.TrimSpace(profile)
	root := cmp.Or(os.Getenv("PI_CONFIG_DIR"), ".omp")
	if profile == "" || profile == "default" {
		return configDir("", "PI_CODING_AGENT_DIR", root, "agent")
	}
	// Named profiles ignore PI_CODING_AGENT_DIR.
	if !filepath.IsLocal(profile) || filepath.Base(profile) != profile || profile == "." {
		return "", errors.New("invalid omp profile name; use --config-dir to select an agent directory")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, root, "profiles", profile, "agent"), nil
}

// omp prefers .yml but updates an existing .yaml file in place.
func ompYAMLPath(dir, name string) string {
	path := filepath.Join(dir, name+".yml")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		alternate := filepath.Join(dir, name+".yaml")
		if _, err := os.Stat(alternate); !os.IsNotExist(err) {
			return alternate
		}
	}
	return path
}

func ompModel(r Route, baseURL string) map[string]any {
	model := piModelBase(r, baseURL)
	if r.DisplayName == "" {
		delete(model, "name") // omp rejects an explicitly empty name
	}
	if c := r.Cost; c != nil {
		// omp's YAML accepts a flat per-million-token price, not Pi's tiers.
		model["cost"] = map[string]any{
			"input": c.Input, "output": c.Output,
			"cacheRead": deref(c.CacheRead), "cacheWrite": deref(c.CacheWrite),
		}
	}
	// A sparse ladder must stay sparse. "none" is an off switch, not an effort.
	var efforts []string
	for _, level := range reasoningOrder {
		if slices.Contains(r.ReasoningLevels, level) {
			efforts = append(efforts, level)
		}
	}
	model["reasoning"] = len(efforts) > 0
	if len(efforts) == 0 {
		return model
	}
	off := slices.Contains(r.ReasoningLevels, "none")
	mode := "effort"
	switch r.TargetAPI {
	case TargetAPIGemini:
		mode = "google-level"
	case TargetAPIMessages:
		mode = "anthropic-adaptive"
		if !piAdaptiveThinking(r.UpstreamModel) {
			mode = "budget"
		}
	case TargetAPIChatCompletions:
		// Avoid probing the gateway or inheriting a model-family remapping
		// (e.g. promoting medium to high when the route accepts medium).
		identity := make(map[string]string, len(efforts))
		for _, level := range efforts {
			identity[level] = level
		}
		compat := map[string]any{"thinkingFormat": "openai", "supportsReasoningEffort": true, "reasoningEffortMap": identity}
		if off {
			compat["reasoningDisableMode"] = "none-effort"
		}
		model["compat"] = compat
	}
	model["thinking"] = map[string]any{"mode": mode, "efforts": efforts, "requiresEffort": !off}
	return model
}

var ompDefaultPath = []string{"modelRoles", "default"}

// Only a single Grid selector belongs to setup. A user's fallback list can
// contain other providers, and a thinking suffix is not part of a route ID.
func ompDefaultRoute(settings map[string]any) RouteName {
	selector, _ := get(settings, ompDefaultPath).Data.(string)
	name, ok := strings.CutPrefix(selector, providerID+"/")
	if !ok || strings.Contains(name, ",") {
		return ""
	}
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		effort := name[i+1:]
		if effort == "off" || effort == "auto" || reasoningRank(effort) >= 0 {
			name = name[:i]
		}
	}
	return RouteName(name)
}

func ompDefaultPaths(settings map[string]any) [][]string {
	if ompDefaultRoute(settings) == "" {
		return nil
	}
	return [][]string{ompDefaultPath}
}

func (ompHarness) Prepare(path string, routes []Route, opts PrepareOptions) ([]*Plan, error) {
	models, primary, err := preparePiModels(path, OMP, routes, opts)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	settings, err := prepareSettings(ompYAMLPath(dir, "config"), nil, func(d map[string]any) ([]setting, error) {
		current := ompDefaultRoute(d)
		if current == primary {
			// Keep any explicit thinking level on this route.
			return []setting{desired(ompDefaultPath, get(d, ompDefaultPath).Data)}, nil
		}
		if !opts.ExplicitPrimary && current == "" && get(d, ompDefaultPath).Exists {
			return nil, nil
		}
		return []setting{desired(ompDefaultPath, providerID+"/"+string(primary))}, nil
	})
	if err != nil {
		return nil, err
	}
	// Creating YAML first would suppress omp's migration of existing settings.
	for _, file := range []struct {
		plan   *Plan
		legacy string
	}{{models, "models.json"}, {settings, "settings.json"}} {
		if !file.plan.file.exists {
			if _, err := os.Stat(filepath.Join(dir, file.legacy)); !os.IsNotExist(err) {
				return nil, fmt.Errorf("run omp to migrate %s before setting up Grid, or select a different --config-dir", file.legacy)
			}
		}
	}
	if len(settings.Keys) == 0 {
		settings.Managed = false
		settings.Warnings = []string{"kept the existing omp default; use --primary-route-id during setup to switch to Grid"}
	}
	return []*Plan{models, settings}, nil
}

func (ompHarness) Teardown(path string) ([]*Plan, error) {
	settings, err := prepareTeardown(ompYAMLPath(filepath.Dir(path), "config"), ompDefaultPaths)
	if err != nil {
		return nil, err
	}
	models, err := prepareTeardown(path, func(map[string]any) [][]string { return [][]string{piProviderPath} })
	if err != nil {
		return nil, err
	}
	return []*Plan{settings, models}, nil
}

func (ompHarness) Inspect(d Detection) (Status, error) {
	r, models, err := inspectConfig(d)
	if err != nil {
		return r, err
	}
	_, settings, err := readConfig(ompYAMLPath(filepath.Dir(d.Path), "config"))
	if err != nil {
		return r, err
	}
	r.DefaultRoute = ompDefaultRoute(settings)
	r.managed(models, [][]string{piProviderPath})
	r.managed(settings, ompDefaultPaths(settings))
	if r.State == StateNotConfigured {
		return r, nil
	}
	labels := piModelLabels(models)
	r.addRoutes(labels)
	_, listed := labels[string(r.DefaultRoute)]
	key, _ := get(models, piCredentialPath).Data.(string)
	switch {
	case key == "" || len(labels) == 0:
		r.State = StateIncomplete
	case r.DefaultRoute == "":
		r.State = StateInactive
	case !listed:
		r.State = StateIncomplete
	}
	return r, nil
}
