package sysprobe

import (
	"context"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
)

// ProcessInfo describes a live local OS process associated with an executable path.
type ProcessInfo struct {
	PID            int    `json:"pid"`
	Name           string `json:"name"`
	ExecutablePath string `json:"executable_path"`
	MemoryBytes    int64  `json:"memory_bytes"`
}

// RootResolution describes the true installation root resolved for an Asset.
type RootResolution struct {
	Root        string `json:"root"`
	IsDir       bool   `json:"is_dir"`
	Exists      bool   `json:"exists"`
	IsProtected bool   `json:"is_protected"`
}

var (
	sizeCacheMu sync.RWMutex
	sizeCache   = make(map[string]sizeCacheEntry)

	reLocalWebURL = regexp.MustCompile(`https?://(?:127\.0\.0\.1|localhost):(\d{2,5})(?:/[^\s"'<>)\],;]*)?`)
)

type sizeCacheEntry struct {
	bytes     int64
	dirMtime  int64
	expiresAt time.Time
}

const sizeCacheTTL = 15 * time.Minute

// InvalidateSizeCache clears cached directory size measurements (all or a specific path).
func InvalidateSizeCache(target string) {
	sizeCacheMu.Lock()
	defer sizeCacheMu.Unlock()
	if strings.TrimSpace(target) == "" {
		sizeCache = make(map[string]sizeCacheEntry)
		return
	}
	delete(sizeCache, normKey(target))
}

// ResolveInstallRoot determines the true installation root folder (or single file for scripts/shared bins)
// while strictly protecting OS directories, user home roots, and shared tool folders (e.g. D:\Tools, D:\nvm, D:\gopath).
func ResolveInstallRoot(a model.Asset, homeDir, storeHome string) RootResolution {
	// 1. Honor explicit InstallRoot if provided and safe.
	if explicit := strings.TrimSpace(a.InstallRoot); explicit != "" && !isRemoteURL(explicit) {
		clean := filepath.Clean(explicit)
		fi, err := os.Stat(clean)
		prot := IsProtectedPath(clean, homeDir, storeHome) || IsSharedToolRoot(clean)
		if err == nil {
			return RootResolution{Root: clean, IsDir: fi.IsDir(), Exists: true, IsProtected: prot}
		}
		return RootResolution{Root: clean, IsDir: true, Exists: false, IsProtected: prot}
	}

	raw := strings.TrimSpace(a.Path)
	if raw == "" || isRemoteURL(raw) {
		return RootResolution{}
	}
	clean := filepath.Clean(raw)
	fi, err := os.Stat(clean)
	exists := err == nil
	isDir := exists && fi.IsDir()

	switch a.Kind {
	case model.KindSkill:
		target := clean
		if (exists && !isDir) || strings.EqualFold(filepath.Base(clean), "SKILL.md") {
			target = filepath.Dir(clean)
			if tfi, terr := os.Stat(target); terr == nil {
				exists = true
				isDir = tfi.IsDir()
			} else {
				exists = false
				isDir = true
			}
		}
		return RootResolution{
			Root:        target,
			IsDir:       isDir,
			Exists:      exists,
			IsProtected: IsProtectedPath(target, homeDir, storeHome) || IsSharedToolRoot(target),
		}

	case model.KindPlugin, model.KindMCP, model.KindRule, model.KindScript:
		return RootResolution{
			Root:        clean,
			IsDir:       isDir,
			Exists:      exists,
			IsProtected: IsProtectedPath(clean, homeDir, storeHome) || IsSharedToolRoot(clean),
		}
	}

	// Software / Runtime / Service resolution.
	if isDir {
		return RootResolution{
			Root:        clean,
			IsDir:       true,
			Exists:      true,
			IsProtected: IsProtectedPath(clean, homeDir, storeHome) || IsSharedToolRoot(clean),
		}
	}

	// Entry points to a file (e.g. D:\PhoneBox\app\PhoneBoxAgent.exe, D:\Tools\gh\bin\gh.exe, D:\platform-tools\adb.exe).
	parent := filepath.Dir(clean)
	parentBase := strings.ToLower(filepath.Base(parent))

	// Case A: Nested inside conventional subfolder (bin/, app/, cmd/, libexec/, runtime/).
	if isConventionalSubdir(parentBase) {
		grand := filepath.Dir(parent)
		if !IsProtectedPath(grand, homeDir, storeHome) && !IsSharedToolRoot(grand) {
			if gfi, gerr := os.Stat(grand); gerr == nil && gfi.IsDir() {
				return RootResolution{Root: grand, IsDir: true, Exists: true, IsProtected: false}
			}
			if !exists && grand != parent && filepath.Dir(grand) != grand {
				return RootResolution{Root: grand, IsDir: true, Exists: false, IsProtected: false}
			}
		}
	}

	// Case B: Directly inside a dedicated software folder (e.g. D:\platform-tools\adb.exe).
	if !IsProtectedPath(parent, homeDir, storeHome) && !IsSharedToolRoot(parent) {
		if shouldPromoteToParent(a, clean, parent, exists) {
			if pfi, perr := os.Stat(parent); perr == nil && pfi.IsDir() {
				return RootResolution{Root: parent, IsDir: true, Exists: true, IsProtected: false}
			}
			if !exists {
				return RootResolution{Root: parent, IsDir: true, Exists: false, IsProtected: false}
			}
		}
	}

	return RootResolution{
		Root:        clean,
		IsDir:       false,
		Exists:      exists,
		IsProtected: IsProtectedPath(clean, homeDir, storeHome) || IsSharedToolRoot(clean),
	}
}

