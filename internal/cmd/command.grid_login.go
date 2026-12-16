package cmd

import (
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("grid login", commandGridLogin)
}

func commandGridLogin(ctx *CommandContext, flags *cmd.GridLoginFlags) error {
	profileName, user, err := gridLogin(ctx, flags.RemoteURL, flags.NoSwitch, flags.InsecureStorage)
	if err != nil {
		return err
	}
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
		ctx.Outputf("Logged in to Grid as %s (%s) as profile %s\n", result.Email, result.WorkspaceName, profileName)
	}
	return nil
}

// gridLogin signs in with [cmd.OAuthLoginGrid] in the browser. The login is
// stored on the session's profile, or, when there is none, on a new profile
// named after the account, which becomes current unless noSwitch.
func gridLogin(ctx *CommandContext, remoteURL string, noSwitch, insecureStorage bool) (string, *managementapi.UserInfo, error) {
	session, err := ctx.authInfo.Session()
	if err != nil {
		return "", nil, err
	}
	if session.IsEphemeral() {
		return "", nil, cmd.NewErrUsagef("the Grid login is stored in a profile, and BASETEN_API_KEY or workload identity is set; " +
			"Grid commands already accept those, or unset them to log in")
	}
	if session.UsesAPIKey() {
		return "", nil, cmd.NewErrUsagef("profile %q authenticates with an API key, which Grid commands already accept", session.ProfileName())
	}
	if remoteURL == "" {
		remoteURL = session.RemoteURL()
	}
	remote, err := NewRemote(remoteURL)
	if err != nil {
		return "", nil, err
	}
	store, err := NewAuthStore(insecureStorage)
	if err != nil {
		return "", nil, err
	}
	profileName, user, err := loginWebProfile(ctx, store, remote, webLoginOptions{
		OAuthLogin: cmd.OAuthLoginGrid,
		Profile:    session.ProfileName(),
		// A session's profile is used as it is; only a new one becomes current.
		NoSwitch: noSwitch || session.ProfileName() != "",
	})
	if err != nil {
		return "", nil, err
	}
	// The rest of the command uses the profile logged in to, rather than
	// selecting one again, which could prompt for a different one.
	ctx.authInfo.profileFlag = profileName
	ctx.authInfo.Reset()
	return profileName, user, nil
}

// gridEnsureLogin signs in with [cmd.OAuthLoginGrid] on a terminal when the
// session is a profile, or no credential at all, without a Grid login that
// works. Otherwise the command's first request reports what is missing.
func gridEnsureLogin(ctx *CommandContext) error {
	session, err := ctx.authInfo.Session()
	if err != nil {
		return err
	}
	if session.IsEphemeral() || session.UsesAPIKey() || !ctx.IsInteractive() {
		return nil
	}
	if session.ProfileName() != "" {
		transport, _, err := ctx.authTransport([]cmd.OAuthLogin{cmd.OAuthLoginGrid})
		if err != nil {
			return err
		}
		if _, err := transport.AccessToken(ctx); err == nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	ctx.LogLine("Logging in to Grid with your browser. To use an API key instead, run `baseten auth login --with-api-key` first.")
	profileName, user, err := gridLogin(ctx, "", false, false)
	if err != nil {
		return err
	}
	// Reported on stderr: stdout is for the command's own result.
	ctx.Logf("Logged in to Grid as %s (%s), profile %s\n", deref(user.Email), deref(user.WorkspaceName), profileName)
	return nil
}
