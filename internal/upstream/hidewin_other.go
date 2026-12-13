//go:build !windows

package upstream

import "os/exec"

func hideCommandWindow(cmd *exec.Cmd) {}
