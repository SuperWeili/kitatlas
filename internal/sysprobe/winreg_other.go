//go:build !windows

package sysprobe

import "context"

// QueryInstalledApps is a no-op on non-Windows platforms.
func QueryInstalledApps(ctx context.Context) []InstalledAppEntry {
	return nil
}
