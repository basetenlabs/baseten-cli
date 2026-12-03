package cmd_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func teamFixture(id, name string, isDefault bool) map[string]any {
	return map[string]any{
		"id":         id,
		"name":       name,
		"default":    isDefault,
		"created_at": "2026-01-02T03:04:05Z",
	}
}

func Test_Org_Team_List_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []any{}})

	h.Require.NoError(h.Execute("org", "team", "list"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No teams found.")
}

func Test_Org_Team_List_Rows(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{teamFixture("t1", "Engineering", true)},
	})

	h.Require.NoError(h.Execute("org", "team", "list"))
	out := h.Stdout.String()
	h.Require.Contains(out, "ID")
	h.Require.Contains(out, "NAME")
	h.Require.Contains(out, "DEFAULT")
	h.Require.Contains(out, "CREATED")
	h.Require.Contains(out, "t1")
	h.Require.Contains(out, "Engineering")
	h.Require.Contains(out, "yes")
}

func Test_Org_Team_List_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{teamFixture("t1", "Engineering", true)},
	})

	h.Require.NoError(h.Execute("org", "team", "list", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"id": "t1"`)
}

func Test_Org_Team_Describe_ByID(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{teamFixture("t1", "Engineering", true)},
	})

	h.Require.NoError(h.Execute("org", "team", "describe", "--team", "t1"))
	out := h.Stdout.String()
	h.Require.Contains(out, "ID:")
	h.Require.Contains(out, "t1")
	h.Require.Contains(out, "Engineering")
	h.Require.Contains(out, "Default:")
	h.Require.NotContains(out, "Icon:")
}

func Test_Org_Team_Describe_ByName(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{teamFixture("t1", "Engineering", true)},
	})

	h.Require.NoError(h.Execute("org", "team", "describe", "--team", "Engineering"))
	out := h.Stdout.String()
	h.Require.Contains(out, "t1")
	h.Require.Contains(out, "Engineering")
	h.Require.NotNil(m.FindCall("GET", "/v1/teams"))
}

// Releases before --team took --team-id and --team-name on describe.
func Test_Org_Team_Describe_DeprecatedTeamFlags(t *testing.T) {
	for _, flag := range []string{"--team-id", "--team-name"} {
		t.Run(flag, func(t *testing.T) {
			h := NewCommandHarness(t)
			h.MockManagementAPI().SetRoute("GET", "/v1/teams", 200, map[string]any{
				"teams": []any{teamFixture("t1", "Engineering", true)},
			})
			value := map[string]string{"--team-id": "t1", "--team-name": "Engineering"}[flag]

			h.Require.NoError(h.Execute("org", "team", "describe", flag, value, "--output", "json"))
			h.Require.Contains(h.Stdout.String(), `"id": "t1"`)
		})
	}
}

func Test_Org_Team_Describe_TeamAndTeamIDRejected(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	h.Require.Error(h.Execute("org", "team", "describe", "--team", "t1", "--team-id", "t1"))
	h.Require.Empty(m.Calls())
}

func Test_Org_Team_Describe_ShowsIcon(t *testing.T) {
	h := NewCommandHarness(t)
	team := teamFixture("t1", "research", false)
	team["icon"] = "🔬"
	h.MockManagementAPI().SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []any{team}})

	h.Require.NoError(h.Execute("org", "team", "describe", "--team", "research"))
	h.Require.Contains(h.Stdout.String(), "Icon:     🔬")
}

func Test_Org_Team_Describe_ByName_NotFound(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []any{}})

	err := h.Execute("org", "team", "describe", "--team", "ghost")
	h.Require.ErrorContains(err, `no team matched "ghost"`)
}

func Test_Org_Team_Describe_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []any{teamFixture("t1", "Engineering", true)}})

	h.Require.NoError(h.Execute("org", "team", "describe", "--team", "t1", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"id": "t1"`)
}

// teamUserFixture is a TeamUser as the management API returns it. An
// organization admin with no team role of their own has a null
// direct_team_role and an effective_team_role of ADMIN.
func teamUserFixture(userID, email, directRole, effectiveRole string) map[string]any {
	var direct any
	if directRole != "" {
		direct = directRole
	}
	return map[string]any{
		"team_id":             "t1",
		"team_name":           "research",
		"user_id":             userID,
		"user_email":          email,
		"user_name":           email,
		"direct_team_role":    direct,
		"effective_team_role": effectiveRole,
	}
}

func teamsRoute(m *MockManagementAPI) {
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{"teams": []any{teamFixture("t1", "research", false)}})
}

func userByEmailRoute(m *MockManagementAPI) {
	m.SetRoute("GET", "/v1/users", 200, map[string]any{
		"items":      []any{userFixture("u1", "ada@acme.io", "Ada Lovelace")},
		"pagination": map[string]any{"has_more": false},
	})
}

