package cmd_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func orgGitHubActionsProviderFixture() map[string]any {
	return map[string]any{
		"id":   "idp1",
		"name": "GitHub Actions",
		"predefined": map[string]any{
			"kind":       "GITHUB_ACTIONS",
			"issuer_url": "https://token.actions.githubusercontent.com",
		},
		"created_by": "u1",
		"created_at": "2026-11-01T00:00:00Z",
		"updated_at": "2026-11-01T00:00:00Z",
	}
}

func orgEKSProviderFixture() map[string]any {
	return map[string]any{
		"id":   "idp2",
		"name": "prod-eks",
		"predefined": map[string]any{
			"kind":       "AWS_EKS",
			"issuer_url": "https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE",
		},
		"created_by": "u1",
		"created_at": "2026-11-01T00:00:00Z",
		"updated_at": "2026-11-01T00:00:00Z",
	}
}

// orgIdentityProviderRoutes serves a GitHub Actions and an Amazon EKS provider.
func orgIdentityProviderRoutes(h *CommandHarness) {
	m := h.MockManagementAPI()
	orgSetFilteredListRoute(m, "/v1/access/identity_providers", orgGitHubActionsProviderFixture(), orgEKSProviderFixture())
	m.SetRoute("GET", "/v1/access/identity_providers/idp1", 200, orgGitHubActionsProviderFixture())
	m.SetRoute("GET", "/v1/access/identity_providers/idp2", 200, orgEKSProviderFixture())
}

func Test_Org_IdentityProvider_ListPredefined(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/access/predefined_identity_providers", 200, map[string]any{
		"items": []any{
			map[string]any{"kind": "GITHUB_ACTIONS", "name": "GitHub Actions", "issuer_url": "https://token.actions.githubusercontent.com"},
			map[string]any{"kind": "AWS_EKS", "name": "Amazon EKS", "issuer_url_example": "https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE"},
		},
	})

	h.Require.NoError(h.Execute("org", "identity-provider", "list-predefined"))
	out := h.Stdout.String()
	h.Require.Contains(out, "KIND")
	h.Require.Contains(out, "github-actions")
	h.Require.Contains(out, "https://token.actions.githubusercontent.com")
	h.Require.Contains(out, "aws-eks")
	h.Require.Contains(out, "yours, such as https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE")
}

func Test_Org_IdentityProvider_Create(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/access/identity_providers", 200, orgGitHubActionsProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "create", "--kind", "github-actions"))
	h.Require.Equal(map[string]any{"predefined": map[string]any{"kind": "GITHUB_ACTIONS"}},
		m.FindCall("POST", "/v1/access/identity_providers").BodyJSON(t))
	h.Require.Equal("idp1\n", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Created identity provider GitHub Actions")
}

func Test_Org_IdentityProvider_Create_WithIssuer(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/access/identity_providers", 200, orgEKSProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "create", "--kind", "aws-eks", "--name", "prod-eks",
		"--issuer-url", "https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE", "--description", "EKS"))
	h.Require.Equal(map[string]any{
		"name":        "prod-eks",
		"description": "EKS",
		"predefined": map[string]any{
			"kind":       "AWS_EKS",
			"issuer_url": "https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE",
		},
	}, m.FindCall("POST", "/v1/access/identity_providers").BodyJSON(t))
}

func Test_Org_IdentityProvider_Create_GKEAndGitLab(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want map[string]any
	}{
		{"gke", []string{"--kind", "gcp-gke", "--issuer-url",
			"https://container.googleapis.com/v1/projects/my-project/locations/us-central1/clusters/my-cluster"},
			map[string]any{"kind": "GCP_GKE",
				"issuer_url": "https://container.googleapis.com/v1/projects/my-project/locations/us-central1/clusters/my-cluster"}},
		{"gitlab", []string{"--kind", "gitlab"}, map[string]any{"kind": "GITLAB"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewCommandHarness(t)
			m := h.MockManagementAPI()
			m.SetRoute("POST", "/v1/access/identity_providers", 200, orgEKSProviderFixture())

			h.Require.NoError(h.Execute(append([]string{"org", "identity-provider", "create"}, tc.args...)...))
			h.Require.Equal(map[string]any{"predefined": tc.want},
				m.FindCall("POST", "/v1/access/identity_providers").BodyJSON(t))
		})
	}
}

