package sysprobe

import (
	"reflect"
	"testing"
)

func TestParseUninstallCommand(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		want   []string
		wantOK bool
	}{
		{
			name:   "unquoted path with spaces",
			raw:    `C:\Program Files\Google\Drive File Stream\134.0.1.0\uninstall.exe`,
			want:   []string{`C:\Program Files\Google\Drive File Stream\134.0.1.0\uninstall.exe`},
			wantOK: true,
		},
		{
			name:   "unquoted path with spaces and flags",
			raw:    `C:\Program Files\Demo App\unins000.exe /VERYSILENT /NORESTART`,
			want:   []string{`C:\Program Files\Demo App\unins000.exe`, "/VERYSILENT", "/NORESTART"},
			wantOK: true,
		},
		{
			name:   "quoted path with flags",
			raw:    `"C:\Program Files\Demo App\unins000.exe" /SILENT`,
			want:   []string{`C:\Program Files\Demo App\unins000.exe`, "/SILENT"},
			wantOK: true,
		},
		{
			name:   "msiexec /I normalized to /x",
			raw:    `MsiExec.exe /I {12345678-ABCD-1234-ABCD-1234567890AB}`,
			want:   []string{"msiexec.exe", "/x", "{12345678-ABCD-1234-ABCD-1234567890AB}"},
			wantOK: true,
		},
		{
			name:   "msiexec /I{GUID} compact normalized",
			raw:    `MsiExec.exe /I{12345678-ABCD} /qn`,
			want:   []string{"msiexec.exe", "/x{12345678-ABCD}", "/qn"},
			wantOK: true,
		},
		{
			name:   "reject shell injection",
			raw:    `C:\App\uninstall.exe && calc.exe`,
			wantOK: false,
		},
		{
			name:   "reject semicolon injection",
			raw:    `C:\App\uninstall.exe; Remove-Item C:\`,
			wantOK: false,
		},
		{
			name:   "reject empty",
			raw:    "   ",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseUninstallCommand(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("ParseUninstallCommand(%q) ok=%v, want %v (got=%v)", tc.raw, ok, tc.wantOK, got)
			}
			if tc.wantOK && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseUninstallCommand(%q) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestResolveRegistryPathsAndMatchInstalledApp(t *testing.T) {
	entries := []InstalledAppEntry{
		{
			DisplayName:     "Google Drive",
			DisplayVersion:  "134.0.1.0",
			InstallLocation: `C:\Program Files\Google\Drive File Stream\134.0.1.0\GoogleDriveFS.exe`,
			UninstallString: `C:\Program Files\Google\Drive File Stream\134.0.1.0\uninstall.exe`,
		},
		{
			DisplayName:     "7-Zip 24.08 (x64)",
			DisplayVersion:  "24.08",
			InstallLocation: `D:\Tools\7-Zip\`,
			UninstallString: `"D:\Tools\7-Zip\Uninstall.exe"`,
		},
	}

	exe, root := ResolveRegistryPaths(entries[0])
	if exe != `C:\Program Files\Google\Drive File Stream\134.0.1.0\GoogleDriveFS.exe` {
		t.Fatalf("unexpected exePath: %q", exe)
	}
	if root != `C:\Program Files\Google\Drive File Stream\134.0.1.0` {
		t.Fatalf("unexpected rootDir: %q", root)
	}

	// Match by asset name + sibling path (cross-drive cache root E:\GoogleDrive) -> pathMatched must be true
	matched, pathMatched, ok := MatchInstalledAppWithConfidence(entries, "Google Drive for desktop", `C:\Program Files\Google\Drive File Stream\launch.bat`, `E:\GoogleDrive`)
	if !ok || !pathMatched || matched.DisplayName != "Google Drive" {
		t.Fatalf("expected path-matched Google Drive, got ok=%v pathMatched=%v entry=%+v", ok, pathMatched, matched)
	}

	// Match from installer filename like GoogleDriveSetup (no local path yet)
	matched2, pathMatched2, ok := MatchInstalledAppWithConfidence(entries, "GoogleDriveSetup", "", "")
	if !ok || pathMatched2 || matched2.DisplayName != "Google Drive" {
		t.Fatalf("expected name-matched GoogleDriveSetup -> Google Drive, got ok=%v pathMatched=%v entry=%+v", ok, pathMatched2, matched2)
	}

	// Guard against false-positive short substring match across distinct install roots
	extra := append([]InstalledAppEntry{}, entries...)
	extra = append(extra, InstalledAppEntry{
		DisplayName:     "Code",
		InstallLocation: `C:\Program Files\Code\`,
		UninstallString: `C:\Program Files\Code\unins000.exe`,
	})
	if m, _, ok := MatchInstalledAppWithConfidence(extra, "CodeHelper", `D:\Tools\CodeHelper\helper.exe`, `D:\Tools\CodeHelper`); ok {
		t.Fatalf("portable CodeHelper on D: must NOT false-match unrelated C:\\Program Files\\Code, got %+v", m)
	}
	if m, _, ok := MatchInstalledAppWithConfidence(extra, "DriveSyncTool", `D:\Apps\DriveSyncTool\sync.exe`, `D:\Apps\DriveSyncTool`); ok {
		t.Fatalf("DriveSyncTool on D: must NOT false-match unrelated Google Drive, got %+v", m)
	}

	// Non-matching random name should not match
	if _, ok := MatchInstalledApp(entries, "UnrelatedWidget", `D:\Other\widget.exe`, `D:\Other`); ok {
		t.Fatal("expected UnrelatedWidget not to match")
	}
}
