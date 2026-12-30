//go:build windows

package easytier

import (
	"os"
	"os/exec"
)

func setProcessGroup(cmd *exec.Cmd) {}

// Windows 不做 pidfile 接管（面板主要运行于 Linux/macOS），恒返回未存活。
func processAlive(pid int) bool { return false }

func processCmdline(pid int) string { return "" }

func terminatePIDGroup(pid int, force bool) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

func terminateProcess(cmd *exec.Cmd, force bool) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
