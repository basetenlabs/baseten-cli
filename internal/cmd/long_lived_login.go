package cmd

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("grid login", commandGridLogin)
}

// longLivedOAuthClientID is the OAuth client whose sessions outlast the
// default client's.
const longLivedOAuthClientID = "baseten-cli-long-lived"

func longLivedScope(remote *Remote, profileName string) auth.LongLivedCredentialScope {
	return auth.LongLivedCredentialScope{ManagementURL: remote.ManagementURL(), Profile: profileName}
}

func newLongLivedTransport(ctx *CommandContext, store *auth.Store, remote *Remote, profileName string) *auth.LongLivedTransport {
	return &auth.LongLivedTransport{
		Store:        store,
		Scope:        longLivedScope(remote, profileName),
		OAuthConfig:  OAuthConfig(remote.ManagementURL()),
		LoginCommand: "baseten grid login",
		Base:         ctx.httpClient().Transport,
	}
}

// usesLongLivedLogin reports whether the session authenticates a command
// registered with [RegisterLongLived] through the long-lived login. An API key
// or workload identity session authenticates as itself.
func usesLongLivedLogin(session *auth.Session) bool {
	return !session.IsEphemeral() && !session.UsesAPIKey()
}

// longLivedTransport returns an HTTP client for the session profile's
// long-lived login.
func (c *CommandContext) longLivedTransport() (*auth.LongLivedTransport, error) {
	session, err := c.authInfo.Session()
	if err != nil {
		return nil, err
	}
	remote, err := c.authInfo.Remote()
	if err != nil {
		return nil, err
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return nil, err
	}
	return newLongLivedTransport(c, store, remote, session.ProfileName()), nil
}

func (c *CommandContext) newLongLivedManagementClient() (*client.ManagementClient, error) {
	session, err := c.authInfo.Session()
	if err != nil {
		return nil, err
	}
	if !usesLongLivedLogin(session) {
		return c.NewProfileManagementClient()
	}
	transport, err := c.longLivedTransport()
	if err != nil {
		return nil, err
	}
	return client.NewManagementClient(client.ManagementClientOptions{
		BaseURL:    transport.Scope.ManagementURL,
		DeferAuth:  true,
		HTTPClient: transport,
	})
}

// loginLongLived signs in with the browser as the long-lived client and saves
// the credential under the session's profile, or under a new current profile
// named for the account when the session has none.
func loginLongLived(ctx *CommandContext) (string, *managementapi.UserInfo, error) {
	session, err := ctx.authInfo.Session()
	if err != nil {
		return "", nil, err
	}
	remote, err := ctx.authInfo.Remote()
	if err != nil {
		return "", nil, err
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return "", nil, err
	}
	flags := &cmd.AuthLoginFlags{NoSwitch: session.ProfileName() != ""}
	flags.Profile = session.ProfileName()
	profileName, cred, user, err := deviceLogin(ctx, store, remote, flags, longLivedOAuthClientID)
	if err != nil {
		return "", nil, err
	}
	if err := store.AddLongLivedProfile(ctx, profileName, remote.RemoteURL(), !flags.NoSwitch); err != nil {
		return "", nil, err
	}
	if err := store.SetLongLivedCredential(ctx, longLivedScope(remote, profileName), cred, ctx.Warn); err != nil {
		return "", nil, err
	}
	ctx.authInfo.Reset()
	return profileName, user, nil
}

func commandGridLogin(ctx *CommandContext, _ *cmd.GridLoginFlags) error {
	session, err := ctx.authInfo.Session()
	if err != nil {
		return err
	}
	if session.IsEphemeral() {
		return cmd.NewErrUsagef("grid login stores a browser login in a profile; unset BASETEN_API_KEY and the workload identity variables first")
	}
	profileName, user, err := loginLongLived(ctx)
	if err != nil {
		return err
	}
	return writeLoginResult(ctx, profileName, user)
}

// ensureLongLivedLogin signs in with the browser when the session needs the
// long-lived login and has none that still works. Off a terminal it does
// nothing, leaving the first request to report the missing login.
func ensureLongLivedLogin(ctx *CommandContext) error {
	session, err := ctx.authInfo.Session()
	if err != nil {
		return err
	}
	if !usesLongLivedLogin(session) || !ctx.IsInteractive() {
		return nil
	}
	transport, err := ctx.longLivedTransport()
	if err != nil {
		return err
	}
	token, err := transport.Store.LongLivedAccessToken(ctx, transport.Scope, transport.OAuthConfig, transport.Base)
	if err != nil && !errors.Is(err, auth.ErrLongLivedLoginExpired) {
		return err
	}
	if token != nil {
		return nil
	}
	ctx.LogLine("Signing in with your browser. To use an API key instead, run `baseten auth login --with-api-key` first.")
	profileName, user, err := loginLongLived(ctx)
	if err != nil {
		return err
	}
	// Reported on stderr: stdout is for the command's own result.
	ctx.Logf("Logged in as %s (%s), profile %s\n", deref(user.Email), deref(user.WorkspaceName), profileName)
	return nil
}

// logoutLongLived revokes the long-lived session stored for profileName, if
// any, and forgets its credential.
func logoutLongLived(ctx *CommandContext, store *auth.Store, profileName, remoteURL string) error {
	remote, err := NewRemote(remoteURL)
	if err != nil {
		return err
	}
	transport := newLongLivedTransport(ctx, store, remote, profileName)
	cred, err := store.GetLongLivedCredential(ctx, transport.Scope)
	if err != nil || cred == nil {
		return err
	}
	if err := revokeLongLivedSession(ctx, transport); err != nil {
		ctx.Warnf("server-side session revocation failed: %v", err)
	}
	return store.ClearLongLivedCredential(ctx, transport.Scope)
}

func revokeLongLivedSession(ctx *CommandContext, transport *auth.LongLivedTransport) error {
	req, err := http.NewRequestWithContext(
		ctx.Context, http.MethodPost, transport.Scope.ManagementURL+"/v1/users/auth/logout", nil,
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
