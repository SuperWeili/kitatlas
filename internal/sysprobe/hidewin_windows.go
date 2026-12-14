//go:build windows

package sysprobe

import (
	"os/exec"
	"syscall"
)

func hideProxyCommandWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
