package harness

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Oh My Pi shares Pi's route selection and !command credential convention,
// but not its configuration files, model capabilities, or extensions.
type ompHarness struct{ piHarness }

func (ompHarness) Name() string { return OMP }

func (h ompHarness) Detect(ctx context.Context, execer Execer, dir string) (Detection, error) {
	path, err := OMPConfigPath(dir)
	if err != nil {
		return Detection{}, err
	}
	return detect(ctx, execer, h.Name(), []candidate{cliCandidate("omp")}, path)
}

// OMPConfigPath resolves the selected profile without launching omp from its token helper.
func OMPConfigPath(dir string) (string, error) {
	if dir == "" {
		var err error
		dir, err = ompAgentDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Abs(ompYAMLPath(dir, "models"))
}

var (
	// Match omp's profile rules on every OS. Never fold an invalid name into another team's profile.
	ompProfileName       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	ompReservedName      = regexp.MustCompile(`^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)
	ErrInvalidOMPProfile = errors.New("invalid omp profile name; use a non-reserved lowercase name of up to 64 characters")
)

func ompAgentDir() (string, error) {
	legacy := strings.TrimSpace(os.Getenv("PI_PROFILE"))
	profile, ok := os.LookupEnv("OMP_PROFILE")
	if !ok {
		profile = legacy
	}
	profile = strings.TrimSpace(profile)
	root := cmp.Or(os.Getenv("PI_CONFIG_DIR"), ".omp")
	if profile == "" || profile == "default" {
		// Selecting default from a named profile must not reuse the agent directory
		// exported by the parent omp process. Keep genuine custom directories.
		if ok && legacy != "" && legacy != "default" && os.Getenv("PI_CODING_AGENT_DIR") != "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			if SamePath(os.Getenv("PI_CODING_AGENT_DIR"), filepath.Join(home, root, "profiles", legacy, "agent")) {
				return filepath.Join(home, root, "agent"), nil
			}
		}
		return configDir("", "PI_CODING_AGENT_DIR", root, "agent")
	}
	// Named profiles ignore PI_CODING_AGENT_DIR.
	if !ompProfileName.MatchString(profile) || strings.HasSuffix(profile, ".") || ompReservedName.MatchString(profile) {
		return "", ErrInvalidOMPProfile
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

func (ompHarness) HasBackgroundRole() bool { return true }

// With no Grid background selection, omp resolves tiny through its own smol role.
func (ompHarness) BackgroundRoute(s Selection) RouteName { return s.Background }

var (
	ompDefaultPath = []string{"modelRoles", "default"}
	ompTinyPath    = []string{"modelRoles", "tiny"}
)

// omp accepts unambiguous prefixes of at least two characters for thinking
// levels. The special auto alias must be spelled out.
func ompThinkingSuffix(s string) bool {
	if s == "auto" {
		return true
	}
	if len(s) < 2 {
		return false
	}
	matches := 0
	for _, level := range []string{"inherit", "off", "minimal", "low", "medium", "high", "xhigh", "max", "persistent"} {
		if strings.HasPrefix(level, s) {
			matches++
		}
	}
	return matches == 1
}

// Only a single Grid selector belongs to setup. A user's fallback list can
// contain other providers, and a thinking suffix is not part of a route ID.
func ompRoleRoute(settings map[string]any, path []string) RouteName {
	selector, _ := get(settings, path).Data.(string)
	name, ok := strings.CutPrefix(selector, providerID+"/")
	if !ok || strings.Contains(name, ",") {
		return ""
	}
	if i := strings.LastIndexByte(name, ':'); i > 0 && ompThinkingSuffix(name[i+1:]) {
		name = name[:i]
	}
	return RouteName(name)
}

func ompManagedPaths(settings map[string]any) [][]string {
	var paths [][]string
	for _, path := range [][]string{ompDefaultPath, ompTinyPath} {
		if ompRoleRoute(settings, path) != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

func (ompHarness) Prepare(path string, routes []Route, opts PrepareOptions) ([]*Plan, error) {
	models, primary, err := preparePiModels(path, OMP, routes, opts)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	var warnings []string
	settings, err := prepareSettings(ompYAMLPath(dir, "config"), nil, func(d map[string]any) ([]setting, error) {
		var changes []setting
		background := opts.Selection.Background
		// Don't introduce Grid background requests into an otherwise non-Grid profile.
		if !opts.ExplicitPrimary && !opts.ExplicitBackground && get(d, ompDefaultPath).Exists && ompRoleRoute(d, ompDefaultPath) == "" && !get(d, ompTinyPath).Exists {
			background = ""
		}
		for _, role := range []struct {
			path     []string
			route    RouteName
			explicit bool
			flag     string
		}{
			{ompDefaultPath, primary, opts.ExplicitPrimary, "--primary-route-id"},
			{ompTinyPath, background, opts.ExplicitBackground, "--background-route-id"},
		} {
			current := ompRoleRoute(d, role.path)
			value := get(d, role.path)
			switch {
			case role.route == "":
				if current != "" {
					changes = append(changes, setting{Path: role.path})
				}
			case current == role.route:
				// Keep the user's thinking suffix on a matching Grid selector.
				changes = append(changes, desired(role.path, value.Data))
			case !role.explicit && current == "" && value.Exists:
				warnings = append(warnings, fmt.Sprintf("kept the existing omp %s; use %s during setup to switch to Grid", role.path[1], role.flag))
			default:
				changes = append(changes, desired(role.path, providerID+"/"+string(role.route)))
			}
		}
		return changes, nil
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
	settings.Managed = len(settings.Keys) > 0
	settings.Warnings = warnings
	return []*Plan{models, settings}, nil
}

func (ompHarness) Teardown(path string) ([]*Plan, error) {
	settings, err := prepareTeardown(ompYAMLPath(filepath.Dir(path), "config"), ompManagedPaths)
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
	r.DefaultRoute = ompRoleRoute(settings, ompDefaultPath)
	r.BackgroundRoute = ompRoleRoute(settings, ompTinyPath)
	r.managed(models, [][]string{piProviderPath})
	r.managed(settings, ompManagedPaths(settings))
	if r.State == StateNotConfigured {
		return r, nil
	}
	labels := piModelLabels(models)
	r.addRoutes(labels)
	_, listed := labels[string(r.DefaultRoute)]
	_, backgroundListed := labels[string(r.BackgroundRoute)]
	key, _ := get(models, piCredentialPath).Data.(string)
	switch {
	case key == "" || len(labels) == 0:
		r.State = StateIncomplete
	case r.DefaultRoute == "":
		r.State = StateInactive
	case !listed || (r.BackgroundRoute != "" && !backgroundListed):
		r.State = StateIncomplete
	}
	return r, nil
}
