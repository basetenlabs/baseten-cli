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

// longLivedOAuthClientID is the OAuth client whose sessions outlast the
// default client's.
const longLivedOAuthClientID = "baseten-cli-long-lived"

func longLivedScope(remote *Remote, profileName string) auth.LongLivedCredentialScope {
	return auth.LongLivedCredentialScope{ManagementURL: remote.ManagementURL(), Profile: profileName}
}

// loginLongLived signs in with the browser as the long-lived client and saves
// the credential apart from the profile's own, leaving the caller to report it.
func loginLongLived(ctx *CommandContext, store *auth.Store, remote *Remote, flags *cmd.AuthLoginFlags) (string, *managementapi.UserInfo, error) {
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
	return profileName, user, nil
}

// longLivedTransport returns an HTTP client for the session profile's
// long-lived login, or nil when the session has no profile to hold one.
func (c *CommandContext) longLivedTransport() (*auth.LongLivedTransport, error) {
	session, err := c.authInfo.Session()
	if err != nil {
		return nil, err
	}
	if session.ProfileName() == "" || session.IsEphemeral() {
		return nil, nil
	}
	remote, err := c.authInfo.Remote()
	if err != nil {
		return nil, err
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return nil, err
	}
	return &auth.LongLivedTransport{
		Store:       store,
		Scope:       longLivedScope(remote, session.ProfileName()),
		OAuthConfig: OAuthConfig(remote.ManagementURL()),
		Base:        c.httpClient().Transport,
	}, nil
}

// hasProfileCredential reports whether the session profile has a credential of
// its own, as opposed to only a long-lived login.
func (c *CommandContext) hasProfileCredential() (bool, error) {
	session, err := c.authInfo.Session()
	if err != nil {
		return false, err
	}
	if session.UsesAPIKey() {
		return true, nil
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return false, err
	}
	_, err = store.GetOAuthCredential(c, session.ProfileName())
	if ctxErr := c.Err(); ctxErr != nil {
		return false, ctxErr
	}
	return err == nil, nil
}

// NewGridManagementClient creates a management API client for the Grid
// commands the long-lived login covers. It uses that login when the session
// profile has a valid one and the profile's own credential otherwise.
func (c *CommandContext) NewGridManagementClient() (*client.ManagementClient, error) {
	transport, err := c.longLivedTransport()
	if err != nil {
		return nil, err
	}
	if transport == nil {
		return c.NewManagementClient()
	}
	token, err := transport.Store.LongLivedAccessToken(c, transport.Scope, transport.OAuthConfig, transport.Base)
	switch {
	case errors.Is(err, auth.ErrLongLivedLoginExpired):
		fallback, fallbackErr := c.hasProfileCredential()
		if fallbackErr != nil {
			return nil, fallbackErr
		}
		if !fallback {
			return nil, fmt.Errorf("%w (run `baseten grid setup` to re-authenticate)", err)
		}
		return c.NewManagementClient()
	case err != nil:
		return nil, err
	case token == nil:
		return c.NewManagementClient()
	}
	return client.NewManagementClient(client.ManagementClientOptions{
		BaseURL:    transport.Scope.ManagementURL,
		DeferAuth:  true,
		HTTPClient: transport,
	})
}

// gridSignedIn reports whether the session profile can authenticate a Grid
// command now, with its long-lived login or its own OAuth credential.
func gridSignedIn(ctx *CommandContext) (bool, error) {
	longLived, err := ctx.longLivedTransport()
	if err != nil {
		return false, err
	}
	if longLived != nil {
		token, err := longLived.Store.LongLivedAccessToken(ctx, longLived.Scope, longLived.OAuthConfig, longLived.Base)
		if err != nil && !errors.Is(err, auth.ErrLongLivedLoginExpired) {
			return false, err
		}
		if token != nil {
			return true, nil
		}
	}
	transport, _, err := ctx.AuthTransport()
	if err != nil {
		return false, err
	}
	_, err = transport.AccessToken(ctx)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return false, ctxErr
	}
	return err == nil, nil
}

// logoutLongLived revokes the long-lived session stored for profileName, if
// any, and forgets its credential.
func logoutLongLived(ctx *CommandContext, store *auth.Store, profileName, remoteURL string) error {
	remote, err := NewRemote(remoteURL)
	if err != nil {
		return err
	}
	scope := longLivedScope(remote, profileName)
	cred, err := store.GetLongLivedCredential(ctx, scope)
	if err != nil || cred == nil {
		return err
	}
	transport := &auth.LongLivedTransport{
		Store:       store,
		Scope:       scope,
		OAuthConfig: OAuthConfig(remote.ManagementURL()),
		Base:        ctx.httpClient().Transport,
	}
	if err := revokeLongLivedSession(ctx, transport); err != nil {
		ctx.Warnf("server-side session revocation failed: %v", err)
	}
	return store.ClearLongLivedCredential(ctx, scope)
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