func Test_Org_Team_Create(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/teams", 200, teamFixture("t1", "research", false))

	h.Require.NoError(h.Execute("org", "team", "create", "--name", "research", "--icon", "🔬"))
	h.Require.Equal(map[string]any{"name": "research", "icon": "🔬"}, m.FindCall("POST", "/v1/teams").BodyJSON(t))
	h.Require.Equal("t1\n", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Created team research")
}

// An empty --icon clears the icon with an explicit null; an omitted icon is left unchanged.
func Test_Org_Team_Update_ByNameRenamesAndClearsIcon(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	m.SetRoute("PATCH", "/v1/teams/t1", 200, teamFixture("t1", "applied-research", false))

	h.Require.NoError(h.Execute("org", "team", "update", "--team", "research",
		"--new-name", "applied-research", "--icon", ""))
	h.Require.Equal(`{"icon":null,"name":"applied-research"}`, strings.TrimSpace(m.FindCall("PATCH", "/v1/teams/t1").Body))
	h.Require.Contains(h.Stderr.String(), "Updated team applied-research")
}

func Test_Org_Team_Update_NothingToUpdate(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	h.Require.ErrorContains(h.Execute("org", "team", "update", "--team", "t1"), "nothing to update")
	h.Require.Empty(m.Calls())
}

func Test_Org_Team_Delete_Yes(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	m.SetRoute("DELETE", "/v1/teams/t1", 200, map[string]any{"id": "t1", "name": "research"})

	h.Require.NoError(h.Execute("org", "team", "delete", "--team", "t1", "--yes"))
	h.Require.NotNil(m.FindCall("DELETE", "/v1/teams/t1"))
	h.Require.Contains(h.Stderr.String(), "Deleted team research (t1)")
}

func Test_Org_Team_Delete_RequiresYesWithoutTerminal(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)

	h.Require.ErrorContains(h.Execute("org", "team", "delete", "--team", "t1"), "pass --yes")
	h.Require.Nil(m.FindCall("DELETE", "/v1/teams/t1"))
}

func Test_Org_Team_Delete_EmptyTeamRejected(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("org", "team", "delete", "--team", "", "--yes")
	h.Require.ErrorContains(err, "--team must not be empty")
	h.Require.Empty(m.Calls())
}

func Test_Org_Team_User_List_PaginatesAndFiltersDirect(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	m.SetRouteFunc("GET", "/v1/teams/t1/users", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":      []any{teamUserFixture("u1", "ada@acme.io", "TEAM_MEMBER", "TEAM_MEMBER")},
				"pagination": map[string]any{"has_more": true, "cursor": "page2"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":      []any{teamUserFixture("u2", "grace@acme.io", "", "ADMIN")},
			"pagination": map[string]any{"has_more": false},
		})
	})

	h.Require.NoError(h.Execute("org", "team", "user", "list", "--team", "t1", "--direct-only"))
	out := h.Stdout.String()
	h.Require.Contains(out, "DIRECT TEAM ROLE")
	h.Require.Contains(out, "EFFECTIVE TEAM ROLE")
	h.Require.Contains(out, "team-member")
	h.Require.Contains(out, "grace@acme.io")
	h.Require.Contains(out, "admin")
	h.Require.Equal("true", m.FindCall("GET", "/v1/teams/t1/users").Query().Get("direct_only"))
}

func Test_Org_Team_User_List_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	m.SetRoute("GET", "/v1/teams/t1/users", 200, map[string]any{
		"items":      []any{},
		"pagination": map[string]any{"has_more": false},
	})

	h.Require.NoError(h.Execute("org", "team", "user", "list", "--team", "t1", "--output", "json"))
	h.Require.JSONEq(`{"items":[]}`, h.Stdout.String())
}

func Test_Org_Team_User_Describe(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	m.SetRoute("GET", "/v1/teams/t1/users/u2", 200, teamUserFixture("u2", "grace@acme.io", "", "ADMIN"))

	h.Require.NoError(h.Execute("org", "team", "user", "describe", "--team", "t1", "--user-id", "u2"))
	out := h.Stdout.String()
	h.Require.Contains(out, "grace@acme.io")
	h.Require.Contains(out, "Direct Team Role:     -")
	h.Require.Contains(out, "Effective Team Role:  admin")
}

func Test_Org_Team_User_Add_ByNameAndEmail(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	userByEmailRoute(m)
	m.SetRoute("POST", "/v1/teams/t1/users", 200, teamUserFixture("u1", "ada@acme.io", "TEAM_ADMIN", "TEAM_ADMIN"))

	h.Require.NoError(h.Execute("org", "team", "user", "add", "--team", "research",
		"--user-email", "ada@acme.io", "--team-role", "team-admin"))
	h.Require.Equal("ada@acme.io", m.FindCall("GET", "/v1/users").Query().Get("email"))
	h.Require.Equal(map[string]any{"user_id": "u1", "team_role": "TEAM_ADMIN"},
		m.FindCall("POST", "/v1/teams/t1/users").BodyJSON(t))
	h.Require.Contains(h.Stderr.String(), "Added ada@acme.io to team research as team-admin")
}

func Test_Org_Team_User_Update(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	m.SetRoute("PATCH", "/v1/teams/t1/users/u1", 200, teamUserFixture("u1", "ada@acme.io", "TEAM_VIEWER", "TEAM_VIEWER"))

	h.Require.NoError(h.Execute("org", "team", "user", "update", "--team", "t1",
		"--user-id", "u1", "--team-role", "team-viewer"))
	h.Require.Equal(map[string]any{"team_role": "TEAM_VIEWER"},
		m.FindCall("PATCH", "/v1/teams/t1/users/u1").BodyJSON(t))
	h.Require.Contains(h.Stderr.String(), "Set ada@acme.io's team role in team research to team-viewer")
}

func Test_Org_Team_User_Remove(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	teamsRoute(m)
	m.SetRoute("DELETE", "/v1/teams/t1/users/u1", 200, map[string]any{
		"team_id": "t1", "team_name": "research", "user_id": "u1",
		"user_email": "ada@acme.io", "user_name": "Ada Lovelace",
	})

	h.Require.NoError(h.Execute("org", "team", "user", "remove", "--team", "t1", "--user-id", "u1"))
	h.Require.NotNil(m.FindCall("DELETE", "/v1/teams/t1/users/u1"))
	h.Require.Contains(h.Stderr.String(), "Removed ada@acme.io from team research")
}

func Test_Org_Team_User_Remove_EmptyUserIDRejected(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("org", "team", "user", "remove", "--team", "t1", "--user-id", "")
	h.Require.ErrorContains(err, "--user-id or --user-email must not be empty")
	h.Require.Empty(m.Calls())
}
