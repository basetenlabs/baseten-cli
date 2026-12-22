package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

type codexHarness struct{}

// catalogPath is the model catalog Baseten owns next to the Codex settings.
func catalogPath(path string) string {
	return filepath.Join(filepath.Dir(path), "baseten-models.json")
}

func (codexHarness) Name() string { return Codex }

func (h codexHarness) Detect(ctx context.Context, execer Execer, dir string) (Detection, error) {
	dir, err := configDir(dir, "CODEX_HOME", ".codex")
	if err != nil {
		return Detection{}, err
	}
	path := filepath.Join(dir, "config.toml")
	d, err := detect(ctx, execer, h.Name(), codexCandidates(), path)
	if err != nil {
		return d, err
	}
	if runtime.GOOS == "windows" {
		if store, ok := codexStoreInstall(ctx, execer); ok && !slices.ContainsFunc(d.Installs, func(i Install) bool { return SamePath(i.Binary, store.Binary) }) {
			d.Installs = append(d.Installs, store)
			d.Installed = true
		}
	}
	return d, nil
}

const codexWindowsPackage = "OpenAI.Codex"

// codexStoreInstall detects the Microsoft Store / Intune MSIX Codex app, delegates to Get-AppxPackage
// for permissions.
func codexStoreInstall(ctx context.Context, execer Execer) (Install, bool) {
	powershell, err := execer.LookPath("powershell")
	if err != nil {
		return Install{}, false
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var out bytes.Buffer
	command := CommandContext(ctx, powershell, "-NoProfile", "-Command", "Get-AppxPackage -Name "+codexWindowsPackage+" | Select-Object -First 1 Version, InstallLocation | ConvertTo-Json -Compress")
	command.Stdout = &out
	if execer.Exec(command) != nil {
		return Install{}, false
	}
	var pkg struct {
		Version         string
		InstallLocation string
	}
	if json.Unmarshal(bytes.TrimSpace(out.Bytes()), &pkg) != nil || pkg.InstallLocation == "" {
		return Install{}, false
	}
	return Install{
		Kind:    InstallDesktop,
		Binary:  filepath.Join(pkg.InstallLocation, "app", "resources", "codex.exe"),
		Version: pkg.Version,
	}, true
}

func codexCandidates() []candidate {
	candidates := []candidate{cliCandidate("codex")}
	if local := windowsLocalAppData(); runtime.GOOS == "windows" && local != "" {
		candidates = append(candidates, cliCandidate(filepath.Join(local, "Programs", "OpenAI", "Codex", "bin", "codex.exe")))
	}
	return append(candidates, desktopCandidates(desktopCodexBinaries()...)...)
}

// codexBinary is the Codex that codexCommand runs: the CLI, else a desktop app's.
func codexBinary(execer Execer) string {
	for _, c := range codexCandidates() {
		if _, err := execer.LookPath(c.binary); err == nil {
			return c.binary
		}
	}
	return "codex"
}

// linuxDesktopCodex is where the ChatGPT desktop app's x64 .deb package
// installs its bundled Codex.
const linuxDesktopCodex = "/usr/lib/chatgpt/resources/codex"

// CodexDesktopLocations describes where Detect looks for a desktop-bundled
// Codex on this platform, or "" if it looks only on PATH.
func CodexDesktopLocations() string {
	switch runtime.GOOS {
	case "darwin":
		return "ChatGPT.app or Codex.app"
	case "linux":
		return filepath.Dir(filepath.Dir(linuxDesktopCodex))
	case "windows":
		return `%LOCALAPPDATA%\OpenAI\Codex\bin or the Microsoft Store app`
	}
	return ""
}

func desktopCodexBinaries() []string {
	switch runtime.GOOS {
	case "darwin":
		roots := []string{"/Applications"}
		if home, err := os.UserHomeDir(); err == nil {
			roots = append(roots, filepath.Join(home, "Applications"))
		}
		var binaries []string
		for _, root := range roots {
			for _, app := range []string{"ChatGPT.app", "Codex.app"} {
				resources := filepath.Join(root, app, "Contents", "Resources")
				binaries = append(binaries,
					filepath.Join(resources, "codex"),
					filepath.Join(resources, "codex-cli", "CodexCLI.app", "Contents", "MacOS", "codex"),
				)
			}
		}
		return binaries
	case "linux":
		return []string{linuxDesktopCodex}
	case "windows":
		local := windowsLocalAppData()
		if local == "" {
			return nil
		}
		bin := filepath.Join(local, "OpenAI", "Codex", "bin")
		binaries, _ := filepath.Glob(filepath.Join(bin, "*", "codex.exe"))
		binaries = append(binaries, filepath.Join(bin, "codex.exe"))
		slices.SortStableFunc(binaries, func(a, b string) int { return modTime(b).Compare(modTime(a)) })
		return binaries
	}
	return nil
}

// NB(nikhil): Infer which binary contains the latest version, when semvars are not available.
func modTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func codexCommand(ctx context.Context, execer Execer, dir string, args ...string) (string, error) {
	bin, err := execer.LookPath(codexBinary(execer))
	if err != nil {
		return "", err
	}
	var out, errOut bytes.Buffer
	command := CommandContext(ctx, bin, args...)
	command.Env = append(os.Environ(), "CODEX_HOME="+dir)
	command.Stdout, command.Stderr = &out, &errOut
	if err := execer.Exec(command); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w: %v", ctx.Err(), err)
		}
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return out.String(), nil
}

