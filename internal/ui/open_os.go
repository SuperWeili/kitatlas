package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// OpenBrowser opens a local http://127.0.0.1 URL in the OS default browser without shell interpretation.
func OpenBrowser(targetURL string) error {
	if !strings.HasPrefix(targetURL, "http://127.0.0.1:") && !strings.HasPrefix(targetURL, "http://localhost:") {
		return fmt.Errorf("refusing to open non-local URL")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	case "darwin":
		cmd = exec.Command("open", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	return cmd.Start()
}

// RevealInFileManager safely opens a verified local directory or reveals a file in the OS file manager.
// It rejects URLs and UNC network paths and never executes the target file itself.
func RevealInFileManager(targetPath string) error {
	raw := strings.TrimSpace(targetPath)
	if raw == "" {
		return fmt.Errorf("empty path")
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return fmt.Errorf("cannot open remote URL in file manager")
	}
	if strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, "//") {
		return fmt.Errorf("refusing to open UNC network path")
	}

	clean := filepath.Clean(raw)
	fi, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("path does not exist on disk: %w", err)
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		if fi.IsDir() {
			cmd = exec.Command("explorer.exe", clean)
		} else if !strings.ContainsAny(clean, " \t,") {
			cmd = exec.Command("explorer.exe", "/select,"+clean)
		} else {
			// Fall back to opening the parent directory when path contains spaces/commas to guarantee reliable launch.
			cmd = exec.Command("explorer.exe", filepath.Dir(clean))
		}
	case "darwin":
		if fi.IsDir() {
			cmd = exec.Command("open", clean)
		} else {
			cmd = exec.Command("open", "-R", clean)
		}
	default:
		dir := clean
		if !fi.IsDir() {
			dir = filepath.Dir(clean)
		}
		cmd = exec.Command("xdg-open", dir)
	}
	return cmd.Start()
}
