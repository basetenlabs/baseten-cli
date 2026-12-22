package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-cli/internal/harness"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/client/managementapi"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func init() {
	Register("grid setup", commandGridSetup)
	Register("grid status", commandGridStatus)
	Register("grid sync", commandGridSync)
	Register("grid teardown", commandGridTeardown)
	Register("grid token", commandGridToken)
	Register("grid claude-served-model", commandGridClaudeServedModel)
	Register("grid route-classifier list", commandGridRouteClassifierList)
	Register("grid route-classifier describe", commandGridRouteClassifierDescribe)
	Register("grid team-settings describe", commandGridTeamSettingsDescribe)
	Register("grid team-settings update", commandGridTeamSettingsUpdate)
	Register("grid user-settings list", commandGridUserSettingsList)
	Register("grid user-settings describe", commandGridUserSettingsDescribe)
	Register("grid user-settings update", commandGridUserSettingsUpdate)
}

// gridHarnessPickerLabelWidth caps picker labels so they don't wrap.
const gridHarnessPickerLabelWidth = 80

func gridHarnessInstalls(d harness.Detection) []cmd.GridHarnessInstall {
	installs := make([]cmd.GridHarnessInstall, 0, len(d.Installs))
	for _, install := range d.Installs {
		installs = append(installs, cmd.GridHarnessInstall{Kind: install.Kind, Binary: install.Binary, Version: install.Version})
	}
	return installs
}

// gridHarnessInstallsLabel summarizes a harness's installs as "1.2.3" for one
// CLI, or "1.2.3 (CLI), 2.0.1 (Desktop)" when several were found.
func gridHarnessInstallsLabel(installs []cmd.GridHarnessInstall) string {
	if len(installs) == 0 {
		return "not found"
	}
	parts := make([]string, 0, len(installs))
	for _, install := range installs {
		version := cmp.Or(gridHarnessVersionNumber.FindString(install.Version), "version unavailable")
		if len(installs) > 1 {
			version += " (" + install.Kind + ")"
		}
		parts = append(parts, version)
	}
	return strings.Join(parts, ", ")
}

// gridHarnessVersionNumber finds the version number in a harness's --version
// output, such as "2.1.272" in "2.1.272 (Claude Code)" or "0.134.0" in
// "codex-cli 0.134.0".
var gridHarnessVersionNumber = regexp.MustCompile(`\d+(\.\d+)+\S*`)

type gridSelectedHarness struct {
	harness.Harness
	detection harness.Detection
	selection gridHarnessSelection
}

func (h gridSelectedHarness) recordKey() string {
	return harness.RecordKey(h.Name(), h.detection.Path)
}

type gridSyncRun struct {
	team    *managementapi.Team
	targets []gridHarnessTarget
	plans   []*harness.Plan
	// token is the session's API key for targets set up with --use-session-credential.
	token string
}

// gridSelectHarnesses returns the harnesses a command applies to. Setup offers
// installed harnesses; status and teardown find configured ones, even when
// the harness is no longer installed.
func gridSelectHarnesses(ctx *CommandContext, flags cmd.GridHarnessFlags, setup bool) ([]gridSelectedHarness, error) {
	if !harness.Supported() {
		return nil, errors.New("Grid harness integrations are not supported on this platform")
	}
	explicit := len(flags.Harness) > 0
	if flags.ConfigDir != "" && len(flags.Harness) != 1 {
		return nil, cmd.NewErrUsagef("--config-dir requires exactly one --harness")
	}
	if setup && !explicit && !ctx.IsInteractive() {
		return nil, cmd.NewErrUsagef("pass --harness when stdin is not a terminal")
	}
	var selected []gridSelectedHarness
	for _, h := range harness.All() {
		if explicit && !slices.Contains(flags.Harness, h.Name()) {
			continue
		}
		d, err := h.Detect(ctx, ctx.Execer(), flags.ConfigDir)
		if !explicit && errors.Is(err, harness.ErrInvalidOMPProfile) {
			ctx.Warnf("skipping omp: %v", err)
			continue
		}
		if err != nil {
			return nil, err
		}
		switch {
		case setup && !d.Installed && explicit:
			searched := "not on PATH"
			locations := map[string]string{harness.Codex: harness.CodexDesktopLocations(), harness.OpenCode: harness.OpenCodeDesktopLocations(), harness.Claude: harness.ClaudeDesktopLocations()}
			if l := locations[h.Name()]; l != "" {
				searched += " or in " + l
			}
			return nil, fmt.Errorf("%s is not installed or %s", h.Name(), searched)
		case setup && !d.Installed:
			continue
		case !setup && !explicit:
			status, err := h.Inspect(d)
			if err != nil {
				// One broken file shouldn't hide the other harnesses. An explicit --harness still fails.
				ctx.Warnf("skipping %s: settings at %s are misconfigured: %v", h.Name(), gridHarnessDisplayPath(d.Path), err)
				continue
			}
			if status.State == harness.StateNotConfigured {
				continue
			}
		}
		selected = append(selected, gridSelectedHarness{Harness: h, detection: d})
	}
	if !setup || explicit {
		return selected, nil
	}
	if len(selected) == 0 {
		return nil, errors.New("no supported harnesses are installed")
	}
	// The picker sizes itself for one line per option, so a label that wraps
	// pushes the options below it out of view. Labels leave out the settings
	// path, which can be arbitrarily long, and the rest of the version output.
	options := make([]huh.Option[string], 0, len(selected))
	for _, s := range selected {
		label := ansi.Truncate(s.Name()+"  "+gridHarnessInstallsLabel(gridHarnessInstalls(s.detection)), gridHarnessPickerLabelWidth, "…")
		options = append(options, huh.NewOption(label, s.Name()))
	}
	var names []string
	proceed := true
	// Enter toggles a harness like Space does, so confirming is its own step
	// on the buttons below the list.
	keys := huh.NewDefaultKeyMap()
	keys.MultiSelect.Toggle = key.NewBinding(key.WithKeys("enter", "space", "x"))
	keys.MultiSelect.Next = key.NewBinding(key.WithKeys("tab"))
	keys.MultiSelect.Submit = key.NewBinding(key.WithKeys("tab"))
	list := huh.NewMultiSelect[string]().
		Title("Select harnesses to configure").
		Options(options...).
		// Without a height, huh takes the title's line out of the options' rows
		// and hides the last option.
		Height(len(options) + 1).
		Value(&names).
		Validate(func(names []string) error {
			if len(names) == 0 {
				return errors.New("choose at least one harness")
			}
			return nil
		})
	// The arrow keys carry on from the last harness to the buttons and back,
	// which huh otherwise reaches only with Tab and Shift+Tab.
	last := options[len(options)-1].Value
	err := ctx.RunPromptForm(huh.NewForm(huh.NewGroup(
		&promptArrowExit{Field: list, arrow: "down", exit: tea.KeyPressMsg{Code: tea.KeyTab}, atEdge: func() bool {
			hovered, ok := list.Hovered()
			return ok && hovered == last
		}},
		&promptArrowExit{Field: huh.NewConfirm().Affirmative("Continue").Negative("").Value(&proceed),
			arrow: "up", exit: tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, atEdge: func() bool { return true }},
	)).WithKeyMap(keys))
	if err != nil {
		return nil, err
	}
	if !proceed {
		return nil, huh.ErrUserAborted
	}
	return slices.DeleteFunc(selected, func(s gridSelectedHarness) bool { return !slices.Contains(names, s.Name()) }), nil
}

// gridHarnessTarget pairs a detected harness with the raw setup options to apply.
// Setup fills the record from flags; sync fills it from the harness.json
// record and may blank stored routes that no longer exist.
type gridHarnessTarget struct {
	gridSelectedHarness
	record  harness.Record
	current harness.Selection // Installed routes during sync, never saved as explicit selections.
}

func gridLoadHarnessSetupRoutes(ctx *CommandContext, api *managementapi.Client, selectedTeam string) (*managementapi.Team, []gridHarnessRoute, error) {
	// teamID is the team last sent, which after a pick is the chosen one.
	var teamID *string
	listed, err := CallWithTeam(ctx, api, selectedTeam, func(id *string) ([]gridHarnessRoute, error) {
		teamID = id
		return listGridHarnessRoutes(ctx, api, id)
	})
	if err != nil {
		return nil, nil, err
	}
	if len(listed) == 0 {
		return nil, nil, errors.New("no routes available for this team; create one with 'baseten grid route create'")
	}
	// Harness-scoped routes resolve an omitted team and keep every page in that team.
	team := &managementapi.Team{Id: listed[0].TeamId, Name: listed[0].TeamName}
	if team.Id == "" {
		return nil, nil, errors.New("routes API returned a route without a team ID")
	}
	if teamID != nil && team.Id != *teamID {
		return nil, nil, fmt.Errorf("routes API returned team %q, requested %q", team.Id, *teamID)
	}
	for _, route := range listed {
		if route.TeamId != team.Id {
			return nil, nil, errors.New("routes API returned routes from different teams")
		}
	}
	return team, listed, nil
}

// gridHelperPath returns the fully qualified path in BASETEN_GRID_CLI_WRAPPER unchanged
// when set. Otherwise, it returns the baseten on PATH when it is this binary,
// else this binary with a warning. The PATH entry is kept unresolved so a
// Homebrew upgrade, which moves the symlink target, does not break the helper.
func gridHelperPath() (helper, warning string, err error) {
	if wrapper := os.Getenv("BASETEN_GRID_CLI_WRAPPER"); wrapper != "" {
		return wrapper, "", nil
	}
	if helper, err = os.Executable(); err != nil {
		return "", "", err
	}
	onPath, err := exec.LookPath("baseten")
	if err != nil {
		return helper, fmt.Sprintf("baseten is not on your PATH; harnesses will run %s", helper), nil
	}

	// NB(nikhil): Checks to see whether the version of `baseten` on the PATH is the same one
	// that is currently running. Extra protection for what we write into harness config files.
	onPathInfo, onPathErr := os.Stat(onPath)
	helperInfo, helperErr := os.Stat(helper)
	if onPathErr == nil && helperErr == nil && os.SameFile(onPathInfo, helperInfo) {
		return onPath, "", nil
	}
	return helper, fmt.Sprintf("harnesses will run %s, not the baseten on your PATH (%s)", helper, onPath), nil
}

