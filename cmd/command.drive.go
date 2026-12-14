package cmd

import "github.com/basetenlabs/baseten-go/client/managementapi"

const drivePreRelease = "PRE-RELEASE: Drive commands are not GA yet. " +
	"Their arguments, flags, and output may change.\n\n"

var commandDrive = Command{
	Name:    "drive",
	Summary: "Manage drives (PRE-RELEASE)",
	Description: drivePreRelease +
		"Drives are shared storage that outlives sandboxes, and many sandboxes can mount the same " +
		"drive at once. Create one, then mount it in a running sandbox with 'sandbox drive mount'. " +
		"Only sandboxes in the drive's region can mount it.",
	Children: []Command{
		{
			Name:    "list",
			Summary: "List drives (PRE-RELEASE)",
			Description: drivePreRelease +
				"Lists the team's drives, newest first, up to --limit. Filter by --query or repeatable " +
				"--status. Labels are not listed; see them with 'drive describe'.",
			Flags: DriveListFlags{},
			Output: &CommandOutput[DriveList]{
				TextDescription: "Table with columns: NAME, STATUS, REGION, CREATED. Prints \"No drives " +
					"found.\" to stderr when the list is empty, and a note to stderr when --limit left " +
					"some out.",
				Examples: []CommandExample{
					{
						Description: "List drives.",
						Command:     "baseten drive list",
					},
					{
						Description: "List only failed drives.",
						Command:     "baseten drive list --status failed",
					},
				},
				JQExample: CommandExample{
					Description: "Print the name of every drive.",
					Command:     "baseten drive list --jq '.items[].name'",
				},
			},
		},
		{
			Name:    "describe",
			Summary: "Describe a drive (PRE-RELEASE)",
			Description: drivePreRelease +
				"Retrieves one drive's record: status, region, and labels.",
			Flags: DriveDescribeFlags{},
			Output: &CommandOutput[managementapi.Drive]{
				TextDescription: "One field per line describing the drive. Empty fields are left out.",
				Examples: []CommandExample{{
					Description: "Describe a drive.",
					Command:     "baseten drive describe --name my-drive",
				}},
				JQExample: CommandExample{
					Description: "Print the drive's region.",
					Command:     "baseten drive describe --name my-drive --jq '.region'",
				},
			},
		},
		{
			Name:    "create",
			Summary: "Create a drive (PRE-RELEASE)",
			Description: drivePreRelease +
				"Creates a drive and prints its record.",
			Flags: DriveCreateFlags{},
			Output: &CommandOutput[managementapi.Drive]{
				TextDescription: "One field per line describing the created drive. Empty fields are left out.",
				Examples: []CommandExample{
					{
						Description: "Create a drive.",
						Command:     "baseten drive create --name my-drive",
					},
					{
						Description: "Create one in a specific region with labels.",
						Command:     "baseten drive create --name my-drive --region us-was-1 --label team=cli",
					},
				},
				JQExample: CommandExample{
					Description: "Create a drive and print its status.",
					Command:     "baseten drive create --name my-drive --jq '.status'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a drive (PRE-RELEASE)",
			Description: drivePreRelease +
				"Replaces a drive's labels. Any --label replaces all of them, and --clear-labels " +
				"removes them all. A drive's name and region cannot be changed.",
			Flags: DriveUpdateFlags{},
			Output: &CommandOutput[managementapi.Drive]{
				TextDescription: "One field per line describing the updated drive. Empty fields are left out.",
				Examples: []CommandExample{{
					Description: "Replace a drive's labels.",
					Command:     "baseten drive update --name my-drive --label env=dev",
				}},
				JQExample: CommandExample{
					Description: "Replace a drive's labels and print them.",
					Command:     "baseten drive update --name my-drive --label env=dev --jq '.labels'",
				},
			},
		},
		{
			Name:    "delete",
			Summary: "Delete a drive (PRE-RELEASE)",
			Description: drivePreRelease +
				"Deletes a drive and all its data. This cannot be undone. Deletion continues after " +
				"this command returns.",
			Flags: DriveDeleteFlags{},
			Output: &CommandOutput[managementapi.Drive]{
				TextDescription: "A confirmation line on stderr.",
				JSONDescription: "The drive's record as deletion starts.",
				Examples: []CommandExample{{
					Description: "Delete a drive without the confirmation prompt.",
					Command:     "baseten drive delete --name my-drive --yes",
				}},
				JQExample: CommandExample{
					Description: "Delete a drive and print its status.",
					Command:     "baseten drive delete --name my-drive --yes --jq '.status'",
				},
			},
		},
	},
}

// DriveList is the JSON shape of 'baseten drive list'.
type DriveList struct {
	Items []managementapi.Drive `json:"items"`
}

// DriveRefFlags selects one drive.
type DriveRefFlags struct {
	Name string `flag:"name" desc:"Name of the drive." required:"true"`
	Team string `flag:"team" desc:"Team name or ID the drive belongs to. Defaults to your only team; required if you belong to more than one. Run 'baseten org team list' to see teams."`
}

// DriveListFlags configures 'baseten drive list'.
type DriveListFlags struct {
	CommandFlags

	Team   string   `flag:"team" desc:"Team name or ID to list drives of. Defaults to your only team; required if you belong to more than one. Run 'baseten org team list' to see teams."`
	Query  string   `flag:"query" desc:"Search over drive names."`
	Status []string `flag:"status" desc:"Only drives with one of these statuses. Repeatable." enum:"deleting,deployed,deploying,failed"`
	Limit  int      `flag:"limit" desc:"Most drives to list. 0 lists all." default:"1000"`
}

// DriveDescribeFlags configures 'baseten drive describe'.
type DriveDescribeFlags struct {
	CommandFlags
	DriveRefFlags
}

// DriveCreateFlags configures 'baseten drive create'. Unset flags are left out
// of the request, so the server applies its defaults.
type DriveCreateFlags struct {
	CommandFlags

	Name   string   `flag:"name" desc:"Unique name of the drive. The server generates one when omitted."`
	Team   string   `flag:"team" desc:"Team name or ID to create the drive in. Defaults to your only team; required if you belong to more than one. Run 'baseten org team list' to see teams."`
	Region string   `flag:"region" desc:"Region of the drive, such as us-pdx-1, or auto. Only sandboxes in the same region can mount it. Defaults to auto: the closest region with drives."`
	Label  []string `flag:"label" desc:"Label as KEY=VALUE. Repeatable."`
}

// DriveUpdateFlags configures 'baseten drive update'.
type DriveUpdateFlags struct {
	CommandFlags
	DriveRefFlags

	Label       []string `flag:"label" desc:"Label as KEY=VALUE, replacing all of the drive's labels. Repeatable. Cannot be combined with --clear-labels."`
	ClearLabels bool     `flag:"clear-labels" desc:"Remove all of the drive's labels. Cannot be combined with --label."`
}

// DriveDeleteFlags configures 'baseten drive delete'.
type DriveDeleteFlags struct {
	CommandFlags
	DriveRefFlags

	Yes bool `flag:"yes" desc:"Skip the interactive confirmation prompt. Required when stdin is not a terminal."`
}
