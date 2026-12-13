package sysprobe

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func TestResolveInstallRoot_RealLayouts(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	storeHome := filepath.Join(tmp, "kitatlas-store")
	_ = os.MkdirAll(home, 0o755)
	_ = os.MkdirAll(storeHome, 0o755)

	// 1. Nested app/ folder: <tmp>/PhoneBox/app/PhoneBoxAgent.exe -> <tmp>/PhoneBox
	phoneBoxRoot := filepath.Join(tmp, "PhoneBox")
	phoneBoxExe := filepath.Join(phoneBoxRoot, "app", "PhoneBoxAgent.exe")
	_ = os.MkdirAll(filepath.Dir(phoneBoxExe), 0o755)
	_ = os.WriteFile(phoneBoxExe, []byte("exe"), 0o644)

	res := ResolveInstallRoot(model.Asset{
		Name: "PhoneBox",
		Kind: model.KindApp,
		Path: phoneBoxExe,
	}, home, storeHome)
	if res.Root != phoneBoxRoot || !res.IsDir || !res.Exists || res.IsProtected {
		t.Fatalf("PhoneBox root = %+v, want %s", res, phoneBoxRoot)
	}

	// 2. Nested bin/ folder inside shared Tools: <tmp>/Tools/gh/bin/gh.exe -> <tmp>/Tools/gh
	ghRoot := filepath.Join(tmp, "Tools", "gh")
	ghExe := filepath.Join(ghRoot, "bin", "gh.exe")
	_ = os.MkdirAll(filepath.Dir(ghExe), 0o755)
	_ = os.WriteFile(ghExe, []byte("gh"), 0o644)

	res = ResolveInstallRoot(model.Asset{
		Name: "GitHub CLI (gh)",
		Kind: model.KindApp,
		Path: ghExe,
	}, home, storeHome)
	if res.Root != ghRoot || !res.IsDir || !res.Exists {
		t.Fatalf("gh root = %+v, want %s", res, ghRoot)
	}

	// 3. Dedicated folder referenced in Uninstall (like D:\platform-tools\adb.exe -> D:\platform-tools)
	ptRoot := filepath.Join(tmp, "platform-tools")
	adbExe := filepath.Join(ptRoot, "adb.exe")
	_ = os.MkdirAll(ptRoot, 0o755)
	_ = os.WriteFile(adbExe, []byte("adb"), 0o644)
	_ = os.WriteFile(filepath.Join(ptRoot, "AdbWinApi.dll"), []byte("dll"), 0o644)

	res = ResolveInstallRoot(model.Asset{
		Name:      "Android Platform-Tools (adb)",
		Kind:      model.KindRuntime,
		Path:      adbExe,
		Uninstall: "Stop adb server, delete " + ptRoot + ", and remove from PATH",
	}, home, storeHome)
	if res.Root != ptRoot || !res.IsDir || !res.Exists {
		t.Fatalf("adb root = %+v, want %s", res, ptRoot)
	}

	// 4. Standalone script must NOT promote to enclosing directory.
	scriptDir := filepath.Join(tmp, "myscripts")
	scriptFile := filepath.Join(scriptDir, "backup.ps1")
	_ = os.MkdirAll(scriptDir, 0o755)
	_ = os.WriteFile(scriptFile, []byte("echo hi"), 0o644)

	res = ResolveInstallRoot(model.Asset{
		Name: "backup.ps1",
		Kind: model.KindScript,
		Path: scriptFile,
	}, home, storeHome)
	if res.Root != scriptFile || res.IsDir {
		t.Fatalf("script root = %+v, want single file %s", res, scriptFile)
	}

	// 5. Explicit InstallRoot wins when safe.
	explicitRoot := filepath.Join(tmp, "CustomTool")
	_ = os.MkdirAll(explicitRoot, 0o755)
	res = ResolveInstallRoot(model.Asset{
		Name:        "CustomTool",
		Kind:        model.KindApp,
		Path:        filepath.Join(explicitRoot, "run.exe"),
		InstallRoot: explicitRoot,
	}, home, storeHome)
	if res.Root != explicitRoot || !res.IsDir {
		t.Fatalf("explicit root = %+v, want %s", res, explicitRoot)
	}
}

func TestProtectedAndSharedRoots(t *testing.T) {
	home := filepath.Join("C:", "Users", "tester")
	storeHome := filepath.Join("D:", "DevHub", "kitatlas")

	for _, shared := range []string{`D:\Tools`, `D:\DevHub`, `D:\nvm`, `D:\gopath`, `D:\gopath\bin`} {
		if !IsSharedToolRoot(shared) {
			t.Errorf("expected %q to be IsSharedToolRoot=true", shared)
		}
	}
	for _, safe := range []string{`D:\PhoneBox`, `D:\platform-tools`, `D:\Tools\gh`, `D:\go`} {
		if IsSharedToolRoot(safe) {
			t.Errorf("expected %q to be IsSharedToolRoot=false", safe)
		}
	}
	for _, prot := range []string{`C:\`, `D:\`, `C:\Windows`, `C:\Program Files`, home, filepath.Join(home, "Downloads"), storeHome, `/var`, `/var/log/system.log`} {
		if !IsProtectedPath(prot, home, storeHome) {
			t.Errorf("expected %q to be IsProtectedPath=true", prot)
		}
	}
	if IsProtectedPath("/var/folders/q2/abc123/T/test/Tools/gh", "/Users/tester", "/Users/tester/.kitatlas") {
		t.Errorf("macOS /var/folders temp path must not be falsely flagged as protected")
	}
}

func TestDirSizeBytesAndPathUnderRoot(t *testing.T) {
	tmp := t.TempDir()
	sub := filepath.Join(tmp, "app")
	_ = os.MkdirAll(sub, 0o755)
	_ = os.WriteFile(filepath.Join(tmp, "a.bin"), make([]byte, 1024), 0o644)
	_ = os.WriteFile(filepath.Join(sub, "b.bin"), make([]byte, 2048), 0o644)

	InvalidateSizeCache("")
	sz := DirSizeBytes(tmp, time.Second)
	if sz != 3072 {
		t.Fatalf("DirSizeBytes = %d, want 3072", sz)
	}

	if !PathUnderRoot(filepath.Join(sub, "b.bin"), tmp) {
		t.Fatalf("expected child file to be under root")
	}
	if PathUnderRoot(tmp+"2", tmp) {
		t.Fatalf("sibling prefix must NOT match PathUnderRoot")
	}
}

func TestDetectWebURL(t *testing.T) {
	url, _ := DetectWebURL(model.Asset{
		Usage: "Start agent; open http://127.0.0.1:8765 for settings",
	})
	if url != "http://127.0.0.1:8765" {
		t.Fatalf("DetectWebURL = %q, want http://127.0.0.1:8765", url)
	}
	if u2, _ := DetectWebURL(model.Asset{Usage: "open https://example.com:8080"}); u2 != "" {
		t.Fatalf("non-loopback URL must be ignored, got %q", u2)
	}

	// Verify IPv6-only [::1] listener is detected as alive for localhost URLs.
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	u6, alive := DetectWebURL(model.Asset{Usage: fmt.Sprintf("open http://localhost:%d", port)})
	if u6 == "" || !alive {
		t.Fatalf("expected IPv6 localhost:%d alive=true, got url=%q alive=%v", port, u6, alive)
	}
}