func isConventionalSubdir(base string) bool {
	switch base {
	case "bin", "app", "cmd", "libexec", "runtime":
		return true
	default:
		return false
	}
}

func shouldPromoteToParent(a model.Asset, filePath, parent string, fileExists bool) bool {
	// 1. Uninstall notes or setup notes explicitly name the parent directory (e.g. "delete D:\platform-tools").
	if mentionsPath(a.Uninstall, parent) || mentionsPath(a.Notes, parent) {
		return true
	}

	parentBase := strings.ToLower(filepath.Base(parent))
	// 2. Directly under a drive root (e.g. D:\platform-tools) and already verified not protected/shared.
	grand := filepath.Dir(parent)
	if grand != "" && filepath.Dir(grand) == grand && parentBase != "" {
		return true
	}

	// 3. Parent folder name matches asset name or executable stem (e.g. D:\Tools\ripgrep\rg.exe or D:\Tools\ffmpeg\ffmpeg.exe).
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath)))
	nameLower := strings.ToLower(a.Name)
	if len(parentBase) >= 3 && (strings.Contains(nameLower, parentBase) || (len(stem) >= 3 && strings.Contains(parentBase, stem))) {
		return true
	}

	// 4. Dedicated folder heuristic: contains companion libraries / uninstaller / docs when present on disk.
	if fileExists {
		entries, err := os.ReadDir(parent)
		if err == nil && len(entries) >= 2 && len(entries) <= 80 {
			for _, e := range entries {
				ln := strings.ToLower(e.Name())
				if strings.HasSuffix(ln, ".dll") || strings.HasSuffix(ln, ".so") || strings.HasSuffix(ln, ".dylib") ||
					(strings.HasPrefix(ln, "unins") && strings.HasSuffix(ln, ".exe")) ||
					ln == "license" || ln == "license.txt" || ln == "notice.txt" {
					return true
				}
			}
		}
	}
	return false
}

func mentionsPath(text, dir string) bool {
	if strings.TrimSpace(text) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	lt := strings.ToLower(filepath.ToSlash(text))
	ld := strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Clean(dir)), "/"))
	if len(ld) < 4 {
		return false
	}
	idx := strings.Index(lt, ld)
	if idx < 0 {
		return false
	}
	end := idx + len(ld)
	if end < len(lt) {
		ch := lt[end]
		// Ensure boundary so D:\Tools doesn't match D:\Tools\gh when checking D:\Tools.
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' || ch == '/' {
			return false
		}
	}
	return true
}

// IsSharedToolRoot reports whether p is a shared multi-tool container folder that must NEVER be deleted as a whole.
func IsSharedToolRoot(p string) bool {
	sl := strings.TrimRight(strings.ReplaceAll(strings.ToLower(filepath.Clean(strings.TrimSpace(p))), "\\", "/"), "/")
	if sl == "" || sl == "." {
		return true
	}
	// Drive-root level shared containers like D:\Tools, D:\Apps, D:\DevHub, D:\Software, D:\bin, E:\Tools.
	if len(sl) >= 3 && sl[1] == ':' && sl[2] == '/' {
		rest := sl[3:]
		switch rest {
		case "tools", "tool", "bin", "apps", "app", "software", "softwares", "devhub", "dev", "programs", "portable", "runtimes", "sdks", "sdk", "jdk", "jdk17", "idearep", "projects", "work", "workspace":
			return true
		}
	}
	for _, suffix := range []string{
		"/nvm", "/nvm/nodejs", "/gopath", "/gopath/bin", "/.cargo", "/.cargo/bin",
		"/appdata/roaming/npm", "/.local/bin", "/usr/local", "/usr/local/bin", "/opt/homebrew", "/opt/homebrew/bin",
		"/scoop/shims",
	} {
		if sl == suffix || strings.HasSuffix(sl, suffix) {
			return true
		}
	}
	return false
}