// gridPlanHarnessSetup builds the setup plans for targets that share one team. The
// behavior differs slightly on ineligible Route selection:
//  1. If in `setup`, we emit a validation error.
//  2. If in `sync`, we emit a warning, and clobber with the new server default.
func gridPlanHarnessSetup(ctx *CommandContext, api *managementapi.Client, team *managementapi.Team, listed []gridHarnessRoute, targets []gridHarnessTarget, forSync bool) ([]*harness.Plan, error) {
	// Routes reach external providers through team connections, which resolve
	// each connection route's upstream provider and model.
	connections, err := listGridConnections(ctx, api, managementapi.GetV1GridConnectionsParams{TeamId: &team.Id})
	if err != nil {
		return nil, err
	}
	providers := harness.NewProviders(connections)
	var routes []harness.Route
	var skipped []string
	for _, l := range listed {
		r, err := harness.NewRoute(l.GridRoute, providers, l.Aliases...)
		switch {
		case err == nil:
			routes = append(routes, r)
		case !forSync && slices.ContainsFunc(targets, func(t gridHarnessTarget) bool { return t.record.Route == harness.RouteName(l.Name) }):
			return nil, cmd.NewErrValidation(err)
		default:
			skipped = append(skipped, l.Name)
		}
	}
	if len(routes) == 0 {
		return nil, cmd.NewErrValidation(errors.New("none of the team's routes have usable model metadata"))
	}
	if len(skipped) > 0 {
		ctx.VerboseLogf("Skipping routes without usable model metadata: %s\n", strings.Join(skipped, ", "))
	}
	// One provider configuration serves every route, so they must share an endpoint.
	endpoint := ""
	for _, r := range listed {
		if slices.Contains(skipped, r.Name) {
			continue
		}
		invokeURL := strings.TrimRight(r.InvokeUrl, "/")
		if endpoint == "" {
			endpoint = invokeURL
		} else if invokeURL != endpoint {
			return nil, fmt.Errorf("team %s has routes with different invoke URLs", team.Name)
		}
	}
	dropped := make([][][2]string, len(targets))
	if forSync {
		for i := range targets {
			target := &targets[i]
			callable := target.Routes(routes)
			for _, option := range []struct {
				label  string
				stored *harness.RouteName
			}{
				{"primary route", &target.record.Route},
				{"background route", &target.record.BackgroundRoute},
				{"subagent route", &target.record.SubagentRoute},
				{"fallback route", &target.record.FallbackRoute},
			} {
				if *option.stored != "" && !gridRouteAvailable(callable, *option.stored) {
					dropped[i] = append(dropped[i], [2]string{option.label, string(*option.stored)})
					*option.stored = ""
				}
			}
		}
	}
	defaults, err := gridHarnessDefaults(ctx, api, team.Id, targets)
	if err != nil {
		return nil, err
	}
	helper := ""
	hasIntelligentRoute := slices.ContainsFunc(routes, func(r harness.Route) bool { return r.IntelligentRoute })
	if slices.ContainsFunc(targets, func(t gridHarnessTarget) bool {
		return t.record.CredentialSource == harness.CredentialSourceHelper || (hasIntelligentRoute && t.Name() == harness.Claude && !t.record.NoClaudeServedModel)
	}) {
		var warning string
		if helper, warning, err = gridHelperPath(); err != nil {
			return nil, err
		}
		// Only setup warns; sync rewrites the same helper.
		if warning != "" && !forSync {
			ctx.Warnf("%s", warning)
		}
	}
	var plans []*harness.Plan
	for i := range targets {
		target := &targets[i]
		callable := target.Routes(routes)
		if len(callable) == 0 {
			return nil, fmt.Errorf("team %s has no routes that %s can call", team.Name, target.Name())
		}
		selection := gridHarnessRouteSelection(ctx, target, defaults[target.Name()], callable)
		resolved, err := selection.Selection.Resolve(callable)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", target.Name(), err)
		}
		for _, d := range dropped[i] {
			using := resolved.Primary
			switch d[0] {
			case "background route":
				using = cmp.Or(target.BackgroundRoute(resolved), "harness default")
			case "subagent route":
				using = resolved.Subagent
			case "fallback route":
				using = resolved.Fallback
			}
			ctx.Warnf("%s: %s %q no longer exists; using %q", target.Name(), d[0], d[1], using)
		}
		target.selection = selection
		var targetHelper *harness.Helper
		if target.record.CredentialSource == harness.CredentialSourceHelper {
			targetHelper = &harness.Helper{Path: helper, Profile: target.record.Profile}
		}
		noOpenCodeServedModel := target.record.NoOpenCodeServedModel || !harness.HasOpenCode2(target.detection)
		current, err := target.Prepare(target.detection.Path, harness.SortRoutesByProvider(callable), harness.PrepareOptions{
			Selection:                 selection.Selection,
			ExplicitPrimary:           !forSync && target.record.Route != "",
			ExplicitBackground:        !forSync && target.record.BackgroundRoute != "",
			Endpoint:                  endpoint,
			Helper:                    targetHelper,
			CLI:                       helper,
			Installs:                  target.detection.Installs,
			NoClaudeServedModel:       target.record.NoClaudeServedModel,
			NoPiServedModel:           target.record.NoPiServedModel,
			NoOpenCodeServedModel:     noOpenCodeServedModel,
			GitContext:                target.record.GitContext,
			ClaudeExtendedPromptCache: target.record.ClaudeExtendedPromptCache,
			KeepChatGPTLogin:          target.record.KeepChatGPTLogin,
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", target.Name(), err)
		}
		for _, p := range current {
			p.Harness = target.Name()
		}
		plans = append(plans, current...)
	}
	return plans, nil
}

func commandGridSetup(ctx *CommandContext, f *cmd.GridSetupFlags) error {
	quotedDir, err := harness.QuoteShellArg("--config-dir", f.ConfigDir)
	if err != nil {
		return cmd.NewErrUsagef("%s", err)
	}
	if f.UseSessionCredential && f.KeyName != "" {
		return cmd.NewErrUsagef("--key-name is not used with --use-session-credential; the session's API key already exists")
	}
	if err := gridRequireGit(ctx, f.GitContext); err != nil {
		return err
	}
	selected, err := gridSelectHarnesses(ctx, f.GridHarnessFlags, true)
	if err != nil {
		return err
	}
	session, err := ctx.authInfo.Session()
	if err != nil {
		return err
	}
	// Workload identity has neither a profile the helper could resolve inside
	// the harness nor a long-lived key to install.
	if session.WorkloadIdentity() != nil {
		return cmd.NewErrUsagef("harness setup needs a stored profile or an API key; workload identity " +
			"credentials are short-lived and cannot be installed in a harness")
	}
	// Only an API key session has a key to install, which no login provides.
	if f.UseSessionCredential && !session.UsesAPIKey() {
		return errors.New("the session has no API key to install; set BASETEN_API_KEY or use an API-key profile")
	}
	// A dry run changes nothing, so it does not log in.
	if !f.DryRun && !f.UseSessionCredential {
		if err := gridEnsureLogin(ctx); err != nil {
			return err
		}
		// Logging in may have created the session's profile.
		if session, err = ctx.authInfo.Session(); err != nil {
			return err
		}
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	api := cl.API()
	team, listed, err := gridLoadHarnessSetupRoutes(ctx, api, f.Team)
	if err != nil {
		return err
	}
	credentialSource := harness.CredentialSourceHelper
	// An ephemeral session has no profile the helper could resolve inside the
	// harness, so its key is installed instead.
	if f.UseSessionCredential || session.IsEphemeral() {
		credentialSource = harness.CredentialSourceSession
	}
	passed := ctx.Command.Flags().Changed("hide-served-model-indicator")
	servedModel := !f.HideServedModel
	var offered, labels []string
	for _, name := range []string{harness.Claude, harness.Pi, harness.OpenCode} {
		if gridOffersServedModel(selected, listed, name) {
			offered = append(offered, name)
			labels = append(labels, gridHarnessLabel(name))
		}
	}
	if len(labels) > 0 && !passed && !f.Yes && !f.DryRun && ctx.IsInteractive() {
		if servedModel, err = gridAskServedModel(ctx, labels); err != nil {
			return err
		}
	}
	noServedModel := func(name string) bool { return !servedModel && (passed || slices.Contains(offered, name)) }
	keepChatGPT := f.KeepChatGPTLogin
	if i := slices.IndexFunc(selected, func(s gridSelectedHarness) bool { return s.Name() == harness.Codex }); i >= 0 &&
		!ctx.Command.Flags().Changed("keep-chatgpt-login") && !f.Yes && !f.DryRun && ctx.IsInteractive() &&
		harness.CodexLoggedIn(ctx, ctx.Execer(), filepath.Dir(selected[i].detection.Path)) {
		if keepChatGPT, err = gridAskKeepChatGPT(ctx); err != nil {
			return err
		}
	}
	targets := make([]gridHarnessTarget, len(selected))
	for i := range selected {
		record := harness.Record{
			KeyName:                   f.KeyName,
			Profile:                   session.ProfileName(),
			CredentialSource:          credentialSource,
			NoClaudeServedModel:       noServedModel(harness.Claude),
			NoPiServedModel:           noServedModel(harness.Pi),
			NoOpenCodeServedModel:     noServedModel(harness.OpenCode),
			GitContext:                f.GitContext,
			ClaudeExtendedPromptCache: f.ClaudeExtendedPromptCache && selected[i].Name() == harness.Claude,
			KeepChatGPTLogin:          keepChatGPT && selected[i].Name() == harness.Codex,
		}
		if credentialSource == harness.CredentialSourceHelper && !selected[i].SupportsHelper(selected[i].detection) {
			// A harness that cannot run the helper keeps a key.
			record.CredentialSource = ""
		}
		subagentID := f.SubagentRouteID
		if subagentID != "" && !selected[i].SupportsSubagent() {
			subagentID = ""
			ctx.Warnf("--subagent-route-id is not supported by %s; it will be ignored", selected[i].Name())
		}
		// Harness configuration and saved sync selections use route names.
		for _, selection := range []struct {
			flag string
			id   string
			name *harness.RouteName
		}{
			{"--primary-route-id", f.PrimaryRouteID, &record.Route},
			{"--background-route-id", f.BackgroundRouteID, &record.BackgroundRoute},
			{"--subagent-route-id", subagentID, &record.SubagentRoute},
			{"--fallback-route-id", f.FallbackRouteID, &record.FallbackRoute},
		} {
			if selection.id == "" {
				continue
			}
			index := slices.IndexFunc(listed, func(r gridHarnessRoute) bool { return r.Id == selection.id })
			if index < 0 {
				return cmd.NewErrUsagef("%s: no route with ID %q in team %s; run 'baseten grid route list --team %s' to see route IDs", selection.flag, selection.id, team.Name, team.Id)
			}
			if listed[index].Name == "" {
				return fmt.Errorf("route %q has no name", selection.id)
			}
			*selection.name = harness.RouteName(listed[index].Name)
		}
		targets[i] = gridHarnessTarget{gridSelectedHarness: selected[i], record: record}
	}
	plans, err := gridPlanHarnessSetup(ctx, api, team, listed, targets, false)
	if err != nil {
		return err
	}
	for _, p := range plans {
		for _, warning := range p.Warnings {
			ctx.Warn(warning)
		}
	}
	var sessionToken string
	if credentialSource == harness.CredentialSourceSession {
		if sessionToken, err = gridHarnessSessionAPIKey(ctx); err != nil {
			return err
		}
		if err := harness.StageCredentials(plans, sessionToken); err != nil {
			return err
		}
	}
	switch {
	case ctx.JSON:
	case ctx.verbose || f.DryRun:
		gridHarnessVerboseSetupSummary(ctx, team, targets, plans)
	default:
		gridHarnessSetupNotice(ctx, plans)
	}
	if f.DryRun {
		if ctx.JSON {
			outputGridPlansJSON(ctx, plans, nil)
		} else {
			ctx.LogLine(gridDryRunNotice)
		}
		return nil
	}
	// A harness that keeps a Grid API key needs a login that can create one,
	// which the Grid login cannot; this is checked before anything changes.
	if i := slices.IndexFunc(targets, func(t gridHarnessTarget) bool { return t.record.CredentialSource == "" }); i >= 0 && sessionToken == "" {
		if err := gridAPIKeyLoginError(ctx); err != nil {
			ctx.VerboseLogf("standard login unavailable: %v\n", err)
			return fmt.Errorf("%s needs a Grid API key, which only the standard login can create; run `%s`, then set up again",
				gridHarnessLabel(targets[i].Name()), cmd.OAuthLoginDefault.Command)
		}
	}
	if !f.Yes {
		if err := ctx.ConfirmYesNo("Set up Grid?"); err != nil {
			return err
		}
	}
	// The Grid API key is only read or created once the user has confirmed.
	token := sessionToken
	var helperTargets []gridSelectedHarness
	for _, t := range targets {
		switch t.record.CredentialSource {
		case harness.CredentialSourceHelper:
			helperTargets = append(helperTargets, t.gridSelectedHarness)
		case "":
			if token == "" {
				if token, err = gridEnsureHarnessToken(ctx, team, f.KeyName); err != nil {
					return err
				}
			}
		}
	}
	// The keys the helper replaces are read now, before ApplyPlans rewrites the
	// harness files, and deleted only once the new setup is recorded.
	replaced, err := gridUnusedHarnessKeys(ctx, helperTargets)
	if err != nil {
		return err
	}
	replaced = slices.DeleteFunc(replaced, func(key string) bool { return key == token })
	for i := range targets {
		if targets[i].Name() == harness.Codex && !targets[i].record.KeepChatGPTLogin {
			gridHarnessLogoutCodex(ctx, filepath.Dir(targets[i].detection.Path))
		}
	}
	if err := harness.ApplyPlans(plans, token); err != nil {
		return err
	}
	setUp := make([]gridSelectedHarness, len(targets))
	for i, t := range targets {
		setUp[i] = t.gridSelectedHarness
	}
	gridHarnessRestartNotice(ctx, "Grid is set up.", setUp)
	for i := range targets {
		t := &targets[i]
		if t.Name() == harness.Codex && !gridHarnessRestartCodexDaemon(ctx, filepath.Dir(t.detection.Path), f.Yes) {
			// The restart was declined or failed; sync retries it later.
			t.record.CodexRestartPending = true
		}
	}
	if err := gridRecordHarnessSetup(ctx, team, targets); err != nil {
		return err
	}
	var deleted []string
	if len(replaced) > 0 {
		// Setup has succeeded; only the cleanup needs the standard login.
		if err := gridAPIKeyLoginError(ctx); err != nil {
			ctx.VerboseLogf("standard login unavailable: %v\n", err)
			ctx.Warnf("the %d Grid API keys these harnesses used before were not deleted, which needs the standard login; "+
				"delete them in your Baseten API key settings", len(replaced))
		} else if deleted, err = gridDeleteHarnessKeys(ctx, replaced); err != nil {
			return err
		}
	}
	if ctx.JSON {
		outputGridPlansJSON(ctx, plans, deleted)
		return nil
	}
	// The notice's plain teardown command misses a custom --config-dir.
	if f.ConfigDir != "" {
		for i := range targets {
			ctx.Logf("Undo with: baseten grid teardown --harness %s --config-dir %s\n", targets[i].Name(), quotedDir)
		}
	}
	return nil
}

// gridHarnessRestartNotice follows summary with the apps to restart, naming
// Claude Desktop separately since the claude harness configures it too.
func gridHarnessRestartNotice(ctx *CommandContext, summary string, harnesses []gridSelectedHarness) {
	if ctx.JSON || len(harnesses) == 0 {
		return
	}
	var apps []string
	for _, h := range harnesses {
		if !slices.Contains(apps, gridHarnessLabel(h.Name())) {
			apps = append(apps, gridHarnessLabel(h.Name()))
		}
		if h.Name() == harness.Claude && harness.HasClaudeDesktop(h.detection.Installs) {
			apps = append(apps, "Claude Desktop")
		}
	}
	ctx.LogLine(summary + " Restart " + gridJoinAnd(apps) + " to load the changes.")
}

// gridHarnessLabel is the product name of a harness, for prose.
func gridHarnessLabel(name string) string {
	switch name {
	case harness.Claude:
		return "Claude Code"
	case harness.Codex:
		return "Codex"
	case harness.OpenCode:
		return "OpenCode"
	case harness.Pi:
		return "Pi"
	case harness.OMP:
		return "omp"
	default:
		panic("unknown harness " + name)
	}
}

// gridJoinAnd joins items as "a", "a and b", or "a, b and c".
func gridJoinAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	last := len(items) - 1
	return strings.Join(items[:last], ", ") + " and " + items[last]
}

