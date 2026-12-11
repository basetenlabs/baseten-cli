package cmd

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"

	"charm.land/huh/v2"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-go/client/managementapi"
	"github.com/cli/browser"
)

func init() {
	Register("auth login", commandAuthLogin)
	Register("auth logout", commandAuthLogout)
	Register("auth switch", commandAuthSwitch)
	Register("auth status", commandAuthStatus)
	Register("auth workload-identity-token", commandAuthWorkloadIdentityToken)
	Register("auth list", commandAuthList)
	Register("auth config describe", commandAuthConfigDescribe)
	Register("auth config update", commandAuthConfigUpdate)
}

func commandAuthLogin(ctx *CommandContext, flags *cmd.AuthLoginFlags) error {
	if flags.Web && flags.WithAPIKey {
		return cmd.NewErrUsagef("--web and --with-api-key are mutually exclusive")
	}

	remote, err := NewRemote(flags.RemoteURL)
	if err != nil {
		return err
	}
	store, err := NewAuthStore(flags.InsecureStorage)
	if err != nil {
		return err
	}
	// The store never sets a current profile in this mode, so --no-switch is
	// implied; reject an explicit request to switch.
	if ctx.Command.Flags().Changed("no-switch") && !flags.NoSwitch {
		if af, err := store.Load(); err != nil {
			return err
		} else if af.RequireExplicitProfile {
			return cmd.NewErrUsagef("--no-switch=false cannot be used when explicit profile selection is required")
		}
	}

	method := ""
	if flags.Web {
		method = "web"
	} else if flags.WithAPIKey {
		method = "api_key"
	} else if ctx.IsInteractive() {
		var choice string
		err := ctx.RunPrompt(huh.NewSelect[string]().
			Title("How would you like to authenticate?").
			Options(
				huh.NewOption("Login with Baseten credentials (browser)", "web"),
				huh.NewOption("Paste an API key", "api_key"),
			).
			Value(&choice))
		if err != nil {
			return err
		}
		method = choice
	} else {
		return cmd.NewErrUsagef("must specify --web or --with-api-key when not interactive")
	}

	switch method {
	case "web":
		return loginWeb(ctx, store, remote, flags)
	case "api_key":
		return loginAPIKey(ctx, store, remote, flags)
	default:
		return fmt.Errorf("unexpected auth method %q", method)
	}
}

func commandAuthLogout(ctx *CommandContext, flags *cmd.AuthLogoutFlags) error {
	store, err := NewAuthStore(false)
	if err != nil {
		return err
	}

	profileName := flags.Profile
	if profileName == "" {
		profileName = os.Getenv("BASETEN_PROFILE")
	}
	if profileName == "" {
		current, _, ok, err := store.CurrentProfile()
		if err != nil {
			if current, err = ctx.selectExplicitProfile(err); err != nil {
				return err
			}
		} else if !ok {
			return fmt.Errorf("no current profile; pass --profile to choose one to remove")
		}
		profileName = current
	}

	profile, ok := store.GetProfile(profileName)
	if !ok {
		return fmt.Errorf("profile %q not found", profileName)
	}

	if profile.AuthType == auth.AuthTypeOAuth {
		if err := revokeOAuthSession(ctx, store, profileName); err != nil {
			ctx.Warnf("server-side session revocation failed: %v", err)
		}
	} else if gridCred, err := store.GetGridOAuthCredential(ctx, profileName); err == nil && gridCred != nil {
		if err := revokeOAuthSession(ctx, store, profileName); err != nil {
			ctx.Warnf("server-side session revocation failed: %v", err)
		}
	}

	if err := clearCachedTokens(ctx, store, profileName); err != nil {
		return err
	}
	if err := store.RemoveProfile(ctx, profileName); err != nil {
		return err
	}

	if ctx.JSON {
		ctx.OutputJSON(cmd.AuthLogoutResult{Profile: profileName})
	} else {
		ctx.Outputf("Logged out %s\n", profileName)
	}
	return nil
}

