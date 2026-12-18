package cmd_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/creack/pty"
)

// telemetryExportFixture matches the API's TelemetryExportConfigV1 response: metrics_temporality is set for metrics
// exports only, and the auth header value is never returned.
func telemetryExportFixture(id, exportType string) map[string]any {
	fixture := map[string]any{
		"id":                  id,
		"export_type":         exportType,
		"endpoint":            "https://example.com/api/public/otel/v1/traces",
		"protocol":            "otlp_http",
		"metrics_temporality": nil,
		"auth_header_name":    "Authorization",
		"additional_headers":  nil,
		"enabled":             true,
		"created_at":          "2026-12-01T03:04:05Z",
	}
	if exportType == "metrics" {
		fixture["metrics_temporality"] = "delta"
	}
	return fixture
}

func Test_Org_TelemetryExport_Create_GenAITraces(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/telemetry_export_config", 200, telemetryExportFixture("tec1", "genai_traces"))

	h.Stdin.WriteString("Basic abc\r\n")
	h.Require.NoError(h.Execute("org", "telemetry-export", "create",
		"--type", "genai-traces",
		"--endpoint", "https://example.com/api/public/otel/v1/traces",
		"--auth-header-name", "Authorization",
		"--additional-header", "x-langfuse-ingestion-version=4",
	))
	h.Require.Equal("tec1\n", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Created genai-traces telemetry export")
	h.Require.Equal(map[string]any{
		"export_type":        "genai_traces",
		"endpoint":           "https://example.com/api/public/otel/v1/traces",
		"auth_header_name":   "Authorization",
		"auth_header_value":  "Basic abc",
		"additional_headers": map[string]any{"x-langfuse-ingestion-version": "4"},
		"enabled":            true,
	}, m.FindCall("POST", "/v1/telemetry_export_config").BodyJSON(t))
}

func Test_Org_TelemetryExport_Create_Metrics(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/telemetry_export_config", 200, telemetryExportFixture("tec2", "metrics"))

	h.Stdin.WriteString("test-credential")
	h.Require.NoError(h.Execute("org", "telemetry-export", "create",
		"--type", "metrics",
		"--endpoint", "https://example.com/v1/metrics",
		"--auth-header-name", "DD-API-KEY",
		"--metrics-temporality", "delta",
		"--enroll-existing-deployments",
		"--enabled", "false",
	))
	body := m.FindCall("POST", "/v1/telemetry_export_config").BodyJSON(t)
	h.Require.Equal("test-credential", body["auth_header_value"])
	h.Require.NotContains(h.Stdout.String()+h.Stderr.String(), "test-credential")
	h.Require.Equal("metrics", body["export_type"])
	h.Require.Equal("delta", body["metrics_temporality"])
	h.Require.Equal(true, body["enroll_existing_deployments"])
	h.Require.Equal(false, body["enabled"])
}

func Test_Org_TelemetryExport_Create_BadAdditionalHeader(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	h.Require.Error(h.Execute("org", "telemetry-export", "create",
		"--type", "logs",
		"--endpoint", "https://otel.example.com",
		"--auth-header-name", "Authorization",
		"--additional-header", "no-equals-sign",
	))
	h.Require.Empty(m.Calls())
}

func Test_Org_TelemetryExport_Describe_GenAITraces(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/telemetry_export_config/tec1", 200, telemetryExportFixture("tec1", "genai_traces"))

	h.Require.NoError(h.Execute("org", "telemetry-export", "describe", "--id", "tec1"))
	h.Require.Empty(m.FindCall("GET", "/v1/telemetry_export_config/tec1").Query())
	out := h.Stdout.String()
	h.Require.Contains(out, "tec1")
	h.Require.Contains(out, "Type:                 genai-traces")
	h.Require.Contains(out, "Enabled:              yes")
	h.Require.NotContains(out, "Metrics temporality:")
}

func Test_Org_TelemetryExport_Create_RequiresType(t *testing.T) {
	h := NewCommandHarness(t)

	h.Require.ErrorContains(h.Execute("org", "telemetry-export", "create",
		"--endpoint", "https://otel.example.com",
		"--auth-header-name", "Authorization",
	), `required flag(s) "type" not set`)
}

func Test_Org_TelemetryExport_Describe_RequiresID(t *testing.T) {
	h := NewCommandHarness(t)
	h.Require.ErrorContains(h.Execute("org", "telemetry-export", "describe"), `required flag(s) "id" not set`)
}

func Test_Org_TelemetryExport_Describe_NotFound(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/telemetry_export_config/missing", 404, map[string]any{"error": "Not found"})
	err := h.Execute("org", "telemetry-export", "describe", "--id", "missing")
	h.Require.ErrorContains(err, "describing telemetry export missing")
	h.Require.Empty(h.Stdout.String())
}

func Test_Org_TelemetryExport_Describe_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/telemetry_export_config/tec2", 200, telemetryExportFixture("tec2", "metrics"))
	h.Require.NoError(h.Execute("org", "telemetry-export", "describe", "--id", "tec2", "--jq", ".id"))
	h.Require.JSONEq(`"tec2"`, h.Stdout.String())
}