func gridRequireGit(ctx *CommandContext, gitContext bool) error {
	if !gitContext {
		return nil
	}
	if _, err := ctx.Execer().LookPath("git"); err != nil {
		return cmd.NewErrUsagef("git not found on PATH, required by --git-context")
	}
	return nil
}

func gridOffersServedModel(selected []gridSelectedHarness, listed []gridHarnessRoute, name string) bool {
	i := slices.IndexFunc(selected, func(s gridSelectedHarness) bool {
		return s.Name() == name && (name != harness.OpenCode || harness.HasOpenCode2(s.detection))
	})
	if i < 0 {
		return false
	}
	var routes []harness.Route
	for _, l := range listed {
		if r, err := harness.NewRoute(l.GridRoute, nil, l.Aliases...); err == nil {
			routes = append(routes, r)
		}
	}
	return slices.ContainsFunc(selected[i].Routes(routes), func(r harness.Route) bool { return r.IntelligentRoute })
}

func gridAskServedModel(ctx *CommandContext, harnessLabels []string) (bool, error) {
	harnessLabel := gridJoinAnd(harnessLabels)
	show := true
	err := ctx.RunPrompt(huh.NewSelect[bool]().
		Title("Show which model served each response on intelligent routes in "+harnessLabel+"?").
		Options(huh.NewOption("Yes", true), huh.NewOption("No", false)).
		Value(&show))
	return show, err
}

