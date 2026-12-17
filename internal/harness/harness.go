// Package harness configures coding harnesses (Claude, which is Claude Code
// and Claude Desktop together, Codex, OpenCode, Pi, and omp) to use Baseten routes,
// and removes that configuration again.
//
// Setup overwrites a fixed set of integration settings in each harness's native
// settings file. There are no backups: repeating setup refreshes the same
// settings, and teardown deletes them so the harness's native defaults apply.
// Unrelated settings are left alone, and previous values of overwritten
// settings are not restored. Setup and teardown are idempotent.
//
// A harness that supports it runs `baseten grid token` for its credential
// instead of storing a key; setup then removes any key it stored before.
package harness

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/basetenlabs/baseten-go/client/managementapi"
	"github.com/tailscale/hujson"
)

// Harness names, as accepted by --harness.
const (
	// Claude configures Claude Code and, when the app is installed, Claude Desktop.
	Claude   = "claude"
	Codex    = "codex"
	OpenCode = "opencode"
	Pi       = "pi"
	OMP      = "omp"
)

// ClaudeCode is the client name Claude Code and Claude Desktop send on the
// wire, which Baseten keys their catalog, team defaults and usage on. It was
// also the name of the claude harness before Claude Desktop joined it, so
// configurations written then still pass it to 'grid token'.
const ClaudeCode = "claude-code"

// Normalize maps a harness name that has since changed to its current one.
func Normalize(name string) string {
	if name == ClaudeCode {
		return Claude
	}
	return name
}

// Integration states reported by [Harness.Inspect].
const (
	StateNotConfigured = "not-configured"
	StateConfigured    = "configured"
	// StateInactive means Baseten settings exist but another provider is selected.
	StateInactive = "inactive"
	// StateIncomplete means some Baseten settings are missing; rerun setup or teardown.
	StateIncomplete = "incomplete"
)

const providerID = "baseten-harness"

// clientHeader names the harness on each request. Baseten's /v1/models answers
// with a harness-specific catalog for claude-code and codex.
const clientHeader = "X-Baseten-Grid-Client"

// RouteName is a grid route's model ID, the name a harness sends as `model`.
// It is distinct from a Model API slug, which grid hosts do not serve as a route.
type RouteName string

// Harness configures one coding harness. API access, user interaction, and
// output belong to the calling command.
type Harness interface {
	// Name is the --harness value.
	Name() string
	// Detect finds the harness executable and its settings file in configDir,
	// or in the harness's native configuration directory when configDir is empty.
	Detect(ctx context.Context, execer Execer, configDir string) (Detection, error)
	// Prepare plans setup of the settings file at path. With opts.Helper, the
	// harness runs it for its credential. Without it, ApplyPlans inserts a
	// static one.
	Prepare(path string, routes []Route, opts PrepareOptions) ([]*Plan, error)
	// Inspect reports the integration state of the detected settings file.
	Inspect(d Detection) (Status, error)
	// Teardown plans removal of the integration settings at path.
	Teardown(path string) ([]*Plan, error)
	// HasBackgroundRole reports whether the harness has a setting for
	// lightweight background tasks.
	HasBackgroundRole() bool
	// BackgroundRoute is the route for lightweight background tasks, or "" if
	// no Grid route is selected for that role.
	BackgroundRoute(selection Selection) RouteName
	// SupportsSubagent reports whether --subagent-route-id applies to this harness.
	SupportsSubagent() bool
	// SupportsHelper reports whether the harness can run a [Helper] for its
	// credential instead of storing a key.
	SupportsHelper(d Detection) bool
	// Credential returns the routes API key setup wrote to the settings file at
	// path, or "" if there is none.
	Credential(path string) (string, error)
	// Routes returns the routes the harness can call, in order.
	Routes(routes []Route) []Route
}

type PrepareOptions struct {
	Selection Selection
	// ExplicitPrimary is true only when setup was given --primary-route-id,
	// not when sync replays a recorded selection.
	ExplicitPrimary bool
	// ExplicitBackground similarly allows setup, but not sync, to replace a personal background model.
	ExplicitBackground bool
	Endpoint           string
	Helper             *Helper
	CLI                string
	// Installs are the copies of the harness Detect found, for a harness that
	// configures each kind of install in its own files.
	Installs                  []Install
	NoClaudeServedModel       bool
	NoPiServedModel           bool
	NoOpenCodeServedModel     bool
	GitContext                bool
	ClaudeExtendedPromptCache bool
	KeepChatGPTLogin          bool
}

