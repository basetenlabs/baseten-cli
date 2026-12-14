package harness

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func init() {
	commandContext = windowsCommandContext
}

// NB(nikhil): npm installs every harness as a `.cmd` shim, and Go's argument quoting isn't what cmd.exe
// expects. We build the cmd.exe line ourselves: `/d` skips AutoRun, `/v:off` disables `!` expansion.
func windowsCommandContext(ctx context.Context, binary string, args ...string) *exec.Cmd {
	switch strings.ToLower(filepath.Ext(binary)) {
	case ".cmd", ".bat":
		command := exec.CommandContext(ctx, "cmd.exe")
		line := cmdQuote(binary)
		for _, arg := range args {
			line += " " + cmdQuote(arg)
		}
		command.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /v:off /s /c "` + line + `"`}
		return command
	default:
		return exec.CommandContext(ctx, binary, args...)
	}
}