// IsProtectedPath reports whether target is an OS directory, drive root, user home root, or harness root.
func IsProtectedPath(target, homeDir, storeHome string) bool {
	clean := filepath.Clean(strings.TrimSpace(target))
	if clean == "" || clean == "." {
		return true
	}
	if strings.HasPrefix(clean, `\\`) || strings.HasPrefix(clean, "//") {
		return true
	}
	// Drive root or filesystem root (e.g. C:\, D:\, /).
	if filepath.Dir(clean) == clean {
		return true
	}

	nt := normKey(clean)
	slLower := strings.TrimRight(strings.ReplaceAll(strings.ToLower(clean), "\\", "/"), "/")
	// Windows drive root checked OS-independently (e.g. "c:", "d:").
	if len(slLower) == 2 && slLower[1] == ':' {
		return true
	}

	// Allow macOS user temporary directories (/var/folders/... and /private/var/folders/...)
	// while still strictly blocking /var itself and system trees (/var/db, /var/log, /var/root, etc.).
	isMacTemp := strings.HasPrefix(slLower, "/var/folders/") || strings.HasPrefix(slLower, "/private/var/folders/")

	for _, prefix := range []string{
		"c:/windows", "c:/program files", "c:/program files (x86)", "c:/programdata",
		"/system", "/library", "/bin", "/sbin", "/usr", "/etc", "/var",
	} {
		if prefix == "/var" && isMacTemp {
			continue
		}
		if slLower == prefix || strings.HasPrefix(slLower, prefix+"/") {
			return true
		}
	}
	if slLower == "c:/users" || slLower == "/users" || slLower == "/home" {
		return true
	}

	if nh := normKey(homeDir); nh != "" {
		ntLow := strings.ToLower(nt)
		nhLow := strings.ToLower(nh)
		if ntLow == nhLow {
			return true
		}
		for _, rel := range []string{
			"desktop", "documents", "downloads", "appdata", "appdata/roaming", "appdata/local",
			".gemini", ".gemini/config", ".gemini/config/skills", ".gemini/config/plugins", ".gemini/antigravity",
			".agents", ".agents/skills", ".agents/plugins",
			".codex", ".codex/skills", ".codex/plugins",
			".claude", ".claude/skills", ".claude/plugins",
			".cursor", ".cursor/skills",
			"scoop", "scoop/apps",
		} {
			if ntLow == nhLow+"/"+rel {
				return true
			}
		}
	}

	if ns := normKey(storeHome); ns != "" && nt == ns {
		return true
	}
	return false
}

// PathUnderRoot reports whether candidate is equal to or strictly inside root (with path separator boundary).
func PathUnderRoot(candidate, root string) bool {
	nc := normKey(candidate)
	nr := normKey(root)
	if nc == "" || nr == "" {
		return false
	}
	return nc == nr || strings.HasPrefix(nc, nr+"/")
}

// DirSizeBytes computes the real disk footprint in bytes of a file or directory, cached for 15m and time-bounded.
func DirSizeBytes(target string, timeout time.Duration) int64 {
	clean := filepath.Clean(strings.TrimSpace(target))
	if clean == "" || clean == "." || isRemoteURL(clean) {
		return 0
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		return 0
	}
	mtime := fi.ModTime().UnixNano()
	key := normKey(clean)
	now := time.Now()

	sizeCacheMu.RLock()
	if ent, ok := sizeCache[key]; ok && now.Before(ent.expiresAt) && ent.dirMtime == mtime {
		sizeCacheMu.RUnlock()
		return ent.bytes
	}
	sizeCacheMu.RUnlock()

	return measureAndCacheSize(clean, fi, timeout)
}

func measureAndCacheSize(clean string, fi os.FileInfo, timeout time.Duration) int64 {
	mtime := fi.ModTime().UnixNano()
	key := normKey(clean)
	var total int64
	if !fi.IsDir() {
		total = fi.Size()
	} else {
		if timeout <= 0 {
			timeout = 250 * time.Millisecond
		}
		deadline := time.Now().Add(timeout)
		count := 0
		_ = filepath.WalkDir(clean, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return nil
			}
			count++
			if count%128 == 0 && time.Now().After(deadline) {
				return fs.SkipAll
			}
			// Never recurse into symlinks / directory junctions.
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				if info, ierr := d.Info(); ierr == nil {
					total += info.Size()
				}
			}
			return nil
		})
	}

	sizeCacheMu.Lock()
	sizeCache[key] = sizeCacheEntry{bytes: total, dirMtime: mtime, expiresAt: time.Now().Add(sizeCacheTTL)}
	sizeCacheMu.Unlock()
	return total
}

