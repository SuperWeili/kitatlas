package scanner

import (
	"bufio"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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
		baseDepth := pathDepth(root)

		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return nil
			}
			depth := pathDepth(p) - baseDepth
			if d.IsDir() {
				if depth > 0 && (ignores[strings.ToLower(d.Name())] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				if depth > maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			kind := wd.Kind
			runner, isScript := scriptExts[ext]
			isApp := appExts[ext]
			if !isScript && !isApp {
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
			usage := p
			if isScript && runner != "" {
				usage = runner + p
			}
			summary := "Local " + string(kind) + " in " + filepath.Base(root)
			if isScript {
				if c := extractScriptComment(p); c != "" {
					summary = c
				}
			}
			info, _ := d.Info()
			var size int64
			if info != nil {
				size = info.Size()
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
				Tags:    []string{string(kind), strings.TrimPrefix(ext, ".")},
				Bytes:   size,
			})
			return nil
		})
	}
	return assets, nil
}

func pathDepth(p string) int {
	clean := filepath.Clean(p)
	return strings.Count(clean, string(filepath.Separator))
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
		for _, prefix := range []string{"#", "//", "::", "REM "} {
			if strings.HasPrefix(line, prefix) {
				c := strings.TrimSpace(strings.TrimPrefix(line, prefix))
				if len(c) >= 4 {
					return model.TruncateSummary(c, 120)
				}
			}
		}
		break
	}
	return ""
}
