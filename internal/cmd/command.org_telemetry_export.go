package cmd

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("org telemetry-export create", commandOrgTelemetryExportCreate)
	Register("org telemetry-export describe", commandOrgTelemetryExportDescribe)
	Register("org telemetry-export update", commandOrgTelemetryExportUpdate)
}

// telemetryExportTypeToAPIValue maps a --type value to the API's export_type, which is lowercase.
func telemetryExportTypeToAPIValue(value string) string {
	return strings.ReplaceAll(value, "-", "_")
}

func readTelemetryAuthHeader(ctx *CommandContext) (string, error) {
	var value string
	if ctx.IsInteractive() {
		err := ctx.RunPrompt(huh.NewInput().
			Title("Authentication header value").
			EchoMode(huh.EchoModePassword).
			Value(&value))
		if err != nil {
			return "", err
		}
	} else {
		buf, err := io.ReadAll(ctx.Stdin)
		if err != nil {
			return "", fmt.Errorf("reading authentication header from stdin: %w", err)
		}
		value = strings.TrimRight(string(buf), "\r\n")
	}
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n") {
		return "", cmd.NewErrUsagef("supply a single non-empty authentication header value at the prompt or via stdin")
	}
	return value, nil
}

func commandOrgTelemetryExportCreate(ctx *CommandContext, flags *cmd.OrgTelemetryExportCreateFlags) error {
	headers, err := sandboxParseKeyValues("additional-header", flags.AdditionalHeaders)
	if err != nil {
		return err
	}
	enabled := true
	if value := flags.Enabled.Pointer(); value != nil {
		enabled = *value
	}
	exportType := managementapi.CreateTelemetryExportConfigRequestExportType(telemetryExportTypeToAPIValue(flags.Type))
	req := managementapi.CreateTelemetryExportConfigRequest{
		ExportType:     &exportType,
		Endpoint:       flags.Endpoint,
		AuthHeaderName: flags.AuthHeaderName,
		Enabled:        enabled,
	}
	if headers != nil {
		req.AdditionalHeaders = &headers
	}
	if flags.MetricsTemporality != "" {
		temporality := managementapi.CreateTelemetryExportConfigRequestMetricsTemporality(flags.MetricsTemporality)
		req.MetricsTemporality = &temporality
	}
	if flags.EnrollExistingDeployments {
		req.EnrollExistingDeployments = &flags.EnrollExistingDeployments
	}

	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	req.AuthHeaderValue, err = readTelemetryAuthHeader(ctx)
	if err != nil {
		return err
	}
	config, err := cl.API().PostTelemetryExportConfig(ctx, req)
	if err != nil {
		return fmt.Errorf("creating %s telemetry export: %w", flags.Type, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(config)
		return nil
	}
	ctx.Logf("Created %s telemetry export\n", enumFromAPIValue(string(config.ExportType)))
	ctx.OutputLine(config.Id)
	return nil
}

func commandOrgTelemetryExportDescribe(ctx *CommandContext, flags *cmd.OrgTelemetryExportDescribeFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	exportType := managementapi.GetV1TelemetryExportConfigParamsExportType(telemetryExportTypeToAPIValue(flags.Type))
	config, err := cl.API().GetTelemetryExportConfig(ctx, managementapi.GetV1TelemetryExportConfigParams{
		ExportType: &exportType,
	})
	if err != nil {
		return fmt.Errorf("describing %s telemetry export: %w", flags.Type, err)
	}
	// The API returns null when the organization has no export of the kind, which decodes to an empty config.
	found := config.Id != ""

	if ctx.JSON {
		if found {
			ctx.OutputJSON(config)
		} else {
			ctx.OutputJSON(nil)
		}
		return nil
	}
	if !found {
		ctx.Logf("No %s telemetry export found.\n", flags.Type)
		return nil
	}
	enabled := "no"
	if config.Enabled {
		enabled = "yes"
	}
	ctx.Outputf("ID:                   %s\n", config.Id)
	ctx.Outputf("Type:                 %s\n", enumFromAPIValue(string(config.ExportType)))
	ctx.Outputf("Endpoint:             %s\n", config.Endpoint)
	ctx.Outputf("Protocol:             %s\n", config.Protocol)
	ctx.Outputf("Auth header:          %s\n", config.AuthHeaderName)
	if config.AdditionalHeaders != nil && len(*config.AdditionalHeaders) > 0 {
		names := make([]string, 0, len(*config.AdditionalHeaders))
		for name := range *config.AdditionalHeaders {
			names = append(names, name)
		}
		slices.Sort(names)
		ctx.Outputf("Additional headers:   %s\n", strings.Join(names, ", "))
	}
	if config.MetricsTemporality != nil {
		ctx.Outputf("Metrics temporality:  %s\n", *config.MetricsTemporality)
	}
	ctx.Outputf("Enabled:              %s\n", enabled)
	ctx.Outputf("Created:              %s\n", config.CreatedAt.UTC().Format(time.RFC3339))
	return nil
}

func commandOrgTelemetryExportUpdate(ctx *CommandContext, flags *cmd.OrgTelemetryExportUpdateFlags) error {
	headers, err := sandboxParseKeyValues("additional-header", flags.AdditionalHeaders)
	if err != nil {
		return err
	}
	if flags.ClearAdditionalHeaders {
		if headers != nil {
			return cmd.NewErrUsagef("--clear-additional-headers cannot be used with --additional-header")
		}
		headers = map[string]string{}
	}
	var req managementapi.PatchTelemetryExportConfigRequest
	if flags.Endpoint != "" {
		req.Endpoint = &flags.Endpoint
	}
	if flags.AuthHeaderName != "" {
		req.AuthHeaderName = &flags.AuthHeaderName
	}
	if headers != nil {
		req.AdditionalHeaders = &headers
	}
	req.Enabled = flags.Enabled.Pointer()
	if flags.MetricsTemporality != "" {
		temporality := managementapi.PatchTelemetryExportConfigRequestMetricsTemporality(flags.MetricsTemporality)
		req.MetricsTemporality = &temporality
	}
	if !flags.RotateAuthHeader && req == (managementapi.PatchTelemetryExportConfigRequest{}) {
		return cmd.NewErrUsagef("nothing to update; pass --endpoint, --auth-header-name, --rotate-auth-header, " +
			"--additional-header, --clear-additional-headers, --enabled or --metrics-temporality")
	}

	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	if flags.RotateAuthHeader {
		value, err := readTelemetryAuthHeader(ctx)
		if err != nil {
			return err
		}
		req.AuthHeaderValue = &value
	}
	config, err := cl.API().PatchTelemetryExportConfig(ctx, flags.ID, req)
	if err != nil {
		return fmt.Errorf("updating telemetry export %s: %w", flags.ID, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(config)
		return nil
	}
	ctx.Logf("Updated telemetry export %s\n", config.Id)
	return nil
}
