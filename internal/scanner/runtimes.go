package scanner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/SuperWeili/kitatlas/internal/model"
)

type runtimesScanner struct{}

func (runtimesScanner) ID() string { return "runtimes" }

type curatedTool struct {
	Bin     string
	Name    string
	Kind    model.AssetKind
	Summary string
	Tags    []string
	EnvHint string // Optional env var whose directory points to the real physical root (e.g. JAVA_HOME, GOROOT, NVM_HOME)
}

// High-signal curated developer runtime & CLI list (~25 entries) to prevent OS/consumer app noise.
var curatedTools = []curatedTool{
	{Bin: "node", Name: "Node.js", Kind: model.KindRuntime, Summary: "JavaScript/TypeScript runtime", Tags: []string{"node", "js", "ts"}, EnvHint: "NVM_SYMLINK"},
	{Bin: "nvm", Name: "NVM", Kind: model.KindRuntime, Summary: "Node Version Manager", Tags: []string{"node", "nvm", "version-manager"}, EnvHint: "NVM_HOME"},
	{Bin: "npm", Name: "npm", Kind: model.KindRuntime, Summary: "Node package manager", Tags: []string{"node", "npm", "pkg"}},
	{Bin: "pnpm", Name: "pnpm", Kind: model.KindRuntime, Summary: "Fast disk-efficient Node package manager", Tags: []string{"node", "pnpm", "pkg"}},
	{Bin: "bun", Name: "Bun", Kind: model.KindRuntime, Summary: "All-in-one JavaScript runtime & bundler", Tags: []string{"bun", "js", "ts"}},
	{Bin: "deno", Name: "Deno", Kind: model.KindRuntime, Summary: "Secure JavaScript/TypeScript runtime", Tags: []string{"deno", "js", "ts"}},
	{Bin: "java", Name: "Java (JDK)", Kind: model.KindRuntime, Summary: "Java Development Kit runtime", Tags: []string{"java", "jdk", "jvm"}, EnvHint: "JAVA_HOME"},
	{Bin: "mvn", Name: "Maven", Kind: model.KindApp, Summary: "Java build & dependency tool", Tags: []string{"java", "maven", "build"}},
	{Bin: "gradle", Name: "Gradle", Kind: model.KindApp, Summary: "JVM build automation tool", Tags: []string{"java", "gradle", "build"}},
	{Bin: "go", Name: "Go", Kind: model.KindRuntime, Summary: "Go programming language toolchain", Tags: []string{"go", "golang"}, EnvHint: "GOROOT"},
	{Bin: "python", Name: "Python", Kind: model.KindRuntime, Summary: "Python interpreter runtime", Tags: []string{"python", "py"}},
	{Bin: "python3", Name: "Python 3", Kind: model.KindRuntime, Summary: "Python 3 interpreter runtime", Tags: []string{"python", "py"}},
	{Bin: "uv", Name: "uv", Kind: model.KindApp, Summary: "Ultra-fast Python package & venv manager", Tags: []string{"python", "uv", "pkg"}},
	{Bin: "cargo", Name: "Cargo (Rust)", Kind: model.KindRuntime, Summary: "Rust toolchain & package manager", Tags: []string{"rust", "cargo"}},
	{Bin: "git", Name: "Git", Kind: model.KindApp, Summary: "Distributed version control CLI", Tags: []string{"git", "vcs"}},
	{Bin: "gh", Name: "GitHub CLI", Kind: model.KindApp, Summary: "Official GitHub command-line tool", Tags: []string{"git", "github", "cli"}},
	{Bin: "docker", Name: "Docker", Kind: model.KindService, Summary: "Container runtime & build CLI", Tags: []string{"docker", "container"}},
	{Bin: "kubectl", Name: "kubectl", Kind: model.KindApp, Summary: "Kubernetes cluster CLI", Tags: []string{"k8s", "kubernetes"}},
	{Bin: "ffmpeg", Name: "FFmpeg", Kind: model.KindApp, Summary: "Audio/video processing CLI", Tags: []string{"video", "audio", "media", "ffmpeg"}},
	{Bin: "sqlite3", Name: "SQLite CLI", Kind: model.KindApp, Summary: "SQLite local database shell", Tags: []string{"sql", "sqlite", "db"}},
	{Bin: "psql", Name: "PostgreSQL CLI", Kind: model.KindApp, Summary: "PostgreSQL client shell", Tags: []string{"sql", "postgres", "db"}},
	{Bin: "redis-cli", Name: "Redis CLI", Kind: model.KindApp, Summary: "Redis command-line client", Tags: []string{"redis", "cache", "db"}},
	{Bin: "ollama", Name: "Ollama", Kind: model.KindService, Summary: "Local LLM runner", Tags: []string{"llm", "ai", "ollama"}},
	{Bin: "scoop", Name: "Scoop", Kind: model.KindApp, Summary: "Windows command-line package installer", Tags: []string{"windows", "pkg", "scoop"}},
	{Bin: "brew", Name: "Homebrew", Kind: model.KindApp, Summary: "macOS/Linux package manager", Tags: []string{"macos", "linux", "pkg", "brew"}},
}

