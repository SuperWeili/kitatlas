//go:build !windows

package uninstaller

import (
	"context"
	"fmt"
)

func restoreUserEnvItems(_ context.Context, _ []string, _ map[string]string) error {
	return fmt.Errorf("当前操作系统无 Windows 用户注册表环境变量需要还原，请检查 shell profile")
}
