//go:build windows

package uninstaller

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// restoreUserEnvItems incrementally adds back missing User PATH segments and non-secret tool env vars.
func restoreUserEnvItems(ctx context.Context, pathSegs []string, envVars map[string]string) error {
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n")

	if len(pathSegs) > 0 {
		b.WriteString("$add = @(")
		for i, seg := range pathSegs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString("'")
			b.WriteString(strings.ReplaceAll(filepath.Clean(seg), "'", "''"))
			b.WriteString("'")
		}
		b.WriteString(")\n")
		b.WriteString(`$cur = [Environment]::GetEnvironmentVariable('Path', 'User')
$parts = @()
$seen = @{}
if ($cur) {
  foreach ($s in ($cur -split ';')) {
    $t = $s.Trim()
    if (-not $t) { continue }
    $parts += $t
    $seen[$t.TrimEnd('\').ToLowerInvariant()] = $true
  }
}
foreach ($a in $add) {
  $norm = $a.TrimEnd('\').ToLowerInvariant()
  if (-not $seen.ContainsKey($norm)) {
    $parts += $a
    $seen[$norm] = $true
  }
}
[Environment]::SetEnvironmentVariable('Path', ($parts -join ';'), 'User')
`)
	}

	for k, v := range envVars {
		ek := strings.ReplaceAll(strings.TrimSpace(k), "'", "''")
		ev := strings.ReplaceAll(v, "'", "''")
		if ek == "" {
			continue
		}
		b.WriteString(fmt.Sprintf("[Environment]::SetEnvironmentVariable('%s', '%s', 'User')\n", ek, ev))
	}

	qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(qctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", b.String()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("restore User environment failed: %s", firstLine(string(out)))
	}
	return nil
}