func (runtimesScanner) Scan(ctx context.Context, opts Options) ([]model.Asset, error) {
	type probeResult struct {
		asset    *model.Asset
		resolved string
	}
	results := make([]probeResult, len(curatedTools))
	var wg sync.WaitGroup
	var extraPOSIXDirs []string
	if runtime.GOOS != "windows" {
		extraPOSIXDirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}
		if h := strings.TrimSpace(opts.HomeDir); h != "" {
			extraPOSIXDirs = append(extraPOSIXDirs,
				filepath.Join(h, ".local", "bin"),
				filepath.Join(h, "go", "bin"),
				filepath.Join(h, ".cargo", "bin"),
			)
		}
	}

	for idx, tool := range curatedTools {
		wg.Add(1)
		go func(i int, t curatedTool) {
			defer wg.Done()
			if ctx.Err() != nil {
				return
			}
			binPath, err := lookRuntimeBin(t.Bin, extraPOSIXDirs)
			var envKeys []string
			rootDir := ""

			if t.EnvHint != "" {
				if val := strings.TrimSpace(os.Getenv(t.EnvHint)); val != "" {
					if st, serr := os.Stat(val); serr == nil && st.IsDir() {
						rootDir = filepath.Clean(val)
						envKeys = append(envKeys, t.EnvHint)
					}
				}
			}
			if err != nil && rootDir == "" {
				return
			}

			resolved := binPath
			if binPath != "" {
				if realPath, rerr := filepath.EvalSymlinks(binPath); rerr == nil {
					resolved = realPath
				}
				resolved = filepath.Clean(resolved)
			}

			displayPath := resolved
			if displayPath == "" {
				displayPath = rootDir
			}
			usage := t.Bin + " --version"
			if resolved != "" {
				usage = resolved + " --version"
			}
			if rootDir != "" && t.EnvHint != "" {
				displayPath = rootDir
				usage = t.EnvHint + "=" + rootDir + " | " + usage
			}

			a := model.Asset{
				ID:      model.MakeID("local", t.Kind, t.Bin),
				Name:    t.Name,
				Kind:    t.Kind,
				Source:  "auto",
				Harness: "local",
				Scope:   "system",
				Path:    displayPath,
				Enabled: true,
				Summary: t.Summary,
				Usage:   usage,
				Tags:    append([]string{}, t.Tags...),
				EnvKeys: envKeys,
			}
			results[i] = probeResult{asset: &a, resolved: resolved}
		}(idx, tool)
	}
	wg.Wait()

	var assets []model.Asset
	seenExec := make(map[string]struct{}, len(results))
	for _, r := range results {
		if r.asset == nil {
			continue
		}
		if r.resolved != "" {
			key := normKey(r.resolved)
			if _, dup := seenExec[key]; dup {
				continue
			}
			seenExec[key] = struct{}{}
		}
		assets = append(assets, *r.asset)
	}
	return assets, nil
}

func lookRuntimeBin(binName string, extraPOSIXDirs []string) (string, error) {
	binPath, err := exec.LookPath(binName)
	if err == nil && runtime.GOOS == "windows" && isWindowsStorePythonStub(binPath) {
		if realBin := findNonStubInPathWindows(binName); realBin != "" {
			return realBin, nil
		}
		return "", exec.ErrNotFound
	}
	if err != nil && len(extraPOSIXDirs) > 0 {
		for _, dir := range extraPOSIXDirs {
			cand := filepath.Join(dir, binName)
			if fi, serr := os.Stat(cand); serr == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				return cand, nil
			}
		}
	}
	return binPath, err
}

// isWindowsStorePythonStub detects the built-in 0-byte Windows Store redirector aliases
// (%LOCALAPPDATA%\Microsoft\WindowsApps\python.exe / python3.exe) when no real Store Python
// package (PythonSoftwareFoundation.Python.*) is installed alongside them.
func isWindowsStorePythonStub(binPath string) bool {
	sl := strings.ToLower(strings.ReplaceAll(filepath.Clean(strings.TrimSpace(binPath)), `\`, `/`))
	if !strings.HasSuffix(sl, "/microsoft/windowsapps/python.exe") &&
		!strings.HasSuffix(sl, "/microsoft/windowsapps/python3.exe") {
		return false
	}
	fi, err := os.Lstat(binPath)
	if err != nil || fi.IsDir() || fi.Size() != 0 {
		return false
	}
	entries, err := os.ReadDir(filepath.Dir(binPath))
	if err == nil {
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(strings.ToLower(e.Name()), "pythonsoftwarefoundation.python.") {
				return false
			}
		}
	}
	return true
}

func findNonStubInPathWindows(binName string) string {
	exts := []string{".exe", ".cmd", ".bat", ".com"}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		dir = strings.TrimSpace(strings.Trim(dir, `"`))
		if dir == "" {
			continue
		}
		for _, ext := range exts {
			cand := filepath.Join(dir, binName+ext)
			if isWindowsStorePythonStub(cand) {
				continue
			}
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				return cand
			}
		}
	}
	return ""
}
