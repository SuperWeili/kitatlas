package uninstaller

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MoveToTrash moves a local file or directory to the OS Recycle Bin / Trash so accidental uninstalls remain reversible.
func MoveToTrash(targetPath string) error {
	clean := filepath.Clean(strings.TrimSpace(targetPath))
	if clean == "" || clean == "." {
		return fmt.Errorf("empty target path")
	}
	if strings.HasPrefix(clean, `\\`) || strings.HasPrefix(clean, "//") {
		return fmt.Errorf("refusing to trash UNC path: %s", clean)
	}
	fi, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("target path not found: %w", err)
	}

	switch runtime.GOOS {
	case "windows":
		return moveToWindowsRecycleBin(clean, fi.IsDir())
	case "darwin":
		return moveToMacTrash(clean)
	default:
		return moveToLinuxTrash(clean)
	}
}

func moveToWindowsRecycleBin(clean string, isDir bool) error {
	// Single-quoted PowerShell literal strings perform zero variable or command expansion.
	escaped := strings.ReplaceAll(clean, "'", "''")
	method := "DeleteFile"
	if isDir {
		method = "DeleteDirectory"
	}
	script := fmt.Sprintf(
		"Add-Type -AssemblyName Microsoft.VisualBasic; [Microsoft.VisualBasic.FileIO.FileSystem]::%s('%s', 'OnlyErrorDialogs', 'SendToRecycleBin')",
		method, escaped,
	)
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("move to Recycle Bin failed: %s", msg)
	}
	if _, serr := os.Stat(clean); serr == nil {
		return fmt.Errorf("item still exists after moving to Recycle Bin: %s", clean)
	}
	return nil
}

func moveToMacTrash(clean string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	trashDir := filepath.Join(home, ".Trash")
	if err := os.MkdirAll(trashDir, 0o700); err != nil {
		return err
	}
	dest := uniqueDestPath(trashDir, filepath.Base(clean))
	return os.Rename(clean, dest)
}

func moveToLinuxTrash(clean string) error {
	dataHome := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	if dataHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dataHome = filepath.Join(home, ".local", "share")
	}
	filesDir := filepath.Join(dataHome, "Trash", "files")
	infoDir := filepath.Join(dataHome, "Trash", "info")
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return err
	}
	dest := uniqueDestPath(filesDir, filepath.Base(clean))
	destName := filepath.Base(dest)
	infoContent := fmt.Sprintf(
		"[Trash Info]\nPath=%s\nDeletionDate=%s\n",
		encodeTrashPath(clean),
		time.Now().Format("2006-01-02T15:04:05"),
	)
	_ = os.WriteFile(filepath.Join(infoDir, destName+".trashinfo"), []byte(infoContent), 0o600)
	return os.Rename(clean, dest)
}

func uniqueDestPath(dir, base string) string {
	candidate := filepath.Join(dir, base)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, time.Now().UnixMilli(), ext))
}

func encodeTrashPath(p string) string {
	parts := strings.Split(filepath.ToSlash(p), "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/")
}
