package session

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const maxClaudeArchiveFileBytes = 64 * 1024

type claudeArchivedMark struct {
	Archived bool   `json:"archived"`
	At       string `json:"at,omitempty"`
	By       string `json:"by,omitempty"`
}

func claudeConfigDir() string {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); v != "" {
		return filepath.Clean(v)
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}

func claudeDesktopSessionsDir() string {
	if v := strings.TrimSpace(os.Getenv("FLEET_CLAUDE_DESKTOP_DIR")); v != "" {
		return filepath.Clean(v)
	}
	if runtime.GOOS != "darwin" {
		return ""
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, "Library", "Application Support", "Claude", "claude-code-sessions")
}

func isRegularNoSymlink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

func readClaudeArchivedMarkFile(path string) (claudeArchivedMark, bool) {
	if !isRegularNoSymlink(path) {
		return claudeArchivedMark{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return claudeArchivedMark{}, false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxClaudeArchiveFileBytes))
	if err != nil {
		return claudeArchivedMark{}, false
	}
	var mark claudeArchivedMark
	if json.Unmarshal(raw, &mark) != nil {
		return claudeArchivedMark{}, false
	}
	return mark, true
}

func resolveClaudeProjectSessionDir(sessionID, transcriptPath string) string {
	if ValidateUUID(sessionID) != nil {
		return ""
	}
	cfgDir := claudeConfigDir()
	if cfgDir == "" {
		return ""
	}
	projectsDir := filepath.Join(cfgDir, "projects")
	if tp := strings.TrimSpace(transcriptPath); tp != "" {
		clean := filepath.Clean(tp)
		if strings.HasPrefix(clean, projectsDir+string(filepath.Separator)) && filepath.Base(clean) == sessionID+".jsonl" {
			return strings.TrimSuffix(clean, ".jsonl")
		}
	}
	matches, _ := filepath.Glob(filepath.Join(projectsDir, "*", sessionID+".jsonl"))
	for _, m := range matches {
		if isRegularNoSymlink(m) {
			return strings.TrimSuffix(m, ".jsonl")
		}
	}
	markMatches, _ := filepath.Glob(filepath.Join(projectsDir, "*", sessionID, "archived.json"))
	for _, m := range markMatches {
		if isRegularNoSymlink(m) {
			return filepath.Dir(m)
		}
	}
	return ""
}

func claudeDesktopSessionArchived(sessionID string) bool {
	root := claudeDesktopSessionsDir()
	if root == "" {
		return false
	}
	matches, _ := filepath.Glob(filepath.Join(root, "*", "*", "local_*.json"))
	for _, p := range matches {
		if !isRegularNoSymlink(p) {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		raw, rErr := io.ReadAll(io.LimitReader(f, 512*1024))
		_ = f.Close()
		if rErr != nil {
			continue
		}
		var rec struct {
			CLISessionID string `json:"cliSessionId"`
			IsArchived   bool   `json:"isArchived"`
		}
		if json.Unmarshal(raw, &rec) == nil && rec.CLISessionID == sessionID && rec.IsArchived {
			return true
		}
	}
	return false
}

// ClaudeTranscriptArchived reports whether Claude Desktop/SDK marked sessionID as archived.
func ClaudeTranscriptArchived(sessionID, transcriptPath string) bool {
	if ValidateUUID(sessionID) != nil {
		return false
	}
	if dir := resolveClaudeProjectSessionDir(sessionID, transcriptPath); dir != "" {
		if mark, ok := readClaudeArchivedMarkFile(filepath.Join(dir, "archived.json")); ok {
			return mark.Archived
		}
	}
	return claudeDesktopSessionArchived(sessionID)
}

func isValidClaudeUUID(s string) bool {
	return ValidateUUID(s) == nil
}

// ArchiveClaudeTranscript writes Claude's per-session archived.json mark when a matching
// local transcript exists so Claude.app also reflects sessions closed from Fleet.
func ArchiveClaudeTranscript(sessionID, transcriptPath string) error {
	if !isValidClaudeUUID(sessionID) {
		return nil
	}
	dir := resolveClaudeProjectSessionDir(sessionID, transcriptPath)
	if dir == "" {
		return nil
	}
	markPath := filepath.Join(dir, "archived.json")
	if existing, ok := readClaudeArchivedMarkFile(markPath); ok && existing.Archived {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(claudeArchivedMark{
		Archived: true,
		At:       time.Now().UTC().Format(time.RFC3339),
		By:       "fleet",
	})
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(markPath, append(data, '\n'), 0o600, nil, nil)
	return err
}

// ManagedClaudeSessionIDs snapshots live Rex/tmux Claude conversation UUIDs before kill/kill-all removes state files.
func ManagedClaudeSessionIDs(name string) []string {
	return ManagedClaudeSessionIDsContext(context.Background(), name)
}

// ManagedClaudeSessionIDsContext snapshots live Rex/tmux Claude conversation UUIDs using ctx for tmux subprocess calls.
func ManagedClaudeSessionIDsContext(ctx context.Context, name string) []string {
	spec, err := GetSpec(HarnessClaude)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && ValidateUUID(id) == nil && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	rDir := rexStateDir(spec.Name)
	if name != "" {
		if ValidateName(name) == nil {
			if st, ok := readTrackedStateFile(filepath.Join(rDir, name+".json")); ok {
				addID(st.ID)
			}
			if tmuxPane := tmuxShowPaneOptionCtx(ctx, "="+spec.Prefix+name+":", spec.PaneOption); tmuxPane != "" {
				if st, ok := parseTrackedState(tmuxPane); ok {
					addID(st.ID)
				}
			}
		}
		return ids
	}
	if entries, err := os.ReadDir(rDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			if st, ok := readTrackedStateFile(filepath.Join(rDir, ent.Name())); ok {
				addID(st.ID)
			}
		}
	}
	for _, sess := range tmuxListSessionsCtx(ctx) {
		if !strings.HasPrefix(sess, spec.Prefix) {
			continue
		}
		panes, pErr := tmuxListPanesCtx(ctx, "="+sess)
		if pErr != nil {
			continue
		}
		for _, p := range panes {
			if st, ok := parseTrackedState(tmuxShowPaneOptionCtx(ctx, p.ID, spec.PaneOption)); ok {
				addID(st.ID)
			}
		}
	}
	return ids
}
