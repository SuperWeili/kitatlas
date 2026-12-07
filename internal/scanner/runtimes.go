package scanner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

func (runtimesScanner) Scan(_ context.Context, _ Options) ([]model.Asset, error) {
	var assets []model.Asset
	seenExec := make(map[string]struct{})

	for _, tool := range curatedTools {
		binPath, err := exec.LookPath(tool.Bin)
		var envKeys []string
		rootDir := ""

		if tool.EnvHint != "" {
			if val := strings.TrimSpace(os.Getenv(tool.EnvHint)); val != "" {
				if st, serr := os.Stat(val); serr == nil && st.IsDir() {
					rootDir = filepath.Clean(val)
					envKeys = append(envKeys, tool.EnvHint)
				}
			}
		}

		if err != nil && rootDir == "" {
			continue
		}

		resolved := binPath
		if binPath != "" {
			if realPath, rerr := filepath.EvalSymlinks(binPath); rerr == nil {
				resolved = realPath
			}
			resolved = filepath.Clean(resolved)
			if _, dup := seenExec[normKey(resolved)]; dup {
				continue
			}
			seenExec[normKey(resolved)] = struct{}{}
		}

		displayPath := resolved
		if displayPath == "" {
			displayPath = rootDir
		}
		// Prefer physical root directory for env-anchored runtimes (e.g., D:\jdk17\jdk-17.0.12, D:\go, D:\nvm)
		// while preserving exact executable invocation in usage.
		usage := tool.Bin + " --version"
		if resolved != "" {
			usage = resolved + " --version"
		}
		if rootDir != "" && tool.EnvHint != "" {
			displayPath = rootDir
			usage = tool.EnvHint + "=" + rootDir + " | " + usage
		}

		assets = append(assets, model.Asset{
			ID:      model.MakeID("local", tool.Kind, tool.Bin),
			Name:    tool.Name,
			Kind:    tool.Kind,
			Source:  "auto",
			Harness: "local",
			Scope:   "system",
			Path:    displayPath,
			Enabled: true,
			Summary: tool.Summary,
			Usage:   usage,
			Tags:    append([]string{}, tool.Tags...),
			EnvKeys: envKeys,
		})
	}
	return assets, nil
}