// ComputeSizesConcurrent measures multiple paths concurrently with a bounded worker pool.
func ComputeSizesConcurrent(paths []string, workers int, perDirTimeout time.Duration) map[string]int64 {
	uniq := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		k := normKey(p)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		uniq = append(uniq, p)
	}
	out := make(map[string]int64, len(uniq))
	if len(uniq) == 0 {
		return out
	}
	if workers <= 0 {
		workers = 6
	}
	if workers > len(uniq) {
		workers = len(uniq)
	}

	jobs := make(chan string, len(uniq))
	for _, p := range uniq {
		jobs <- p
	}
	close(jobs)

	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				sz := DirSizeBytes(p, perDirTimeout)
				mu.Lock()
				out[normKey(p)] = sz
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}

// ExtractWebURL parses a loopback http(s) URL from asset metadata without performing any network dial.
func ExtractWebURL(a model.Asset) (rawURL string, port string) {
	candidates := make([]string, 0, len(a.Endpoints)+3)
	candidates = append(candidates, a.Endpoints...)
	candidates = append(candidates, a.Usage, a.Notes, a.Path)

	var found string
	for _, text := range candidates {
		m := reLocalWebURL.FindStringSubmatch(text)
		if len(m) >= 2 {
			found = strings.TrimRight(m[0], ".,;)")
			port = m[1]
			break
		}
	}
	if found == "" {
		return "", ""
	}
	u, err := url.Parse(found)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return "", ""
	}
	return found, port
}

// DetectWebURL finds a local loopback web URL in an asset's metadata and probes whether its port is listening right now.
func DetectWebURL(a model.Asset) (rawURL string, alive bool) {
	found, port := ExtractWebURL(a)
	if found == "" || port == "" {
		return "", false
	}
	u, err := url.Parse(found)
	if err == nil && strings.EqualFold(u.Hostname(), "localhost") {
		return found, probeLoopbackDualStack(port, 40*time.Millisecond)
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), 40*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return found, true
	}
	return found, false
}

func probeLoopbackDualStack(port string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	resCh := make(chan bool, 2)
	dialOne := func(host string) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if err == nil {
			_ = conn.Close()
			resCh <- true
			return
		}
		resCh <- false
	}
	go dialOne("127.0.0.1")
	go dialOne("::1")

	for i := 0; i < 2; i++ {
		if <-resCh {
			cancel()
			return true
		}
	}
	return false
}

// ExtractDrive returns the drive label ("D:", "C:") on Windows or root ("/") on POSIX.
func ExtractDrive(p string) string {
	clean := strings.TrimSpace(p)
	if clean == "" || isRemoteURL(clean) {
		return ""
	}
	if len(clean) >= 2 && clean[1] == ':' {
		return strings.ToUpper(clean[:2])
	}
	if strings.HasPrefix(clean, "/") {
		return "/"
	}
	return ""
}

// ExtractLocationBucket groups an install path into a concise human-readable location bucket for the Overview dashboard.
func ExtractLocationBucket(p, homeDir string) string {
	clean := strings.TrimSpace(p)
	if clean == "" || isRemoteURL(clean) {
		return "远程 / URL"
	}
	clean = filepath.Clean(clean)
	sl := filepath.ToSlash(clean)
	nh := normKey(homeDir)
	nc := normKey(clean)

	if nh != "" && strings.HasPrefix(nc, nh+"/") {
		rel := sl[len(filepath.ToSlash(filepath.Clean(homeDir)))+1:]
		parts := strings.Split(rel, "/")
		if len(parts) >= 2 && strings.HasPrefix(parts[0], ".") {
			return "~/" + parts[0] + "/" + parts[1]
		}
		if len(parts) >= 1 {
			return "~/" + parts[0]
		}
		return "~"
	}

	if len(clean) >= 3 && clean[1] == ':' {
		drive := strings.ToUpper(clean[:2])
		rest := strings.TrimPrefix(sl[2:], "/")
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 && strings.EqualFold(parts[0], "Tools") {
			return drive + `\Tools`
		}
		if len(parts) >= 1 && parts[0] != "" {
			return drive + `\`
		}
		return drive + `\`
	}
	return filepath.Dir(clean)
}

// NormKey exposes canonical path normalization for map lookups across packages.
func NormKey(p string) string {
	return normKey(p)
}

func normKey(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	c := filepath.ToSlash(filepath.Clean(p))
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
	}
	return strings.TrimRight(c, "/")
}

func isRemoteURL(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}
