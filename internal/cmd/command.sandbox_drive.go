package cmd

import (
	"fmt"
	"strconv"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/sandboxapi"
	"github.com/basetenlabs/baseten-go/sandbox"
)

func init() {
	Register("sandbox drive list", commandSandboxDriveList)
	Register("sandbox drive mount", commandSandboxDriveMount)
	Register("sandbox drive unmount", commandSandboxDriveUnmount)
}

func commandSandboxDriveList(ctx *CommandContext, flags *cmd.SandboxDriveListFlags) error {
	instance, err := sandboxInstance(ctx, flags.SandboxRefFlags)
	if err != nil {
		return err
	}
	mounts, err := instance.Drives().ListMounts(ctx)
	if err != nil {
		return fmt.Errorf("listing drive mounts in sandbox %s: %w", flags.Name, err)
	}
	if ctx.JSON {
		items := make([]sandboxapi.DriveMountInfo, 0, len(mounts))
		for _, mount := range mounts {
			items = append(items, sandboxDriveMountInfo(mount))
		}
		ctx.OutputJSON(cmd.SandboxDriveList{Items: items})
		return nil
	}
	if len(mounts) == 0 {
		ctx.LogLine("No drives mounted.")
		return nil
	}
	rows := make([][]string, 0, len(mounts))
	for _, mount := range mounts {
		rows = append(rows, []string{mount.DriveName, mount.DrivePath, mount.MountPath, strconv.FormatBool(mount.ReadOnly)})
	}
	ctx.OutputTable(TableOutput{
		Headers: []string{"DRIVE", "DRIVE PATH", "MOUNT PATH", "READ ONLY"},
		Rows:    rows,
	})
	return nil
}

func commandSandboxDriveMount(ctx *CommandContext, flags *cmd.SandboxDriveMountFlags) error {
	instance, err := sandboxInstance(ctx, flags.SandboxRefFlags)
	if err != nil {
		return err
	}
	mount, err := instance.Drives().Mount(ctx, sandbox.DriveMountOptions{
		Name:      flags.DriveName,
		MountPath: flags.MountPath,
		DrivePath: flags.DrivePath,
		ReadOnly:  flags.ReadOnly,
	})
	if err != nil {
		return fmt.Errorf("mounting drive %s in sandbox %s: %w", flags.DriveName, flags.Name, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(sandboxDriveMountInfo(*mount))
		return nil
	}
	ctx.Outputf("Drive:        %s\n", mount.DriveName)
	sandboxOutputField(ctx, "Drive path:   ", mount.DrivePath)
	ctx.Outputf("Mount path:   %s\n", mount.MountPath)
	ctx.Outputf("Read only:    %t\n", mount.ReadOnly)
	return nil
}

func commandSandboxDriveUnmount(ctx *CommandContext, flags *cmd.SandboxDriveUnmountFlags) error {
	instance, err := sandboxInstance(ctx, flags.SandboxRefFlags)
	if err != nil {
		return err
	}
	if err := instance.Drives().Unmount(ctx, sandbox.DriveUnmountOptions{MountPath: flags.MountPath}); err != nil {
		return fmt.Errorf("unmounting the drive at %s in sandbox %s: %w", flags.MountPath, flags.Name, err)
	}
	ctx.Logf("Unmounted the drive at %s.\n", flags.MountPath)
	return nil
}

// sandboxDriveMountInfo returns the wire form of a mount, for JSON output.
func sandboxDriveMountInfo(mount sandbox.DriveMount) sandboxapi.DriveMountInfo {
	return sandboxapi.DriveMountInfo{
		DriveName: &mount.DriveName,
		DrivePath: &mount.DrivePath,
		MountPath: &mount.MountPath,
		ReadOnly:  &mount.ReadOnly,
	}
}
