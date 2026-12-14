package scanner

import (
	"bufio"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/SuperWeili/kitatlas/internal/model"
)

type watchDirsScanner struct{}

func (watchDirsScanner) ID() string { return "watchdirs" }

var scriptExts = map[string]string{
	".ps1": "powershell -ExecutionPolicy Bypass -File ",
	".sh":  "bash ",
	".py":  "python ",
	".mjs": "node ",
	".js":  "node ",
	".bat": "",
	".cmd": "",
}

var appExts = map[string]bool{
	".exe":      true,
	".appimage": true,
}

func (watchDirsScanner) Scan(ctx context.Context, opts Options) ([]model.Asset, error) {
	if len(opts.Config.WatchDirs) == 0 {
		return nil, nil
	}
	ignores := make(map[string]bool, len(opts.Config.IgnorePatterns))
	for _, p := range opts.Config.IgnorePatterns {
		ignores[strings.ToLower(strings.TrimSpace(p))] = true
	}

	var assets []model.Asset
	for _, wd := range opts.Config.WatchDirs {
		root := filepath.Clean(strings.TrimSpace(wd.Path))
		if root == "" {
			continue
		}
		if _, err := os.Stat(root); err != nil {
			continue
		}
		maxDepth := wd.MaxDepth
		if maxDepth <= 0 {
			maxDepth = 2
		}

		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return nil
			}
			depth := relDepth(root, p)
			if d.IsDir() {
				if depth > 0 && (ignores[strings.ToLower(d.Name())] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				// Recognize macOS .app application bundles as single apps instead of recursing into Contents/.
				if depth > 0 && strings.HasSuffix(strings.ToLower(d.Name()), ".app") {
					if !isNoiseExecutable(d.Name()) {
						name := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
						quotedPath := p
						if strings.ContainsAny(p, " \t") {
							quotedPath = `"` + p + `"`
						}
						kind := wd.Kind
						if kind == "" {
							kind = model.KindApp
						}
						assets = append(assets, model.Asset{
							ID:      model.MakeID("local", kind, name),
							Name:    name,
							Kind:    kind,
							Source:  "auto",
							Harness: "local",
							Scope:   "global",
							Path:    p,
							Enabled: true,
							Summary: "macOS application in " + filepath.Base(root),
							Usage:   "open " + quotedPath,
							Tags:    []string{string(kind), "app"},
						})
					}
					return filepath.SkipDir
				}
				if depth > maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			lowName := strings.ToLower(d.Name())
			if strings.HasSuffix(lowName, ".tmp") || strings.HasSuffix(lowName, ".bak") || strings.HasSuffix(lowName, ".old") {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			kind := wd.Kind
			runner, isScript := scriptExts[ext]
			isApp := appExts[ext]
			var info fs.FileInfo
			if !isScript && !isApp && runtime.GOOS != "windows" && ext == "" {
				if fi, ierr := d.Info(); ierr == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
					info = fi
					isApp = true
				}
			}
			if !isScript && !isApp {
				return nil
			}
			if isApp && isNoiseExecutable(d.Name()) {
				return nil
			}
			if kind == "" {
				if isScript {
					kind = model.KindScript
				} else {
					kind = model.KindApp
				}
			}
			name := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
			quotedPath := p
			if strings.ContainsAny(p, " \t") {
				quotedPath = `"` + p + `"`
			}
			usage := quotedPath
			if isScript && runner != "" {
				usage = runner + quotedPath
			}
			summary := "Local " + string(kind) + " in " + filepath.Base(root)
			if isScript {
				if c := extractScriptComment(p); c != "" {
					summary = c
				}
			}
			if info == nil {
				info, _ = d.Info()
			}
			var size int64
			if info != nil {
				size = info.Size()
			}
			tags := []string{string(kind)}
			if extTag := strings.TrimPrefix(ext, "."); extTag != "" {
				tags = append(tags, extTag)
			}
			assets = append(assets, model.Asset{
				ID:      model.MakeID("local", kind, name),
				Name:    name,
				Kind:    kind,
				Source:  "auto",
				Harness: "local",
				Scope:   "global",
				Path:    p,
				Enabled: true,
				Summary: summary,
				Usage:   usage,
				Tags:    tags,
				Bytes:   size,
			})
			return nil
		})
	}
	return assets, nil
}

func isNoiseExecutable(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, pref := range []string{"unins", "uninstall", "vc_redist", "crashpad", "elevate", "squirrel", "update"} {
		if strings.HasPrefix(low, pref) {
			return true
		}
	}
	return strings.Contains(low, "uninstall") || strings.Contains(low, "crashreporter")
}

func relDepth(root, target string) int {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == "" {
		return 0
	}
	return strings.Count(rel, string(filepath.Separator)) + 1
}

func extractScriptComment(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for i := 0; i < 8 && sc.Scan(); i++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#!") {
			continue
		}
		lower := strings.ToLower(line)
		for _, prefix := range []string{"#", "//", "::", "rem "} {
			if strings.HasPrefix(lower, prefix) {
				c := strings.TrimSpace(line[len(prefix):])
				if utf8.RuneCountInString(c) >= 2 {
					return model.TruncateSummary(c, 120)
				}
			}
		}
		break
	}
	return ""
}
