package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// IncomingPayload is a unified superset of Antigravity, Claude Code, and Codex CLI hook stdin JSON.
type IncomingPayload struct {
	// Common / Antigravity fields
	ConversationID     string `json:"conversationId"`
	SessionID          string `json:"session_id"`
	HookEventName      string `json:"hookEventName"`
	Error              string `json:"error"`
	ContinuationActive bool   `json:"continuationActive"`
	StopHookActive     bool   `json:"stop_hook_active"`
	TerminationReason  string `json:"terminationReason"`

	// Antigravity toolCall envelope
	ToolCall *struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`

	// Claude Code / Codex tool_input envelope
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
	Command   string         `json:"command"`
}

type pendingState struct {
	ConversationID string      `json:"conversation_id"`
	UpdatedAt      string      `json:"updated_at"`
	Nudged         bool        `json:"nudged"`
	Items          []Detection `json:"items"`
}

// Handle executes the ultra-fast two-stage Hook state machine and always writes valid JSON to stdout.
// Any internal read/parse error safely falls back to `{}` so the host AI loop is never disrupted.
func Handle(harness, event, storeHome string, stdin io.Reader, stdout io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(stdin, 512*1024))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return writeEmptyJSON(stdout)
	}
	var payload IncomingPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return writeEmptyJSON(stdout)
	}

	convID := strings.TrimSpace(payload.ConversationID)
	if convID == "" {
		convID = strings.TrimSpace(payload.SessionID)
	}
	if convID == "" {
		convID = "default"
	}

	pendingDir := filepath.Join(storeHome, "pending")
	statePath := filepath.Join(pendingDir, safeFileName(convID)+".json")

	switch strings.ToLower(strings.TrimSpace(event)) {
	case "post-tool", "posttooluse":
		handlePostTool(payload, pendingDir, statePath)
		// Critical invariant: PostToolUse NEVER overwrites command stdout; always emit `{}`.
		return writeEmptyJSON(stdout)

	case "stop":
		resp := handleStop(strings.ToLower(strings.TrimSpace(harness)), payload, statePath)
		return writeJSON(stdout, resp)

	default:
		return writeEmptyJSON(stdout)
	}
}

func handlePostTool(p IncomingPayload, pendingDir, statePath string) {
	// Ignore failed commands so we never record a failed installation.
	if strings.TrimSpace(p.Error) != "" {
		return
	}
	cmd := extractCommand(p)
	if cmd == "" {
		return
	}
	det := ClassifyCommand(cmd)
	switch det.Kind {
	case EventRecorded:
		// Agent already recorded/cleaned up via kitatlas add/rm; clear session debt.
		_ = os.Remove(statePath)
		return
	case EventInstall, EventUninstall:
		pruneStalePending(pendingDir, 24*time.Hour)
		st := loadPending(statePath, p.ConversationID)
		for _, existing := range st.Items {
			if existing.Kind == det.Kind && existing.Method == det.Method && existing.Target == det.Target {
				return
			}
		}
		st.Items = append(st.Items, det)
		st.Nudged = false
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_ = savePending(pendingDir, statePath, st)
	}
}

func handleStop(harness string, p IncomingPayload, statePath string) map[string]any {
	// Hard anti-loop guard: never force a second continuation.
	if p.ContinuationActive || p.StopHookActive {
		return map[string]any{}
	}
	// Never block user cancel, errors, or token/invocation limits in Antigravity.
	if harness == "antigravity" && p.TerminationReason != "" && p.TerminationReason != "NO_TOOL_CALL" {
		return map[string]any{}
	}

	st := loadPending(statePath, p.ConversationID)
	if len(st.Items) == 0 || st.Nudged {
		return map[string]any{}
	}

	// Mark nudged before returning so even if the agent declines to run kitatlas add, next Stop exits cleanly.
	st.Nudged = true
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = savePending(filepath.Dir(statePath), statePath, st)

	reason := buildNudgeReason(harness, st.Items)
	if harness == "antigravity" {
		return map[string]any{
			"decision": "continue",
			"reason":   reason,
		}
	}
	// Claude Code & Codex CLI standard Stop block schema
	return map[string]any{
		"decision": "block",
		"reason":   reason,
	}
}

func buildNudgeReason(harness string, items []Detection) string {
	var installs, uninstalls []string
	for _, it := range items {
		if it.Kind == EventUninstall {
			uninstalls = append(uninstalls, it.Target)
			continue
		}
		part := fmt.Sprintf("%s (%s)", it.Target, it.Method)
		if it.SuggestedUninstall != "" {
			part += fmt.Sprintf(" [suggested --uninstall: %q]", it.SuggestedUninstall)
		}
		installs = append(installs, part)
	}

	var msgs []string
	if len(installs) > 0 {
		msgs = append(msgs, fmt.Sprintf(
			"[KitAtlas] Detected unrecorded tool/extension install(s): %s. Before finishing, run `kitatlas add --name ... --kind ... --path ... --usage ... --uninstall ... --method ... --installed-by %s` to record its location, launch usage, and uninstall steps (skip only if temporary).",
			strings.Join(installs, "; "), harness,
		))
	}
	if len(uninstalls) > 0 {
		msgs = append(msgs, fmt.Sprintf(
			"[KitAtlas] Detected uninstall(s): %s. If tracked in KitAtlas, run `kitatlas rm <id-or-name>` to keep the registry clean.",
			strings.Join(uninstalls, ", "),
		))
	}
	return strings.Join(msgs, " ")
}

func extractCommand(p IncomingPayload) string {
	if p.ToolCall != nil && p.ToolCall.Args != nil {
		for _, key := range []string{"CommandLine", "command", "cmd"} {
			if v, ok := p.ToolCall.Args[key].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	if p.ToolInput != nil {
		for _, key := range []string{"command", "CommandLine", "cmd"} {
			if v, ok := p.ToolInput[key].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	return strings.TrimSpace(p.Command)
}

func loadPending(path, convID string) pendingState {
	data, err := os.ReadFile(path)
	if err != nil {
		return pendingState{ConversationID: convID}
	}
	var st pendingState
	if err := json.Unmarshal(data, &st); err != nil {
		return pendingState{ConversationID: convID}
	}
	return st
}

func savePending(dir, path string, st pendingState) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func pruneStalePending(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func safeFileName(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	out := b.String()
	if len(out) > 64 {
		return out[:64]
	}
	return out
}

func writeEmptyJSON(w io.Writer) error {
	_, err := io.WriteString(w, "{}\n")
	return err
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}
