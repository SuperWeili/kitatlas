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