// commandGridSync refreshes the harnesses configured on this machine with
// the team and options recorded by their last setup.
func commandGridSync(ctx *CommandContext, f *cmd.GridSyncFlags) error {
	updates := []struct {
		flag    string
		harness string
		set     func(*harness.Record)
	}{
		{"hide-served-model-indicator", harness.Claude, func(r *harness.Record) { r.NoClaudeServedModel = f.HideServedModel }},
		{"hide-served-model-indicator", harness.Pi, func(r *harness.Record) { r.NoPiServedModel = f.HideServedModel }},
		{"hide-served-model-indicator", harness.OpenCode, func(r *harness.Record) { r.NoOpenCodeServedModel = f.HideServedModel }},
		{"git-context", "", func(r *harness.Record) { r.GitContext = f.GitContext }},
		{"claude-extended-prompt-cache", harness.Claude, func(r *harness.Record) { r.ClaudeExtendedPromptCache = f.ClaudeExtendedPromptCache }},
	}
	if err := gridRequireGit(ctx, f.GitContext); err != nil {
		return err
	}
	if !harness.Supported() {
		return errors.New("Grid harness integrations are not supported on this platform")
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	api := cl.API()
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		return err
	}
	file, err := harness.LoadRecords(dir)
	if err != nil {
		return err
	}
	profile, managementURL, err := gridHarnessRecordScope(ctx)
	if err != nil {
		return err
	}

	// Record exactly what was setup, preserving the flags. We skip any records that don't match
	// the targets of this current `sync`.
	var targets []gridHarnessTarget
	for _, h := range harness.All() {
		for _, record := range file.RecordsFor(h.Name()) {
			if record.Profile != profile || record.ManagementURL != managementURL {
				continue
			}
			d, err := h.Detect(ctx, ctx.Execer(), filepath.Dir(record.Config))
			if err != nil {
				return err
			}
			if !harness.SameConfig(h.Name(), d.Path, record.Config) {
				continue
			}
			status, err := h.Inspect(d)
			if err != nil {
				ctx.Warnf("skipping %s: settings at %s are misconfigured: %v", h.Name(), gridHarnessDisplayPath(d.Path), err)
				continue
			}
			if status.State == harness.StateNotConfigured {
				continue
			}
			record.Config = d.Path
			for _, u := range updates {
				if ctx.Command.Flags().Changed(u.flag) && (u.harness == "" || u.harness == h.Name()) {
					u.set(&record)
				}
			}
			targets = append(targets, gridHarnessTarget{
				gridSelectedHarness: gridSelectedHarness{Harness: h, detection: d},
				record:              record,
				current:             harness.Selection{Primary: status.DefaultRoute, Background: status.BackgroundRoute},
			})
		}
	}
	if len(targets) == 0 {
		if ctx.JSON {
			ctx.OutputJSON(cmd.GridPlanList{Items: []cmd.GridPlan{}})
		} else {
			ctx.LogLine("No harnesses to sync. Run 'baseten grid setup' first.")
		}
		return nil
	}
	// A dry run changes nothing, so it does not log in. The client sends
	// nothing until here, and reads the stored login on each request.
	if !f.DryRun {
		if err := gridEnsureLogin(ctx); err != nil {
			return err
		}
	}

	// NB(nikhil): Group targets that share a team and Grid API key, so each group is
	// planned and applied together.
	groups := map[string][]gridHarnessTarget{}
	for _, t := range targets {
		key := t.record.TeamID + ":" + t.record.CredentialSource + ":" + t.record.KeyName
		groups[key] = append(groups[key], t)
	}

	var runs []gridSyncRun
	for _, group := range groups {
		// Fetching the current session key allows us to inject into plans and detect if rotation has happened.
		var sessionToken string
		if group[0].record.CredentialSource == harness.CredentialSourceSession {
			var err error
			if sessionToken, err = gridHarnessSessionAPIKey(ctx); err != nil {
				return fmt.Errorf("%s: %w; these harnesses were set up with --use-session-credential", group[0].Name(), err)
			}
		}
		team, listed, err := gridLoadHarnessSetupRoutes(ctx, api, group[0].record.TeamID)
		if err != nil {
			return fmt.Errorf("%s: loading routes for recorded team %s: %w", group[0].Name(), group[0].record.TeamID, err)
		}
		run := gridSyncRun{team: team, targets: group, token: sessionToken}
		if run.plans, err = gridPlanHarnessSetup(ctx, api, run.team, listed, run.targets, true); err != nil {
			return err
		}
		if sessionToken != "" {
			if err := harness.StageCredentials(run.plans, sessionToken); err != nil {
				return err
			}
		}
		runs = append(runs, run)
	}

	// NB(nikhil): Re-extract targets / plans from the runs, because they might have changed due to
	// route eligibility.
	targets, plans := extractFromGridSyncRuns(runs)
	if !ctx.JSON && (ctx.verbose || f.DryRun) {
		for _, run := range runs {
			gridHarnessVerboseSetupSummary(ctx, run.team, run.targets, run.plans)
		}
	}
	if f.DryRun {
		if ctx.JSON {
			outputGridPlansJSON(ctx, plans, nil)
		} else {
			ctx.LogLine(gridDryRunNotice)
		}
		return nil
	}
	changed := slices.ContainsFunc(plans, func(p *harness.Plan) bool { return p.Changed })
	if !changed {
		// Retry codex daemon restarts that were declined or failed earlier.
		for i := range targets {
			gridHarnessSyncCodexDaemon(ctx, &targets[i], false, f.Yes)
		}
		if err := gridSaveHarnessRecords(dir, file, targets); err != nil {
			return err
		}
		if ctx.JSON {
			outputGridPlansJSON(ctx, plans, nil)
		} else {
			ctx.LogLine("All configured harnesses are up to date.")
		}
		return nil
	}
	// A harness that keeps a Grid API key needs a login that can read or create
	// one, which the Grid login cannot; this is checked before anything changes.
	if i := slices.IndexFunc(runs, func(run gridSyncRun) bool {
		return run.token == "" && run.targets[0].record.CredentialSource != harness.CredentialSourceHelper
	}); i >= 0 {
		if err := gridAPIKeyLoginError(ctx); err != nil {
			ctx.VerboseLogf("standard login unavailable: %v\n", err)
			return fmt.Errorf("%s needs a Grid API key, which only the standard login can create; run `%s`, then sync again",
				gridHarnessLabel(runs[i].targets[0].Name()), cmd.OAuthLoginDefault.Command)
		}
	}
	if !f.Yes {
		if err := ctx.ConfirmYesNo("Update harness settings?"); err != nil {
			return err
		}
	}
	for i := range runs {
		run := &runs[i]
		// The Grid API key is only read or created once the user has confirmed.
		token := run.token
		if token == "" && run.targets[0].record.CredentialSource != harness.CredentialSourceHelper {
			if token, err = gridEnsureHarnessToken(ctx, run.team, run.targets[0].record.KeyName); err != nil {
				return err
			}
		}
		for _, t := range run.targets {
			if t.Name() == harness.Codex && !t.record.KeepChatGPTLogin {
				gridHarnessLogoutCodex(ctx, filepath.Dir(t.detection.Path))
			}
		}
		if err := harness.ApplyPlans(run.plans, token); err != nil {
			return err
		}
	}
	var updated []gridSelectedHarness
	for _, t := range targets {
		if slices.ContainsFunc(plans, func(p *harness.Plan) bool { return p.Changed && harness.RecordKey(p.Harness, p.Path) == t.recordKey() }) {
			updated = append(updated, t.gridSelectedHarness)
		}
	}
	gridHarnessRestartNotice(ctx, "Harness settings updated.", updated)
	for i := range targets {
		name := targets[i].Name()
		plansChanged := slices.ContainsFunc(plans, func(p *harness.Plan) bool { return p.Harness == name && p.Changed })
		gridHarnessSyncCodexDaemon(ctx, &targets[i], plansChanged, f.Yes)
	}
	if err := gridSaveHarnessRecords(dir, file, targets); err != nil {
		return err
	}
	if ctx.JSON {
		outputGridPlansJSON(ctx, plans, nil)
	}
	return nil
}

func extractFromGridSyncRuns(runs []gridSyncRun) (targets []gridHarnessTarget, plans []*harness.Plan) {
	for _, run := range runs {
		targets = append(targets, run.targets...)
		plans = append(plans, run.plans...)
	}

	return targets, plans
}

// gridHarnessSyncCodexDaemon restarts the codex app-server daemon for one target, like
// setup does, when this sync changed its settings or an earlier restart is
// still pending. A declined or failed restart stays pending for the next sync.
func gridHarnessSyncCodexDaemon(ctx *CommandContext, target *gridHarnessTarget, changed, yes bool) {
	if target.Name() != harness.Codex || (!changed && !target.record.CodexRestartPending) {
		return
	}
	target.record.CodexRestartPending = !gridHarnessRestartCodexDaemon(ctx, filepath.Dir(target.detection.Path), yes)
}

// gridHarnessRecordScope returns the profile and management URL that scope harness
// records, matching the scope of saved Grid API keys.
func gridHarnessRecordScope(ctx *CommandContext) (profile, managementURL string, err error) {
	remote, err := ctx.authInfo.Remote()
	if err != nil {
		return "", "", err
	}
	session, err := ctx.authInfo.Session()
	if err != nil {
		return "", "", err
	}
	return session.ProfileName(), remote.ManagementURL(), nil
}

// gridRecordHarnessSetup saves the setup options of targets as their harness
// records, so sync can replay them.
func gridRecordHarnessSetup(ctx *CommandContext, team *managementapi.Team, targets []gridHarnessTarget) error {
	profile, managementURL, err := gridHarnessRecordScope(ctx)
	if err != nil {
		return err
	}
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		return err
	}
	file, err := harness.LoadRecords(dir)
	if err != nil {
		return err
	}
	for i := range targets {
		t := &targets[i]
		t.record.Config = t.detection.Path
		t.record.Profile = profile
		t.record.ManagementURL = managementURL
		t.record.TeamID = team.Id
		file.Harnesses[t.recordKey()] = t.record
	}
	return harness.SaveRecords(dir, file)
}

// gridSaveHarnessRecords writes the targets' records back, persisting routes that
// fell back to defaults and deferred codex restarts.
func gridSaveHarnessRecords(dir string, file harness.RecordFile, targets []gridHarnessTarget) error {
	for i := range targets {
		file.Harnesses[targets[i].recordKey()] = targets[i].record
	}
	return harness.SaveRecords(dir, file)
}

// gridForgetHarnessRecords removes only the selected configurations from sync.
func gridForgetHarnessRecords(selected []gridSelectedHarness) error {
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		return err
	}
	file, err := harness.LoadRecords(dir)
	if err != nil {
		return err
	}
	for _, choice := range selected {
		delete(file.Harnesses, choice.recordKey())
	}
	return harness.SaveRecords(dir, file)
}

// gridHarnessSessionAPIKey returns the session's API key to install in harness
// settings. Never mints a new key, read only.
func gridHarnessSessionAPIKey(ctx *CommandContext) (string, error) {
	session, err := ctx.authInfo.Session()
	if err != nil {
		return "", err
	}
	key, err := session.APIKey(ctx)
	if err != nil {
		return "", fmt.Errorf("reading the session's API key: %w", err)
	}
	if key == "" {
		return "", errors.New("the session has no API key to install; set BASETEN_API_KEY or use an API-key profile")
	}
	return key, nil
}

// gridHarnessSetupNotice says what setup is about to change, before asking to apply.
func gridHarnessSetupNotice(ctx *CommandContext, plans []*harness.Plan) {
	if !slices.ContainsFunc(plans, func(p *harness.Plan) bool { return p.Changed }) {
		return
	}
	ctx.LogLine("")
	ctx.LogLine("Modifies harness settings to set Grid as the gateway with your configured models.")
	ctx.LogLine("To remove Grid, run baseten grid teardown.")
	ctx.LogLine("")
}

const gridDryRunNotice = "Dry run: nothing was changed."

// gridHarnessLogoutCodex signs Codex out of ChatGPT now, rather than at its next
// start once forced_login_method takes effect.
func gridHarnessLogoutCodex(ctx *CommandContext, dir string) {
	if !harness.CodexLoggedIn(ctx, ctx.Execer(), dir) {
		return
	}
	hint := "Run `codex logout` and delete `" + gridHarnessDisplayPath(harness.CodexCloudConfigPath(dir)) + "` to stop the workspace default model from overriding Grid's model."
	if err := harness.CodexLogout(ctx, ctx.Execer(), dir); err != nil {
		auth := filepath.Join(dir, "auth.json")
		if os.Remove(auth) != nil {
			ctx.Warnf("codex logout failed: %v", err)
			ctx.LogLine(hint)
			return
		}
		ctx.Warnf("codex logout failed (%v); removed %s instead", err, gridHarnessDisplayPath(auth))
	}
	if err := harness.CodexClearCloudConfig(dir); err != nil {
		ctx.Warnf("could not remove the cached workspace policy: %v", err)
		ctx.LogLine(hint)
		return
	}
	ctx.LogLine("Signed Codex out of ChatGPT.")
}

// gridAskKeepChatGPT asks whether to leave Codex signed in to ChatGPT.
func gridAskKeepChatGPT(ctx *CommandContext) (bool, error) {
	signOut := true
	err := ctx.RunPrompt(huh.NewSelect[bool]().
		Title("Sign Codex out of ChatGPT?").
		Description("A ChatGPT workspace can switch new Codex threads off Grid's model.").
		Options(huh.NewOption("Yes", true), huh.NewOption("No, keep ChatGPT", false)).
		Value(&signOut))
	return !signOut, err
}

const gridHarnessCodexDaemonRestartHint = "Run `codex app-server daemon restart` when you're done so Codex loads the changes."

const gridHarnessCodexDaemonRestartNotice = "Changes are applied on the next daemon restart."