func Test_Org_IdentityProvider_Create_FlagValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no kind", nil, "kind"},
		{"unknown kind", []string{"--kind", "okta"}, "okta"},
		{"custom without name", []string{"--kind", "custom", "--issuer-url", "https://sso.example.com"}, "--kind custom requires --name"},
		{"custom without issuer", []string{"--kind", "custom", "--name", "sso"}, "--kind custom requires --issuer-url"},
		{"keys for predefined", []string{"--kind", "gcp", "--jwks-url", "https://example.com/keys"}, "only for --kind custom"},
		{"two key sources", []string{"--kind", "custom", "--name", "sso", "--issuer-url", "https://sso.example.com",
			"--jwks-discovery", "--jwks-url", "https://example.com/keys"}, "pass only one of"},
		{"unreadable key file", []string{"--kind", "custom", "--name", "sso", "--issuer-url", "https://sso.example.com",
			"--jwks-file", filepath.Join(t.TempDir(), "missing.json")}, "reading --jwks-file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewCommandHarness(t)
			h.MockManagementAPI().SetHandlerFallback(func(_ http.ResponseWriter, _ *http.Request) {
				t.Fatalf("server should not be hit on usage error")
			})
			err := h.Execute(append([]string{"org", "identity-provider", "create"}, tc.args...)...)
			h.Require.ErrorContains(err, tc.want)
			h.Require.Equal(2, h.ExitCode)
		})
	}
}

func Test_Org_IdentityProvider_List(t *testing.T) {
	h := NewCommandHarness(t)
	orgIdentityProviderRoutes(h)

	h.Require.NoError(h.Execute("org", "identity-provider", "list", "--kind", "aws-eks"))
	out := h.Stdout.String()
	h.Require.Contains(out, "KIND")
	h.Require.NotContains(out, "github-actions")
	h.Require.Contains(out, "https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE")
	h.Require.Equal("AWS_EKS", h.MockManagementAPI().FindCall("GET", "/v1/access/identity_providers").Query().Get("predefined_kind"))
}

func Test_Org_IdentityProvider_List_JQ(t *testing.T) {
	h := NewCommandHarness(t)
	orgIdentityProviderRoutes(h)

	h.Require.NoError(h.Execute("org", "identity-provider", "list", "--jq", ".items[].name"))
	h.Require.Equal("\"GitHub Actions\"\n\"prod-eks\"\n", h.Stdout.String())
}

func Test_Org_IdentityProvider_Describe_ByKind(t *testing.T) {
	h := NewCommandHarness(t)
	orgIdentityProviderRoutes(h)

	h.Require.NoError(h.Execute("org", "identity-provider", "describe", "--name", "github-actions"))
	out := h.Stdout.String()
	h.Require.Contains(out, "ID:               idp1")
	h.Require.Contains(out, "Kind:             github-actions")
	h.Require.Contains(out, "Issuer URL:       https://token.actions.githubusercontent.com")
}

func Test_Org_IdentityProvider_Update(t *testing.T) {
	h := NewCommandHarness(t)
	orgIdentityProviderRoutes(h)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", "/v1/access/identity_providers/idp2", 200, orgEKSProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "update", "--name", "prod-eks", "--new-name", "eks"))
	h.Require.Equal(map[string]any{"name": "eks"}, m.FindCall("PATCH", "/v1/access/identity_providers/idp2").BodyJSON(t))
}

func Test_Org_IdentityProvider_Update_ClearDescription(t *testing.T) {
	h := NewCommandHarness(t)
	orgIdentityProviderRoutes(h)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", "/v1/access/identity_providers/idp2", 200, orgEKSProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "update", "--name", "prod-eks", "--description", ""))
	h.Require.Equal(map[string]any{"description": ""}, m.FindCall("PATCH", "/v1/access/identity_providers/idp2").BodyJSON(t))
}

func Test_Org_IdentityProvider_Describe_ByKind_MultipleMatches(t *testing.T) {
	h := NewCommandHarness(t)
	other := orgEKSProviderFixture()
	other["id"] = "idp3"
	other["name"] = "staging-eks"
	orgSetFilteredListRoute(h.MockManagementAPI(), "/v1/access/identity_providers", orgEKSProviderFixture(), other)

	err := h.Execute("org", "identity-provider", "describe", "--name", "aws-eks")
	h.Require.ErrorContains(err, `multiple identity providers of kind "aws-eks"`)
}

