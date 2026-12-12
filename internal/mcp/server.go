package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/ui"
)

const (
	defaultProtocolVersion = "2024-11-05"
	dashboardResourceURI   = "ui://kitatlas/dashboard.html"
	mcpAppMIME             = "text/html;profile=mcp-app"
)

// ServeOptions configures the KitAtlas stdio MCP / MCP App server.
type ServeOptions struct {
	StoreHome      string
	Version        string
	UIOnly         bool // Exposes only the dashboard entrypoint (~35 tokens) + app-only UI bridge (0 model tokens).
	SkipLiveProbes bool // Disables live OS process/disk probing in unit tests.
}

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

// Serve runs the full KitAtlas MCP + MCP App server over newline-delimited JSON-RPC stdio.
func Serve(storeHome, version string, in io.Reader, out io.Writer) error {
	return ServeWithOptions(ServeOptions{
		StoreHome: storeHome,
		Version:   version,
		UIOnly:    false,
	}, in, out)
}

// ServeWithOptions runs the KitAtlas stdio MCP / MCP App server with explicit options.
func ServeWithOptions(opts ServeOptions, in io.Reader, out io.Writer) error {
	uiSrv, err := ui.NewServer(ui.Options{
		StoreHome:      opts.StoreHome,
		Version:        opts.Version,
		NoOpen:         true,
		SkipAutoScan:   opts.SkipLiveProbes,
		SkipLiveProbes: opts.SkipLiveProbes,
	})
	if err != nil {
		return err
	}

	srvCtx, srvCancel := context.WithCancel(context.Background())
	defer srvCancel()

	if !opts.SkipLiveProbes {
		go uiSrv.Warmup(srvCtx)
	}

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	var encMu sync.Mutex
	writeResp := func(resp rpcResponse) {
		encMu.Lock()
		_ = enc.Encode(resp)
		encMu.Unlock()
	}

	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	defer wg.Wait()

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			writeResp(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
			continue
		}
		// Notifications have no id and expect no response.
		if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
			continue
		}
		// Dispatch UI dashboard / app API tool calls concurrently so lightweight RPCs
		// (resources/read, ping, tools/list) are never blocked behind disk/network calls.
		if req.Method == "tools/call" && isConcurrentUITool(req.Params) {
			r := req
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				resp := dispatch(opts, uiSrv, r)
				if r.ID != nil {
					writeResp(resp)
				}
			}()
			continue
		}
		resp := dispatch(opts, uiSrv, req)
		if req.ID != nil {
			writeResp(resp)
		}
	}
	return sc.Err()
}

func isConcurrentUITool(rawParams json.RawMessage) bool {
	var p struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return false
	}
	return p.Name == "kitatlas_dashboard" || p.Name == "kitatlas_app_api"
}

func dispatch(opts ServeOptions, uiSrv *ui.Server, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		proto := defaultProtocolVersion
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
			proto = strings.TrimSpace(p.ProtocolVersion)
		}
		return okResp(req.ID, map[string]any{
			"protocolVersion": proto,
			"capabilities": map[string]any{
				"tools":     map[string]any{},
				"resources": map[string]any{},
			},
			"serverInfo": map[string]any{"name": "kitatlas", "version": opts.Version},
		})

	case "ping":
		return okResp(req.ID, map[string]any{})

	case "resources/list":
		return okResp(req.ID, map[string]any{
			"resources": []map[string]any{
				{
					"uri":         dashboardResourceURI,
					"name":        "KitAtlas Dashboard",
					"description": "Local AI install manager, disk overview, install receipts, and multi-step clean uninstaller.",
					"mimeType":    mcpAppMIME,
					"_meta": map[string]any{
						"ui": map[string]any{
							"prefersBorder": false,
						},
					},
				},
			},
		})

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.URI) == "" {
			return errResp(req.ID, -32602, "invalid resources/read params")
		}
		if strings.TrimSpace(params.URI) != dashboardResourceURI {
			return errResp(req.ID, -32602, "unknown resource uri: "+params.URI)
		}
		return okResp(req.ID, map[string]any{
			"contents": []map[string]any{
				{
					"uri":      dashboardResourceURI,
					"mimeType": mcpAppMIME,
					"text":     string(ui.IndexHTML()),
					"_meta": map[string]any{
						"ui": map[string]any{
							"prefersBorder": false,
						},
					},
				},
			},
		})

	case "tools/list":
		return okResp(req.ID, map[string]any{"tools": toolSchemas(opts.UIOnly)})

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errResp(req.ID, -32602, "invalid tools/call params")
		}
		return handleToolCall(req.ID, opts, uiSrv, params.Name, params.Arguments)

	default:
		return errResp(req.ID, -32601, "method not found: "+req.Method)
	}
}

