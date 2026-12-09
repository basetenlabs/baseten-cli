package cmd

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("drive list", commandDriveList)
	Register("drive describe", commandDriveDescribe)
	Register("drive create", commandDriveCreate)
	Register("drive update", commandDriveUpdate)
	Register("drive delete", commandDriveDelete)
}

func commandDriveList(ctx *CommandContext, flags *cmd.DriveListFlags) error {
	management, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	params := managementapi.ListDrivesParams{}
	if flags.Query != "" {
		params.Q = &flags.Query
	}
	if len(flags.Status) > 0 {
		statuses := make([]managementapi.DriveStatus, 0, len(flags.Status))
		for _, status := range flags.Status {
			statuses = append(statuses, managementapi.DriveStatus(enumToAPIValue(status)))
		}
		params.Status = &statuses
	}
	var truncated bool
	items, err := CallWithTeam(ctx, management.API(), flags.Team, func(teamID *string) (items []managementapi.Drive, err error) {
		params.TeamId = teamID
		items, truncated, err = sandboxCollectPages(flags.Limit, func(cursor *string, pageLimit int) ([]managementapi.Drive, managementapi.SandboxApiPagination, error) {
			params.Cursor, params.Limit = cursor, &pageLimit
			page, err := management.Drives().API().ListDrives(ctx, params)
			if err != nil {
				return nil, managementapi.SandboxApiPagination{}, err
			}
			return page.Items, page.Pagination, nil
		})
		return items, err
	})
	if err != nil {
		return fmt.Errorf("listing drives: %w", err)
	}
	if truncated {
		ctx.Logf("Reached the --limit of %d; more exist. Increase --limit or use --limit 0 for no limit.\n", flags.Limit)
	}

	if ctx.JSON {
		ctx.OutputJSON(cmd.DriveList{Items: normalizeJSONSlice(items)})
		return nil
	}
	if len(items) == 0 {
		ctx.LogLine("No drives found.")
		return nil
	}
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		rows = append(rows, []string{
			deref(item.Name),
			string(item.Status),
			item.Region,
			sandboxFormatTime(item.CreatedAt),
		})
	}
	ctx.OutputTable(TableOutput{
		Headers: []string{"NAME", "STATUS", "REGION", "CREATED"},
		Rows:    rows,
	})
	return nil
}

func commandDriveDescribe(ctx *CommandContext, flags *cmd.DriveDescribeFlags) error {
	management, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	drive, err := CallWithTeam(ctx, management.API(), flags.Team, func(teamID *string) (*managementapi.Drive, error) {
		return management.Drives().API().GetDrive(ctx, flags.Name, managementapi.GetDriveParams{TeamId: teamID})
	})
	if err != nil {
		return fmt.Errorf("describing drive %s: %w", flags.Name, err)
	}
	driveOutputRecord(ctx, drive)
	return nil
}

func commandDriveCreate(ctx *CommandContext, flags *cmd.DriveCreateFlags) error {
	labels, err := sandboxParseKeyValues("label", flags.Label)
	if err != nil {
		return err
	}
	request := managementapi.CreateDriveRequest{}
	if flags.Name != "" {
		request.Name = &flags.Name
	}
	if flags.Region != "" {
		request.Region = &flags.Region
	}
	if labels != nil {
		driveLabels := managementapi.SandboxMetadataLabels(labels)
		request.Labels = &driveLabels
	}
	management, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	drive, err := CallWithTeam(ctx, management.API(), flags.Team, func(teamID *string) (*managementapi.Drive, error) {
		return management.Drives().API().CreateDrive(ctx, managementapi.CreateDriveParams{TeamId: teamID}, request)
	})
	if err != nil {
		return fmt.Errorf("creating drive: %w", err)
	}
	driveOutputRecord(ctx, drive)
	return nil
}

