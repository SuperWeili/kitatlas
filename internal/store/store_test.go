package store

import (
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func TestStoreThreeFileSeparationAndMerge(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	cfg, err := st.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig default: %v", err)
	}
	if cfg.SchemaVersion != model.CurrentSchemaVersion {
		t.Fatalf("unexpected schema version: %d", cfg.SchemaVersion)
	}
	cfg.WatchDirs = []model.WatchDir{{Path: `D:\Tools`, Kind: model.KindApp, MaxDepth: 2}}
	if err := st.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	cfg2, err := st.LoadConfig()
	if err != nil || len(cfg2.WatchDirs) != 1 || cfg2.WatchDirs[0].Path != `D:\Tools` {
		t.Fatalf("LoadConfig roundtrip failed: %+v, err=%v", cfg2, err)
	}

	autoAssets := []model.Asset{
		{
			ID:      "local:runtime:java",
			Name:    "java",
			Kind:    model.KindRuntime,
			Source:  "auto",
			Harness: "local",
			Path:    `D:\jdk17\jdk-17.0.12`,
			Enabled: true,
			Summary: "Auto-detected Java",
		},
		{
			ID:      "antigravity:skill:pdf",
			Name:    "pdf",
			Kind:    model.KindSkill,
			Source:  "auto",
			Harness: "antigravity",
			Path:    `C:\Users\demo\.agents\skills\pdf\SKILL.md`,
			Enabled: true,
			Summary: "PDF skill",
		},
	}
	if err := st.SaveSnapshot(autoAssets); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	manual := model.Asset{
		ID:      "local:runtime:jdk17",
		Name:    "Java 17",
		Kind:    model.KindRuntime,
		Harness: "local",
		Path:    `D:\jdk17\jdk-17.0.12`,
		Enabled: true,
		Usage:   `JAVA_HOME=D:\jdk17\jdk-17.0.12`,
		Tags:    []string{"java", "jdk17"},
	}
	if err := st.UpsertManual(manual); err != nil {
		t.Fatalf("UpsertManual: %v", err)
	}

	all, err := st.LoadAll()
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	// Manual entry with same path + kind merges with auto entry instead of duplicating.
	if len(all) != 2 {
		t.Fatalf("expected 2 merged assets, got %d: %+v", len(all), all)
	}

	removedID, ok, err := st.RemoveManual("Java 17")
	if err != nil || !ok || removedID != "local:runtime:jdk17" {
		t.Fatalf("RemoveManual failed: id=%q ok=%v err=%v", removedID, ok, err)
	}
}

func TestUpsertManualDoesNotMergeDistinctBinariesInSharedRoot(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a1 := model.Asset{
		ID:          "local:app:foo",
		Name:        "foo",
		Kind:        model.KindApp,
		Harness:     "local",
		Path:        `D:\Tools\foo.exe`,
		InstallRoot: `D:\Tools`,
		Tags:        []string{"direct-download"},
	}
	a2 := model.Asset{
		ID:          "local:app:bar",
		Name:        "bar",
		Kind:        model.KindApp,
		Harness:     "local",
		Path:        `D:\Tools\bar.exe`,
		InstallRoot: `D:\Tools`,
		Tags:        []string{"direct-download", "auto-captured"},
	}
	if err := st.UpsertManual(a1); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertManual(a2); err != nil {
		t.Fatal(err)
	}
	reg, err := st.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg) != 2 {
		t.Fatalf("distinct executables in shared root must NOT be merged, got %d: %+v", len(reg), reg)
	}
}

