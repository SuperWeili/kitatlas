package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/sysprobe"
)

const (
	DefaultRepo = "SuperWeili/kitatlas"
	RepoURL     = "https://github.com/SuperWeili/kitatlas"
	ReleasesURL = "https://github.com/SuperWeili/kitatlas/releases"
	IssuesURL   = "https://github.com/SuperWeili/kitatlas/issues"

	maxDownloadBytes = 50 << 20 // 50 MiB safety cap
)

// Options configures update checking and binary replacement.
type Options struct {
	CurrentVersion     string
	Repo               string
	APIBaseURL         string // Default: https://api.github.com
	BinaryPath         string // Default: current os.Executable()
	GOOS               string // Default: runtime.GOOS
	GOARCH             string // Default: runtime.GOARCH
	HTTPClient         *http.Client
	AllowInsecureLocal bool // Test-only: permits http://127.0.0.1
}

// CheckResult summarizes the latest GitHub Release comparison.
type CheckResult struct {
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	HasUpdate      bool   `json:"has_update"`
	AssetName      string `json:"asset_name,omitempty"`
	AssetURL       string `json:"asset_url,omitempty"`
	ChecksumsURL   string `json:"checksums_url,omitempty"`
	ReleaseURL     string `json:"release_url"`
	PublishedAt    string `json:"published_at,omitempty"`
	ReleaseNotes   string `json:"release_notes,omitempty"`
	Message        string `json:"message"`
}

