package uninstaller

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
)

// ToggleResult reports the outcome of an in-place MCP enable/disable toggle.
type ToggleResult struct {
	AssetID    string `json:"asset_id"`
	AssetName  string `json:"asset_name"`
	Enabled    bool   `json:"enabled"`
	ConfigPath string `json:"config_path"`
	BackupPath string `json:"backup_path,omitempty"`
	Message    string `json:"message"`
}

// ToggleMCP toggles an MCP server in-place inside its native JSON or TOML config file without ever
// copying secrets or credentials into KitAtlas storage.
func ToggleMCP(a model.Asset, enable bool) (ToggleResult, error) {
	if a.Kind != model.KindMCP {
		return ToggleResult{}, fmt.Errorf("only MCP assets support enable/disable toggle")
	}
	if !enable && strings.Contains(strings.ToLower(strings.TrimSpace(a.Name)), "kitatlas") {
		return ToggleResult{}, fmt.Errorf("KitAtlas 自身 MCP 服务受保护，无法在看板内停用")
	}
	cfgPath := filepath.Clean(strings.TrimSpace(a.Path))
	if cfgPath == "" || cfgPath == "." {
		return ToggleResult{}, fmt.Errorf("未定位到该 MCP 的配置文件")
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return ToggleResult{}, fmt.Errorf("读取配置文件失败: %w", err)
	}
	bakPath, err := ensureBackup(cfgPath, raw)
	if err != nil {
		return ToggleResult{}, err
	}

	var updated []byte
	switch strings.ToLower(filepath.Ext(cfgPath)) {
	case ".json":
		updated, err = toggleMCPInJSON(raw, a.Name, enable)
	case ".toml":
		updated, err = toggleMCPInTOML(raw, a.Name, enable)
	default:
		return ToggleResult{}, fmt.Errorf("暂仅支持 JSON / TOML 格式的 MCP 配置切换")
	}
	if err != nil {
		return ToggleResult{}, err
	}
	if err := atomicWrite(cfgPath, updated); err != nil {
		return ToggleResult{}, err
	}

	actionCN := "已停用"
	if enable {
		actionCN = "已启用"
	}
	return ToggleResult{
		AssetID:    a.ID,
		AssetName:  a.Name,
		Enabled:    enable,
		ConfigPath: cfgPath,
		BackupPath: bakPath,
		Message:    fmt.Sprintf("%s MCP「%s」（原配置参数已完整保留）", actionCN, a.Name),
	}, nil
}

// toggleMCPInJSON preserves all sibling top-level keys and every server field (including local env vars)
// while updating only the target server's "disabled" boolean flag in place.
func toggleMCPInJSON(data []byte, serverName string, enable bool) ([]byte, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("invalid JSON config: %w", err)
	}
	rawServers, ok := root["mcpServers"]
	if !ok {
		return nil, fmt.Errorf("mcpServers key not found in JSON")
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(rawServers, &servers); err != nil {
		return nil, fmt.Errorf("invalid mcpServers object: %w", err)
	}

	foundKey := ""
	for k := range servers {
		if k == serverName || strings.EqualFold(k, serverName) {
			foundKey = k
			break
		}
	}
	if foundKey == "" {
		return nil, fmt.Errorf("MCP server %q not found in JSON", serverName)
	}

	var entry map[string]json.RawMessage
	if err := json.Unmarshal(servers[foundKey], &entry); err != nil {
		return nil, fmt.Errorf("invalid MCP entry %q: %w", foundKey, err)
	}
	if enable {
		delete(entry, "disabled")
	} else {
		entry["disabled"] = json.RawMessage("true")
	}

	encEntry, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	servers[foundKey] = encEntry

	encServers, err := json.Marshal(servers)
	if err != nil {
		return nil, err
	}
	root["mcpServers"] = encServers

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// toggleMCPInTOML sets `enabled = true|false` inside [mcp_servers.<name>] while preserving comments & sibling sections.
func toggleMCPInTOML(data []byte, serverName string, enable bool) ([]byte, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")

	targetVal := "false"
	if enable {
		targetVal = "true"
	}

	secStart := -1
	secEnd := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "[[") {
			if end := strings.IndexByte(trimmed, ']'); end > 1 {
				header := strings.TrimSpace(trimmed[1:end])
				parts := splitTOMLKeyPath(header)
				isExact := len(parts) == 2 && parts[0] == "mcp_servers" && (parts[1] == serverName || strings.EqualFold(parts[1], serverName))
				if isExact && secStart < 0 {
					secStart = i
					continue
				}
				if secStart >= 0 {
					secEnd = i
					break
				}
			}
		}
	}
	if secStart < 0 {
		return nil, fmt.Errorf("MCP server %q not found in TOML", serverName)
	}

	replaced := false
	for i := secStart + 1; i < secEnd; i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "#") || t == "" {
			continue
		}
		if eq := strings.IndexByte(t, '='); eq > 0 {
			key := strings.TrimSpace(t[:eq])
			if key == "enabled" {
				lines[i] = "enabled = " + targetVal
				replaced = true
				break
			}
		}
	}
	if !replaced {
		insertAt := secStart + 1
		updated := make([]string, 0, len(lines)+1)
		updated = append(updated, lines[:insertAt]...)
		updated = append(updated, "enabled = "+targetVal)
		updated = append(updated, lines[insertAt:]...)
		lines = updated
	}

	res := strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
	return []byte(res), nil
}