// gridHarnessRestartCodexDaemon restarts the codex app-server daemon after setup,
// asking first when the run is interactive. It reports false when a restart is
// still needed: the prompt was declined or the restart failed.
func gridHarnessRestartCodexDaemon(ctx *CommandContext, dir string, yes bool) bool {
	socket := harness.CodexDaemonSocket(ctx, ctx.Execer(), dir)
	if socket == "" {
		return true
	}
	clients, err := harness.CodexDaemonClients(ctx, ctx.Execer(), socket)
	switch {
	case err != nil:
		ctx.Warnf("couldn't check for running Codex sessions (%v); restarting Codex interrupts any current turns", err)
	case clients > 0:
		ctx.Warnf("%d Codex session(s) are running; restarting Codex interrupts their current turn (resume with `codex resume`)", clients)
	}
	if !yes && ctx.IsInteractive() {
		if ctx.ConfirmYesNo("Restart Codex now? This closes all open Codex sessions and stops any running turns.") != nil {
			ctx.LogLine(gridHarnessCodexDaemonRestartNotice)
			return false
		}
	}
	restore, err := harness.CodexSkipShutdownGrace(dir)
	if err != nil {
		ctx.Warnf("could not skip the codex app-server daemon's shutdown grace: %v", err)
	}
	pid, err := harness.RestartCodexDaemon(ctx, ctx.Execer(), dir)
	if restore != nil {
		if err := restore(); err != nil {
			ctx.Warnf("could not restore the codex app-server daemon's settings: %v", err)
		}
	}
	if err != nil {
		ctx.Warnf("could not restart the codex app-server daemon: %v", err)
		ctx.LogLine(gridHarnessCodexDaemonRestartHint)
		return false
	}
	ctx.VerboseLogf("Restarted codex app-server daemon (pid %d) so the new model catalog takes effect.\n", pid)
	return true
}

const (
	gridHarnessRouteFromFlag    = "flag"
	gridHarnessRouteFromCLI     = "CLI default"
	gridHarnessRouteFromCurrent = "current setting"
	gridHarnessRouteFromTeam    = "team default"
	gridHarnessRouteFromDefault = "default"
)

const (
	gridHarnessRolePrimary    = "primary"
	gridHarnessRoleBackground = "background"
)

type gridHarnessSelection struct {
	harness.Selection
	primarySource    string
	backgroundSource string
}

const gridHarnessDefaultsTimeout = 5 * time.Second

// Defaults are optional; only cancellation of setup is fatal.
func gridHarnessDefaults(ctx *CommandContext, api *managementapi.Client, teamID string, targets []gridHarnessTarget) (map[string]*managementapi.GridHarnessModels, error) {
	var needed, preserveOMP bool
	for _, t := range targets {
		needPrimary := t.record.Route == ""
		needBackground := t.record.BackgroundRoute == "" && t.HasBackgroundRole()
		if !needPrimary && !needBackground {
			continue
		}
		needed = true
		if t.Name() == harness.OMP && ((needPrimary && t.current.Primary != "") || (needBackground && t.current.Background != "")) {
			preserveOMP = true
			break
		}
	}
	if !needed {
		return nil, nil
	}
	requestCtx, cancel := context.WithTimeout(ctx, gridHarnessDefaultsTimeout)
	defer cancel()
	var defaults map[string]*managementapi.GridHarnessModels
	var err error
	if preserveOMP {
		defaults, err = getGridOMPSyncDefaults(requestCtx, api, teamID)
	} else {
		var settings *managementapi.GridTeamSettings
		settings, err = api.GetGridTeamSettings(requestCtx, managementapi.GetV1GridTeamSettingsParams{TeamId: &teamID})
		if err == nil {
			defaults = gridModelsByHarness(&settings.HarnessDefaults)
		}
	}
	var re *managementapi.ResponseError
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.As(err, &re) && (re.StatusCode == http.StatusNotFound || re.StatusCode == http.StatusForbidden):
		ctx.VerboseLogf("No harness defaults: HTTP %d\n", re.StatusCode)
		return nil, nil
	case err != nil:
		ctx.Warnf("could not read harness defaults, using CLI defaults where needed: %v", err)
		return nil, nil
	}
	return defaults, nil
}

func gridModelsByHarness(defaults *managementapi.GridHarnessDefaults) map[string]*managementapi.GridHarnessModels {
	return map[string]*managementapi.GridHarnessModels{
		harness.Claude:   &defaults.ClaudeCode,
		harness.OpenCode: &defaults.Opencode,
		harness.Codex:    &defaults.Codex,
		harness.Pi:       &defaults.Pi,
		harness.OMP:      &defaults.Omp,
	}
}

// The SDK decodes both omitted omp defaults and explicitly cleared roles as
// zero values. Only sync of an existing omp selection needs to tell them apart.
func getGridOMPSyncDefaults(ctx context.Context, api *managementapi.Client, teamID string) (map[string]*managementapi.GridHarnessModels, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api.BaseURL+"/v1/grid/team_settings", nil)
	if err != nil {
		return nil, err
	}
	query := req.URL.Query()
	query.Set("team_id", teamID)
	req.URL.RawQuery = query.Encode()
	settings, err := getGridHarnessJSON[struct {
		HarnessDefaults map[string]*managementapi.GridHarnessModels `json:"harness_defaults"`
	}](api, req)
	if err != nil {
		return nil, err
	}
	defaults := settings.HarnessDefaults
	// Other harnesses can share this sync request. The API still names Claude claude_code.
	if defaults != nil {
		defaults[harness.Claude] = defaults["claude_code"]
	}
	return defaults, nil
}

func gridRouteAvailable(callable []harness.Route, name harness.RouteName) bool {
	return name != "" && slices.ContainsFunc(callable, func(r harness.Route) bool { return r.Name == name })
}

// Explicit flags take precedence over server defaults, then CLI defaults.
func gridHarnessRouteSelection(ctx *CommandContext, target *gridHarnessTarget, models *managementapi.GridHarnessModels, callable []harness.Route) gridHarnessSelection {
	record := target.record
	s := gridHarnessSelection{
		Selection: harness.Selection{
			Primary:    record.Route,
			Background: record.BackgroundRoute,
			Subagent:   record.SubagentRoute,
			Fallback:   record.FallbackRoute,
		},
		primarySource:    gridHarnessRouteFromFlag,
		backgroundSource: gridHarnessRouteFromFlag,
	}
	// An unavailable omp configuration is not a request to clear modelRoles.tiny
	// or replace modelRoles.default. Only keep routes still in the team catalog.
	if target.Name() == harness.OMP && models == nil {
		if s.Primary == "" && gridRouteAvailable(callable, target.current.Primary) {
			s.Primary, s.primarySource = target.current.Primary, gridHarnessRouteFromCurrent
		}
		if s.Background == "" && gridRouteAvailable(callable, target.current.Background) {
			s.Background, s.backgroundSource = target.current.Background, gridHarnessRouteFromCurrent
		}
	}
	if models == nil {
		models = &managementapi.GridHarnessModels{}
	}
	if s.Primary == "" {
		s.Primary, s.primarySource = callable[0].Name, gridHarnessRouteFromCLI
		if name, source, ok := gridHarnessDefaultRoute(ctx, target.Name(), gridHarnessRolePrimary, models.Primary, callable); ok {
			s.Primary, s.primarySource = name, source
		}
	}
	if s.Background == "" && target.HasBackgroundRole() {
		s.backgroundSource = gridHarnessRouteFromCLI
		if name, source, ok := gridHarnessDefaultRoute(ctx, target.Name(), gridHarnessRoleBackground, models.Background, callable); ok {
			s.Background, s.backgroundSource = name, source
		}
	}
	return s
}

func gridHarnessDefaultRoute(ctx *CommandContext, harnessName, role string, model *managementapi.GridHarnessModel, callable []harness.Route) (harness.RouteName, string, bool) {
	if model == nil {
		return "", "", false
	}
	source := gridHarnessRouteFromTeam
	if model.Source != managementapi.GridSettingSource_team {
		ctx.VerboseLogf("Unknown source %q for the %s %s default\n", model.Source, harnessName, role)
		source = gridHarnessRouteFromDefault
	}
	name := harness.RouteName(model.Route.Name)
	if gridRouteAvailable(callable, name) {
		return name, source, true
	}
	// The API also labels auto-selected defaults as "team", without checking
	// API compatibility. Skip incompatible defaults without a user-facing warning.
	ctx.VerboseLogf("Ignoring the %s for the %s %s route: %s can't call route %s\n", source, harnessName, role, harnessName, model.Route.Name)
	return "", "", false
}

func commandGridStatus(ctx *CommandContext, f *cmd.GridStatusFlags) error {
	selected, err := gridSelectHarnesses(ctx, f.GridHarnessFlags, false)
	if err != nil {
		return err
	}
	results := make([]cmd.GridHarnessStatus, 0, len(selected))
	for _, choice := range selected {
		r, err := choice.Inspect(choice.detection)
		if err != nil {
			return fmt.Errorf("%s: %w", choice.Name(), err)
		}
		routes := make([]cmd.GridHarnessRoute, 0, len(r.Routes))
		for _, route := range r.Routes {
			routes = append(routes, cmd.GridHarnessRoute{Name: string(route.Name), DisplayName: route.DisplayName})
		}
		results = append(results, cmd.GridHarnessStatus{
			Harness:            r.Name,
			Config:             r.Path,
			Installed:          r.Installed,
			Installs:           gridHarnessInstalls(r.Detection),
			State:              r.State,
			DefaultRoute:       string(r.DefaultRoute),
			BackgroundRoute:    string(r.BackgroundRoute),
			Routes:             routes,
			ManagedSettings:    r.Managed,
			NameColumnOverride: r.NameColumnOverride,
		})
	}
	if ctx.JSON {
		ctx.OutputJSON(cmd.GridStatusList{Items: normalizeJSONSlice(results)})
		return nil
	}
	if len(results) == 0 {
		ctx.LogLine("Grid isn't set up for any harness. Run baseten grid setup.")
		return nil
	}
	for _, r := range results {
		ctx.Outputf("%s: %s\n", r.Harness, r.State)
		ctx.Outputf("  Config            %s\n", gridHarnessDisplayPath(r.Config))
		ctx.Outputf("  Version           %s\n", gridHarnessInstallsLabel(r.Installs))
		if r.DefaultRoute != "" {
			ctx.Outputf("  Primary route     %s\n", r.DefaultRoute)
		}
		if r.BackgroundRoute != "" {
			ctx.Outputf("  Background route  %s\n", r.BackgroundRoute)
		}
		ctx.OutputLine("")
		rows := make([]harness.Route, 0, len(r.Routes))
		for _, route := range r.Routes {
			rows = append(rows, harness.Route{Name: harness.RouteName(route.Name), DisplayName: route.DisplayName})
		}
		nameColumn := "NAME"
		if r.NameColumnOverride != nil {
			nameColumn = *r.NameColumnOverride
		}
		gridHarnessRouteTable(ctx, "Configured routes", nameColumn, rows)
		ctx.OutputLine("")
		ctx.VerboseLogf("%s settings: %s\n", r.Harness, strings.Join(r.ManagedSettings, ", "))
	}
	return nil
}