func commandDriveUpdate(ctx *CommandContext, flags *cmd.DriveUpdateFlags) error {
	if flags.ClearLabels && len(flags.Label) > 0 {
		return cmd.NewErrUsagef("--label and --clear-labels cannot be combined")
	}
	labels, err := sandboxParseKeyValues("label", flags.Label)
	if err != nil {
		return err
	}
	// An empty map is sent, not left out, so the server removes every label.
	if flags.ClearLabels {
		labels = map[string]string{}
	}
	request := managementapi.UpdateDriveRequest{}
	if labels != nil {
		driveLabels := managementapi.SandboxMetadataLabels(labels)
		request.Labels = &driveLabels
	}
	management, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	drive, err := CallWithTeam(ctx, management.API(), flags.Team, func(teamID *string) (*managementapi.Drive, error) {
		return management.Drives().API().UpdateDrive(ctx, flags.Name, managementapi.UpdateDriveParams{TeamId: teamID}, request)
	})
	if err != nil {
		return fmt.Errorf("updating drive %s: %w", flags.Name, err)
	}
	driveOutputRecord(ctx, drive)
	return nil
}

func commandDriveDelete(ctx *CommandContext, flags *cmd.DriveDeleteFlags) error {
	if !flags.Yes {
		if err := ctx.ConfirmYesNo(fmt.Sprintf("Delete drive %s and all its data? This cannot be undone.", flags.Name)); err != nil {
			return err
		}
	}
	management, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	drive, err := CallWithTeam(ctx, management.API(), flags.Team, func(teamID *string) (*managementapi.Drive, error) {
		return management.Drives().API().DeleteDrive(ctx, flags.Name, managementapi.DeleteDriveParams{TeamId: teamID})
	})
	if err != nil {
		return fmt.Errorf("deleting drive %s: %w", flags.Name, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(drive)
		return nil
	}
	ctx.Logf("Deleting drive %s.\n", flags.Name)
	return nil
}

func driveOutputRecord(ctx *CommandContext, drive *managementapi.Drive) {
	if ctx.JSON {
		ctx.OutputJSON(drive)
		return
	}
	ctx.Outputf("Name:         %s\n", deref(drive.Name))
	ctx.Outputf("Status:       %s\n", drive.Status)
	sandboxOutputField(ctx, "Region:       ", drive.Region)
	if drive.Labels != nil && len(*drive.Labels) > 0 {
		labels := *drive.Labels
		pairs := make([]string, 0, len(labels))
		// Sorted, so the same labels always print the same way.
		for _, key := range slices.Sorted(maps.Keys(labels)) {
			pairs = append(pairs, key+"="+labels[key])
		}
		ctx.Outputf("Labels:       %s\n", strings.Join(pairs, ", "))
	}
	sandboxOutputField(ctx, "Created:      ", sandboxFormatTime(drive.CreatedAt))
	sandboxOutputField(ctx, "Created by:   ", deref(drive.CreatedBy))
	sandboxOutputField(ctx, "Updated:      ", sandboxFormatTime(drive.UpdatedAt))
	sandboxOutputField(ctx, "Updated by:   ", deref(drive.UpdatedBy))
}

// driveTokenExpiryLeeway is how long before its stated expiry a cached token
// is treated as expired, the same as baseten-go's for the tokens it holds.
const driveTokenExpiryLeeway = 60 * time.Second

// driveTokenProvider reuses drive tokens across invocations. baseten-go holds
// the token for the rest of the invocation, so this is asked only when it has
// none, when its token nears expiry, or when its token was revoked.
type driveTokenProvider struct {
	scope   auth.DriveTokenScope
	persist bool
}

func (p *driveTokenProvider) DriveToken(ctx context.Context, opts client.DriveTokenOptions) (client.DriveToken, error) {
	// A cache that cannot be opened is not used, and never fails the command:
	// a mint still gets a token.
	var store *auth.Store
	if p.persist {
		store, _ = NewAuthStore(false)
	}
	// A revoked token is skipped; the mint replacing it overwrites the stored
	// one.
	if store != nil {
		stored, err := store.GetDriveToken(ctx, p.scope)
		if err != nil {
			return client.DriveToken{}, err
		}
		if stored != nil && stored.Token != opts.RevokedToken && time.Now().Before(stored.ExpiresAt.Add(-driveTokenExpiryLeeway)) {
			return client.DriveToken{Token: stored.Token, ExpiresAt: stored.ExpiresAt}, nil
		}
	}
	minted, err := client.DefaultDriveTokenProvider().DriveToken(ctx, opts)
	if err != nil {
		return client.DriveToken{}, err
	}
	if store != nil {
		if err := store.SetDriveToken(ctx, p.scope, auth.DriveToken{Token: minted.Token, ExpiresAt: minted.ExpiresAt}); err != nil {
			return client.DriveToken{}, err
		}
	}
	return minted, nil
}
