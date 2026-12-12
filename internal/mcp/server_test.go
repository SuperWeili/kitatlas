package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPServeRegisterAndFind(t *testing.T) {
	storeHome := t.TempDir()
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kitatlas_register","arguments":{"name":"FFmpeg","kind":"app","harness":"local","path":"D:\\Tools\\ffmpeg","usage":"ffmpeg -i in.mp4 --token=sk-proj-secret1234567890 out.mp4","uninstall":"Remove D:\\Tools\\ffmpeg","method":"zip-extract","installed_by":"antigravity","tags":["video","ffmpeg"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"kitatlas_find","arguments":{"query":"ffmpeg","full":false}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"kitatlas_find","arguments":{"query":"ffmpeg","full":true}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := ServeWithOptions(ServeOptions{StoreHome: storeHome, Version: "0.4.1", UIOnly: false, SkipLiveProbes: true}, strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 JSON-RPC responses (notification skipped), got %d:\n%s", len(lines), out.String())
	}

	// Verify initialize declares both tools and resources capabilities.
	if !strings.Contains(lines[0], `"resources"`) || !strings.Contains(lines[0], `"tools"`) {
		t.Fatalf("initialize missing capabilities: %s", lines[0])
	}

	// Full mode exposes 4 tools: kitatlas_dashboard, kitatlas_app_api (app-only), kitatlas_find, kitatlas_register.
	var listResp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil || len(listResp.Result.Tools) != 4 {
		t.Fatalf("expected 4 tools in full mode, got: %s", lines[1])
	}

	// Verify secret scrubbed and full=false omits uninstall while full=true includes it.
	if strings.Contains(out.String(), "sk-proj-secret") {
		t.Fatalf("SECRET LEAKED in MCP output: %s", out.String())
	}
	if strings.Contains(lines[3], "Remove D:") {
		t.Fatalf("full=false should omit uninstall to save tokens: %s", lines[3])
	}
	if !strings.Contains(lines[4], "Remove D:") || !strings.Contains(lines[4], "zip-extract") {
		t.Fatalf("full=true should include uninstall & method: %s", lines[4])
	}
}

func TestMCPAppUIOnlyResourcesAndEntrypoints(t *testing.T) {
	storeHome := t.TempDir()
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"ui://kitatlas/dashboard.html"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"kitatlas_dashboard","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"kitatlas_app_api","arguments":{"method":"GET","path":"/api/state"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := ServeWithOptions(ServeOptions{StoreHome: storeHome, Version: "0.4.1", UIOnly: true, SkipLiveProbes: true}, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeWithOptions error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 responses, got %d:\n%s", len(lines), out.String())
	}

	// Index responses by JSON-RPC id since UI tool calls run concurrently without blocking resources/read.
	byID := make(map[int]string, len(lines))
	for _, ln := range lines {
		var hdr struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal([]byte(ln), &hdr); err == nil {
			byID[hdr.ID] = ln
		}
	}

	// 1. resources/list & resources/read serve text/html;profile=mcp-app
	if !strings.Contains(byID[2], `"ui://kitatlas/dashboard.html"`) || !strings.Contains(byID[2], `"text/html;profile=mcp-app"`) {
		t.Fatalf("unexpected resources/list: %s", byID[2])
	}
	if !strings.Contains(byID[3], `"text/html;profile=mcp-app"`) || !strings.Contains(byID[3], "<!doctype html>") {
		t.Fatalf("unexpected resources/read: %s", byID[3])
	}

	// 2. UIOnly mode exposes exactly 2 tools: kitatlas_dashboard (global + aux_pane) and kitatlas_app_api (visibility: ["app"])
	var listResp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(byID[4]), &listResp); err != nil || len(listResp.Result.Tools) != 2 {
		t.Fatalf("expected 2 tools in ui-only mode, got: %s", byID[4])
	}
	if !strings.Contains(byID[4], `"type":"global"`) || !strings.Contains(byID[4], `"type":"aux_pane"`) || !strings.Contains(byID[4], `"visibility":["app"]`) {
		t.Fatalf("missing Antigravity entrypoints or app-only visibility: %s", byID[4])
	}

	// 3. tools/call kitatlas_dashboard and kitatlas_app_api both return structuredContent with overview,
	//    and kitatlas_app_api avoids duplicating the full JSON in content[0].text.
	if !strings.Contains(byID[5], `"structuredContent"`) || !strings.Contains(byID[5], `"overview"`) {
		t.Fatalf("kitatlas_dashboard missing structuredContent: %s", byID[5])
	}
	if !strings.Contains(byID[6], `"structuredContent"`) || !strings.Contains(byID[6], `"overview"`) {
		t.Fatalf("kitatlas_app_api /api/state missing structuredContent: %s", byID[6])
	}
	if !strings.Contains(byID[6], `"text":"ok"`) {
		t.Fatalf("kitatlas_app_api should compact content[0].text to \"ok\" to avoid 2x IPC bloat, got: %s", byID[6])
	}
}
