package auth_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

const longLivedClientID = "baseten-cli-long-lived"

func longLivedScope(remote string) auth.LongLivedCredentialScope {
	return auth.LongLivedCredentialScope{ManagementURL: remote, Profile: profileA}
}

func TestStore_LongLivedCredentialIsolation(t *testing.T) {
	for name, s := range map[string]*auth.Store{"keyring": newKeyringStore(t), "plaintext": newInsecureStore(t)} {
		t.Run(name, func(t *testing.T) {
			keyring.MockInit()
			longLived := auth.OAuthCredential{AccessToken: "long-access", RefreshToken: "long-refresh", ClientID: longLivedClientID}
			own := auth.OAuthCredential{AccessToken: "own-access", RefreshToken: "own-refresh", ClientID: "baseten-cli"}

			got, err := s.GetLongLivedCredential(t.Context(), longLivedScope(remoteURL))
			require.NoError(t, err)
			require.Nil(t, got)

			require.NoError(t, s.AddLongLivedProfile(t.Context(), profileA, remoteURL, true))
			require.NoError(t, s.SetLongLivedCredential(t.Context(), longLivedScope(remoteURL), longLived, nil))
			current, profile, ok, err := s.CurrentProfile()
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, profileA, current)
			require.Equal(t, remoteURL, profile.RemoteURL)
			_, err = s.GetOAuthCredential(t.Context(), profileA)
			require.Error(t, err, "a long-lived login gives the profile no credential of its own")

			// Signing the profile in, and adding it again, leave both credentials in place.
			require.NoError(t, s.SetOAuthProfile(t.Context(), profileA, remoteURL, own, true, nil))
			require.NoError(t, s.AddLongLivedProfile(t.Context(), profileA, remoteURL, false))
			gotOwn, err := s.GetOAuthCredential(t.Context(), profileA)
			require.NoError(t, err)
			require.Equal(t, &own, gotOwn)
			got, err = s.GetLongLivedCredential(t.Context(), longLivedScope(remoteURL))
			require.NoError(t, err)
			require.Equal(t, &longLived, got)

			// Another remote's login is a different credential.
			got, err = s.GetLongLivedCredential(t.Context(), longLivedScope(otherRemote))
			require.NoError(t, err)
			require.Nil(t, got)

			require.NoError(t, s.ClearLongLivedCredential(t.Context(), longLivedScope(remoteURL)))
			got, err = s.GetLongLivedCredential(t.Context(), longLivedScope(remoteURL))
			require.NoError(t, err)
			require.Nil(t, got)
			gotOwn, err = s.GetOAuthCredential(t.Context(), profileA)
			require.NoError(t, err)
			require.Equal(t, &own, gotOwn)
		})
	}
}

func TestStore_AddLongLivedProfile_ReplacesProfileOnRemoteChange(t *testing.T) {
	keyring.MockInit()
	s := newKeyringStore(t)
	require.NoError(t, s.SetOAuthProfile(t.Context(), profileA, otherRemote,
		auth.OAuthCredential{AccessToken: "own-access", RefreshToken: "own-refresh"}, true, nil))

	require.NoError(t, s.AddLongLivedProfile(t.Context(), profileA, remoteURL, false))

	profile, ok := s.GetProfile(profileA)
	require.True(t, ok)
	require.Equal(t, remoteURL, profile.RemoteURL)
	_, err := s.GetOAuthCredential(t.Context(), profileA)
	require.Error(t, err)
}

func TestStore_LongLivedAccessToken_RefreshAndExpiry(t *testing.T) {
	keyring.MockInit()
	s := storeWithConfigDir(t)
	own := auth.OAuthCredential{AccessToken: "own-access", RefreshToken: "own-refresh", Expiry: time.Now().Add(time.Hour), ClientID: "baseten-cli"}
	require.NoError(t, s.SetOAuthProfile(t.Context(), profileA, remoteURL, own, true, nil))
	scope := longLivedScope(remoteURL)

	// No long-lived login stored.
	token, err := s.LongLivedAccessToken(t.Context(), scope, newOAuthConfig("http://unused/token"), nil)
	require.NoError(t, err)
	require.Nil(t, token)

	var gotClientID string
	refuse := false
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		gotClientID = r.Form.Get("client_id")
		if user, _, ok := r.BasicAuth(); ok && gotClientID == "" {
			gotClientID = user
		}
		w.Header().Set("Content-Type", "application/json")
		if refuse {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "long-new-access", "refresh_token": "long-new-refresh", "token_type": "Bearer", "expires_in": 3600,
		})
	}))
	defer tokenSrv.Close()
	cfg := newOAuthConfig(tokenSrv.URL)

	// An expired credential is refreshed as the client that issued it, and the
	// rotated credential is saved without touching the profile's own.
	require.NoError(t, s.SetLongLivedCredential(t.Context(), scope,
		auth.OAuthCredential{RefreshToken: "long-refresh", ClientID: longLivedClientID}, nil))
	token, err = s.LongLivedAccessToken(t.Context(), scope, cfg, nil)
	require.NoError(t, err)
	require.Equal(t, "long-new-access", token.Token)
	require.Equal(t, longLivedClientID, gotClientID)
	saved, err := s.GetLongLivedCredential(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, "long-new-refresh", saved.RefreshToken)
	require.Equal(t, longLivedClientID, saved.ClientID)
	gotOwn, err := s.GetOAuthCredential(t.Context(), profileA)
	require.NoError(t, err)
	require.Equal(t, "own-access", gotOwn.AccessToken)
	ownToken, err := (&auth.Transport{Session: mustResolve(t, profileA), OAuthConfig: cfg}).AccessToken(t.Context())
	require.NoError(t, err)
	require.Equal(t, "own-access", ownToken.Token)

	// The transport sends the same token.
	var gotAuthorization string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthorization = r.Header.Get("Authorization")
	}))
	defer apiSrv.Close()
	resp, err := (&auth.LongLivedTransport{Store: s, Scope: scope, OAuthConfig: cfg}).Do(mustRequest(t, apiSrv.URL))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, "Bearer long-new-access", gotAuthorization)

	// A refused refresh reports the login as expired.
	refuse = true
	require.NoError(t, s.SetLongLivedCredential(t.Context(), scope,
		auth.OAuthCredential{RefreshToken: "revoked", ClientID: longLivedClientID}, nil))
	_, err = s.LongLivedAccessToken(t.Context(), scope, cfg, nil)
	require.ErrorIs(t, err, auth.ErrLongLivedLoginExpired)
}

func TestTransport_ProfileWithOnlyALongLivedLoginNeedsAFullLogin(t *testing.T) {
	keyring.MockInit()
	s := storeWithConfigDir(t)
	require.NoError(t, s.AddLongLivedProfile(t.Context(), profileA, remoteURL, true))
	require.NoError(t, s.SetLongLivedCredential(t.Context(), longLivedScope(remoteURL),
		auth.OAuthCredential{AccessToken: "long-access", RefreshToken: "long-refresh", Expiry: time.Now().Add(time.Hour), ClientID: longLivedClientID}, nil))

	tr := &auth.Transport{Session: mustResolve(t, profileA), OAuthConfig: newOAuthConfig("http://unused/token")}
	_, err := tr.AccessToken(t.Context())
	require.ErrorContains(t, err, "this command requires a full login")
	require.ErrorContains(t, err, "baseten auth login")
}
