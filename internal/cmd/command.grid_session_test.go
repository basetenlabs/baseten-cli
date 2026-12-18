package cmd_test

import (
	"testing"

	"github.com/basetenlabs/baseten-cli/internal/cmd"
)

const gridSessionsPath = "/v1/grid/sessions"
const gridSessionPath = gridSessionsPath + "/abc1234"

func gridSessionAPI(t *testing.T) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h := NewCommandHarness(t)
	api := h.MockManagementAPI()
	api.SetRoute("GET", "/v1/teams", 200, gridTwoTeams)
	record := map[string]any{
		"id": "abc1234", "name": "review", "team_id": "team-a", "team_name": "Engineering",
		"status": "RUNNING", "expires_at": sandboxTestTime,
	}
	api.SetRoute("POST", gridSessionsPath, 200, record)
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": []any{record}})
	api.SetRoute("DELETE", gridSessionPath, 200, map[string]string{"id": "abc1234"})
	return h, api
}

func Test_Grid_Session_Create(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "create"), "--yes")
	h.Require.Nil(api.FindCall("POST", gridSessionsPath))
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes", "--team", "Engineering", "--name", "review", "-o", "json"))
	h.Require.JSONEq(`{"team_id":"team-a","name":"review"}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.JSONEq(`{"id":"abc1234","team_id":"team-a","team_name":"Engineering","name":"review","status":"RUNNING","expires_at":"2026-09-30T22:00:00Z"}`, h.Stdout.String())
	h.Require.Nil(api.FindCall("POST", gridSessionPath+"/pair"))
}

func Test_Grid_Session_Create_GeneratedName(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.NoError(h.Execute("grid", "session", "create", "--yes"))
	h.Require.JSONEq(`{}`, api.FindCall("POST", gridSessionsPath).Body)
	h.Require.Equal("review\n", h.Stdout.String())
	h.Require.Nil(api.FindCall("GET", "/v1/teams"))
}

func Test_Grid_Session_List(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.NoError(h.Execute("grid", "session", "list"))
	h.Require.Contains(h.Stdout.String(), "review")
	h.Require.Contains(h.Stdout.String(), "RUNNING")
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": nil})
	h.Require.NoError(h.Execute("grid", "session", "list", "-o", "json"))
	h.Require.JSONEq(`{"items":[]}`, h.Stdout.String())
}

func Test_Grid_Session_List_AmbiguousTeam(t *testing.T) {
	h, api := gridSessionAPI(t)
	sandboxTestAmbiguousTeamRoute(api, "GET", gridSessionsPath, 200, map[string]any{"items": []any{}})
	h.Require.ErrorContains(h.Execute("grid", "session", "list"), "pass --team")
	h.Context = cmd.WithPromptAnswers(h.Context, "2")
	h.Require.NoError(h.Execute("grid", "session", "list"))
	h.Require.Equal([]string{"", "", "team-b"}, sandboxTestTeamIDs(api, "GET", gridSessionsPath))
}

func Test_Grid_Session_Delete(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "review", "--team", "team-a"), "--yes")
	h.Require.Nil(api.FindCall("DELETE", gridSessionPath))
	h.Require.NoError(h.Execute("grid", "session", "delete", "--name", "review", "--team", "Engineering", "--yes", "-o", "json"))
	h.Require.JSONEq(`{"id":"abc1234"}`, h.Stdout.String())
	h.Require.Equal(1, countCalls(api, "DELETE", gridSessionPath))
	for _, call := range sandboxTestCalls(api, "GET", gridSessionsPath) {
		h.Require.Equal("review", call.Query().Get("name"))
		h.Require.Equal("team-a", call.Query().Get("team_id"))
	}
}

func Test_Grid_Session_Delete_RequiresExactMatch(t *testing.T) {
	h, api := gridSessionAPI(t)
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "re", "--yes"), "exact match")
	api.SetRoute("GET", gridSessionsPath, 200, map[string]any{"items": []any{}})
	h.Require.ErrorContains(h.Execute("grid", "session", "delete", "--name", "review", "--yes"), "not found")
	h.Require.Nil(api.FindCall("DELETE", gridSessionPath))
}
