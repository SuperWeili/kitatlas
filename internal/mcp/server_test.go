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
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kitatlas_register","arguments":{"name":"FFmpeg","kind":"app","harness":"local","path":"D:\\Tools\\ffmpeg","usage":"ffmpeg -i in.mp4 --token=sk-proj-secret1234567890 out.mp4","uninstall":"Remove D:\\Tools\\ffmpeg","method":"zip-extract","installed_by":"antigravity","tags":["video","ffmpeg"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"kitatlas_find","arguments":{"query":"ffmpeg","full":false}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"kitatlas_find","arguments":{"query":"ffmpeg","full":true}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := Serve(storeHome, "0.2.0", strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 JSON-RPC responses (notification skipped), got %d:\n%s", len(lines), out.String())
	}

	// Verify tools/list exposes exactly 2 lean tools.
	var listResp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil || len(listResp.Result.Tools) != 2 {
		t.Fatalf("expected 2 tools, got: %s", lines[1])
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