// Helper is the credential command a harness runs instead of storing a key:
// this CLI, with the profile setup used pinned so the harness resolves the
// same one regardless of its environment.
type Helper struct {
	Path    string
	Profile string
}

// args are the credential command's arguments after the CLI path.
func (h *Helper) args(name string) []string {
	return []string{"grid", "token", "--harness", name, "--profile", h.Profile}
}

func (h *Helper) shellCommand(name string) (string, error) {
	exe, err := QuoteShellArg("Grid helper path", h.Path)
	if err != nil {
		return "", err
	}
	profile, err := QuoteShellArg("profile name", h.Profile)
	if err != nil {
		return "", err
	}
	return exe + " grid token --harness " + name + " --profile " + profile, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// NB(nikhil): Rejects `%`, `!` and `"` on Windows instead of escaping them, since there's no
// escaping that's safe everywhere. Low risk to reject these characters for now.
func QuoteShellArg(field, value string) (string, error) {
	if runtime.GOOS != "windows" {
		return shellQuote(value), nil
	}
	if strings.ContainsAny(value, "%!\"\r\n") {
		return "", fmt.Errorf("%s cannot contain %%, !, double quotes or line breaks on Windows", field)
	}
	return cmdQuote(value), nil
}

var commandContext = exec.CommandContext

func CommandContext(ctx context.Context, binary string, args ...string) *exec.Cmd {
	return commandContext(ctx, binary, args...)
}

func cmdQuote(s string) string {
	parts := strings.Split(s, `"`)
	for i, part := range parts {
		trailing := len(part) - len(strings.TrimRight(part, `\`))
		parts[i] += strings.Repeat(`\`, trailing)
	}
	return `"` + strings.Join(parts, `\"`) + `"`
}

func SamePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return a == b
}

func Supported() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "linux" || runtime.GOOS == "windows"
}

// All returns every supported harness.
func All() []Harness {
	return []Harness{claudeHarness{}, codexHarness{}, openCodeHarness{}, piHarness{}, ompHarness{}}
}

// TargetAPI is the wire protocol a harness calls a route with.
type TargetAPI string

const (
	TargetAPIMessages        TargetAPI = "messages"
	TargetAPIResponses       TargetAPI = "responses"
	TargetAPIChatCompletions TargetAPI = "chat-completions"
	TargetAPIGemini          TargetAPI = "gemini"
)

var targetAPIsByFormat = map[managementapi.GridRouteMetadataApiFormats]TargetAPI{
	managementapi.GridRouteMetadataApiFormats_messages:         TargetAPIMessages,
	managementapi.GridRouteMetadataApiFormats_responses:        TargetAPIResponses,
	managementapi.GridRouteMetadataApiFormats_chat_completions: TargetAPIChatCompletions,
	managementapi.GridRouteMetadataApiFormats_gemini:           TargetAPIGemini,
}

type RouteAliasKind string

const (
	RouteAliasKindClaudeDesktop RouteAliasKind = "CLAUDE_DESKTOP"
	// RouteAliasKindAlias names another model ID the gateway resolves to the route.
	RouteAliasKindAlias RouteAliasKind = "ALIAS"
)

type RouteAlias struct {
	Name string         `json:"name"`
	Kind RouteAliasKind `json:"kind"`
}

// Route is a Baseten route as shown in a harness's model picker, with the model
// capabilities supplied by the route's own metadata.
type Route struct {
	Name               RouteName
	DisplayName        string
	ClaudeDesktopAlias string
	Aliases            []RouteName
	// Provider is the route's upstream provider, such as ProviderAnthropic.
	// It is "" when unknown, as for an intelligent route that picks a model per request.
	Provider              string
	UpstreamModel         string
	IntelligentRoute      bool
	ContextWindow         int
	AutoCompactTokenLimit int
	OutputLimit           int
	InputModalities       []string
	Tools                 bool
	ReasoningLevels       []string
	ParallelTools         bool
	// Messages and Responses report whether the route serves the Anthropic
	// Messages API and the OpenAI Responses API.
	Messages  bool
	Responses bool
	TargetAPI TargetAPI
	// Cost is the provider's list price, or nil if unknown.
	Cost *Cost
}

// Cost holds prices in USD per 1M tokens. Optional prices are nil when unknown.
type Cost struct {
	Input, Output         float64
	CacheRead, CacheWrite *float64
	// LongContext prices long-context requests, when the provider tiers them.
	LongContext *Cost
}

// Providers lists a team's route connections by ID, as the provider each
// one authenticates with.
type Providers map[string]string

// NewProviders indexes a team's connections by ID.
func NewProviders(connections []managementapi.GridConnection) Providers {
	providers := Providers{}
	for _, c := range connections {
		if provider, err := c.Config.Discriminator(); err == nil {
			providers[c.Id] = provider
		}
	}
	return providers
}

// NewRoute converts a route from the routes API, resolving the provider of a
// route that reaches one through a team connection. It fails if the route's
// model metadata is missing or is not enough to configure a harness.
func NewRoute(api managementapi.GridRoute, providers Providers, aliases ...RouteAlias) (Route, error) {
	r := Route{Name: RouteName(api.Name), DisplayName: api.DisplayName, IntelligentRoute: routeIsIntelligentRoute(api)}
	for _, alias := range aliases {
		switch alias.Kind {
		case RouteAliasKindClaudeDesktop:
			if r.ClaudeDesktopAlias == "" {
				r.ClaudeDesktopAlias = alias.Name
			}
		case RouteAliasKindAlias:
			r.Aliases = append(r.Aliases, RouteName(alias.Name))
		}
	}
	r.Provider, r.UpstreamModel = routeTarget(api, providers)
	m := api.Metadata
	if m == nil {
		return r, fmt.Errorf("route %q has no model metadata", r.Name)
	}
	formats := m.ApiFormats
	if len(formats) == 0 {
		return r, fmt.Errorf("route %q has no supported API formats", r.Name)
	}
	var known bool
	if r.TargetAPI, known = targetAPIsByFormat[formats[0]]; !known {
		return r, fmt.Errorf("route %q prefers unknown API format %q", r.Name, formats[0])
	}
	r.ContextWindow, r.OutputLimit = deref(m.ContextWindow), deref(m.MaxOutputTokens)
	r.AutoCompactTokenLimit = deref(m.AutoCompactTokenLimit)
	r.InputModalities = slices.DeleteFunc(slices.Clone(m.InputModalities), func(modality string) bool {
		return modality != "text" && modality != "image"
	})
	r.Tools = deref(m.Tools)
	r.ReasoningLevels, r.ParallelTools = deref(m.ReasoningEffortLevels), deref(m.ParallelToolCalls)
	r.Messages, r.Responses = slices.Contains(formats, managementapi.GridRouteMetadataApiFormats_messages), slices.Contains(formats, managementapi.GridRouteMetadataApiFormats_responses)
	if c := m.Cost; c != nil {
		r.Cost = newCost(managementapi.ExploreCostValues{Input: c.Input, Output: c.Output, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite})
		if r.Cost != nil && c.LongContext != nil {
			r.Cost.LongContext = newCost(*c.LongContext)
		}
	}
	return r, validateRoute(r)
}

// newCost returns nil unless both input and output prices are known.
func newCost(c managementapi.ExploreCostValues) *Cost {
	if c.Input == nil || c.Output == nil {
		return nil
	}
	return &Cost{Input: *price(c.Input), Output: *price(c.Output), CacheRead: price(c.CacheRead), CacheWrite: price(c.CacheWrite)}
}

// price widens the generated float32 by its shortest decimal form, so 0.3
// stays 0.3 rather than 0.30000001192092896.
func price(p *float32) *float64 {
	if p == nil {
		return nil
	}
	f, _ := strconv.ParseFloat(strconv.FormatFloat(float64(*p), 'g', -1, 32), 64)
	return &f
}

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// validateRoute rejects a route whose metadata the harnesses cannot describe or drive.
func validateRoute(r Route) error {
	switch {
	case !r.Tools:
		return fmt.Errorf("route %q lacks tool support", r.Name)
	case r.ContextWindow <= 0 || r.OutputLimit <= 0 || r.OutputLimit > r.ContextWindow:
		return fmt.Errorf("route %q has no usable context and output limits", r.Name)
	case len(r.InputModalities) == 0:
		return fmt.Errorf("route %q has no input modalities", r.Name)
	}
	for _, level := range r.ReasoningLevels {
		if level != "none" && reasoningRank(level) < 0 {
			return fmt.Errorf("route %q has an unsupported reasoning level", r.Name)
		}
	}
	return nil
}

func routeByName(routes []Route, name RouteName) (Route, bool) {
	i := slices.IndexFunc(routes, func(r Route) bool { return r.Name == name })
	if i < 0 {
		return Route{}, false
	}
	return routes[i], true
}

// xhighReasoningLevels replaces max with xhigh, for harnesses whose highest
// effort level is xhigh.
func xhighReasoningLevels(levels []string) []string {
	out := make([]string, 0, len(levels))
	for _, level := range levels {
		if level == "max" {
			level = "xhigh"
		}
		if !slices.Contains(out, level) {
			out = append(out, level)
		}
	}
	return out
}

var reasoningOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// reasoningRank orders real effort levels, or returns -1 for "none" and unknown levels.
func reasoningRank(level string) int { return slices.Index(reasoningOrder, level) }

// reasoningBounds returns the lowest and highest real effort levels, or nils
// if there are none.
func reasoningBounds(levels []string) (low, high any) {
	ranked := slices.DeleteFunc(slices.Clone(levels), func(l string) bool { return reasoningRank(l) < 0 })
	if len(ranked) == 0 {
		return nil, nil
	}
	byRank := func(a, b string) int { return reasoningRank(a) - reasoningRank(b) }
	return slices.MinFunc(ranked, byRank), slices.MaxFunc(ranked, byRank)
}

// Route providers, as the routes API names them on connections and targets.
const (
	ProviderAnthropic = "ANTHROPIC"
	ProviderOpenAI    = "OPENAI"
	ProviderBaseten   = "BASETEN_MODEL_API"
	ProviderBedrock   = "BEDROCK"
	ProviderVertex    = "VERTEX"
	ProviderAzure     = "AZURE"
	ProviderXAI       = "XAI"
)

var providerOrder = []string{ProviderBaseten, ProviderAnthropic, ProviderOpenAI, ProviderAzure, ProviderXAI, ProviderVertex, ProviderBedrock}

// routeGroupRank puts intelligent routes first, then routes by provider in
// providerOrder, then routes whose provider is unknown.
func routeGroupRank(r Route) int {
	if r.IntelligentRoute {
		return 0
	}
	if i := slices.Index(providerOrder, r.Provider); i >= 0 {
		return 1 + i
	}
	return 1 + len(providerOrder)
}

// SortRoutesByProvider returns routes grouped as harness pickers list them,
// keeping the routes API's newest-first order within each group.
func SortRoutesByProvider(routes []Route) []Route {
	sorted := slices.Clone(routes)
	slices.SortStableFunc(sorted, func(a, b Route) int { return cmp.Compare(routeGroupRank(a), routeGroupRank(b)) })
	return sorted
}

// routeTarget resolves the upstream provider and, for connections, the model ID.
func routeTarget(api managementapi.GridRoute, providers Providers) (string, string) {
	switch kind, _ := api.Target.Discriminator(); kind {
	case ProviderBaseten:
		return ProviderBaseten, ""
	case "CONNECTION":
		if t, err := api.Target.AsGridRouteTargetConnection(); err == nil {
			return providers[t.ConnectionId], t.Model
		}
	}
	return "", ""
}

func routeIsIntelligentRoute(api managementapi.GridRoute) bool {
	kind, _ := api.Target.Discriminator()
	return kind != "" && kind != ProviderBaseten && kind != "CONNECTION"
}

// Selection holds the requested routes. Empty fields use each harness's default.
type Selection struct {
	Primary    RouteName
	Background RouteName
	Subagent   RouteName
	Fallback   RouteName
}

// Resolve defaults the primary route to the first route and the subagent and
// fallback routes to the primary, then checks that every selected route exists.
func (s Selection) Resolve(routes []Route) (Selection, error) {
	if len(routes) == 0 {
		return s, errors.New("no accessible routes")
	}
	s.Primary = cmp.Or(s.Primary, routes[0].Name)
	s.Subagent = cmp.Or(s.Subagent, s.Primary)
	s.Fallback = cmp.Or(s.Fallback, s.Primary)
	for _, name := range []RouteName{s.Primary, s.Background, s.Subagent, s.Fallback} {
		if name != "" && !slices.ContainsFunc(routes, func(r Route) bool { return r.Name == name }) {
			return s, fmt.Errorf("route %q is not one of the team's routes this harness can call", name)
		}
	}
	return s, nil
}

// Detection describes a harness installation and its settings file.
type Detection struct {
	Name      string
	Path      string
	Installed bool
	// Installs lists every copy of the harness found, the one on PATH first.
	// They all read the settings file at Path.
	Installs []Install
}

// Install is one copy of a harness executable.
type Install struct {
	// Kind is how the harness was installed: InstallCLI or InstallDesktop.
	Kind    string
	Binary  string
	Version string
}

// Install kinds.
const (
	InstallCLI     = "CLI"
	InstallDesktop = "Desktop"
)

// candidate is a place a harness executable may be. A bare name is looked up
// on PATH; a path is checked directly.
type candidate struct {
	kind   string
	binary string
}

func cliCandidate(binary string) candidate { return candidate{InstallCLI, binary} }

func desktopCandidates(binaries ...string) []candidate {
	out := make([]candidate, 0, len(binaries))
	for _, binary := range binaries {
		out = append(out, candidate{InstallDesktop, binary})
	}
	return out
}

// Execer runs subprocesses. The CLI's shared executor satisfies it.
type Execer interface {
	LookPath(file string) (string, error)
	Exec(cmd *exec.Cmd) error
}

// detect looks for every candidate and reads the version of each one found.
// The same executable reached two ways, such as a desktop app's CLI that is
// also on PATH, is listed once.
func detect(ctx context.Context, execer Execer, name string, candidates []candidate, path string) (Detection, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return Detection{}, err
	}
	d := Detection{Name: name, Path: path}
	seen := map[string]bool{}
	for _, c := range candidates {
		bin, err := execer.LookPath(c.binary)
		if err != nil {
			continue
		}
		resolved := bin
		if real, err := filepath.EvalSymlinks(bin); err == nil {
			resolved = real
		}
		key := resolved
		if runtime.GOOS == "windows" {
			key = strings.ToLower(resolved)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		d.Installs = append(d.Installs, Install{Kind: c.kind, Binary: bin, Version: version(ctx, execer, bin)})
	}
	d.Installed = len(d.Installs) > 0
	return d, nil
}

func version(ctx context.Context, execer Execer, bin string) string {
	return commandVersion(ctx, execer, bin, "--version")
}

func commandVersion(ctx context.Context, execer Execer, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out bytes.Buffer
	command := CommandContext(ctx, name, args...)
	command.Stdout = &out
	if execer.Exec(command) != nil {
		return ""
	}
	v, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	return v
}

// configDir returns dir, else the directory named by env, else home joined with rel.
func configDir(dir, env string, rel ...string) (string, error) {
	if dir = cmp.Or(dir, os.Getenv(env)); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(append([]string{home}, rel...)...), nil
}

// Status describes the current integration settings of one harness.
type Status struct {
	Detection
	State           string
	DefaultRoute    RouteName
	BackgroundRoute RouteName
	Routes          []Route
	// Managed lists the integration settings present in the file.
	Managed []string
	// NB(nikhil): Claude desktop requres 'Aliases' instead of the traditional `Name`
	NameColumnOverride *string
}

func inspectConfig(d Detection) (Status, map[string]any, error) {
	r := Status{Detection: d, State: StateNotConfigured}
	_, data, err := readConfig(d.Path)
	if err != nil {
		return r, nil, err
	}
	model, _ := data["model"].(string)
	r.DefaultRoute = RouteName(model)
	return r, data, nil
}

func (r *Status) managed(data map[string]any, paths [][]string) {
	for _, path := range paths {
		if get(data, path).Exists {
			r.Managed = append(r.Managed, pathKey(path))
		}
	}
	if len(r.Managed) > 0 {
		r.State = StateConfigured
	}
}

func (r *Status) addRoutes(labels map[string]string) {
	for name, label := range labels {
		r.Routes = append(r.Routes, Route{Name: RouteName(name), DisplayName: label})
	}
	slices.SortFunc(r.Routes, func(a, b Route) int { return strings.Compare(string(a.Name), string(b.Name)) })
}

// Plan is a pending change to one file. It exposes paths and setting names
// only, never credential values.
type Plan struct {
	Harness  string
	Path     string
	Keys     []string
	Replaced []string
	// Changes lists each setting the plan adds, updates or removes, without values.
	// It is empty for plans that write a whole file.
	Changes []Change
	// Warnings are notes about something setup could not do as asked.
	Warnings []string
	Managed  bool
	Changed  bool

	file           *configFile
	data           []byte
	config         map[string]any
	credentialPath []string
	// bearerPath, if set, receives the token as an Authorization header value.
	bearerPath []string
	teardown   bool
	remove     bool
	files      []ownedFile
	// paths are the settings Changes is computed over.
	paths [][]string
}

// ChangeOp says what a plan does to one setting.
type ChangeOp string

const (
	ChangeAdd    ChangeOp = "add"
	ChangeUpdate ChangeOp = "update"
	ChangeRemove ChangeOp = "remove"
)

// Change is one setting a plan adds, updates or removes.
type Change struct {
	Op  ChangeOp
	Key string
}

type ownedFile struct {
	name string
	data []byte
}

// StageCredentials puts the proposed token into configuration files, to aid with diff detection.
func StageCredentials(plans []*Plan, token string) error {
	for _, p := range plans {
		if !p.teardown {
			if err := p.setCredential(token); err != nil {
				return err
			}
		}
	}
	return nil
}

// ApplyPlans writes plans in order, inserting token into setup plans first.
// Concurrent invocations are not supported, and a multi-file operation is not a
// transaction: rerun an interrupted setup or teardown to finish it.
func ApplyPlans(plans []*Plan, token string) error {
	for _, p := range plans {
		if !p.teardown {
			if err := p.setCredential(token); err != nil {
				return err
			}
		}
	}
	for _, p := range plans {
		if err := p.apply(); err != nil {
			return err
		}
	}
	return nil
}

type value struct {
	Exists bool
	Data   any
}

type setting struct {
	Path      []string
	Installed value
}

func pathKey(p []string) string { return strings.Join(p, ".") }

func desired(p []string, v any) setting {
	return setting{Path: p, Installed: value{Exists: true, Data: v}}
}

// Two failed encodings must never count as a match.
func sameEncoding(marshal func(any) ([]byte, error), a, b any) bool {
	aa, err := marshal(a)
	if err != nil {
		return false
	}
	bb, err := marshal(b)
	return err == nil && bytes.Equal(aa, bb)
}

func get(d map[string]any, p []string) value {
	for _, k := range p[:len(p)-1] {
		child, ok := d[k].(map[string]any)
		if !ok {
			return value{}
		}
		d = child
	}
	v, ok := d[p[len(p)-1]]
	return value{Exists: ok, Data: v}
}

func put(d map[string]any, p []string, v value) error {
	if len(p) == 1 {
		if v.Exists {
			d[p[0]] = v.Data
		} else {
			delete(d, p[0])
		}
		return nil
	}
	child, ok := d[p[0]].(map[string]any)
	if !ok {
		if _, exists := d[p[0]]; exists {
			return fmt.Errorf("%s conflicts with a scalar", p[0])
		}
		if !v.Exists {
			return nil
		}
		child = map[string]any{}
		d[p[0]] = child
	}
	if err := put(child, p[1:], v); err != nil {
		return err
	}
	if len(child) == 0 {
		delete(d, p[0])
	}
	return nil
}

func readConfig(path string) (*configFile, map[string]any, error) {
	f, err := readFile(path)
	if err != nil {
		return nil, nil, err
	}
	d, err := decodeConfig(path, f.data)
	return f, d, err
}

// credential reads the string at key from the settings file at path.
func credential(path string, key []string) (string, error) {
	_, data, err := readConfig(path)
	if err != nil {
		return "", err
	}
	token, _ := get(data, key).Data.(string)
	return token, nil
}

func prepareSettings(path string, credentialPath []string, build func(map[string]any) ([]setting, error)) (*Plan, error) {
	f, d, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	original, err := decodeConfig(path, f.data)
	if err != nil {
		return nil, err
	}
	settings, err := build(d)
	if err != nil {
		return nil, err
	}
	p := &Plan{Path: path, Managed: true, file: f, config: d, credentialPath: credentialPath}
	for _, v := range settings {
		if err := put(d, v.Path, v.Installed); err != nil {
			return nil, err
		}
		p.addKey(v.Path)
	}
	if len(credentialPath) > 0 && !slices.ContainsFunc(p.paths, func(k []string) bool { return slices.Equal(k, credentialPath) }) {
		p.paths = append(p.paths, credentialPath)
	}
	// Keep the file's credential until ApplyPlans inserts the real one, so a
	// preview only reports real changes.
	if len(credentialPath) > 0 {
		if current := get(original, credentialPath); current.Exists {
			if err := put(d, credentialPath, current); err != nil {
				return nil, err
			}
		}
	}
	for _, v := range settings {
		if before := get(original, v.Path); before.Exists && !sameEncoding(json.Marshal, before, get(d, v.Path)) {
			p.Replaced = append(p.Replaced, pathKey(v.Path))
		}
	}
	return p, p.encode()
}

// prepareTeardown deletes the settings that scope reports as Baseten's.
func prepareTeardown(path string, scope func(map[string]any) [][]string) (*Plan, error) {
	f, d, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	p := &Plan{Path: path, file: f, config: d, teardown: true}
	for _, key := range scope(d) {
		if !get(d, key).Exists {
			continue
		}
		if err := put(d, key, value{}); err != nil {
			return nil, err
		}
		p.addKey(key)
	}
	p.Managed = len(p.Keys) > 0
	return p, p.encode()
}

// prepareRemoval deletes a file Baseten owns entirely. Shared settings files are
// never deleted, even when teardown leaves them empty.
func prepareRemoval(path string) (*Plan, error) {
	f, err := readFile(path)
	if err != nil {
		return nil, err
	}
	return &Plan{Path: path, file: f, Managed: f.exists, Changed: f.exists, teardown: true, remove: true}, nil
}

func prepareFiles(dir string, files []ownedFile) *Plan {
	p := &Plan{Path: dir, Managed: true, files: files}
	for _, f := range files {
		p.Keys = append(p.Keys, f.name)
		current, err := os.ReadFile(filepath.Join(dir, f.name))
		switch {
		case err != nil:
			p.Changes = append(p.Changes, Change{Op: ChangeAdd, Key: f.name})
		case !bytes.Equal(current, f.data):
			p.Changes = append(p.Changes, Change{Op: ChangeUpdate, Key: f.name})
		}
		p.Changed = len(p.Changes) > 0
	}
	return p
}

func prepareFilesRemoval(dir string, files []ownedFile) *Plan {
	p := &Plan{Path: dir, teardown: true, remove: true}
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(dir, f.name)); err == nil {
			p.Keys = append(p.Keys, f.name)
			p.Changes = append(p.Changes, Change{Op: ChangeRemove, Key: f.name})
			p.files = append(p.files, f)
		}
	}
	p.Managed, p.Changed = len(p.files) > 0, len(p.files) > 0
	return p
}

func prepareSealedFile(path string, body []byte, missing string) ([]*Plan, error) {
	f, err := readFile(path)
	if err != nil {
		return nil, err
	}
	if f.exists && !gridSetupSealed(f.data) {
		return []*Plan{{Path: path, Warnings: []string{"left " + path + " unchanged because Grid didn't create it; " + missing}, file: f, data: f.data}}, nil
	}
	data := append(slices.Clone(body), gridSetupSeal(body)...)
	return []*Plan{{Path: path, Managed: true, Changed: !bytes.Equal(data, f.data), file: f, data: data}}, nil
}

func prepareSealedFileRemoval(path string) ([]*Plan, error) {
	f, err := readFile(path)
	if err != nil || !f.exists || !gridSetupSealed(f.data) {
		return nil, err
	}
	return []*Plan{{Path: path, Managed: true, Changed: true, file: f, teardown: true, remove: true}}, nil
}

func gridSetupSeal(body []byte) string {
	return fmt.Sprintf("export const basetenGridSetupSha256 = \"%x\";\n", sha256.Sum256(body))
}

func gridSetupSealed(data []byte) bool {
	i := bytes.LastIndexByte(bytes.TrimSuffix(data, []byte("\n")), '\n')
	return string(data[i+1:]) == gridSetupSeal(data[:i+1])
}

func (p *Plan) encode() error {
	original, err := decodeConfig(p.Path, p.file.data)
	if err != nil {
		return err
	}
	p.data = p.file.data
	if !reflect.DeepEqual(original, p.config) {
		if p.data, err = encodeConfig(p.Path, p.config, p.file.data, p.paths); err != nil {
			return err
		}
	}
	p.Changed = !bytes.Equal(p.data, p.file.data)
	p.Changes = nil
	for _, path := range p.paths {
		before, after := get(original, path), get(p.config, path)
		switch {
		case sameEncoding(json.Marshal, before, after):
		case !before.Exists:
			p.Changes = append(p.Changes, Change{Op: ChangeAdd, Key: pathKey(path)})
		case !after.Exists:
			p.Changes = append(p.Changes, Change{Op: ChangeRemove, Key: pathKey(path)})
		default:
			p.Changes = append(p.Changes, Change{Op: ChangeUpdate, Key: pathKey(path)})
		}
	}
	return nil
}

func (p *Plan) addKey(path []string) {
	p.Keys = append(p.Keys, pathKey(path))
	p.paths = append(p.paths, path)
}

func (p *Plan) setCredential(token string) error {
	if len(p.credentialPath) == 0 {
		return nil
	}
	if err := put(p.config, p.credentialPath, value{Exists: true, Data: token}); err != nil {
		return err
	}
	if len(p.bearerPath) > 0 {
		if err := put(p.config, p.bearerPath, value{Exists: true, Data: "Bearer " + token}); err != nil {
			return err
		}
	}
	return p.encode()
}

func (p *Plan) apply() error {
	switch {
	case !p.Changed:
		return nil
	case len(p.files) > 0 && p.remove:
		return removeFiles(p.Path, p.files)
	case len(p.files) > 0:
		return writeFiles(p.Path, p.files)
	case p.remove:
		if err := os.Remove(p.Path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case p.teardown:
		// An existing file keeps its permissions.
		return os.WriteFile(p.Path, p.data, 0o600)
	default:
		if err := os.MkdirAll(filepath.Dir(p.Path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p.Path, p.data, 0o600); err != nil {
			return err
		}
		// Setup writes a credential, so the file is private.
		return os.Chmod(p.Path, 0o600)
	}
}

func writeFiles(dir string, files []ownedFile) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f.name), f.data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func removeFiles(dir string, files []ownedFile) error {
	for _, f := range slices.Backward(files) {
		if err := os.Remove(filepath.Join(dir, f.name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		return os.Remove(dir)
	}
	return nil
}

func decode(b []byte) (map[string]any, error) {
	d := map[string]any{}
	if len(bytes.TrimSpace(b)) == 0 {
		return d, nil
	}
	// Standardize accepts plain JSON too, so .json and .jsonc share one reader.
	standardized, err := hujson.Standardize(bytes.Clone(b))
	if err != nil {
		return nil, errors.New("invalid settings JSON; repair it before continuing")
	}
	decoder := json.NewDecoder(bytes.NewReader(standardized))
	decoder.UseNumber()
	if err := decoder.Decode(&d); err != nil || d == nil {
		return nil, errors.New("invalid settings JSON; repair it before continuing")
	}
	return d, nil
}

func encode(d any) ([]byte, error) {
	b, err := json.MarshalIndent(d, "", "  ")
	return append(b, '\n'), err
}

func decodeConfig(path string, b []byte) (map[string]any, error) {
	switch filepath.Ext(path) {
	case ".yml", ".yaml":
		return decodeYAML(b)
	case ".toml":
		d := map[string]any{}
		if _, err := toml.Decode(string(b), &d); err != nil {
			return nil, errors.New("invalid settings TOML; repair it before continuing")
		}
		return d, nil
	default:
		return decode(b)
	}
}

// JSONC and TOML are re-encoded. YAML edits only replace the managed paths
// in the existing document, so unrelated comments and aliases survive.
func encodeConfig(path string, d map[string]any, original []byte, paths [][]string) ([]byte, error) {
	switch filepath.Ext(path) {
	case ".yml", ".yaml":
		return encodeYAML(original, d, paths)
	case ".toml":
		var b bytes.Buffer
		err := toml.NewEncoder(&b).Encode(d)
		return b.Bytes(), err
	default:
		return encode(d)
	}
}

// configFile is a settings file as read before planning.
type configFile struct {
	exists bool
	data   []byte
}

func readFile(path string) (*configFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &configFile{}, nil
	}
	return &configFile{exists: err == nil, data: data}, err
}
