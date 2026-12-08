package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/store"
)

const protocolVersion = "2024-11-05"

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve runs the minimal 2-tool KitAtlas MCP server over newline-delimited JSON-RPC stdio.
func Serve(storeHome, version string, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
			continue
		}
		// Notifications have no id and expect no response.
		if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
			continue
		}
		resp := dispatch(storeHome, version, req)
		if req.ID != nil {
			_ = enc.Encode(resp)
		}
	}
	return sc.Err()
}

func dispatch(storeHome, version string, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return okResp(req.ID, map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "kitatlas", "version": version},
		})
	case "ping":
		return okResp(req.ID, map[string]any{})
	case "tools/list":
		return okResp(req.ID, map[string]any{"tools": toolSchemas()})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errResp(req.ID, -32602, "invalid tools/call params")
		}
		return handleToolCall(req.ID, storeHome, params.Name, params.Arguments)
	default:
		return errResp(req.ID, -32601, "method not found: "+req.Method)
	}
}

func toolSchemas() []map[string]any {
	return []map[string]any{
		{
			"name":        "kitatlas_find",
			"description": "Search local tools, runtimes, scripts, MCP servers, plugins, and skills with minimal tokens. Set full=true to include uninstall steps and notes.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":   map[string]any{"type": "string", "description": "Search keywords"},
					"kind":    map[string]any{"type": "string", "description": "Optional kind filter"},
					"harness": map[string]any{"type": "string", "description": "Optional harness filter"},
					"full":    map[string]any{"type": "boolean", "description": "Include uninstall steps, install method, and notes"},
					"limit":   map[string]any{"type": "integer", "description": "Max hits (default 5)"},
				},
			},
		},
		{
			"name":        "kitatlas_register",
			"description": "Register a newly installed local app, runtime, script, MCP, plugin, or skill (with path, usage, and uninstall steps). Env keys ONLY, never secret values.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"name", "path"},
				"properties": map[string]any{
					"name":         map[string]any{"type": "string"},
					"kind":         map[string]any{"type": "string", "description": "runtime|app|script|service|mcp|skill|plugin|rule"},
					"harness":      map[string]any{"type": "string", "description": "Owner harness (default: local)"},
					"path":         map[string]any{"type": "string"},
					"summary":      map[string]any{"type": "string"},
					"usage":        map[string]any{"type": "string"},
					"uninstall":    map[string]any{"type": "string"},
					"method":       map[string]any{"type": "string"},
					"installed_by": map[string]any{"type": "string"},
					"notes":        map[string]any{"type": "string"},
					"tags":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"env_keys":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
	}
}

func handleToolCall(id any, storeHome, name string, rawArgs json.RawMessage) rpcResponse {
	st, err := store.Open(storeHome)
	if err != nil {
		return toolError(id, err.Error())
	}

	switch name {
	case "kitatlas_find":
		var args struct {
			Query   string `json:"query"`
			Kind    string `json:"kind"`
			Harness string `json:"harness"`
			Full    bool   `json:"full"`
			Limit   int    `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if args.Limit <= 0 {
			args.Limit = 5
		}
		assets, err := st.LoadAll()
		if err != nil {
			return toolError(id, err.Error())
		}
		if len(assets) == 0 {
			cfg, _ := st.LoadConfig()
			homeDir, _ := os.UserHomeDir()
			wsDir, _ := os.Getwd()
			if res, serr := scanner.RunAll(context.Background(), scanner.Options{
				HomeDir: homeDir, WorkspaceDir: wsDir, Config: cfg,
			}, scanner.DefaultScanners()); serr == nil {
				assets = res.Assets
			}
		}
		hits, total := engine.Find(assets, engine.FindOptions{
			Query:   args.Query,
			Kind:    args.Kind,
			Harness: args.Harness,
			Limit:   args.Limit,
		})
		compact := engine.ToCompact(args.Query, hits, total, args.Full)
		b, _ := json.Marshal(compact)
		return toolText(id, string(b))

	case "kitatlas_register":
		var args struct {
			Name        string   `json:"name"`
			Kind        string   `json:"kind"`
			Harness     string   `json:"harness"`
			Path        string   `json:"path"`
			Summary     string   `json:"summary"`
			Usage       string   `json:"usage"`
			Uninstall   string   `json:"uninstall"`
			Method      string   `json:"method"`
			InstalledBy string   `json:"installed_by"`
			Notes       string   `json:"notes"`
			Tags        []string `json:"tags"`
			EnvKeys     []string `json:"env_keys"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return toolError(id, "invalid arguments: "+err.Error())
		}
		if strings.TrimSpace(args.Name) == "" || strings.TrimSpace(args.Path) == "" {
			return toolError(id, "name and path are required")
		}
		if args.Kind == "" {
			args.Kind = string(model.KindApp)
		}
		if !model.ValidKind(args.Kind) {
			return toolError(id, "invalid kind: "+args.Kind)
		}
		cfg, _ := st.LoadConfig()
		extraRedact, _ := redact.CompileExtra(cfg.ExtraRedactPatterns)

		cleanPath := strings.TrimSpace(args.Path)
		if !strings.HasPrefix(cleanPath, "http://") && !strings.HasPrefix(cleanPath, "https://") {
			cleanPath = filepath.Clean(cleanPath)
		}
		sum := strings.TrimSpace(args.Summary)
		if sum == "" {
			sum = args.Name + " (" + args.Kind + ")"
		}
		harness := strings.TrimSpace(args.Harness)
		if harness == "" {
			harness = "local"
		}
		asset := model.Asset{
			ID:            model.MakeID(harness, model.AssetKind(args.Kind), args.Name),
			SchemaVersion: model.CurrentSchemaVersion,
			Name:          strings.TrimSpace(args.Name),
			Kind:          model.AssetKind(args.Kind),
			Source:        "manual",
			Harness:       harness,
			Scope:         "global",
			Path:          cleanPath,
			Enabled:       true,
			Summary:       model.TruncateSummary(sum, 140),
			Usage:         strings.TrimSpace(args.Usage),
			Uninstall:     strings.TrimSpace(args.Uninstall),
			InstallMethod: strings.TrimSpace(args.Method),
			InstalledBy:   strings.TrimSpace(args.InstalledBy),
			Notes:         strings.TrimSpace(args.Notes),
			Tags:          args.Tags,
			EnvKeys:       args.EnvKeys,
			UpdatedAt:     model.NowRFC3339(),
		}
		redact.SanitizeAsset(&asset, extraRedact)
		if err := st.UpsertManual(asset); err != nil {
			return toolError(id, err.Error())
		}
		return toolText(id, fmt.Sprintf(`{"ok":true,"id":%q,"path":%q}`, asset.ID, asset.Path))

	default:
		return toolError(id, "unknown tool: "+name)
	}
}

func okResp(id, result any) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func errResp(id any, code int, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}

func toolText(id any, text string) rpcResponse {
	return okResp(id, map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	})
}

func toolError(id any, msg string) rpcResponse {
	return okResp(id, map[string]any{
		"isError": true,
		"content": []map[string]any{{"type": "text", "text": msg}},
	})
}
