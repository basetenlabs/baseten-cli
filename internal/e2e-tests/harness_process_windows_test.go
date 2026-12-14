//go:build e2e && windows

package e2etests

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func harnessProcessGroupSetup(*exec.Cmd) {}

func harnessProcessGroupKill(command *exec.Cmd) {
	if command.Process == nil {
		return
	}
	_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprintf("%d", command.Process.Pid)).Run()
}

func harnessClearTreeLocks(root string) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		_ = os.Chmod(path, 0o755)
		return nil
	})
}

func harnessInvocationTimeout() time.Duration {
	return 300 * time.Second
}
