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
