package cmd_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	internalcmd "github.com/basetenlabs/baseten-cli/internal/cmd"
)

func Test_Model_List_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/models", 200, map[string]any{"models": []any{}})

	h.Require.NoError(h.Execute("model", "list"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No models found.")
}

func Test_Model_List_ExplicitProfile(t *testing.T) {
	h := newExplicitProfileHarness(t)
	var gotAuth string
	h.MockManagementAPI().SetRouteFunc("GET", "/v1/models", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[]}`))
	})

	// Not on a terminal, the command fails before calling the API.
	h.Require.Error(h.Execute("model", "list"))
	h.Require.Contains(h.Stderr.String(), "explicit profile selection is required")
	h.Require.Empty(h.MockManagementAPI().Calls())

	// On a terminal, the picked profile's credential is used.
	h.Context = internalcmd.WithPromptAnswers(h.Context, "2")
	h.Require.NoError(h.Execute("model", "list"))
	h.Require.Contains(h.Stderr.String(), "Use which profile?")
	h.Require.Equal("Bearer key-b", gotAuth)
}

func Test_Model_List_Rows(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id":                 "m-1",
				"name":               "alpha",
				"team_name":          "default",
				"deployments_count":  2,
				"created_at":         "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
			map[string]any{
				"id":                 "m-2",
				"name":               "beta",
				"team_name":          "ml",
				"deployments_count":  0,
				"created_at":         "2026-02-03T04:05:06Z",
				"instance_type_name": "A100",
			},
		},
	})

	h.Require.NoError(h.Execute("model", "list"))
	out := h.Stdout.String()
	h.Require.Contains(out, "ID")
	h.Require.Contains(out, "NAME")
	h.Require.Contains(out, "TEAM")
	h.Require.Contains(out, "DEPLOYMENTS")
	h.Require.Contains(out, "CREATED")
	h.Require.Contains(out, "m-1")
	h.Require.Contains(out, "alpha")
	h.Require.Contains(out, "beta")
	h.Require.Contains(out, "2026-01-02T03:04:05Z")
}

func Test_Model_List_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id": "m-1", "name": "alpha", "team_name": "default",
				"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
		},
	})

	h.Require.NoError(h.Execute("model", "list", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"name": "alpha"`)
}

func Test_Model_List_ScopedByTeam(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{
			map[string]any{"id": "team-abc", "name": "ml"},
		},
	})
	m.SetRoute("GET", "/v1/teams/team-abc/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id": "m-1", "name": "alpha", "team_name": "ml",
				"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
		},
	})

	h.Require.NoError(h.Execute("model", "list", "--team", "ml"))
	h.Require.NotNil(m.FindCall("GET", "/v1/teams/team-abc/models"))
	h.Require.Contains(h.Stdout.String(), "alpha")
}

func Test_Model_Describe_ByID(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "name": "alpha", "team_name": "default",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	})

	h.Require.NoError(h.Execute("model", "describe", "--model-id", "m-1"))
	out := h.Stdout.String()
	h.Require.Contains(out, "ID:")
	h.Require.Contains(out, "m-1")
	h.Require.Contains(out, "alpha")
}

func Test_Model_Describe_ByName(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id": "m-1", "name": "alpha", "team_name": "default",
				"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
		},
	})
	m.SetRoute("GET", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "name": "alpha", "team_name": "default",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	})

	h.Require.NoError(h.Execute("model", "describe", "--model-name", "alpha"))
	h.Require.NotNil(m.FindCall("GET", "/v1/models/m-1"))
	// The name filter is applied server-side via the ?name= query param.
	listCall := m.FindCall("GET", "/v1/models")
	h.Require.NotNil(listCall)
	h.Require.Equal("alpha", listCall.Query().Get("name"))
}

func Test_Model_Describe_ByNameAmbiguous(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id": "m-1", "name": "alpha", "team_name": "default",
				"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
			map[string]any{
				"id": "m-2", "name": "alpha", "team_name": "ml",
				"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
		},
	})

	err := h.Execute("model", "describe", "--model-name", "alpha")
	h.Require.ErrorContains(err, "multiple models named")
	h.Require.ErrorContains(err, "--team")
}

func Test_Model_Describe_ByNameWithTeam(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{
			map[string]any{"id": "team-abc", "name": "ml"},
		},
	})
	m.SetRoute("GET", "/v1/teams/team-abc/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id": "m-2", "name": "alpha", "team_name": "ml",
				"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
		},
	})
	m.SetRoute("GET", "/v1/models/m-2", 200, map[string]any{
		"id": "m-2", "name": "alpha", "team_name": "ml",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	})

	h.Require.NoError(h.Execute("model", "describe", "--model-name", "alpha", "--team", "ml"))
	h.Require.NotNil(m.FindCall("GET", "/v1/models/m-2"))
}

