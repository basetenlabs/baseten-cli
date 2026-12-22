package e2etests

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func init() {
	gridCommandContext = gridWindowsCommandContext
}

// gridWindowsCommandContext runs npm's `.cmd` shims, which is how every
// harness installs on Windows, through cmd.exe with the quoting cmd.exe
// expects. Go quotes arguments for programs, not for cmd.exe. /d skips AutoRun
// and /v:off keeps ! literal. This is what the CLI's harness package does.
func gridWindowsCommandContext(ctx context.Context, binary string, args ...string) *exec.Cmd {
	switch strings.ToLower(filepath.Ext(binary)) {
	case ".cmd", ".bat":
		command := exec.CommandContext(ctx, "cmd.exe")
		line := gridCmdQuote(binary)
		for _, arg := range args {
			line += " " + gridCmdQuote(arg)
		}
		command.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /v:off /s /c "` + line + `"`}
		return command
	default:
		return exec.CommandContext(ctx, binary, args...)
	}
}

// gridCmdQuote quotes s as one cmd.exe argument.
func gridCmdQuote(s string) string {
	parts := strings.Split(s, `"`)
	for i, part := range parts {
		trailing := len(part) - len(strings.TrimRight(part, `\`))
		parts[i] += strings.Repeat(`\`, trailing)
	}
	return `"` + strings.Join(parts, `\"`) + `"`
}
