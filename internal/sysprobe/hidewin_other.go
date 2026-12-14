//go:build !windows

package sysprobe

import "os/exec"

func hideProxyCommandWindow(_ *exec.Cmd) {}
