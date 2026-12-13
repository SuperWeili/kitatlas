package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/usage"
)

// HandleOptions configures execution of the two-stage anti-forgetting Hook state machine.
type HandleOptions struct {
	Harness            string
	Event              string
	StoreHome          string
	BinaryPath         string // Pinned executable path so Stop reminders match the exact installed binary.
	PinHome            bool   // When true, include `--home <StoreHome>` in Stop nudge commands to prevent split-brain.
	DisableAutoCapture bool   // For testing pure Stop-nudge flows without direct registry auto-capture.
	OnExtensionChange  func() // Optional callback invoked only on AI extension install/uninstall to keep snapshot fresh.
}

// IncomingPayload is a unified superset of Antigravity, Claude Code, and Codex CLI hook stdin JSON.
type IncomingPayload struct {
	ConversationID     string `json:"conversationId"`
	SessionID          string `json:"session_id"`
	HookEventName      string `json:"hookEventName"`
	Error              string `json:"error"`
	ContinuationActive bool   `json:"continuationActive"`
	StopHookActive     bool   `json:"stop_hook_active"`
	TerminationReason  string `json:"terminationReason"`

	ToolCall *struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`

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
func Handle(opts HandleOptions, stdin io.Reader, stdout io.Writer) error {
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

	pendingDir := filepath.Join(opts.StoreHome, "pending")
	statePath := filepath.Join(pendingDir, safeFileName(convID)+".json")

	switch strings.ToLower(strings.TrimSpace(opts.Event)) {
	case "post-tool", "posttooluse":
		handlePostTool(opts, convID, payload, pendingDir, statePath)
		// Critical invariant: PostToolUse NEVER overwrites command stdout; always emit `{}`.
		return writeEmptyJSON(stdout)

	case "stop":
		resp := handleStop(opts, convID, payload, statePath)
		return writeJSON(stdout, resp)

	default:
		return writeEmptyJSON(stdout)
	}
}

func handlePostTool(opts HandleOptions, convID string, p IncomingPayload, pendingDir, statePath string) {
	if strings.TrimSpace(p.Error) != "" {
		return
	}
	cmd := extractCommand(p)
	if cmd == "" {
		return
	}
	// Record only the normalized leading executable name in a per-conversation shard (<0.5ms, zero secrets).
	_ = usage.AppendHookCommand(opts.StoreHome, convID, opts.Harness, cmd, time.Now().UTC())
	det := ClassifyCommand(cmd)
	switch det.Kind {
	case EventRecorded:
		settlePendingDebt(cmd, convID, pendingDir, statePath)
		return
	case EventInstall:
		if IsAIExtensionEvent(det) {
			if opts.OnExtensionChange != nil {
				opts.OnExtensionChange()
				if !opts.DisableAutoCapture {
					// Extension snapshot was refreshed directly; zero extra AI turns needed!
					return
				}
			}
		} else if !opts.DisableAutoCapture {
			if capRes, err := TryAutoCapture(opts, det); err == nil {
				det.AutoCaptured = true
				if capRes.Resolved {
					det.ResolvedPath = capRes.Path
					if capRes.Root != "" {
						det.InstallRoot = capRes.Root
					}
					// Deterministic path/root resolved & persisted silently: zero-perception complete!
					return
				}
			}
		}
		queuePending(pendingDir, statePath, convID, det)

	case EventUninstall:
		if IsAIExtensionEvent(det) && opts.OnExtensionChange != nil {
			opts.OnExtensionChange()
			if !opts.DisableAutoCapture {
				return
			}
		}
		if !opts.DisableAutoCapture && TryAutoRemove(opts, det) {
			return
		}
		queuePending(pendingDir, statePath, convID, det)
	}
}

func queuePending(pendingDir, statePath, convID string, det Detection) {
	pruneStalePending(pendingDir, 24*time.Hour)
	st := loadPending(statePath, convID)
	for _, existing := range st.Items {
		if existing.Kind == det.Kind && existing.Method == det.Method && existing.Target == det.Target {
			return
		}
	}
	st.Items = append(st.Items, det)
	st.Nudged = false
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = savePendingAtomic(pendingDir, statePath, st)
}

// settlePendingDebt removes ONLY pending entries matched by the `kitatlas add`/`rm` command.
// If the command has no extractable target matching any pending item, it clears the queue to avoid false nagging.
func settlePendingDebt(cmd, convID, pendingDir, statePath string) {
	st := loadPending(statePath, convID)
	if len(st.Items) == 0 {
		_ = os.Remove(statePath)
		return
	}
	targets := ExtractLedgerTargets(cmd)
	if len(targets) == 0 {
		_ = os.Remove(statePath)
		return
	}

	remaining := make([]Detection, 0, len(st.Items))
	matchedAny := false
	for _, item := range st.Items {
		if itemMatchesTargets(item, targets) {
			matchedAny = true
			continue
		}
		remaining = append(remaining, item)
	}

	if !matchedAny || len(remaining) == 0 {
		_ = os.Remove(statePath)
		return
	}
	st.Items = remaining
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = savePendingAtomic(pendingDir, statePath, st)
}

func itemMatchesTargets(item Detection, targets []string) bool {
	itemTarget := strings.ToLower(strings.TrimSpace(item.Target))
	itemBase := strings.ToLower(strings.TrimSuffix(filepath.Base(item.Target), filepath.Ext(item.Target)))
	for _, t := range targets {
		if t == "" || len(t) < 2 {
			continue
		}
		if strings.Contains(itemTarget, t) || strings.Contains(t, itemTarget) {
			return true
		}
		if itemBase != "" && len(itemBase) >= 2 && (strings.Contains(itemBase, t) || strings.Contains(t, itemBase)) {
			return true
		}
	}
	return false
}

func handleStop(opts HandleOptions, convID string, p IncomingPayload, statePath string) map[string]any {
	harness := strings.ToLower(strings.TrimSpace(opts.Harness))
	if p.ContinuationActive || p.StopHookActive {
		return map[string]any{}
	}
	if harness == "antigravity" && p.TerminationReason != "" && p.TerminationReason != "NO_TOOL_CALL" {
		return map[string]any{}
	}

	st := loadPending(statePath, convID)
	if len(st.Items) == 0 || st.Nudged {
		return map[string]any{}
	}

	st.Nudged = true
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = savePendingAtomic(filepath.Dir(statePath), statePath, st)

	reason := buildNudgeReason(opts, harness, st.Items)
	if harness == "antigravity" {
		return map[string]any{
			"decision": "continue",
			"reason":   reason,
		}
	}
	return map[string]any{
		"decision": "block",
		"reason":   reason,
	}
}

func buildNudgeReason(opts HandleOptions, harness string, items []Detection) string {
	bin := strings.TrimSpace(opts.BinaryPath)
	if bin == "" {
		bin = "kitatlas"
	} else if strings.ContainsAny(bin, " \t") {
		bin = `"` + bin + `"`
	}
	homeFlag := ""
	if opts.PinHome && strings.TrimSpace(opts.StoreHome) != "" {
		h := opts.StoreHome
		if strings.ContainsAny(h, " \t") {
			h = `"` + h + `"`
		}
		homeFlag = " --home " + h
	}

	var installs, uninstalls []string
	for _, it := range items {
		if it.Kind == EventUninstall {
			uninstalls = append(uninstalls, it.Target)
			continue
		}
		part := fmt.Sprintf("%s (%s)", it.Target, it.Method)
		if it.InstallRoot != "" {
			part += fmt.Sprintf(" [--root %q]", it.InstallRoot)
		}
		if it.Command != "" {
			part += fmt.Sprintf(" [--install-cmd %q]", it.Command)
		}
		if it.SuggestedUninstall != "" {
			part += fmt.Sprintf(" [--uninstall %q]", it.SuggestedUninstall)
		}
		installs = append(installs, part)
	}

	var msgs []string
	if len(installs) > 0 {
		msgs = append(msgs, fmt.Sprintf(
			"[KitAtlas] Detected unrecorded tool/extension install(s): %s. Before finishing, run `%s add --name ... --kind ... --path ... --root ... --install-cmd ... --usage ... --uninstall ... --method ... --installed-by %s%s` to record its full install receipt (skip only if temporary).",
			strings.Join(installs, "; "), bin, harness, homeFlag,
		))
	}
	if len(uninstalls) > 0 {
		msgs = append(msgs, fmt.Sprintf(
			"[KitAtlas] Detected uninstall(s): %s. If tracked in KitAtlas, run `%s rm <id-or-name>%s` to keep the registry clean.",
			strings.Join(uninstalls, ", "), bin, homeFlag,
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
	if st.ConversationID == "" {
		st.ConversationID = convID
	}
	return st
}

// savePendingAtomic writes pending state via temp file + rename so concurrent tool calls cannot corrupt JSON.
func savePendingAtomic(dir, path string, st pendingState) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pending-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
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