func codexDaemonCommand(ctx context.Context, execer Execer, dir string, args ...string) (map[string]any, error) {
	out, err := codexCommand(ctx, execer, dir, append([]string{"app-server", "daemon"}, args...)...)
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		return nil, err
	}
	return result, nil
}

func CodexLoggedIn(ctx context.Context, execer Execer, dir string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := codexCommand(ctx, execer, dir, "login", "status")
	return err == nil
}

func CodexLogout(ctx context.Context, execer Execer, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := codexCommand(ctx, execer, dir, "logout")
	return err
}

func codexDaemonSettingsPath(dir string) string {
	return filepath.Join(dir, "app-server-daemon", "settings.json")
}

func CodexCloudConfigPath(dir string) string {
	return filepath.Join(dir, "cloud-config-bundle-cache.json")
}

func CodexClearCloudConfig(dir string) error {
	if err := os.Remove(CodexCloudConfigPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func CodexDaemonSocket(ctx context.Context, execer Execer, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, err := codexDaemonCommand(ctx, execer, dir, "version")
	if err != nil || result["status"] != "running" {
		return ""
	}
	socket, _ := result["socketPath"].(string)
	return socket
}

func CodexDaemonClients(ctx context.Context, execer Execer, socket string) (int, error) {
	socket, err := filepath.EvalSymlinks(socket)
	if err != nil {
		return 0, err
	}
	lsof, err := execer.LookPath("lsof")
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	command := exec.CommandContext(ctx, lsof, "-U", "-F", "n")
	command.Stdout = &out
	if err := execer.Exec(command); err != nil {
		return 0, err
	}
	return codexSocketClients(out.String(), socket)
}

func codexSocketClients(lsof, socket string) (int, error) {
	sockets := 0
	for _, line := range strings.Split(lsof, "\n") {
		name, _, _ := strings.Cut(strings.TrimPrefix(line, "n"), " type=")
		if strings.HasPrefix(line, "n") && name == socket {
			sockets++
		}
	}
	if sockets == 0 {
		return 0, errors.New("the daemon socket is not listed by lsof")
	}
	return sockets - 1, nil
}

const codexShutdownGraceKey = "shutdownGraceSeconds"

func CodexSkipShutdownGrace(dir string) (func() error, error) {
	path := codexDaemonSettingsPath(dir)
	original, err := os.ReadFile(path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return nil, err
	}
	settings := map[string]any{}
	if !missing && (json.Unmarshal(original, &settings) != nil || settings == nil) {
		return nil, fmt.Errorf("%s is not a JSON object", path)
	}
	settings[codexShutdownGraceKey] = 0
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, err
	}
	if missing {
		return func() error {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}, nil
	}
	return func() error { return os.WriteFile(path, original, 0o600) }, nil
}

func RestartCodexDaemon(ctx context.Context, execer Execer, dir string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := codexDaemonCommand(ctx, execer, dir, "restart")
	if err != nil {
		return 0, err
	}
	pid, _ := result["pid"].(float64)
	return int(pid), nil
}

func (codexHarness) HasBackgroundRole() bool { return false }

func (codexHarness) BackgroundRoute(Selection) RouteName { return "" }

var codexCredentialPath = []string{"model_providers", providerID, "experimental_bearer_token"}

// The credential helper's timeout and refresh interval, so a long-running
// app-server daemon stays ahead of token expiry.
const (
	codexHelperTimeout         = 5000
	codexHelperRefreshInterval = 5 * 60 * 1000
)

func (codexHarness) SupportsSubagent() bool { return false }

func (codexHarness) SupportsHelper(Detection) bool { return true }

func (codexHarness) Credential(path string) (string, error) {
	return credential(path, codexCredentialPath)
}

// Routes keeps the routes that serve the OpenAI Responses API, which Codex uses
// for every route.
func (codexHarness) Routes(routes []Route) []Route {
	return slices.DeleteFunc(slices.Clone(routes), func(r Route) bool { return !r.Responses })
}

func (codexHarness) Prepare(path string, routes []Route, opts PrepareOptions) ([]*Plan, error) {
	s, endpoint, helper := opts.Selection, opts.Endpoint, opts.Helper
	switch {
	case s.Background != "":
		return nil, errors.New("--background-route-id is supported only for Claude Code, OpenCode, and omp")
	case s.Subagent != "":
		return nil, errors.New("--subagent-route-id is supported only for Claude Code and OpenCode")
	case s.Fallback != "":
		return nil, errors.New("--fallback-route-id is supported only for Claude Code")
	}
	s, err := s.Resolve(routes)
	if err != nil {
		return nil, err
	}
	provider := map[string]any{
		"name":                 "Baseten",
		"base_url":             strings.TrimRight(endpoint, "/") + "/v1",
		"wire_api":             "responses",
		"requires_openai_auth": false,
		"http_headers":         map[string]any{clientHeader: Codex},
	}
	credentialPath := codexCredentialPath
	if helper != nil {
		credentialPath = nil
		// Absolute: the app-server daemon has no user PATH.
		provider["auth"] = map[string]any{
			"command":             helper.Path,
			"args":                helper.args(Codex),
			"timeout_ms":          codexHelperTimeout,
			"refresh_interval_ms": codexHelperRefreshInterval,
		}
	} else {
		provider["experimental_bearer_token"] = ""
	}
	values := []setting{
		desired([]string{"model"}, string(s.Primary)),
		desired([]string{"model_provider"}, providerID),
		desired([]string{"model_catalog_json"}, catalogPath(path)),
		desired([]string{"review_model"}, string(s.Primary)),
		desired([]string{"model_providers", providerID}, provider),
	}
	// Blocking ChatGPT login keeps a ChatGPT workspace's default model from
	// overriding the route in new threads.
	forcedLogin := []string{"forced_login_method"}
	p, err := prepareSettings(path, credentialPath, func(data map[string]any) ([]setting, error) {
		switch {
		case !opts.KeepChatGPTLogin:
			return append(values, desired(forcedLogin, "api")), nil
		case data["forced_login_method"] == "api":
			return append(values, setting{Path: forcedLogin}), nil
		default:
			return values, nil
		}
	})
	if err != nil {
		return nil, err
	}
	models := []any{}
	for i, r := range routes {
		efforts := xhighReasoningLevels(r.ReasoningLevels)
		levels := []any{}
		for _, level := range efforts {
			levels = append(levels, map[string]any{"effort": level, "description": level})
		}
		low, _ := reasoningBounds(efforts)
		// Codex requires every field.
		model := map[string]any{
			"slug":                         string(r.Name),
			"display_name":                 r.DisplayName,
			"description":                  "Baseten route",
			"base_instructions":            "",
			"default_reasoning_level":      low,
			"supported_reasoning_levels":   levels,
			"shell_type":                   "shell_command",
			"visibility":                   "list",
			"supported_in_api":             true,
			"priority":                     i,
			"supports_reasoning_summaries": false,
			"support_verbosity":            false,
			"default_verbosity":            nil,
			"apply_patch_tool_type":        nil,
			"truncation_policy":            map[string]any{"mode": "tokens", "limit": 10000},
			"context_window":               r.ContextWindow,
			"input_modalities":             r.InputModalities,
			"supports_parallel_tool_calls": r.ParallelTools,
			"supports_search_tool":         true,
			"experimental_supported_tools": []any{},
		}
		if r.AutoCompactTokenLimit > 0 {
			model["auto_compact_token_limit"] = r.AutoCompactTokenLimit
		}
		models = append(models, model)
	}
	catalog, err := prepareSettings(catalogPath(path), nil, func(map[string]any) ([]setting, error) {
		return []setting{desired([]string{"models"}, models)}, nil
	})
	if err != nil {
		return nil, err
	}
	// The catalog precedes the settings that reference it.
	return []*Plan{catalog, p}, nil
}

func codexTeardownPaths(data map[string]any, catalog string) [][]string {
	paths := [][]string{{"model_providers", providerID}}
	// Only reset shared defaults while Baseten is the selected provider.
	if data["model_provider"] == providerID {
		paths = append(paths, []string{"model_provider"}, []string{"model"}, []string{"review_model"})
	}
	if path, ok := data["model_catalog_json"].(string); ok && SamePath(path, catalog) {
		paths = append(paths, []string{"model_catalog_json"})
	}
	if data["forced_login_method"] == "api" {
		paths = append(paths, []string{"forced_login_method"})
	}
	return paths
}

func (codexHarness) Teardown(path string) ([]*Plan, error) {
	config, err := prepareTeardown(path, func(data map[string]any) [][]string {
		return codexTeardownPaths(data, catalogPath(path))
	})
	if err != nil {
		return nil, err
	}
	removal, err := prepareRemoval(catalogPath(path))
	if err != nil {
		return nil, err
	}
	return []*Plan{config, removal}, nil
}

func (codexHarness) Inspect(d Detection) (Status, error) {
	r, data, err := inspectConfig(d)
	if err != nil {
		return r, err
	}
	r.managed(data, codexTeardownPaths(data, catalogPath(d.Path)))
	f, models, err := readConfig(catalogPath(d.Path))
	switch {
	case err != nil:
		// Setup rewrites a malformed catalog and teardown deletes it.
		r.State = StateIncomplete
		return r, nil
	case r.State == StateNotConfigured:
		if f.exists {
			r.State = StateIncomplete
		}
		return r, nil
	case !get(data, []string{"model_providers", providerID}).Exists || !f.exists:
		r.State = StateIncomplete
	case data["model_provider"] != providerID:
		r.State = StateInactive
	}
	labels := map[string]string{}
	entries, _ := models["models"].([]any)
	for _, entry := range entries {
		if row, ok := entry.(map[string]any); ok {
			name, _ := row["slug"].(string)
			labels[name], _ = row["display_name"].(string)
		}
	}
	r.addRoutes(labels)
	return r, nil
}
