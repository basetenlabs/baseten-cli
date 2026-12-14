package cmd

import "github.com/basetenlabs/baseten-go/client/sandboxapi"

var commandSandboxDrive = Command{
	Name:    "drive",
	Summary: "Mount drives in a sandbox (PRE-RELEASE)",
	Description: sandboxPreRelease +
		"Mounts drives created with 'drive create' in a running sandbox. A mount lasts until it is " +
		"unmounted, and survives standby. Only drives in the sandbox's region can be mounted.",
	Children: []Command{
		{
			Name:    "list",
			Summary: "List a sandbox's drive mounts (PRE-RELEASE)",
			Description: sandboxPreRelease +
				"Lists the drives mounted in a sandbox.",
			Flags: SandboxDriveListFlags{},
			Output: &CommandOutput[SandboxDriveList]{
				TextDescription: "Table with columns: DRIVE, DRIVE PATH, MOUNT PATH, READ ONLY. Prints " +
					"\"No drives mounted.\" to stderr when the list is empty.",
				Examples: []CommandExample{{
					Description: "List a sandbox's drive mounts.",
					Command:     "baseten sandbox drive list --name my-sandbox",
				}},
				JQExample: CommandExample{
					Description: "Print where each drive is mounted.",
					Command:     "baseten sandbox drive list --name my-sandbox --jq '.items[].mountPath'",
				},
			},
		},
		{
			Name:    "mount",
			Summary: "Mount a drive in a sandbox (PRE-RELEASE)",
			Description: sandboxPreRelease +
				"Mounts a drive, or one folder of it with --drive-path, at a path in a running sandbox.",
			Flags: SandboxDriveMountFlags{},
			Output: &CommandOutput[sandboxapi.DriveMountInfo]{
				TextDescription: "One field per line describing the mount. Empty fields are left out.",
				Examples: []CommandExample{
					{
						Description: "Mount a drive.",
						Command:     "baseten sandbox drive mount --name my-sandbox --drive-name my-drive --mount-path /mnt/data",
					},
					{
						Description: "Mount one folder of a drive read-only.",
						CommandLines: []string{
							"baseten sandbox drive mount --name my-sandbox --drive-name my-drive --mount-path /mnt/data",
							"--drive-path /datasets --read-only",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Mount a drive and print whether the mount is read-only.",
					CommandLines: []string{
						"baseten sandbox drive mount --name my-sandbox --drive-name my-drive --mount-path /mnt/data",
						"--jq '.readOnly'",
					},
				},
			},
		},
		{
			Name:    "unmount",
			Summary: "Unmount a drive from a sandbox (PRE-RELEASE)",
			Description: sandboxPreRelease +
				"Unmounts the drive at a path in a running sandbox. The drive and its data are kept.",
			Flags: SandboxDriveUnmountFlags{},
			Output: &CommandOutput[struct{}]{
				TextDescription: "A confirmation line on stderr.",
				Examples: []CommandExample{{
					Description: "Unmount a drive.",
					Command:     "baseten sandbox drive unmount --name my-sandbox --mount-path /mnt/data",
				}},
				JSONOutputUnimportant: true,
			},
		},
	},
}

// SandboxDriveList is the JSON shape of 'baseten sandbox drive list'.
type SandboxDriveList struct {
	Items []sandboxapi.DriveMountInfo `json:"items"`
}

// SandboxDriveListFlags configures 'baseten sandbox drive list'.
type SandboxDriveListFlags struct {
	CommandFlags
	SandboxRefFlags
}

// SandboxDriveMountFlags configures 'baseten sandbox drive mount'.
type SandboxDriveMountFlags struct {
	CommandFlags
	SandboxRefFlags

	DriveName string `flag:"drive-name" desc:"Name of the drive to mount, in the sandbox's region." required:"true"`
	MountPath string `flag:"mount-path" desc:"Absolute path in the sandbox to mount the drive at, such as /mnt/data." required:"true"`
	DrivePath string `flag:"drive-path" desc:"Folder of the drive to mount. Defaults to the whole drive."`
	ReadOnly  bool   `flag:"read-only" desc:"Mount the drive read-only."`
}

// SandboxDriveUnmountFlags configures 'baseten sandbox drive unmount'.
type SandboxDriveUnmountFlags struct {
	CommandFlags
	SandboxRefFlags

	MountPath string `flag:"mount-path" desc:"Path in the sandbox the drive is mounted at." required:"true"`
}