func Test_Org_IdentityProvider_Delete_ByID(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("DELETE", "/v1/access/identity_providers/idp2", 200, map[string]any{"id": "idp2", "deleted": true})

	h.Require.NoError(h.Execute("org", "identity-provider", "delete", "--id", "idp2"))
	h.Require.Contains(h.Stderr.String(), "Deleted identity provider idp2")
}

func orgCustomProviderFixture() map[string]any {
	return map[string]any{
		"id":   "idp4",
		"name": "keycloak",
		"custom": map[string]any{
			"issuer_url": "https://sso.example.com/realms/ci",
			"jwks":       map[string]any{"type": "DISCOVERY"},
		},
		"created_by": "u1",
		"created_at": "2026-11-01T00:00:00Z",
		"updated_at": "2026-11-01T00:00:00Z",
	}
}

func Test_Org_IdentityProvider_List_Custom(t *testing.T) {
	h := NewCommandHarness(t)
	orgSetFilteredListRoute(h.MockManagementAPI(), "/v1/access/identity_providers", orgGitHubActionsProviderFixture(), orgCustomProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "list"))
	out := h.Stdout.String()
	h.Require.Contains(out, "github-actions")
	h.Require.Regexp(`idp4\s+keycloak\s+custom\s+https://sso.example.com/realms/ci`, out)
}

func Test_Org_IdentityProvider_Describe_Custom(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/access/identity_providers/idp4", 200, orgCustomProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "describe", "--id", "idp4"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Kind:             custom")
	h.Require.Contains(out, "Issuer URL:       https://sso.example.com/realms/ci")
	h.Require.Contains(out, "Signing keys:     discovered from the issuer")
}

func Test_Org_IdentityProvider_Create_Custom_DefaultsToDiscovery(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/access/identity_providers", 200, orgCustomProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "create", "--kind", "custom", "--name", "keycloak",
		"--issuer-url", "https://sso.example.com/realms/ci"))
	h.Require.Equal(map[string]any{
		"name": "keycloak",
		"custom": map[string]any{
			"issuer_url": "https://sso.example.com/realms/ci",
			"jwks":       map[string]any{"type": "DISCOVERY"},
		},
	}, m.FindCall("POST", "/v1/access/identity_providers").BodyJSON(t))
	h.Require.Equal("idp4\n", h.Stdout.String())
}

func Test_Org_IdentityProvider_Create_Custom_InlineKeys(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/access/identity_providers", 200, orgCustomProviderFixture())
	path := filepath.Join(t.TempDir(), "jwks.json")
	h.Require.NoError(os.WriteFile(path, []byte(`{"keys":[{"kty":"EC","kid":"k1","crv":"P-256","x":"AA","y":"BB"}]}`), 0o600))

	h.Require.NoError(h.Execute("org", "identity-provider", "create", "--kind", "custom", "--name", "keycloak",
		"--issuer-url", "https://sso.example.com/realms/ci", "--jwks-file", path))
	h.Require.Equal(map[string]any{
		"type": "INLINE",
		"keys": []any{map[string]any{"kty": "EC", "kid": "k1", "crv": "P-256", "x": "AA", "y": "BB"}},
	}, m.FindCall("POST", "/v1/access/identity_providers").BodyJSON(t)["custom"].(map[string]any)["jwks"])
}

func Test_Org_IdentityProvider_Create_Custom_RejectsNonJWKSetFile(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetHandlerFallback(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatalf("server should not be hit on usage error")
	})
	path := filepath.Join(t.TempDir(), "key.json")
	h.Require.NoError(os.WriteFile(path, []byte(`{"kty":"EC","kid":"k1"}`), 0o600))

	err := h.Execute("org", "identity-provider", "create", "--kind", "custom", "--name", "keycloak",
		"--issuer-url", "https://sso.example.com/realms/ci", "--jwks-file", path)
	h.Require.ErrorContains(err, "must hold a JWK Set")
}