func commandGridTeardown(ctx *CommandContext, f *cmd.GridTeardownFlags) error {
	selected, err := gridSelectHarnesses(ctx, f.GridHarnessFlags, false)
	if err != nil {
		return err
	}
	var plans []*harness.Plan
	var names []string
	for _, choice := range selected {
		current, err := choice.Teardown(choice.detection.Path)
		if err != nil {
			return fmt.Errorf("%s: %w", choice.Name(), err)
		}
		for _, p := range current {
			p.Harness = choice.Name()
			if len(p.Keys) > 0 {
				ctx.VerboseLogf("Config: %s\nSettings: %s\n", p.Path, strings.Join(p.Keys, ", "))
			}
		}
		if slices.ContainsFunc(current, func(p *harness.Plan) bool { return p.Managed }) {
			names = append(names, choice.Name())
		}
		plans = append(plans, current...)
	}
	if len(names) == 0 {
		// A hand-reverted harness still has a record; forget it so a restored
		// settings file doesn't bring it back under sync.
		if !f.DryRun {
			if err := gridForgetHarnessRecords(selected); err != nil {
				return err
			}
		}
		if ctx.JSON {
			outputGridPlansJSON(ctx, plans, nil)
		} else {
			ctx.LogLine("Grid isn't set up in the selected harnesses.")
		}
		return nil
	}
	unused, err := gridUnusedHarnessKeys(ctx, selected)
	if err != nil {
		return err
	}
	list := strings.Join(names, ", ")
	question := "Remove Grid?"
	if !ctx.JSON {
		ctx.Outputf("Removes Grid from %s; each harness's own defaults apply and your other settings are kept.\n", list)
	}
	if len(unused) > 0 {
		question = "Remove Grid and delete its API key?"
		if !ctx.JSON {
			ctx.OutputLine("Also deletes the Grid API key they use, since no other harness on this machine uses it.")
		}
	}
	if f.DryRun {
		if ctx.JSON {
			outputGridPlansJSON(ctx, plans, nil)
		} else {
			ctx.LogLine(gridDryRunNotice)
		}
		return nil
	}
	if !f.Yes {
		if err := ctx.ConfirmYesNo(question); err != nil {
			return err
		}
	}
	// Delete the key first: once the settings are gone, teardown can no longer
	// find it to retry.
	var deleted []string
	if len(unused) > 0 {
		if deleted, err = gridDeleteHarnessKeys(ctx, unused); err != nil {
			return err
		}
	}
	if err := harness.ApplyPlans(plans, ""); err != nil {
		return err
	}
	// Teardown forgets the recorded setup so sync no longer refreshes these.
	removed := slices.DeleteFunc(slices.Clone(selected), func(h gridSelectedHarness) bool {
		return !slices.Contains(names, h.Name())
	})
	if err := gridForgetHarnessRecords(removed); err != nil {
		return err
	}
	gridHarnessRestartNotice(ctx, "Grid is removed.", removed)
	for _, choice := range selected {
		if choice.Name() == harness.Codex && slices.Contains(names, harness.Codex) {
			gridHarnessRestartCodexDaemon(ctx, filepath.Dir(choice.detection.Path), f.Yes)
			if slices.ContainsFunc(plans, func(p *harness.Plan) bool {
				return p.Harness == harness.Codex && slices.Contains(p.Keys, "forced_login_method")
			}) {
				ctx.LogLine("To use ChatGPT in Codex again, run `codex login`.")
			}
		}
	}
	if ctx.JSON {
		outputGridPlansJSON(ctx, plans, deleted)
	}
	return nil
}

func outputGridPlansJSON(ctx *CommandContext, plans []*harness.Plan, deletedKeys []string) {
	items := make([]cmd.GridPlan, 0, len(plans))
	for _, p := range plans {
		items = append(items, cmd.GridPlan{
			Harness:          p.Harness,
			Config:           p.Path,
			Settings:         append([]string{}, p.Keys...),
			ReplacedSettings: p.Replaced,
			Managed:          p.Managed,
			Changed:          p.Changed,
		})
	}
	ctx.OutputJSON(cmd.GridPlanList{Items: normalizeJSONSlice(items), DeletedAPIKeys: deletedKeys})
}

func gridHarnessDisplayPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil && filepath.IsLocal(rel) {
		return filepath.Join("~", rel)
	}
	return path
}

func gridHarnessRouteTable(ctx *CommandContext, title, nameColumn string, routes []harness.Route) {
	ctx.Outputf("%s: %d\n", title, len(routes))
	if len(routes) == 0 {
		return
	}
	rows := make([][]string, 0, len(routes))
	for _, route := range routes {
		rows = append(rows, []string{string(route.Name), route.DisplayName})
	}
	ctx.OutputTable(TableOutput{Headers: []string{nameColumn, "DISPLAY NAME"}, Rows: rows})
}

func gridHarnessVerboseSetupSummary(ctx *CommandContext, team *managementapi.Team, selected []gridHarnessTarget, plans []*harness.Plan) {
	renderer := lipgloss.NewRenderer(ctx.Stdout)
	accent := renderer.NewStyle().Inherit(inlineCodeStyle)
	heading := renderer.NewStyle().Bold(true)
	ops := map[harness.ChangeOp]lipgloss.Style{
		harness.ChangeAdd:    renderer.NewStyle().Foreground(lipgloss.Color("2")),
		harness.ChangeUpdate: renderer.NewStyle().Foreground(lipgloss.Color("6")),
		harness.ChangeRemove: renderer.NewStyle().Foreground(lipgloss.Color("1")),
	}
	ctx.Outputf("Team: %s\n", accent.Render(team.Name))
	for _, choice := range selected {
		s := choice.selection
		ctx.Outputf("\n%s\n", heading.Render(choice.Name()))
		ctx.Outputf("  Config            %s\n", gridHarnessDisplayPath(choice.detection.Path))
		ctx.Outputf("  Primary route     %s (%s)\n", accent.Render(string(s.Primary)), s.primarySource)
		if bg := choice.BackgroundRoute(s.Selection); bg != "" {
			ctx.Outputf("  Background route  %s (%s)\n", accent.Render(string(bg)), s.backgroundSource)
		}
		if s.Subagent != "" {
			ctx.Outputf("  Subagent route    %s\n", accent.Render(string(s.Subagent)))
		}
		if choice.Name() == harness.Claude {
			ctx.Outputf("  Fallback route    %s\n", accent.Render(string(cmp.Or(s.Fallback, s.Primary))))
		}
		result := "Already configured"
		for _, p := range plans {
			if !p.Changed || harness.RecordKey(p.Harness, p.Path) != choice.recordKey() {
				continue
			}
			result = "Changes ready to apply"
			if len(p.Changes) == 0 {
				ctx.Outputf("\n  Rewrites %s\n", gridHarnessDisplayPath(p.Path))
				continue
			}
			ctx.Outputf("\n  Changes in %s (values hidden):\n", gridHarnessDisplayPath(p.Path))
			changes := slices.SortedFunc(slices.Values(p.Changes), func(a, b harness.Change) int { return strings.Compare(a.Key, b.Key) })
			for _, c := range changes {
				ctx.Outputf("    %s %s\n", ops[c.Op].Render(fmt.Sprintf("%-7s", c.Op)), c.Key)
			}
		}
		ctx.Outputf("\n  Result            %s\n", accent.Render(result))
	}
	ctx.OutputLine("")
}

// gridUnusedHarnessKeys returns the Grid API keys the selected harnesses use that
// no other harness on this machine still uses. Credentials this CLI does not
// own are never candidates.
func gridUnusedHarnessKeys(ctx *CommandContext, selected []gridSelectedHarness) ([]string, error) {
	protected, sessionToken, err := gridProtectedHarnessCredentials(ctx, selected)
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for i, s := range selected {
		if protected[i] {
			continue
		}
		token, err := s.Credential(s.detection.Path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name(), err)
		}
		if token != "" {
			keys[token] = true
		}
	}
	for _, h := range harness.All() {
		if len(keys) == 0 {
			break
		}
		d, err := h.Detect(ctx, ctx.Execer(), "")
		if errors.Is(err, harness.ErrInvalidOMPProfile) {
			ctx.Warnf("keeping the Grid API key, since omp settings can't be checked: %v", err)
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(selected, func(s gridSelectedHarness) bool {
			return s.Name() == h.Name() && harness.SameConfig(h.Name(), s.detection.Path, d.Path)
		}) {
			continue
		}
		token, err := h.Credential(d.Path)
		if err != nil {
			ctx.Warnf("keeping the Grid API key, since %s settings at %s can't be read: %v", h.Name(), gridHarnessDisplayPath(d.Path), err)
			return nil, nil
		}
		delete(keys, token)
	}
	delete(keys, sessionToken)
	return slices.Sorted(maps.Keys(keys)), nil
}

// gridProtectedHarnessCredentials ensures we don't tear down any credentials
// that are likely shared / owned external to this device (most commonly via --use-session-credential).
func gridProtectedHarnessCredentials(ctx *CommandContext, selected []gridSelectedHarness) (protected []bool, sessionKey string, err error) {
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		return nil, "", err
	}
	file, err := harness.LoadRecords(dir)
	if err != nil {
		return nil, "", err
	}
	sessionKey, _ = gridHarnessSessionAPIKey(ctx)
	protected = make([]bool, len(selected))
	kept := false
	for i, s := range selected {
		record, ok := file.Harnesses[s.recordKey()]
		if ok && record.CredentialSource == harness.CredentialSourceSession && harness.SameConfig(s.Name(), record.Config, s.detection.Path) {
			protected[i] = true
			kept = true
		}
	}
	if kept {
		ctx.VerboseLogf("Keeping the API key installed with --use-session-credential, which this CLI did not create. Delete it where it was created.\n")
	}
	return protected, sessionKey, nil
}

// listGridRouteAPIKeys returns the Grid API keys the caller created, across all
// their machines and teams.
func listGridRouteAPIKeys(ctx context.Context, api *managementapi.Client) (*managementapi.APIKeys, error) {
	category, mine := managementapi.APIKeyCategory_GRID, true
	keys, err := api.GetApiKeys(ctx, managementapi.GetV1ApiKeysParams{Type: &category, CreatedByMe: &mine})
	if err != nil {
		return nil, fmt.Errorf("listing Grid API keys: %w", err)
	}
	return keys, nil
}

// gridAPIKeyManagementClient returns a management client for Grid API keys,
// which Baseten lets only the standard login manage, not the Grid login.
func gridAPIKeyManagementClient(ctx *CommandContext) (*client.ManagementClient, error) {
	return ctx.NewManagementClientWithOptions(ManagementClientOptions{
		OAuthLoginsOverride: []cmd.OAuthLogin{cmd.OAuthLoginDefault},
	})
}

// gridAPIKeyLoginError returns why the session cannot manage Grid API keys, or
// nil when it can.
func gridAPIKeyLoginError(ctx *CommandContext) error {
	transport, _, err := ctx.authTransport([]cmd.OAuthLogin{cmd.OAuthLoginDefault})
	if err != nil {
		return err
	}
	_, err = transport.Credential(ctx)
	return err
}

