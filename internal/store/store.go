package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"gopkg.in/yaml.v3"
)

// Store manages the three separated local-first files: config.yaml, registry.json, snapshot.auto.json.
type Store struct {
	HomeDir string
}

// ResolveHome returns KITATLAS_HOME when set, otherwise ~/.kitatlas.
func ResolveHome() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("KITATLAS_HOME")); custom != "" {
		return filepath.Clean(custom), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".kitatlas"), nil
}

// Open resolves the store directory without writing until needed.
func Open(homeDir string) (*Store, error) {
	if strings.TrimSpace(homeDir) == "" {
		var err error
		homeDir, err = ResolveHome()
		if err != nil {
			return nil, err
		}
	}
	return &Store{HomeDir: filepath.Clean(homeDir)}, nil
}

func (s *Store) ConfigPath() string   { return filepath.Join(s.HomeDir, "config.yaml") }
func (s *Store) RegistryPath() string { return filepath.Join(s.HomeDir, "registry.json") }
func (s *Store) SnapshotPath() string { return filepath.Join(s.HomeDir, "snapshot.auto.json") }

// LoadConfig reads config.yaml or returns clean defaults if absent.
func (s *Store) LoadConfig() (model.Config, error) {
	cfg := model.DefaultConfig()
	data, err := os.ReadFile(s.ConfigPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = model.CurrentSchemaVersion
	}
	return cfg, nil
}

// SaveConfig atomically writes config.yaml.
func (s *Store) SaveConfig(cfg model.Config) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = model.CurrentSchemaVersion
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		return err
	}
	return atomicWrite(s.ConfigPath(), data)
}

// LoadRegistry reads manually/AI-registered assets from registry.json.
func (s *Store) LoadRegistry() ([]model.Asset, error) {
	return loadEnvelope(s.RegistryPath())
}

// SaveRegistry atomically writes registry.json.
func (s *Store) SaveRegistry(assets []model.Asset) error {
	return saveEnvelope(s.RegistryPath(), assets)
}

// LoadSnapshot reads auto-discovered assets from snapshot.auto.json.
func (s *Store) LoadSnapshot() ([]model.Asset, error) {
	return loadEnvelope(s.SnapshotPath())
}

// SaveSnapshot atomically writes snapshot.auto.json.
func (s *Store) SaveSnapshot(assets []model.Asset) error {
	return saveEnvelope(s.SnapshotPath(), assets)
}

// UpsertManual inserts or updates a manual asset in registry.json by ID.
func (s *Store) UpsertManual(asset model.Asset) error {
	assets, err := s.LoadRegistry()
	if err != nil {
		return err
	}
	asset.SchemaVersion = model.CurrentSchemaVersion
	asset.Source = "manual"
	if asset.UpdatedAt == "" {
		asset.UpdatedAt = model.NowRFC3339()
	}
	replaced := false
	inPath := normPath(asset.Path)
	inRoot := normPath(asset.InstallRoot)
	inUninstall := normConcreteUninstall(asset.Uninstall)
	inIsAuto := isAutoCapturedDraft(asset)
	for i := range assets {
		sameID := assets[i].ID == asset.ID
		exPath := normPath(assets[i].Path)
		exIsAuto := isAutoCapturedDraft(assets[i])
		sameKindOrSoft := assets[i].Kind == asset.Kind || (isSoftwareKind(assets[i].Kind) && isSoftwareKind(asset.Kind))
		samePath := inPath != "" && exPath == inPath && sameKindOrSoft
		// Only match by InstallRoot if neither side points to two distinct executable paths (protects shared D:\Tools).
		compatiblePath := inPath == "" || exPath == "" || exPath == inPath || exPath == inRoot || inPath == inRoot
		sameRoot := inRoot != "" && sameKindOrSoft &&
			(normPath(assets[i].InstallRoot) == inRoot || exPath == inRoot) &&
			compatiblePath
		sameRootDraft := inRoot != "" && exIsAuto && normPath(assets[i].InstallRoot) == inRoot &&
			compatiblePath
		sameNameDraft := exIsAuto && strings.EqualFold(strings.TrimSpace(assets[i].Name), strings.TrimSpace(asset.Name))
		sameUninstallDraft := (inIsAuto || exIsAuto) && sameKindOrSoft && inUninstall != "" && normConcreteUninstall(assets[i].Uninstall) == inUninstall
		if sameID || samePath || (inIsAuto && sameRoot) || sameRootDraft || sameNameDraft || sameUninstallDraft {
			// Anti-degrade guard: automatic PostToolUse captures must NEVER overwrite an existing
			// curated/manual record's Name, Summary, Usage, or InstalledAt — only backfill empty fields.
			if inIsAuto && !isAutoCapturedDraft(assets[i]) {
				existing := assets[i]
				if existing.InstallRoot == "" && asset.InstallRoot != "" {
					existing.InstallRoot = asset.InstallRoot
				}
				if existing.InstallCmd == "" && asset.InstallCmd != "" {
					existing.InstallCmd = asset.InstallCmd
				}
				if existing.Uninstall == "" && asset.Uninstall != "" {
					existing.Uninstall = asset.Uninstall
				}
				if existing.InstallMethod == "" && asset.InstallMethod != "" {
					existing.InstallMethod = asset.InstallMethod
				}
				if existing.InstalledBy == "" && asset.InstalledBy != "" {
					existing.InstalledBy = asset.InstalledBy
				}
				assets[i] = existing
				replaced = true
				break
			}
			if inIsAuto && isAutoCapturedDraft(assets[i]) && assets[i].InstalledAt != "" {
				asset.InstalledAt = assets[i].InstalledAt
			}
			if asset.InstalledAt == "" {
				if assets[i].InstalledAt != "" {
					asset.InstalledAt = assets[i].InstalledAt
				} else {
					asset.InstalledAt = assets[i].UpdatedAt
				}
			}
			if asset.InstallRoot == "" {
				asset.InstallRoot = assets[i].InstallRoot
			}
			if asset.InstallCmd == "" {
				asset.InstallCmd = assets[i].InstallCmd
			}
			if asset.Uninstall == "" {
				asset.Uninstall = assets[i].Uninstall
			}
			if asset.InstalledBy == "" {
				asset.InstalledBy = assets[i].InstalledBy
			}
			assets[i] = asset
			replaced = true
			break
		}
	}
	if !replaced {
		if asset.InstalledAt == "" {
			asset.InstalledAt = asset.UpdatedAt
		}
		assets = append(assets, asset)
	}
	return s.SaveRegistry(assets)
}