func TestUpsertManualMergesDirPathDraftAndCrossSoftwareKind(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// 1. Draft has exe path under InstallRoot; curated manual entry specifies InstallRoot as Path.
	if err := st.UpsertManual(model.Asset{
		ID:          "local:app:phonebox-draft",
		Name:        "PhoneBoxAgent",
		Kind:        model.KindApp,
		Harness:     "local",
		Path:        `D:\PhoneBox\app\PhoneBoxAgent.exe`,
		InstallRoot: `D:\PhoneBox`,
		Tags:        []string{"zip-extract", "auto-captured"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertManual(model.Asset{
		ID:          "local:app:phonebox",
		Name:        "PhoneBox",
		Kind:        model.KindApp,
		Harness:     "local",
		Path:        `D:\PhoneBox`,
		InstallRoot: `D:\PhoneBox`,
		Summary:     "Curated PhoneBox entry",
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Curated runtime entry at exact exe path must NOT be duplicated by auto-captured KindApp at same exe path.
	if err := st.UpsertManual(model.Asset{
		ID:          "local:runtime:adb",
		Name:        "Android Platform-Tools (adb)",
		Kind:        model.KindRuntime,
		Harness:     "local",
		Path:        `D:\platform-tools\adb.exe`,
		InstallRoot: `D:\platform-tools`,
		Summary:     "Curated adb runtime",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertManual(model.Asset{
		ID:          "local:app:adb",
		Name:        "adb",
		Kind:        model.KindApp,
		Harness:     "local",
		Path:        `D:\platform-tools\adb.exe`,
		InstallRoot: `D:\platform-tools`,
		Summary:     "Auto-captured stub",
		Tags:        []string{"zip-extract", "auto-captured"},
	}); err != nil {
		t.Fatal(err)
	}

	reg, err := st.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg) != 2 {
		t.Fatalf("expected 2 cleanly merged assets, got %d: %+v", len(reg), reg)
	}
	if reg[0].Name != "PhoneBox" || reg[1].Kind != model.KindRuntime || reg[1].Name != "Android Platform-Tools (adb)" {
		t.Fatalf("unexpected merged assets: %+v", reg)
	}
}

func TestUpsertManualDedupsAutoCaptureByConcreteUninstallAndRemoveSnapshot(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	curated := model.Asset{
		ID:          "local:app:google-drive-for-desktop",
		Name:        "Google Drive for desktop",
		Kind:        model.KindApp,
		Harness:     "local",
		Path:        `C:\Program Files\Google\Drive File Stream\launch.bat`,
		InstallRoot: `E:\GoogleDrive`,
		Summary:     "Curated Google Drive client",
		Uninstall:   `C:\Program Files\Google\Drive File Stream\134.0.1.0\uninstall.exe`,
	}
	if err := st.UpsertManual(curated); err != nil {
		t.Fatal(err)
	}
	autoDup := model.Asset{
		ID:          "local:app:google-drive",
		Name:        "Google Drive",
		Kind:        model.KindApp,
		Harness:     "local",
		Path:        `C:\Program Files\Google\Drive File Stream\134.0.1.0\GoogleDriveFS.exe`,
		InstallRoot: `C:\Program Files\Google\Drive File Stream\134.0.1.0`,
		Summary:     "由 antigravity 通过 installer 自动记录",
		Uninstall:   `C:\Program Files\Google\Drive File Stream\134.0.1.0\uninstall.exe`,
		Tags:        []string{"installer", "auto-captured"},
	}
	if err := st.UpsertManual(autoDup); err != nil {
		t.Fatal(err)
	}
	reg, err := st.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg) != 1 || reg[0].ID != curated.ID || reg[0].Name != curated.Name {
		t.Fatalf("expected auto-captured duplicate to merge into curated entry by Uninstall, got %+v", reg)
	}

	// Verify RemoveSnapshot atomically removes only the targeted auto snapshot entry.
	if err := st.SaveSnapshot([]model.Asset{
		{ID: "local:runtime:python", Name: "Python", Kind: model.KindRuntime, Source: "auto", Path: `C:\gone\python.exe`},
		{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Source: "auto", Path: `D:\go`},
	}); err != nil {
		t.Fatal(err)
	}
	removed, ok, err := st.RemoveSnapshot("local:runtime:python")
	if err != nil || !ok || removed.ID != "local:runtime:python" {
		t.Fatalf("RemoveSnapshot failed: removed=%+v ok=%v err=%v", removed, ok, err)
	}
	snap, err := st.LoadSnapshot()
	if err != nil || len(snap) != 1 || snap[0].ID != "local:runtime:go" {
		t.Fatalf("unexpected snapshot after RemoveSnapshot: %+v err=%v", snap, err)
	}
}
