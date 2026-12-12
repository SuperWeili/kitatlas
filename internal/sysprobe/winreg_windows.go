//go:build windows

package sysprobe

import (
	"context"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const (
	regKeyWow6464Key = 0x0100
	regKeyWow6432Key = 0x0200
)

var (
	advapi32DLL       = syscall.NewLazyDLL("advapi32.dll")
	procRegEnumKeyExW = advapi32DLL.NewProc("RegEnumKeyExW")
)

// QueryInstalledApps reads Windows Uninstall registry hives natively via advapi32.dll
// (HKLM 64-bit, HKLM 32-bit WOW64, and HKCU) in < 5 ms with zero PowerShell spawning.
func QueryInstalledApps(ctx context.Context) []InstalledAppEntry {
	if ctx != nil && ctx.Err() != nil {
		return nil
	}

	type hiveSpec struct {
		root   syscall.Handle
		subkey string
		access uint32
	}
	const uninstallSubkey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`
	hives := []hiveSpec{
		{syscall.HKEY_LOCAL_MACHINE, uninstallSubkey, syscall.KEY_READ | regKeyWow6464Key},
		{syscall.HKEY_LOCAL_MACHINE, uninstallSubkey, syscall.KEY_READ | regKeyWow6432Key},
		{syscall.HKEY_CURRENT_USER, uninstallSubkey, syscall.KEY_READ},
	}

	out := make([]InstalledAppEntry, 0, 128)
	seen := make(map[string]struct{}, 128)

	for _, hv := range hives {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		entries := enumUninstallHive(ctx, hv.root, hv.subkey, hv.access)
		for _, e := range entries {
			dedupKey := strings.ToLower(e.DisplayName + "|" + e.UninstallString + "|" + e.InstallLocation)
			if _, dup := seen[dedupKey]; dup {
				continue
			}
			seen[dedupKey] = struct{}{}
			out = append(out, e)
		}
	}
	return out
}

func enumUninstallHive(ctx context.Context, root syscall.Handle, subkey string, access uint32) []InstalledAppEntry {
	subPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return nil
	}
	var hKey syscall.Handle
	if err := syscall.RegOpenKeyEx(root, subPtr, 0, access, &hKey); err != nil {
		return nil
	}
	defer func() { _ = syscall.RegCloseKey(hKey) }()

	var out []InstalledAppEntry
	nameBuf := make([]uint16, 260)

	for idx := uint32(0); ; idx++ {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		nameLen := uint32(len(nameBuf))
		r1, _, _ := procRegEnumKeyExW.Call(
			uintptr(hKey),
			uintptr(idx),
			uintptr(unsafe.Pointer(&nameBuf[0])),
			uintptr(unsafe.Pointer(&nameLen)),
			0, 0, 0, 0,
		)
		if r1 != 0 {
			break
		}
		childName := syscall.UTF16ToString(nameBuf[:nameLen])
		if childName == "" {
			continue
		}
		childPtr, perr := syscall.UTF16PtrFromString(childName)
		if perr != nil {
			continue
		}
		var childKey syscall.Handle
		if oerr := syscall.RegOpenKeyEx(hKey, childPtr, 0, access, &childKey); oerr != nil {
			continue
		}
		disp := strings.TrimSpace(readRegString(childKey, "DisplayName"))
		if disp != "" {
			unins := strings.TrimSpace(readRegString(childKey, "UninstallString"))
			quiet := strings.TrimSpace(readRegString(childKey, "QuietUninstallString"))
			loc := strings.TrimSpace(readRegString(childKey, "InstallLocation"))
			if unins != "" || quiet != "" || loc != "" {
				out = append(out, InstalledAppEntry{
					DisplayName:          disp,
					DisplayVersion:       strings.TrimSpace(readRegString(childKey, "DisplayVersion")),
					InstallLocation:      loc,
					UninstallString:      unins,
					QuietUninstallString: quiet,
					InstallDate:          strings.TrimSpace(readRegString(childKey, "InstallDate")),
				})
			}
		}
		_ = syscall.RegCloseKey(childKey)
	}
	return out
}

func readRegString(hKey syscall.Handle, valueName string) string {
	valPtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return ""
	}
	var valType uint32
	var bufLen uint32
	if err := syscall.RegQueryValueEx(hKey, valPtr, nil, &valType, nil, &bufLen); err != nil || bufLen == 0 {
		return ""
	}
	if valType != syscall.REG_SZ && valType != syscall.REG_EXPAND_SZ {
		return ""
	}
	if bufLen > 64*1024 {
		return ""
	}
	buf := make([]uint16, (bufLen+1)/2)
	if err := syscall.RegQueryValueEx(hKey, valPtr, nil, &valType, (*byte)(unsafe.Pointer(&buf[0])), &bufLen); err != nil {
		return ""
	}
	s := syscall.UTF16ToString(buf)
	if valType == syscall.REG_EXPAND_SZ && strings.Contains(s, "%") {
		s = expandWinEnvPercent(s)
	}
	return s
}

func expandWinEnvPercent(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '%' {
			if end := strings.IndexByte(s[i+1:], '%'); end > 0 {
				varName := s[i+1 : i+1+end]
				if val, ok := os.LookupEnv(varName); ok {
					out.WriteString(val)
				} else {
					out.WriteString(s[i : i+end+2])
				}
				i += end + 2
				continue
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}