// RemoveManual removes an asset by ID (or exact case-insensitive name) from registry.json.
func (s *Store) RemoveManual(query string) (string, bool, error) {
	assets, err := s.LoadRegistry()
	if err != nil {
		return "", false, err
	}
	q := strings.TrimSpace(query)
	out := make([]model.Asset, 0, len(assets))
	removedID := ""
	for _, a := range assets {
		if removedID == "" && (a.ID == q || strings.EqualFold(a.Name, q)) {
			removedID = a.ID
			continue
		}
		out = append(out, a)
	}
	if removedID == "" {
		return "", false, nil
	}
	if err := s.SaveRegistry(out); err != nil {
		return "", false, err
	}
	return removedID, true, nil
}

// RemoveSnapshot removes a single asset by exact ID (preferred) or case-insensitive name from snapshot.auto.json.
func (s *Store) RemoveSnapshot(query string) (model.Asset, bool, error) {
	assets, err := s.LoadSnapshot()
	if err != nil {
		return model.Asset{}, false, err
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return model.Asset{}, false, nil
	}
	matchIdx := -1
	for i, a := range assets {
		if a.ID == q {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		for i, a := range assets {
			if strings.EqualFold(a.Name, q) {
				matchIdx = i
				break
			}
		}
	}
	if matchIdx < 0 {
		return model.Asset{}, false, nil
	}
	removed := assets[matchIdx]
	out := make([]model.Asset, 0, len(assets)-1)
	out = append(out, assets[:matchIdx]...)
	out = append(out, assets[matchIdx+1:]...)
	if err := s.SaveSnapshot(out); err != nil {
		return model.Asset{}, false, err
	}
	return removed, true, nil
}

// LoadAll returns a unified view merging snapshot.auto.json and registry.json.
// Manual entries augment or override auto entries on matching ID or normalized path.
func (s *Store) LoadAll() ([]model.Asset, error) {
	autoAssets, err := s.LoadSnapshot()
	if err != nil {
		return nil, err
	}
	manualAssets, err := s.LoadRegistry()
	if err != nil {
		return nil, err
	}

	byID := make(map[string]model.Asset, len(autoAssets)+len(manualAssets))
	pathToID := make(map[string]string, len(autoAssets))

	for _, a := range autoAssets {
		byID[a.ID] = a
		if a.Kind != model.KindMCP {
			if np := normPath(a.Path); np != "" {
				pathToID[np] = a.ID
			}
		}
	}

	for _, m := range manualAssets {
		if existing, ok := byID[m.ID]; ok {
			byID[m.ID] = mergeManual(existing, m)
			continue
		}
		if m.Kind != model.KindMCP {
			if np := normPath(m.Path); np != "" {
				if autoID, ok := pathToID[np]; ok && byID[autoID].Kind == m.Kind {
					merged := mergeManual(byID[autoID], m)
					delete(byID, autoID)
					byID[merged.ID] = merged
					continue
				}
			}
		}
		byID[m.ID] = m
	}

	out := make([]model.Asset, 0, len(byID))
	for _, a := range byID {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Harness != out[j].Harness {
			return out[i].Harness < out[j].Harness
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func mergeManual(auto, manual model.Asset) model.Asset {
	merged := manual
	if merged.Summary == "" {
		merged.Summary = auto.Summary
	}
	if merged.Usage == "" {
		merged.Usage = auto.Usage
	}
	if merged.Uninstall == "" {
		merged.Uninstall = auto.Uninstall
	}
	if merged.InstallMethod == "" {
		merged.InstallMethod = auto.InstallMethod
	}
	if merged.InstallRoot == "" {
		merged.InstallRoot = auto.InstallRoot
	}
	if merged.InstallCmd == "" {
		merged.InstallCmd = auto.InstallCmd
	}
	if merged.InstalledAt == "" {
		merged.InstalledAt = auto.InstalledAt
	}
	if merged.InstalledBy == "" {
		merged.InstalledBy = auto.InstalledBy
	}
	if merged.Notes == "" {
		merged.Notes = auto.Notes
	}
	if merged.EstimatedTokens == 0 {
		merged.EstimatedTokens = auto.EstimatedTokens
	}
	if merged.SchemaTokens == 0 {
		merged.SchemaTokens = auto.SchemaTokens
	}
	if merged.ToolCount == 0 {
		merged.ToolCount = auto.ToolCount
	}
	if merged.TokenSource == "" {
		merged.TokenSource = auto.TokenSource
	}
	if merged.Bytes == 0 {
		merged.Bytes = auto.Bytes
	}
	if len(merged.EnvKeys) == 0 {
		merged.EnvKeys = auto.EnvKeys
	}
	return merged
}

func normPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return lower
	}
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func loadEnvelope(path string) ([]model.Asset, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var env model.AssetEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, err
	}
	return env.Assets, nil
}

func saveEnvelope(path string, assets []model.Asset) error {
	if assets == nil {
		assets = []model.Asset{}
	}
	env := model.AssetEnvelope{
		SchemaVersion: model.CurrentSchemaVersion,
		UpdatedAt:     model.NowRFC3339(),
		Assets:        assets,
	}
	data, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWrite(path, data)
}

func isSoftwareKind(k model.AssetKind) bool {
	return k == model.KindApp || k == model.KindRuntime || k == model.KindScript || k == model.KindService
}

func isAutoCapturedDraft(a model.Asset) bool {
	for _, t := range a.Tags {
		if strings.EqualFold(strings.TrimSpace(t), "auto-captured") {
			return true
		}
	}
	return false
}

// normConcreteUninstall normalizes specific uninstall commands/paths for auto-capture deduplication
// while ignoring generic placeholder instructions.
func normConcreteUninstall(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	for _, generic := range []string{
		"run the application's uninstaller",
		"remove binary installed by",
		"remove installed skill folder",
		"uninstall via windows installed apps",
	} {
		if strings.HasPrefix(s, generic) {
			return ""
		}
	}
	s = strings.ReplaceAll(s, `\`, `/`)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, `"'`)
	if len(s) < 10 {
		return ""
	}
	return s
}

func atomicWrite(path string, data []byte) error {
	return AtomicWrite(path, data)
}

// AtomicWrite writes data to a temp file in the target directory and atomically renames it into place.
// On Windows, transient sharing violations during concurrent reads/writes are retried with brief backoff.
func AtomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".kitatlas-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	var renameErr error
	maxAttempts := 1
	if runtime.GOOS == "windows" {
		maxAttempts = 6
	}
	delay := 10 * time.Millisecond
	for attempt := 0; attempt < maxAttempts; attempt++ {
		renameErr = os.Rename(tmpName, path)
		if renameErr == nil {
			return nil
		}
		if attempt+1 < maxAttempts {
			time.Sleep(delay)
			delay *= 2
		}
	}
	_ = os.Remove(tmpName)
	return renameErr
}