// ApplyResult summarizes a completed SHA-256-verified binary self-update.
type ApplyResult struct {
	PreviousVersion string `json:"previous_version"`
	NewVersion      string `json:"new_version"`
	Updated         bool   `json:"updated"`
	BinaryPath      string `json:"binary_path,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	ReleaseURL      string `json:"release_url"`
	NeedsRestart    bool   `json:"needs_restart"`
	Message         string `json:"message"`
}

type ghRelease struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Body        string `json:"body"`
	Assets      []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// CheckLatest queries GitHub Releases API (only on explicit user demand) and compares versions.
func CheckLatest(ctx context.Context, opts Options) (CheckResult, error) {
	opts = normalizeOpts(opts)
	endpoint := strings.TrimRight(opts.APIBaseURL, "/") + "/repos/" + opts.Repo + "/releases/latest"
	if err := validateDownloadURL(endpoint, opts.AllowInsecureLocal); err != nil {
		return CheckResult{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return CheckResult{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "kitatlas/"+cleanVer(opts.CurrentVersion))

	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return CheckResult{}, fmt.Errorf("连接 GitHub Releases 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return CheckResult{
			CurrentVersion: cleanVer(opts.CurrentVersion),
			LatestVersion:  cleanVer(opts.CurrentVersion),
			HasUpdate:      false,
			ReleaseURL:     ReleasesURL,
			Message:        "GitHub 仓库暂未发布正式 Release",
		}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return CheckResult{}, fmt.Errorf("GitHub API 返回状态码 %d", resp.StatusCode)
	}

	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel); err != nil {
		return CheckResult{}, fmt.Errorf("解析 Release 响应失败: %w", err)
	}

	cur := cleanVer(opts.CurrentVersion)
	latest := cleanVer(rel.TagName)
	if latest == "" {
		return CheckResult{}, errors.New("未解析到有效版本号")
	}

	ext := "tar.gz"
	if opts.GOOS == "windows" {
		ext = "zip"
	}
	wantAsset := fmt.Sprintf("kitatlas_%s_%s_%s.%s", latest, opts.GOOS, opts.GOARCH, ext)

	var assetURL, checksumsURL string
	for _, a := range rel.Assets {
		if a.Name == wantAsset {
			assetURL = a.BrowserDownloadURL
		} else if a.Name == "checksums.txt" {
			checksumsURL = a.BrowserDownloadURL
		}
	}

	relURL := rel.HTMLURL
	if relURL == "" {
		relURL = ReleasesURL
	}
	hasUpdate := CompareVersions(cur, latest) < 0
	msg := fmt.Sprintf("当前已是最新版本 v%s", cur)
	if hasUpdate {
		msg = fmt.Sprintf("发现新版本 v%s（当前 v%s）", latest, cur)
	}

	notes := strings.TrimSpace(rel.Body)
	if len(notes) > 600 {
		notes = notes[:600] + "..."
	}

	return CheckResult{
		CurrentVersion: cur,
		LatestVersion:  latest,
		HasUpdate:      hasUpdate,
		AssetName:      wantAsset,
		AssetURL:       assetURL,
		ChecksumsURL:   checksumsURL,
		ReleaseURL:     relURL,
		PublishedAt:    rel.PublishedAt,
		ReleaseNotes:   notes,
		Message:        msg,
	}, nil
}

// ApplyUpdate downloads the matching OS/CPU archive, verifies SHA-256 against checksums.txt,
// extracts the binary in pure Go, and atomically replaces the current executable.
func ApplyUpdate(ctx context.Context, opts Options) (ApplyResult, error) {
	opts = normalizeOpts(opts)
	chk, err := CheckLatest(ctx, opts)
	if err != nil {
		return ApplyResult{}, err
	}
	if !chk.HasUpdate {
		return ApplyResult{
			PreviousVersion: chk.CurrentVersion,
			NewVersion:      chk.LatestVersion,
			Updated:         false,
			BinaryPath:      opts.BinaryPath,
			ReleaseURL:      chk.ReleaseURL,
			Message:         chk.Message,
		}, nil
	}
	if chk.AssetURL == "" {
		return ApplyResult{}, fmt.Errorf("未在 v%s Release 中找到适配当前平台的包 (%s)", chk.LatestVersion, chk.AssetName)
	}
	if chk.ChecksumsURL == "" {
		return ApplyResult{}, fmt.Errorf("v%s Release 缺少 checksums.txt，出于安全原因已中止更新", chk.LatestVersion)
	}

	checksumBytes, err := downloadBytes(ctx, opts, chk.ChecksumsURL, 1<<20)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("下载 checksums.txt 失败: %w", err)
	}
	expectedHash, ok := findChecksum(string(checksumBytes), chk.AssetName)
	if !ok {
		return ApplyResult{}, fmt.Errorf("checksums.txt 中未找到 %s 的校验值", chk.AssetName)
	}

	archiveBytes, err := downloadBytes(ctx, opts, chk.AssetURL, maxDownloadBytes)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("下载更新包失败: %w", err)
	}
	sum := sha256.Sum256(archiveBytes)
	actualHash := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actualHash, expectedHash) {
		return ApplyResult{}, fmt.Errorf("SHA-256 校验不匹配（期望 %s，实际 %s），已中止更新", expectedHash, actualHash)
	}

	binName := "kitatlas"
	if opts.GOOS == "windows" {
		binName = "kitatlas.exe"
	}
	var binBytes []byte
	if strings.HasSuffix(chk.AssetName, ".zip") {
		binBytes, err = extractFromZip(archiveBytes, binName)
	} else {
		binBytes, err = extractFromTarGz(archiveBytes, binName)
	}
	if err != nil {
		return ApplyResult{}, fmt.Errorf("解压更新包失败: %w", err)
	}

	targetPath := strings.TrimSpace(opts.BinaryPath)
	if targetPath == "" {
		exe, eerr := os.Executable()
		if eerr != nil {
			return ApplyResult{}, fmt.Errorf("定位当前程序路径失败: %w", eerr)
		}
		if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil && realExe != "" {
			exe = realExe
		}
		targetPath = filepath.Clean(exe)
	}

	if err := replaceBinaryAtomic(targetPath, binBytes); err != nil {
		return ApplyResult{}, fmt.Errorf("替换可执行文件失败: %w", err)
	}

	return ApplyResult{
		PreviousVersion: chk.CurrentVersion,
		NewVersion:      chk.LatestVersion,
		Updated:         true,
		BinaryPath:      targetPath,
		SHA256:          actualHash,
		ReleaseURL:      chk.ReleaseURL,
		NeedsRestart:    true,
		Message:         fmt.Sprintf("已通过 SHA-256 校验更新至 v%s（重启或重载窗口后生效）", chk.LatestVersion),
	}, nil
}

// CompareVersions compares two SemVer strings (e.g. "0.5.0-dev" < "0.5.0" < "0.5.1").
// Returns -1 if a < b, 0 if equal, +1 if a > b.
func CompareVersions(a, b string) int {
	pa, preA := parseSemVer(a)
	pb, preB := parseSemVer(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	if preA == preB {
		return 0
	}
	if preA != "" && preB == "" {
		return -1
	}
	if preA == "" && preB != "" {
		return 1
	}
	if preA < preB {
		return -1
	}
	return 1
}

func parseSemVer(v string) ([3]int, string) {
	s := strings.TrimPrefix(strings.TrimSpace(v), "v")
	pre := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	var out [3]int
	parts := strings.Split(s, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		n, _ := strconv.Atoi(parts[i])
		out[i] = n
	}
	return out, pre
}

func cleanVer(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

func normalizeOpts(opts Options) Options {
	if strings.TrimSpace(opts.Repo) == "" {
		opts.Repo = DefaultRepo
	}
	if strings.TrimSpace(opts.APIBaseURL) == "" {
		opts.APIBaseURL = "https://api.github.com"
	}
	if strings.TrimSpace(opts.GOOS) == "" {
		opts.GOOS = runtime.GOOS
	}
	if strings.TrimSpace(opts.GOARCH) == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.HTTPClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = sysprobe.ResolveHTTPProxy
		tr.TLSHandshakeTimeout = 15 * time.Second
		tr.ResponseHeaderTimeout = 20 * time.Second
		opts.HTTPClient = &http.Client{
			Timeout:   180 * time.Second,
			Transport: tr,
		}
	}
	return opts
}

func validateDownloadURL(raw string, allowLocal bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	if allowLocal && strings.EqualFold(u.Scheme, "http") {
		h := strings.ToLower(u.Hostname())
		if h == "127.0.0.1" || h == "localhost" {
			return nil
		}
	}
	return fmt.Errorf("拒绝非 HTTPS 下载地址: %s", raw)
}

func downloadBytes(ctx context.Context, opts Options, rawURL string, limit int64) ([]byte, error) {
	if err := validateDownloadURL(rawURL, opts.AllowInsecureLocal); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "kitatlas/"+cleanVer(opts.CurrentVersion))
	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("下载文件超过大小限制")
	}
	return data, nil
}

func findChecksum(content, filename string) (string, bool) {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[len(fields)-1], "*")
		if name == filename {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

func extractFromZip(data []byte, wantName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Base(f.Name), wantName) {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, maxDownloadBytes))
		}
	}
	return nil, fmt.Errorf("zip 中未找到 %s", wantName)
}

func extractFromTarGz(data []byte, wantName string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == wantName {
			return io.ReadAll(io.LimitReader(tr, maxDownloadBytes))
		}
	}
	return nil, fmt.Errorf("tar.gz 中未找到 %s", wantName)
}

func replaceBinaryAtomic(targetPath string, binBytes []byte) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".kitatlas-update-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(binBytes); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpName, 0o755)
		if err := os.Rename(tmpName, targetPath); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
		return nil
	}

	// Windows: rename running exe aside to .old, move new binary into place, best-effort remove .old.
	oldPath := targetPath + ".old"
	_ = os.Remove(oldPath)
	hadTarget := false
	if _, err := os.Stat(targetPath); err == nil {
		hadTarget = true
		if err := os.Rename(targetPath, oldPath); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		if hadTarget {
			_ = os.Rename(oldPath, targetPath)
		}
		_ = os.Remove(tmpName)
		return err
	}
	_ = os.Remove(oldPath)
	return nil
}