func Test_Model_Describe_ByNameNotFound(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/models", 200, map[string]any{"models": []any{}})

	err := h.Execute("model", "describe", "--model-name", "ghost")
	h.Require.ErrorContains(err, `no model named "ghost"`)
}

func Test_Model_Describe_TeamWithID_Rejected(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("model", "describe", "--model-id", "m-1", "--team", "ml")
	h.Require.ErrorContains(err, "--team is only valid with --model-name")
}

func Test_Model_Describe_MissingRef(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("model", "describe")
	h.Require.Error(err)
}

func Test_Model_Delete_Yes_ByID(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "name": "alpha", "team_name": "default",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	})
	m.SetRoute("DELETE", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "deleted": true,
	})

	h.Require.NoError(h.Execute("model", "delete", "--model-id", "m-1", "--yes"))
	h.Require.NotNil(m.FindCall("DELETE", "/v1/models/m-1"))
	h.Require.Contains(h.Stderr.String(), "Deleted model alpha (m-1)")
}

func Test_Model_Delete_Yes_ByName(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id": "m-1", "name": "alpha", "team_name": "default",
				"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
				"instance_type_name": "A10G",
			},
		},
	})
	m.SetRoute("GET", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "name": "alpha", "team_name": "default",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	})
	m.SetRoute("DELETE", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "deleted": true,
	})

	h.Require.NoError(h.Execute("model", "delete", "--model-name", "alpha", "--yes"))
	h.Require.NotNil(m.FindCall("DELETE", "/v1/models/m-1"))
}