func toolSchemas(uiOnly bool) []map[string]any {
	tools := []map[string]any{
		{
			"name":        "kitatlas_dashboard",
			"title":       "KitAtlas",
			"description": "Open the KitAtlas local AI install manager dashboard (overview, installed software, usage receipts, and deep uninstall).",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			"_meta": map[string]any{
				"ui": map[string]any{
					"resourceUri": dashboardResourceURI,
				},
				"com.google.antigravity/ui": map[string]any{
					"entrypoints": []map[string]any{
						{"type": "global", "title": "KitAtlas"},
						{"type": "aux_pane", "title": "KitAtlas"},
					},
				},
			},
		},
		{
			"name":        "kitatlas_app_api",
			"title":       "KitAtlas UI Bridge",
			"description": "App-only local bridge for the KitAtlas dashboard UI.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"path"},
				"properties": map[string]any{
					"method": map[string]any{"type": "string", "description": "HTTP verb (GET|POST|DELETE)"},
					"path":   map[string]any{"type": "string", "description": "Internal /api/* path"},
					"body":   map[string]any{"type": "object", "description": "Optional JSON request payload"},
				},
			},
			"_meta": map[string]any{
				"ui": map[string]any{
					"visibility": []string{"app"},
				},
			},
		},
	}

	if !uiOnly {
		tools = append(tools,
			map[string]any{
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
			map[string]any{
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
						"root":         map[string]any{"type": "string"},
						"install_cmd":  map[string]any{"type": "string"},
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
		)
	}
	return tools
}

func handleToolCall(id any, opts ServeOptions, uiSrv *ui.Server, name string, rawArgs json.RawMessage) rpcResponse {
	switch name {
	case "kitatlas_dashboard":
		status, respBytes, err := uiSrv.DispatchAPI(context.Background(), http.MethodGet, "/api/state", nil)
		if err != nil || status >= 400 {
			msg := strings.TrimSpace(string(respBytes))
			if msg == "" && err != nil {
				msg = err.Error()
			}
			return toolError(id, msg)
		}
		var payload map[string]any
		if err := json.Unmarshal(respBytes, &payload); err != nil {
			return toolError(id, "failed to encode dashboard state")
		}
		summary := "KitAtlas dashboard ready."
		if assets, ok := payload["assets"].([]any); ok {
			summary = fmt.Sprintf("KitAtlas dashboard ready (%d indexed items).", len(assets))
		}
		return okResp(id, map[string]any{
			"content":           []map[string]any{{"type": "text", "text": summary}},
			"structuredContent": payload,
		})

	case "kitatlas_app_api":
		var args struct {
			Method string          `json:"method"`
			Path   string          `json:"path"`
			Body   json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return toolError(id, "invalid arguments: "+err.Error())
		}
		var bodyBytes []byte
		trimmed := strings.TrimSpace(string(args.Body))
		if trimmed != "" && trimmed != "null" {
			bodyBytes = []byte(trimmed)
		}
		status, respBytes, err := uiSrv.DispatchAPI(context.Background(), args.Method, args.Path, bodyBytes)
		if err != nil {
			return toolError(id, err.Error())
		}
		var parsed map[string]any
		_ = json.Unmarshal(respBytes, &parsed)
		res := map[string]any{}
		if parsed != nil && status < 400 {
			// Avoid duplicating the full 50 KB JSON inside both content[0].text and structuredContent.
			res["content"] = []map[string]any{{"type": "text", "text": "ok"}}
			res["structuredContent"] = parsed
		} else {
			res["content"] = []map[string]any{{"type": "text", "text": strings.TrimSpace(string(respBytes))}}
			if parsed != nil {
				res["structuredContent"] = parsed
			}
			if status >= 400 {
				res["isError"] = true
			}
		}
		return okResp(id, res)
	}

	st, err := store.Open(opts.StoreHome)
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
		if len(assets) == 0 && !opts.SkipLiveProbes {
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
			Root        string   `json:"root"`
			InstallCmd  string   `json:"install_cmd"`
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
		cleanRoot := strings.TrimSpace(args.Root)
		if cleanRoot != "" && !strings.HasPrefix(cleanRoot, "http://") && !strings.HasPrefix(cleanRoot, "https://") {
			cleanRoot = filepath.Clean(cleanRoot)
		}
		sum := strings.TrimSpace(args.Summary)
		if sum == "" {
			sum = args.Name + " (" + args.Kind + ")"
		}
		harness := strings.TrimSpace(args.Harness)
		if harness == "" {
			harness = "local"
		}
		nowTS := model.NowRFC3339()
		asset := model.Asset{
			ID:            model.MakeID(harness, model.AssetKind(args.Kind), args.Name),
			SchemaVersion: model.CurrentSchemaVersion,
			Name:          strings.TrimSpace(args.Name),
			Kind:          model.AssetKind(args.Kind),
			Source:        "manual",
			Harness:       harness,
			Scope:         "global",
			Path:          cleanPath,
			InstallRoot:   cleanRoot,
			InstallCmd:    strings.TrimSpace(args.InstallCmd),
			InstalledAt:   nowTS,
			Enabled:       true,
			Summary:       model.TruncateSummary(sum, 140),
			Usage:         strings.TrimSpace(args.Usage),
			Uninstall:     strings.TrimSpace(args.Uninstall),
			InstallMethod: strings.TrimSpace(args.Method),
			InstalledBy:   strings.TrimSpace(args.InstalledBy),
			Notes:         strings.TrimSpace(args.Notes),
			Tags:          args.Tags,
			EnvKeys:       args.EnvKeys,
			UpdatedAt:     nowTS,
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
