//go:build windows

package sysprobe

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

// QueryInstalledApps performs a single fast read-only query of Windows Uninstall registry keys
// (HKLM, HKLM WOW6432Node, and HKCU).
func QueryInstalledApps(ctx context.Context) []InstalledAppEntry {
	qctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	const script = `
$ErrorActionPreference = 'SilentlyContinue'
$paths = @(
  'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\*',
  'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\*',
  'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\*'
)
$items = Get-ItemProperty -Path $paths | Where-Object {
  $_.DisplayName -and ($_.UninstallString -or $_.QuietUninstallString -or $_.InstallLocation)
} | ForEach-Object {
  [PSCustomObject]@{
    display_name           = [string]$_.DisplayName
    display_version        = [string]$_.DisplayVersion
    install_location       = [string]$_.InstallLocation
    uninstall_string       = [string]$_.UninstallString
    quiet_uninstall_string = [string]$_.QuietUninstallString
    install_date           = [string]$_.InstallDate
  }
}
@($items) | ConvertTo-Json -Depth 3 -Compress
`
	raw, err := exec.CommandContext(qctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var list []InstalledAppEntry
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil
		}
		return list
	}
	var single InstalledAppEntry
	if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
		return nil
	}
	return []InstalledAppEntry{single}
}