func revokeOAuthSession(ctx *CommandContext, store *auth.Store, profileName string) error {
	session, err := auth.ResolveSession(profileName, "")
	if err != nil {
		return err
	}
	remote, err := NewRemote(session.RemoteURL())
	if err != nil {
		return err
	}
	mgmtURL := remote.ManagementURL()
	revokeWith := func(preferGrid bool) error {
		transport := &auth.Transport{
			Session:         session,
			OAuthConfig:     OAuthConfig(mgmtURL),
			PreferGridOAuth: preferGrid,
			Base:            ctx.httpClient().Transport,
		}
		req, err := http.NewRequestWithContext(
			ctx.Context, http.MethodPost, mgmtURL+"/v1/users/auth/logout", nil,
		)
		if err != nil {
			return err
		}
		resp, err := transport.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			body, _ := io.ReadAll(resp.Body)
			return fmt.Errorf("server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return nil
	}

	var errs []error
	if _, err := store.GetOAuthCredential(ctx, profileName); err == nil {
		if err := revokeWith(false); err != nil {
			errs = append(errs, err)
		}
	}
	if gridCred, err := store.GetGridOAuthCredential(ctx, profileName); err == nil && gridCred != nil {
		if err := revokeWith(true); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// clearCachedTokens forgets the Grid tokens `grid token` cached for a profile,
// the sandbox token sandbox commands cached, the drive token drive commands
// cached, and the volume tokens volume commands cached.
func clearCachedTokens(ctx *CommandContext, store *auth.Store, profileName string) error {
	session, err := auth.ResolveSession(profileName, "")
	if err != nil {
		return err
	}
	remote, err := NewRemote(session.RemoteURL())
	if err != nil {
		return err
	}
	if err := store.ClearGridTokens(ctx, auth.GridTokenScope{ManagementURL: remote.ManagementURL(), Identity: session.CacheIdentity()}); err != nil {
		return err
	}
	if err := store.ClearSandboxToken(ctx, auth.SandboxTokenScope{ManagementURL: remote.ManagementURL(), Identity: session.CacheIdentity()}); err != nil {
		return err
	}
	if err := store.ClearDriveToken(ctx, auth.DriveTokenScope{ManagementURL: remote.ManagementURL(), Identity: session.CacheIdentity()}); err != nil {
		return err
	}
	return store.ClearVolumeTokens(ctx, auth.VolumeTokenScope{ManagementURL: remote.ManagementURL(), Identity: session.CacheIdentity()})
}

func commandAuthSwitch(ctx *CommandContext, flags *cmd.AuthSwitchFlags) error {
	store, err := NewAuthStore(false)
	if err != nil {
		return err
	}
	if af, err := store.Load(); err != nil {
		return err
	} else if af.RequireExplicitProfile {
		return fmt.Errorf("there is no current profile when explicit profile selection is required; " +
			"pass --profile or set BASETEN_PROFILE per command, or disable with " +
			"`baseten auth config update --require-explicit-profile=false` and then rerun this command")
	}

	profileName := flags.Profile
	if profileName == "" {
		if !ctx.IsInteractive() {
			return cmd.NewErrUsagef("must specify --profile when not interactive")
		}

		names, err := store.ProfileNames()
		if err != nil {
			return err
		}
		if len(names) == 0 {
			return fmt.Errorf("no profiles stored; run `baseten auth login`")
		}

		options := make([]huh.Option[string], 0, len(names))
		for _, name := range names {
			options = append(options, huh.NewOption(name, name))
		}
		err = ctx.RunPrompt(huh.NewSelect[string]().
			Title("Switch to which profile?").
			Options(options...).
			Value(&profileName))
		if err != nil {
			return err
		}
	}

	if err := store.SwitchProfile(profileName); err != nil {
		return err
	}

	if ctx.JSON {
		ctx.OutputJSON(cmd.AuthSwitchResult{Profile: profileName})
	} else {
		ctx.Outputf("Switched to %s\n", profileName)
	}
	return nil
}

func commandAuthStatus(ctx *CommandContext, flags *cmd.AuthStatusFlags) error {
	store, err := NewAuthStore(false)
	if err != nil {
		return err
	}

	af, err := store.Load()
	if err != nil {
		return err
	}
	session, err := ctx.authInfo.Session()
	if err != nil {
		return err
	}

	if wi := session.WorkloadIdentity(); wi != nil {
		remoteURL := session.RemoteURL()
		if remoteURL == "" {
			remoteURL = "https://app.baseten.co"
		}
		if ctx.JSON {
			ctx.OutputJSON(cmd.AuthStatusResult{
				RemoteURL:              remoteURL,
				AuthType:               "workload_identity",
				RequireExplicitProfile: af.RequireExplicitProfile,
				Source:                 "workload_identity",
				TrustRuleID:            wi.TrustRuleID,
				IdentityTokenFile:      wi.IdentityTokenFile,
				IdentityTokenInline:    wi.IdentityToken != "",
			})
		} else {
			// The inline token is a credential, so only where it comes from is shown.
			tokenLine := "Identity token file: " + wi.IdentityTokenFile
			if wi.IdentityToken != "" {
				tokenLine = "Identity token: from " + auth.WorkloadIdentityTokenEnv
			}
			ctx.Outputf("Using workload identity\n  Trust rule: %s\n  %s\n  Remote: %s\n",
				wi.TrustRuleID, tokenLine, hyperlink(ctx.Stdout, remoteURL))
		}
		return nil
	}

	if session.IsEphemeral() {
		remoteURL := session.RemoteURL()
		if remoteURL == "" {
			remoteURL = "https://app.baseten.co"
		}
		if ctx.JSON {
			ctx.OutputJSON(cmd.AuthStatusResult{
				RemoteURL:              remoteURL,
				AuthType:               string(auth.AuthTypeAPIKey),
				RequireExplicitProfile: af.RequireExplicitProfile,
				Source:                 "api_key_env",
			})
		} else {
			ctx.Outputf("Using API key from BASETEN_API_KEY\n  Remote: %s\n", hyperlink(ctx.Stdout, remoteURL))
		}
		return nil
	}

	profileName := session.ProfileName()
	if profileName == "" {
		return fmt.Errorf("not logged in; run `baseten auth login` or set BASETEN_API_KEY")
	}
	profile, ok := store.GetProfile(profileName)
	if !ok {
		names, err := store.ProfileNames()
		if err != nil {
			return err
		}
		return auth.NewErrProfileNotFound(names, profileName)
	}

	if ctx.JSON {
		ctx.OutputJSON(cmd.AuthStatusResult{
			Profile:                profileName,
			RemoteURL:              profile.RemoteURL,
			AuthType:               string(profile.AuthType),
			RequireExplicitProfile: af.RequireExplicitProfile,
			Source:                 "profile",
		})
	} else {
		ctx.Outputf("%s\n  Remote: %s\n  Auth type: %s\n", profileName, hyperlink(ctx.Stdout, profile.RemoteURL), profile.AuthType)
		if af.RequireExplicitProfile {
			ctx.OutputLine("  Explicit profile selection: required")
		}
	}
	return nil
}

// commandAuthWorkloadIdentityToken prints an access token exchanged through
// workload identity.
func commandAuthWorkloadIdentityToken(ctx *CommandContext, flags *cmd.AuthWorkloadIdentityTokenFlags) error {
	session, err := ctx.authInfo.Session()
	if err != nil {
		return err
	}
	if session.WorkloadIdentity() == nil {
		return cmd.NewErrUsagef("workload identity is not configured; set %s and %s or %s",
			auth.WorkloadIdentityTrustRuleIDEnv, auth.WorkloadIdentityTokenFileEnv, auth.WorkloadIdentityTokenEnv)
	}
	transport, _, err := ctx.AuthTransport()
	if err != nil {
		return err
	}
	token, err := transport.AccessToken(ctx)
	if err != nil {
		return err
	}
	if ctx.JSON {
		result := cmd.AuthWorkloadIdentityTokenResult{Token: token.Token}
		if !token.ExpiresAt.IsZero() {
			expiresAt := token.ExpiresAt.UTC()
			result.ExpiresAt = &expiresAt
		}
		ctx.OutputJSON(result)
		return nil
	}
	ctx.Outputf("%s\n", token.Token)
	return nil
}

func commandAuthList(ctx *CommandContext, flags *cmd.AuthListFlags) error {
	store, err := NewAuthStore(false)
	if err != nil {
		return err
	}
	af, err := store.Load()
	if err != nil {
		return err
	}

	// Resolve the same way every other command does so the marked profile is
	// the one that would actually be used. Nothing is marked when explicit
	// profile selection is required and nothing selected one.
	inUse := ""
	session, err := auth.ResolveSession(flags.Profile, "")
	var required *auth.ErrExplicitProfileRequired
	if err == nil {
		if !session.IsEphemeral() {
			inUse = session.ProfileName()
		}
	} else if !errors.As(err, &required) {
		return err
	}

	// Sorted to match the `auth switch` picker order.
	names := slices.Sorted(maps.Keys(af.Profiles))
	result := cmd.AuthListResult{Profiles: make([]cmd.AuthListProfile, 0, len(names))}
	allDefaultRemote := true
	for _, name := range names {
		profile := af.Profiles[name]
		result.Profiles = append(result.Profiles, cmd.AuthListProfile{
			Profile:   name,
			RemoteURL: profile.RemoteURL,
			AuthType:  string(profile.AuthType),
			Current:   inUse == name,
		})
		if profile.RemoteURL != "https://app.baseten.co" {
			allDefaultRemote = false
		}
	}

	if ctx.JSON {
		ctx.OutputJSON(result)
		return nil
	}
	if len(result.Profiles) == 0 {
		ctx.LogLine("No profiles found.")
		return nil
	}

	headers := []string{"", "PROFILE", "REMOTE", "AUTH TYPE"}
	if allDefaultRemote {
		headers = []string{"", "PROFILE", "AUTH TYPE"}
	}
	rows := make([][]string, 0, len(result.Profiles))
	for _, p := range result.Profiles {
		marker := ""
		if p.Current {
			marker = "*"
		}
		if allDefaultRemote {
			rows = append(rows, []string{marker, p.Profile, p.AuthType})
		} else {
			rows = append(rows, []string{marker, p.Profile, p.RemoteURL, p.AuthType})
		}
	}
	ctx.OutputTable(TableOutput{Headers: headers, Rows: rows})
	return nil
}

func openBrowserURL(url string) error {
	browser.Stdout = io.Discard
	browser.Stderr = io.Discard
	return browser.OpenURL(url)
}

func loginWeb(ctx *CommandContext, store *auth.Store, remote *Remote, flags *cmd.AuthLoginFlags) error {
	profileName, user, err := loginWebProfile(ctx, store, remote, flags, oauthClientID, false)
	if err != nil {
		return err
	}
	return writeLoginResult(ctx, profileName, user)
}

// loginWebProfile signs in with the browser and stores the profile, leaving
// the caller to report it. When isGrid is true, the credential is stored in
// the profile's Grid OAuth slot without overwriting any primary credential.
func loginWebProfile(ctx *CommandContext, store *auth.Store, remote *Remote, flags *cmd.AuthLoginFlags, clientID string, isGrid bool) (string, *managementapi.UserInfo, error) {
	mgmtURL := remote.ManagementURL()
	cfg := oauthConfigForClient(mgmtURL, clientID)
	oauthCtx := auth.OAuthContext(ctx.Context, ctx.httpClient().Transport)
	devResp, err := cfg.DeviceAuth(oauthCtx)
	if err != nil {
		return "", nil, fmt.Errorf("starting device authorization: %w", err)
	}

	verificationURI := devResp.VerificationURIComplete
	if verificationURI == "" {
		verificationURI = devResp.VerificationURI
	}
	_ = ctx.OpenURL(verificationURI)
	ctx.Logf("Browser opened to authenticate...\n\nIf it didn't open, visit:\n  %s\n\n", verificationURI)
	ctx.Logf("Verification code: %s\n\n", devResp.UserCode)
	ctx.Logf("Waiting...\n")

	token, err := cfg.DeviceAccessToken(oauthCtx, devResp)
	if err != nil {
		return "", nil, fmt.Errorf("waiting for authorization: %w", err)
	}

	if claims, err := decodeJWTClaims(token.AccessToken); err == nil {
		ctx.VerboseLogf("access token claims: %s\n", claims)
	}

	cl, err := ctx.NewManagementClientWithAuth(mgmtURL, "Bearer "+token.AccessToken)
	if err != nil {
		return "", nil, err
	}
	user, err := cl.API().GetUsersMe(ctx.Context)
	if err != nil {
		return "", nil, fmt.Errorf("validating credentials: %w", err)
	}

	email := deref(user.Email)
	profileName := flags.Profile
	if profileName == "" {
		if email == "" {
			return "", nil, fmt.Errorf("could not determine a profile name from the account; pass --profile")
		}
		profileName = defaultProfileName(email, remote)
	}

	warnWriter := ctx.Warn
	// The profile may have been another user's.
	if err := clearCachedTokens(ctx, store, profileName); err != nil {
		return "", nil, err
	}
	cred := auth.OAuthCredential{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		Expiry:       token.Expiry,
		ClientID:     cfg.ClientID,
	}
	var saveErr error
	if isGrid {
		saveErr = store.SetGridOAuthProfile(ctx, profileName, remote.RemoteURL(), cred, !flags.NoSwitch, warnWriter)
	} else {
		saveErr = store.SetOAuthProfile(ctx, profileName, remote.RemoteURL(), cred, !flags.NoSwitch, warnWriter)
	}
	if saveErr != nil {
		return "", nil, saveErr
	}

	return profileName, user, nil
}

func loginAPIKey(ctx *CommandContext, store *auth.Store, remote *Remote, flags *cmd.AuthLoginFlags) error {
	var apiKey string
	if ctx.IsInteractive() {
		err := ctx.RunPrompt(huh.NewInput().
			Title("Paste your API key").
			EchoMode(huh.EchoModePassword).
			Value(&apiKey))
		if err != nil {
			return err
		}
	} else {
		reader := bufio.NewReader(ctx.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("reading API key from stdin: %w", err)
		}
		apiKey = strings.TrimSpace(line)
	}

	if apiKey == "" {
		return fmt.Errorf("API key cannot be empty")
	}

	cl, err := ctx.NewManagementClientWithAuth(remote.ManagementURL(), "Api-Key "+apiKey)
	if err != nil {
		return err
	}
	user, err := cl.API().GetUsersMe(ctx.Context)
	if err != nil {
		return fmt.Errorf("validating API key: %w", err)
	}

	profileName := flags.Profile
	if profileName == "" {
		if !ctx.IsInteractive() {
			return cmd.NewErrUsagef("--profile is required when logging in with an API key non-interactively")
		}
		err := ctx.RunPrompt(huh.NewInput().
			Title("Profile name for this credential").
			Description("e.g. personal, deploy-bot").
			Value(&profileName))
		if err != nil {
			return err
		}
	}
	if profileName == "" {
		return cmd.NewErrUsagef("profile name cannot be empty")
	}

	warnWriter := ctx.Warn
	// The profile may have been another user's.
	if err := clearCachedTokens(ctx, store, profileName); err != nil {
		return err
	}
	if err := store.SetAPIKeyProfile(ctx, profileName, remote.RemoteURL(), apiKey, !flags.NoSwitch, warnWriter); err != nil {
		return err
	}

	return writeLoginResult(ctx, profileName, user)
}

func writeLoginResult(ctx *CommandContext, profileName string, user *managementapi.UserInfo) error {
	result := cmd.AuthLoginResult{
		Profile:       profileName,
		UserID:        user.UserId,
		Email:         deref(user.Email),
		Name:          deref(user.Name),
		WorkspaceName: deref(user.WorkspaceName),
	}
	if ctx.JSON {
		ctx.OutputJSON(result)
	} else {
		ctx.Outputf("Logged in as %s (%s) as profile %s\n", result.Email, result.WorkspaceName, profileName)
	}
	return nil
}

// defaultProfileName derives the profile name for an OAuth login: the email,
// with the remote host appended for non-default remotes to disambiguate.
func defaultProfileName(email string, remote *Remote) string {
	if remote.IsDefault() {
		return email
	}
	return email + ":" + remote.HostLabel()
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func decodeJWTClaims(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return "", fmt.Errorf("not a JWT (got %d segments)", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("base64 decode: %w", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("json unmarshal: %w", err)
	}
	pretty, err := json.MarshalIndent(claims, "", "  ")
	if err != nil {
		return "", err
	}
	return string(pretty), nil
}

func commandAuthConfigDescribe(ctx *CommandContext, flags *cmd.AuthConfigDescribeFlags) error {
	store, err := NewAuthStore(false)
	if err != nil {
		return err
	}
	af, err := store.Load()
	if err != nil {
		return err
	}
	outputAuthConfig(ctx, cmd.AuthConfigResult{RequireExplicitProfile: af.RequireExplicitProfile})
	return nil
}

func commandAuthConfigUpdate(ctx *CommandContext, flags *cmd.AuthConfigUpdateFlags) error {
	if !ctx.Command.Flags().Changed("require-explicit-profile") {
		return cmd.NewErrUsagef("no settings to update; pass --require-explicit-profile[=false]")
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return err
	}
	if err := store.SetRequireExplicitProfile(flags.RequireExplicitProfile); err != nil {
		return err
	}
	outputAuthConfig(ctx, cmd.AuthConfigResult{RequireExplicitProfile: flags.RequireExplicitProfile})
	if !flags.RequireExplicitProfile {
		if _, _, ok, err := store.CurrentProfile(); err != nil {
			return err
		} else if !ok {
			ctx.LogLine("No current profile; select one with `baseten auth switch --profile <profile>`")
		}
	}
	return nil
}

func outputAuthConfig(ctx *CommandContext, result cmd.AuthConfigResult) {
	if ctx.JSON {
		ctx.OutputJSON(result)
	} else {
		ctx.Outputf("Require explicit profile: %t\n", result.RequireExplicitProfile)
	}
}