func Test_Model_Delete_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "name": "alpha", "team_name": "default",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	})
	m.SetRoute("DELETE", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "deleted": true,
	})

	h.Require.NoError(h.Execute("model", "delete", "--model-id", "m-1", "--yes", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"deleted": true`)
}

func Test_Model_Delete_NoTTY_RequiresYes(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/models/m-1", 200, map[string]any{
		"id": "m-1", "name": "alpha", "team_name": "default",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	})

	err := h.Execute("model", "delete", "--model-id", "m-1")
	h.Require.ErrorContains(err, "stdin is not a terminal")
	h.Require.Nil(m.FindCall("DELETE", "/v1/models/m-1"))
}

func Test_Model_Delete_NotFound(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/models", 200, map[string]any{"models": []any{}})

	err := h.Execute("model", "delete", "--model-name", "ghost", "--yes")
	h.Require.ErrorContains(err, `no model named "ghost"`)
}

func Test_Model_AuditLogs_ByID(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/models/m-1/audit_logs", 200, auditLogsBody())

	h.Require.NoError(h.Execute("model", "audit-logs", "--model-id", "m-1"))
	call := m.FindCall("GET", "/v1/models/m-1/audit_logs")
	h.Require.NotNil(call)
	h.Require.Contains(h.Stdout.String(), "MODEL_DEPLOYED")
}

func Test_Model_AuditLogs_ByName(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/models", 200, map[string]any{
		"models": []any{
			map[string]any{"id": "m-1", "name": "alpha", "created_at": "2026-01-01T00:00:00Z", "deployments_count": 1},
		},
	})
	m.SetRoute("GET", "/v1/models/m-1/audit_logs", 200, auditLogsBody())

	h.Require.NoError(h.Execute("model", "audit-logs", "--model-name", "alpha"))
	h.Require.NotNil(m.FindCall("GET", "/v1/models/m-1/audit_logs"))
}

func modelFixture(id, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "team_name": "default",
		"deployments_count": 1, "created_at": "2026-01-02T03:04:05Z",
		"instance_type_name": "A10G",
	}
}

func Test_Model_Rename_ByID(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", "/v1/models/m-1", 200, modelFixture("m-1", "beta"))

	h.Require.NoError(h.Execute("model", "rename", "--model-id", "m-1", "--new-name", "beta"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Renamed model m-1 to beta")
	h.Require.Contains(h.Stderr.String(), "warning: update model_name in config.yaml")
	body := m.FindCall("PATCH", "/v1/models/m-1").BodyJSON(h.T)
	h.Require.Equal(map[string]any{"name": "beta"}, body)
	h.Require.Nil(m.FindCall("POST", "/v1/models"))
}

func Test_Model_Rename_ByNameWithTeam(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{map[string]any{"id": "team-abc", "name": "ml"}},
	})
	m.SetRoute("GET", "/v1/teams/team-abc/models", 200, map[string]any{
		"models": []any{modelFixture("m-2", "alpha")},
	})
	m.SetRoute("PATCH", "/v1/models/m-2", 200, modelFixture("m-2", "beta"))

	h.Require.NoError(h.Execute("model", "rename", "--model-name", "alpha", "--team", "ml", "--new-name", "beta"))
	h.Require.Equal("alpha", m.FindCall("GET", "/v1/teams/team-abc/models").Query().Get("name"))
	h.Require.Equal("beta", m.FindCall("PATCH", "/v1/models/m-2").BodyJSON(h.T)["name"])
}

func Test_Model_Rename_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("PATCH", "/v1/models/m-1", 200, modelFixture("m-1", "beta"))

	h.Require.NoError(h.Execute("model", "rename", "--model-id", "m-1", "--new-name", "beta", "--output", "json"))
	var out map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &out))
	h.Require.Equal("beta", out["name"])
	h.Require.Contains(h.Stderr.String(), "warning: update model_name in config.yaml")
}

func modelInstanceTypePriceFixture(
	id string, gpuType any, gpuCount int, gpuMemoryMiB any, millicpu, memoryMiB int, price float64,
) map[string]any {
	return map[string]any{
		"instance_type": map[string]any{
			"id":                   id,
			"name":                 id + " - display name",
			"gpu_type":             gpuType,
			"gpu_count":            gpuCount,
			"gpu_memory_limit_mib": gpuMemoryMiB,
			"millicpu_limit":       millicpu,
			"memory_limit_mib":     memoryMiB,
		},
		"price": price,
	}
}

func Test_Model_InstanceTypes_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/instance_type_prices", 200,
		map[string]any{"instance_types": []any{}})

	h.Require.NoError(h.Execute("model", "instance-types"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No instance types found.")
}

func Test_Model_InstanceTypes_Table(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/instance_type_prices", 200, map[string]any{
		"instance_types": []any{
			// GPU memory is the total across GPUs, and 0 for CPU-only types, as
			// the API returns it.
			modelInstanceTypePriceFixture("H100:2", "H100", 2, 163840, 32000, 241664, 0.21666),
			modelInstanceTypePriceFixture("A10G:2x24x96", "A10G", 2, 49152, 24000, 96256, 0.05672),
			modelInstanceTypePriceFixture("1x2", nil, 0, 0, 1000, 2048, 0.00058),
			// Same price as A10G:2x24x96 but sorts after it by name.
			modelInstanceTypePriceFixture("L4:2x24x96", "L4", 2, 49152, 24000, 98304, 0.05672),
		},
	})

	h.Require.NoError(h.Execute("model", "instance-types"))
	out := h.Stdout.String()
	h.Require.Regexp(`ID\s+\$/MIN\s+VCPU\s+RAM\s+GPU\s+VRAM`, out)
	h.Require.Regexp(`H100:2\s+\$0\.21666\s+32\s+236 GiB\s+2x H100\s+160 GiB`, out)
	h.Require.Regexp(`A10G:2x24x96\s+\$0\.05672\s+24\s+94 GiB\s+2x A10G\s+48 GiB`, out)
	h.Require.Regexp(`1x2\s+\$0\.00058\s+1\s+2 GiB\s+-\s+-`, out)
	h.Require.Less(strings.Index(out, "1x2"), strings.Index(out, "A10G:2x24x96"))
	h.Require.Less(strings.Index(out, "A10G:2x24x96"), strings.Index(out, "L4:2x24x96"))
	h.Require.Less(strings.Index(out, "L4:2x24x96"), strings.Index(out, "H100:2"))
}

func Test_Model_InstanceTypes_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/instance_type_prices", 200, map[string]any{
		"instance_types": []any{
			modelInstanceTypePriceFixture("H100", "H100", 1, 81920, 16000, 120832, 0.10833),
			modelInstanceTypePriceFixture("1x2", nil, 0, nil, 1000, 2048, 0.00058),
		},
	})

	h.Require.NoError(h.Execute("model", "instance-types", "--output", "json"))
	var out struct {
		InstanceTypes []struct {
			InstanceType struct {
				ID string `json:"id"`
			} `json:"instance_type"`
		} `json:"instance_types"`
	}
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &out))
	h.Require.Len(out.InstanceTypes, 2)
	h.Require.Equal("1x2", out.InstanceTypes[0].InstanceType.ID)
	h.Require.Equal("H100", out.InstanceTypes[1].InstanceType.ID)
}

// Every API command authenticates through the same transport, so one
// management command stands in for all of them.
func Test_Model_List_AuthenticatesWithWorkloadIdentity(t *testing.T) {
	h := newAuthHarness(t)
	setWorkloadIdentityEnv(t)
	serveTokenExchange(h, false)
	var authHeaders []string
	h.MockManagementAPI().SetRouteFunc("GET", "/v1/models", func(w http.ResponseWriter, r *http.Request) {
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[]}`))
	})

	h.Require.NoError(h.Execute("model", "list"))
	h.Require.Equal([]string{"Bearer wif-access"}, authHeaders)
}