func Test_Org_IdentityProvider_Create_Custom_RejectsPrivateKey(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetHandlerFallback(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatalf("a private key should never be sent")
	})
	path := filepath.Join(t.TempDir(), "jwks.json")
	h.Require.NoError(os.WriteFile(path, []byte(`{"keys":[`+
		`{"kty":"EC","kid":"k1","crv":"P-256","x":"x","y":"y"},`+
		`{"kty":"EC","kid":"k2","crv":"P-256","x":"x","y":"y","d":"secret"}]}`), 0o600))

	err := h.Execute("org", "identity-provider", "create", "--kind", "custom", "--name", "keycloak",
		"--issuer-url", "https://sso.example.com/realms/ci", "--jwks-file", path)
	h.Require.ErrorContains(err, "key 1 in --jwks-file is a private key")
	h.Require.Equal(2, h.ExitCode)
}

func Test_Org_IdentityProvider_List_KindCustom(t *testing.T) {
	h := NewCommandHarness(t)
	orgSetFilteredListRoute(h.MockManagementAPI(), "/v1/access/identity_providers", orgCustomProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "list", "--kind", "custom"))
	query := h.MockManagementAPI().FindCall("GET", "/v1/access/identity_providers").Query()
	h.Require.Equal("CUSTOM", query.Get("type"))
	h.Require.Empty(query.Get("predefined_kind"))
}

func Test_Org_IdentityProvider_Describe_Custom_ExplicitURL(t *testing.T) {
	h := NewCommandHarness(t)
	p := orgCustomProviderFixture()
	p["custom"].(map[string]any)["jwks"] = map[string]any{"type": "EXPLICIT_URL", "url": "https://sso.example.com/certs"}
	h.MockManagementAPI().SetRoute("GET", "/v1/access/identity_providers/idp4", 200, p)

	h.Require.NoError(h.Execute("org", "identity-provider", "describe", "--id", "idp4"))
	h.Require.Contains(h.Stdout.String(), "Signing keys:     https://sso.example.com/certs")
}

func Test_Org_IdentityProvider_Update_CustomKeys(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", "/v1/access/identity_providers/idp4", 200, orgCustomProviderFixture())

	h.Require.NoError(h.Execute("org", "identity-provider", "update", "--id", "idp4", "--jwks-url", "https://sso.example.com/certs"))
	h.Require.Equal(map[string]any{
		"custom": map[string]any{"jwks": map[string]any{"type": "EXPLICIT_URL", "url": "https://sso.example.com/certs"}},
	}, m.FindCall("PATCH", "/v1/access/identity_providers/idp4").BodyJSON(t))
}

func Test_Org_IdentityProvider_Verify_Valid(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/access/identity_providers/verify", 200, map[string]any{"valid": true})

	h.Require.NoError(h.Execute("org", "identity-provider", "verify", "--kind", "custom",
		"--issuer-url", "https://sso.example.com/realms/ci"))
	h.Require.Equal(map[string]any{
		"custom": map[string]any{
			"issuer_url": "https://sso.example.com/realms/ci",
			"jwks":       map[string]any{"type": "DISCOVERY"},
		},
	}, m.FindCall("POST", "/v1/access/identity_providers/verify").BodyJSON(t))
	h.Require.Empty(h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Identity provider is valid")
}

func Test_Org_IdentityProvider_Verify_Invalid(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/access/identity_providers/verify", 200,
		map[string]any{"valid": false, "error": "issuer_url doesn't match the Amazon EKS format"})

	err := h.Execute("org", "identity-provider", "verify", "--kind", "aws-eks", "--issuer-url", "https://example.com")
	h.Require.ErrorContains(err, "Identity provider isn't valid: issuer_url doesn't match the Amazon EKS format")
	h.Require.Equal(map[string]any{"predefined": map[string]any{"kind": "AWS_EKS", "issuer_url": "https://example.com"}},
		m.FindCall("POST", "/v1/access/identity_providers/verify").BodyJSON(t))
}

func Test_Org_IdentityProvider_Verify_Invalid_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("POST", "/v1/access/identity_providers/verify", 200,
		map[string]any{"valid": false, "error": "no keys"})

	err := h.Execute("org", "identity-provider", "verify", "--kind", "custom", "--issuer-url", "https://sso.example.com",
		"--jq", ".error")
	h.Require.Error(err)
	h.Require.Equal("\"no keys\"\n", h.Stdout.String())
}