// gridDeleteHarnessKeys deletes the Grid API keys with these values.
func gridDeleteHarnessKeys(ctx *CommandContext, tokens []string) ([]string, error) {
	cl, err := gridAPIKeyManagementClient(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := listGridRouteAPIKeys(ctx, cl.API())
	if err != nil {
		return nil, err
	}
	prefixes := []string{}
	for _, k := range keys.Keys {
		if !slices.ContainsFunc(tokens, func(token string) bool { return strings.HasPrefix(token, k.Prefix) }) {
			continue
		}
		if _, err := cl.API().DeleteApiKeys(ctx, k.Prefix); err != nil {
			return nil, fmt.Errorf("deleting Grid API key %s: %w", k.Prefix, err)
		}
		prefixes = append(prefixes, k.Prefix)
		ctx.VerboseLogf("Deleted Grid API key %s\n", k.Prefix)
	}
	return prefixes, nil
}

// gridDefaultHarnessKeyName derives a key name from the hostname, which may contain
// characters API key names don't allow. Key names are unique per team, so a
// random suffix keeps it clear of other users' keys and this user's earlier ones.
func gridDefaultHarnessKeyName(hostname string) string {
	parts := strings.FieldsFunc(strings.TrimSuffix(strings.ToLower(hostname), ".local"), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	return fmt.Sprintf("baseten-harness-%s-%06x", cmp.Or(strings.Join(parts, "-"), "local-machine"), rand.N(1<<24))
}

// gridEnsureHarnessToken returns the Grid API key setup installs: the one saved
// on this machine for this profile, user, and team while it still exists, or
// else a new one.
func gridEnsureHarnessToken(ctx *CommandContext, team *managementapi.Team, name string) (string, error) {
	cl, err := gridAPIKeyManagementClient(ctx)
	if err != nil {
		return "", err
	}
	api := cl.API()
	remote, err := ctx.authInfo.Remote()
	if err != nil {
		return "", err
	}
	session, err := ctx.authInfo.Session()
	if err != nil {
		return "", err
	}
	user, err := api.GetUsersMe(ctx)
	if err != nil {
		return "", fmt.Errorf("getting current user: %w", err)
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return "", err
	}
	scope := auth.RoutesKeyScope{ManagementURL: remote.ManagementURL(), Profile: session.ProfileName(), UserID: user.UserId, TeamID: team.Id}
	saved, err := store.GetRoutesKey(ctx, scope)
	if err != nil {
		return "", err
	}
	if saved != "" {
		keys, err := listGridRouteAPIKeys(ctx, api)
		if err != nil {
			return "", err
		}
		// The saved key may have been deleted, here or on another machine.
		if slices.ContainsFunc(keys.Keys, func(k managementapi.APIKeyInfo) bool { return strings.HasPrefix(saved, k.Prefix) }) {
			return saved, nil
		}
	}
	if name == "" {
		hostname, err := os.Hostname()
		if err != nil {
			return "", err
		}
		name = gridDefaultHarnessKeyName(hostname)
	}
	created, err := api.PostTeamsApiKeys(ctx, team.Id, managementapi.CreateAPIKeyRequest{
		Type: managementapi.APIKeyCategory_GRID,
		Name: &name,
	})
	if err != nil {
		return "", fmt.Errorf("creating Grid API key: %w", err)
	}
	if err := store.SetRoutesKey(ctx, scope, created.ApiKey, ctx.Warn); err != nil {
		return "", err
	}
	ctx.VerboseLogf("Created Grid API key %s\n", name)
	return created.ApiKey, nil
}

func commandGridRouteClassifierList(ctx *CommandContext, f *cmd.GridRouteClassifierListFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	params := managementapi.GetV1GridRouteClassifiersParams{}
	var items []managementapi.GridRouteClassifier
	for {
		page, err := cl.API().GetGridRouteClassifiers(ctx, params)
		if err != nil {
			return fmt.Errorf("listing route classifiers: %w", err)
		}
		items = append(items, page.Items...)
		if !page.Pagination.HasMore || page.Pagination.Cursor == nil {
			break
		}
		params.Cursor = page.Pagination.Cursor
	}
	if ctx.JSON {
		ctx.OutputJSON(cmd.GridRouteClassifierList{Items: normalizeJSONSlice(items)})
		return nil
	}
	if len(items) == 0 {
		ctx.LogLine("No route classifiers found.")
		return nil
	}
	var rows [][]string
	for _, routeClassifier := range items {
		rows = append(rows, []string{
			routeClassifier.Id,
			routeClassifier.DisplayName,
			gridRouteClassifierTradeoffsText(routeClassifier.SupportedTradeoffs),
			strings.Join(routeClassifier.DecidableCanonicalModelIds, ", "),
		})
	}
	ctx.OutputTable(TableOutput{Headers: []string{"ID", "NAME", "TRADEOFFS", "DECIDABLE MODELS"}, Rows: rows})
	return nil
}

func commandGridRouteClassifierDescribe(ctx *CommandContext, f *cmd.GridRouteClassifierDescribeFlags) error {
	if f.ID == "" {
		return cmd.NewErrUsagef("--id must not be empty")
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	routeClassifier, err := cl.API().GetGridRouteClassifiersRouteClassifierId(ctx, f.ID)
	if err != nil {
		return fmt.Errorf("getting route classifier: %w", err)
	}
	if ctx.JSON {
		ctx.OutputJSON(routeClassifier)
		return nil
	}
	ctx.Outputf("ID:               %s\n", routeClassifier.Id)
	ctx.Outputf("Name:             %s\n", routeClassifier.DisplayName)
	ctx.Outputf("Tradeoffs:        %s\n", gridRouteClassifierTradeoffsText(routeClassifier.SupportedTradeoffs))
	ctx.Outputf("Decidable Models: %s\n", strings.Join(routeClassifier.DecidableCanonicalModelIds, ", "))
	return nil
}

// The API returns no tradeoffs when the route classifier supports all of them.
func gridRouteClassifierTradeoffsText(tradeoffs []managementapi.GridRouteClassifierSupportedTradeoffs) string {
	if len(tradeoffs) == 0 {
		return "all"
	}
	names := make([]string, 0, len(tradeoffs))
	for _, tradeoff := range tradeoffs {
		names = append(names, string(tradeoff))
	}
	return strings.Join(names, ", ")
}

func gridTeamID(ctx *CommandContext, api *managementapi.Client, team string) (*string, error) {
	id, err := ResolveTeam(ctx, api, team)
	if err != nil || id == "" {
		return nil, err
	}
	return &id, nil
}

func commandGridTeamSettingsDescribe(ctx *CommandContext, f *cmd.GridTeamSettingsDescribeFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	team, err := gridTeamID(ctx, cl.API(), f.Team)
	if err != nil {
		return err
	}
	settings, err := cl.API().GetGridTeamSettings(ctx, managementapi.GetV1GridTeamSettingsParams{TeamId: team})
	if err != nil {
		return fmt.Errorf("getting team settings: %w", err)
	}
	outputGridTeamSettings(ctx, settings)
	return nil
}

func gridTeamSettingsUpdate(f *cmd.GridTeamSettingsUpdateFlags) (managementapi.UpdateGridTeamSettingsRequest, error) {
	body := managementapi.UpdateGridTeamSettingsRequest{}
	roles := f.PrimaryRouteID.IsSet() || f.BackgroundRouteID.IsSet()
	if f.ClearHarnessDefaults && (f.Harness != "" || roles) {
		return body, cmd.NewErrUsagef("--clear-harness-defaults cannot be combined with --harness or route flags")
	}
	if roles != (f.Harness != "") {
		return body, cmd.NewErrUsagef("pass --harness together with --primary-route-id or --background-route-id")
	}
	if f.ClearSpendLimit && (f.PerMemberMonthlyLimitUSD.IsSet() || f.TeamWideMonthlyLimitUSD.IsSet()) {
		return body, cmd.NewErrUsagef("--clear-spend-limit cannot be combined with --per-member-monthly-limit-usd or --team-wide-monthly-limit-usd")
	}
	if !roles && !f.ClearHarnessDefaults && !f.ClearSpendLimit && !f.PerMemberMonthlyLimitUSD.IsSet() && !f.TeamWideMonthlyLimitUSD.IsSet() {
		return body, cmd.NewErrUsagef("pass a harness default or spend limit to update")
	}
	if f.ClearHarnessDefaults {
		body.HarnessDefaults = managementapi.NewOptional[managementapi.UpdateGridHarnessDefaults](nil)
	} else if roles {
		defaults := managementapi.UpdateGridHarnessDefaults{}
		primary := managementapi.UpdateGridHarnessModels{Primary: f.PrimaryRouteID.APIOptional()}
		background := managementapi.UpdateGridHarnessModels{Primary: f.PrimaryRouteID.APIOptional(), Background: f.BackgroundRouteID.APIOptional()}
		switch f.Harness {
		case harness.Claude:
			// The API still names the harness claude_code.
			defaults.ClaudeCode = managementapi.NewOptional(&background)
		case "opencode":
			defaults.Opencode = managementapi.NewOptional(&background)
		case "codex", "pi":
			if f.BackgroundRouteID.IsSet() {
				return body, cmd.NewErrUsagef("%s does not support --background-route-id", f.Harness)
			}
			if f.Harness == "codex" {
				defaults.Codex = managementapi.NewOptional(&primary)
			} else {
				defaults.Pi = managementapi.NewOptional(&primary)
			}
		default:
			return body, cmd.NewErrUsagef("unsupported harness %q", f.Harness)
		}
		body.HarnessDefaults = managementapi.NewOptional(&defaults)
	}
	if f.ClearSpendLimit {
		body.SpendLimit = managementapi.NewOptional[managementapi.UpdateGridTeamSpendLimitSetting](nil)
	} else if f.PerMemberMonthlyLimitUSD.IsSet() || f.TeamWideMonthlyLimitUSD.IsSet() {
		body.SpendLimit = managementapi.NewOptional(&managementapi.UpdateGridTeamSpendLimitSetting{
			PerMemberMonthlyLimitUsd: f.PerMemberMonthlyLimitUSD.APIOptional(),
			TeamWideMonthlyLimitUsd:  f.TeamWideMonthlyLimitUSD.APIOptional(),
		})
	}
	return body, nil
}

func commandGridTeamSettingsUpdate(ctx *CommandContext, f *cmd.GridTeamSettingsUpdateFlags) error {
	body, err := gridTeamSettingsUpdate(f)
	if err != nil {
		return err
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	body.TeamId, err = gridTeamID(ctx, cl.API(), f.Team)
	if err != nil {
		return err
	}
	settings, err := cl.API().PatchGridTeamSettings(ctx, body)
	if err != nil {
		return fmt.Errorf("updating team settings: %w", err)
	}
	outputGridTeamSettings(ctx, settings)
	return nil
}

func outputGridTeamSettings(ctx *CommandContext, settings *managementapi.GridTeamSettings) {
	if ctx.JSON {
		ctx.OutputJSON(settings)
		return
	}
	ctx.Outputf("Team name:                     %s\n", settings.TeamName)
	ctx.Outputf("Per-member monthly limit USD:  %s\n", gridSettingText(settings.SpendLimit.PerMemberMonthlyLimitUsd))
	ctx.Outputf("Team-wide monthly limit USD:   %s\n", gridSettingText(settings.SpendLimit.TeamWideMonthlyLimitUsd))
	var rows [][]string
	defaults := gridModelsByHarness(&settings.HarnessDefaults)
	for _, h := range harness.All() {
		models := defaults[h.Name()]
		rows = append(rows, []string{
			h.Name(),
			gridTeamSettingsHarnessDefaultLabel(models.Primary, true),
			gridTeamSettingsHarnessDefaultLabel(models.Background, h.HasBackgroundRole()),
		})
	}
	ctx.OutputTable(TableOutput{Headers: []string{"HARNESS", "PRIMARY", "BACKGROUND"}, Rows: rows})
}

func gridTeamSettingsHarnessDefaultLabel(model *managementapi.GridHarnessModel, supported bool) string {
	if !supported {
		return "n/a"
	}
	if model == nil {
		return "-"
	}
	return fmt.Sprintf("%s (%s)", model.Route.Name, model.Source)
}

func commandGridUserSettingsList(ctx *CommandContext, f *cmd.GridUserSettingsListFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	team, err := gridTeamID(ctx, cl.API(), f.Team)
	if err != nil {
		return err
	}
	params := managementapi.GetV1GridTeamSettingsUsersParams{TeamId: team}
	var items []managementapi.GridTeamUserSettings
	for {
		page, err := cl.API().GetGridTeamSettingsUsers(ctx, params)
		if err != nil {
			return fmt.Errorf("listing user settings: %w", err)
		}
		items = append(items, page.Items...)
		if !page.Pagination.HasMore || page.Pagination.Cursor == nil {
			break
		}
		params.Cursor = page.Pagination.Cursor
	}
	if ctx.JSON {
		ctx.OutputJSON(cmd.GridUserSettingsList{Items: normalizeJSONSlice(items)})
		return nil
	}
	if len(items) == 0 {
		ctx.LogLine("No user settings found.")
		return nil
	}
	var rows [][]string
	for _, user := range items {
		rows = append(rows, []string{user.UserId, gridSettingText(user.Email), user.TeamName, user.MonthSpendUsd,
			gridSettingText(user.SpendLimit.Effective.MonthlyLimitUsd), gridSettingText(user.BlockedBy)})
	}
	ctx.OutputTable(TableOutput{Headers: []string{"USER", "EMAIL", "TEAM", "MONTH SPEND", "EFFECTIVE LIMIT", "BLOCKED BY"}, Rows: rows})
	return nil
}

func commandGridUserSettingsDescribe(ctx *CommandContext, f *cmd.GridUserSettingsDescribeFlags) error {
	if f.User == "" {
		return cmd.NewErrUsagef("--user-id must be a user ID or me")
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	team, err := gridTeamID(ctx, cl.API(), f.Team)
	if err != nil {
		return err
	}
	settings, err := cl.API().GetGridTeamSettingsUsersUserId(ctx, f.User, managementapi.GetV1GridTeamSettingsUsersUserIdParams{TeamId: team})
	if err != nil {
		return fmt.Errorf("getting user settings: %w", err)
	}
	outputGridUserSettings(ctx, settings)
	return nil
}

func commandGridUserSettingsUpdate(ctx *CommandContext, f *cmd.GridUserSettingsUpdateFlags) error {
	if f.User == "" {
		return cmd.NewErrUsagef("--user-id must be a user ID or me")
	}
	if !f.UserMonthlyLimitUSD.IsSet() && !f.MonthOverrideUSD.IsSet() {
		return cmd.NewErrUsagef("pass --user-monthly-limit-usd or --month-override-usd")
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	team, err := gridTeamID(ctx, cl.API(), f.Team)
	if err != nil {
		return err
	}
	settings, err := cl.API().PatchGridTeamSettingsUsers(ctx, f.User, managementapi.UpdateGridUserSettingsRequest{
		TeamId: team,
		SpendLimit: managementapi.NewOptional(&managementapi.UpdateGridSpendLimitSetting{
			UserMonthlyLimitUsd: f.UserMonthlyLimitUSD.APIOptional(), MonthOverrideUsd: f.MonthOverrideUSD.APIOptional(),
		}),
	})
	if err != nil {
		return fmt.Errorf("updating user settings: %w", err)
	}
	outputGridUserSettings(ctx, settings)
	return nil
}

func gridSettingText[T ~string](value *T) string {
	if value == nil {
		return "-"
	}
	return string(*value)
}

func outputGridUserSettings(ctx *CommandContext, settings *managementapi.GridTeamUserSettings) {
	if ctx.JSON {
		ctx.OutputJSON(settings)
		return
	}
	ctx.Outputf("User ID:                    %s\n", settings.UserId)
	ctx.Outputf("Email:                      %s\n", gridSettingText(settings.Email))
	ctx.Outputf("Team name:                  %s\n", settings.TeamName)
	ctx.Outputf("Month spend USD:            %s\n", settings.MonthSpendUsd)
	ctx.Outputf("Standing monthly limit USD: %s\n", gridSettingText(settings.SpendLimit.UserMonthlyLimitUsd))
	ctx.Outputf("Month override USD:         %s\n", gridSettingText(settings.SpendLimit.MonthOverrideUsd))
	teamDefault := "-"
	if settings.SpendLimit.TeamDefault != nil {
		teamDefault = settings.SpendLimit.TeamDefault.PerMemberMonthlyLimitUsd
	}
	ctx.Outputf("Team default limit USD:     %s\n", teamDefault)
	ctx.Outputf("Effective limit USD:        %s\n", gridSettingText(settings.SpendLimit.Effective.MonthlyLimitUsd))
	ctx.Outputf("Effective limit source:     %s\n", gridSettingText(settings.SpendLimit.Effective.Source))
	ctx.Outputf("Team-wide limit USD:        %s\n", gridSettingText(settings.SpendLimit.TeamWideMonthlyLimitUsd))
	ctx.Outputf("Blocked:                    %t\n", settings.IsBlocked)
	ctx.Outputf("Blocked by:                 %s\n", gridSettingText(settings.BlockedBy))
}

// gridTokenMinimumLeft is the remaining life under which a cached token is
// replaced. Harnesses rerun the helper every few minutes.
const gridTokenMinimumLeft = 15 * time.Minute

// commandGridToken prints a Grid token for the harness's recorded team, or
// the --team named. Only the token goes to stdout.
func commandGridToken(ctx *CommandContext, flags *cmd.GridTokenFlags) error {
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		return err
	}
	file, err := harness.LoadRecords(dir)
	if err != nil {
		return err
	}
	name := harness.Normalize(flags.Harness)
	var config string
	if name == harness.OMP {
		// omp exports its active profile to the helper, including when launched with --profile.
		config, err = harness.OMPConfigPath("")
		if err != nil {
			return err
		}
	}
	record, ok := file.Harnesses[harness.RecordKey(name, config)]
	if !ok {
		return fmt.Errorf("%s is not set up; run `baseten grid setup`", name)
	}
	teamID := record.TeamID
	remote, err := ctx.authInfo.Remote()
	if err != nil {
		return err
	}
	session, err := ctx.authInfo.Session()
	if err != nil {
		return err
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	if flags.Team != "" {
		if teamID, err = ResolveTeam(ctx, cl.API(), flags.Team); err != nil {
			return err
		}
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return err
	}
	scope := auth.GridTokenScope{ManagementURL: remote.ManagementURL(), Identity: session.CacheIdentity()}
	persist := session.CachesCapabilityTokens()
	if persist {
		token, err := store.GetGridToken(ctx, scope, teamID)
		if err != nil {
			return err
		}
		if token != nil && time.Until(token.ExpiresAt) > gridTokenMinimumLeft {
			ctx.Output(token.Token + "\n")
			return nil
		}
	}
	minted, err := cl.API().PostGridToken(ctx, managementapi.CreateGridTokenRequest{TeamId: &teamID})
	if err != nil {
		return fmt.Errorf("creating a Grid token: %w", err)
	}
	if persist {
		token := auth.GridToken{Token: minted.Token, ExpiresAt: minted.ExpiresAt}
		if err := store.SetGridToken(ctx, scope, teamID, token, ctx.Warn); err != nil {
			return err
		}
	}
	ctx.Output(minted.Token + "\n")
	return nil
}

const (
	gridClaudeServedModelWait         = 500 * time.Millisecond
	gridClaudeServedModelPollInterval = 100 * time.Millisecond
)

func commandGridClaudeServedModel(ctx *CommandContext, flags *cmd.GridClaudeServedModelFlags) error {
	if on, err := strconv.ParseBool(os.Getenv("BASETEN_CLAUDE_SERVED_MODEL")); err == nil && !on {
		return nil
	}
	var payload struct {
		TranscriptPath       string `json:"transcript_path"`
		LastAssistantMessage string `json:"last_assistant_message"`
		PromptID             string `json:"prompt_id"`
	}
	if json.NewDecoder(ctx.Stdin).Decode(&payload) != nil || payload.TranscriptPath == "" {
		return nil
	}
	message, prompt := "", ""
	if flags.Hook {
		message, prompt = payload.LastAssistantMessage, payload.PromptID
	}
	requested, served := gridAwaitClaudeServedModel(ctx, payload.TranscriptPath, message, prompt, cmp.Or(flags.Wait, gridClaudeServedModelWait))
	label, ok := gridClaudeServedModelIntelligentRouteLabel(append(flags.IntelligentRoute, flags.Router...), requested)
	switch {
	case served == "" || !ok:
	case flags.Hook:
		if out, err := json.Marshal(map[string]string{"systemMessage": "Served by " + served + " via " + label}); err == nil {
			ctx.OutputLine(string(out))
		}
	default:
		ctx.OutputLine(label + " → " + served)
	}
	return nil
}

func gridAwaitClaudeServedModel(ctx context.Context, transcript, message, prompt string, wait time.Duration) (requested, served string) {
	deadline := time.Now().Add(wait)
	for {
		requested, served = harness.ClaudeServedModel(transcript, message, prompt)
		if served != "" || message == "" || time.Now().After(deadline) {
			return requested, served
		}
		select {
		case <-ctx.Done():
			return "", ""
		case <-time.After(gridClaudeServedModelPollInterval):
		}
	}
}

func gridClaudeServedModelIntelligentRouteLabel(intelligentRoutes []string, model string) (string, bool) {
	for _, intelligentRoute := range intelligentRoutes {
		if id, label, _ := strings.Cut(intelligentRoute, "="); id == model {
			return cmp.Or(label, id), true
		}
	}
	return "", false
}