func Test_Org_TelemetryExport_List(t *testing.T) {
	h := NewCommandHarness(t)
	paused := telemetryExportFixture("tec2", "metrics")
	paused["enabled"] = false
	h.MockManagementAPI().SetRoute("GET", "/v1/telemetry_export_config/list", 200, map[string]any{
		"configs": []any{telemetryExportFixture("tec1", "genai_traces"), paused},
	})
	h.Require.NoError(h.Execute("org", "telemetry-export", "list"))
	h.Require.Equal("ID TYPE ENABLED tec1 genai-traces yes tec2 metrics no", strings.Join(strings.Fields(h.Stdout.String()), " "))
}

func Test_Org_TelemetryExport_List_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/telemetry_export_config/list", 200, map[string]any{"configs": []any{}})
	h.Require.NoError(h.Execute("org", "telemetry-export", "list"))
	h.Require.Empty(h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No telemetry exports found.")
}

func Test_Org_TelemetryExport_List_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/telemetry_export_config/list", 200, map[string]any{"configs": []any{}})
	h.Require.NoError(h.Execute("org", "telemetry-export", "list", "--output", "json"))
	h.Require.JSONEq(`{"configs":[]}`, h.Stdout.String())
}

func Test_Org_TelemetryExport_Update_SendsOnlyPassedFields(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", "/v1/telemetry_export_config/tec1", 200, telemetryExportFixture("tec1", "genai_traces"))

	h.Stdin.WriteString("Basic rotated\n")
	h.Require.NoError(h.Execute("org", "telemetry-export", "update", "--id", "tec1",
		"--enabled", "false", "--rotate-auth-header"))
	h.Require.Equal(`{"auth_header_value":"Basic rotated","enabled":false}`,
		strings.TrimSpace(m.FindCall("PATCH", "/v1/telemetry_export_config/tec1").Body))
	h.Require.Contains(h.Stderr.String(), "Updated telemetry export tec1")
}

func Test_Org_TelemetryExport_Update_ClearAdditionalHeaders(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	const path = "/v1/telemetry_export_config/tec1"
	m.SetRoute("PATCH", path, 200, telemetryExportFixture("tec1", "logs"))

	h.Require.NoError(h.Execute("org", "telemetry-export", "update", "--id", "tec1", "--clear-additional-headers"))
	h.Require.JSONEq(`{"additional_headers":{}}`, m.FindCall("PATCH", path).Body)
}

func Test_Org_TelemetryExport_Update_ConflictingHeaders(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("org", "telemetry-export", "update", "--id", "tec1",
		"--clear-additional-headers", "--additional-header", "X-Test=value")
	h.Require.ErrorContains(err, "--clear-additional-headers cannot be used with --additional-header")
}

func Test_Org_TelemetryExport_Update_NothingToUpdate(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("org", "telemetry-export", "update", "--id", "tec1")
	h.Require.Error(err)
	h.Require.Contains(err.Error(), "nothing to update")
	h.Require.Empty(m.Calls())
}

func Test_Org_TelemetryExport_Update_RotateOnly(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	const path = "/v1/telemetry_export_config/tec1"
	m.SetRoute("PATCH", path, 200, telemetryExportFixture("tec1", "logs"))
	if runtime.GOOS == "windows" {
		t.Skip("password prompt requires a Unix pseudo-terminal")
	}
	t.Setenv("TERM", "dumb")
	control, terminal, err := pty.Open()
	h.Require.NoError(err)
	t.Cleanup(func() {
		_ = control.Close()
		_ = terminal.Close()
	})
	h.StdinReader = terminal
	_, err = control.WriteString("Bearer replacement\n")
	h.Require.NoError(err)
	h.Require.NoError(h.Execute("org", "telemetry-export", "update", "--id", "tec1", "--rotate-auth-header"))
	h.Require.JSONEq(`{"auth_header_value":"Bearer replacement"}`, m.FindCall("PATCH", path).Body)
	h.Require.Contains(h.Stderr.String(), "Authentication header value")
	h.Require.NotContains(h.Stdout.String()+h.Stderr.String(), "Bearer replacement")
}

func Test_Org_TelemetryExport_AuthInput(t *testing.T) {
	for _, args := range [][]string{
		{"org", "telemetry-export", "create", "--type", "logs", "--endpoint", "https://example.com", "--auth-header-name", "Authorization"},
		{"org", "telemetry-export", "update", "--id", "tec1", "--rotate-auth-header"},
	} {
		t.Run(args[2], func(t *testing.T) {
			for _, input := range []string{"", "  \n", "one\ntwo"} {
				h := NewCommandHarness(t)
				m := h.MockManagementAPI()
				h.Stdin.WriteString(input)
				h.Require.ErrorContains(h.Execute(args...), "single non-empty authentication header value")
				h.Require.Empty(m.Calls())
			}
			h := NewCommandHarness(t)
			h.Require.ErrorContains(h.Execute(append(args, "--auth-header-value", "example")...), "unknown flag")
		})
	}
}
