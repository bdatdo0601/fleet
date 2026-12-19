package session

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestClaudeTranscriptArchivedAndArchiveWrite(t *testing.T) {
	cfgDir := t.TempDir()
	desktopDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	t.Setenv("FLEET_CLAUDE_DESKTOP_DIR", desktopDir)

	const id1 = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1"
	const id2 = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee2"
	projDir := filepath.Join(cfgDir, "projects", "-tmp-app")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tp1 := filepath.Join(projDir, id1+".jsonl")
	if err := os.WriteFile(tp1, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ClaudeTranscriptArchived(id1, tp1) {
		t.Fatal("expected unarchived session to return false")
	}
	if err := ArchiveClaudeTranscript(id1, tp1); err != nil {
		t.Fatalf("ArchiveClaudeTranscript: %v", err)
	}
	if !ClaudeTranscriptArchived(id1, "") {
		t.Fatal("expected archived.json to mark session archived")
	}
	// Unarchiving (archived: false) must clear it.
	if err := os.WriteFile(filepath.Join(projDir, id1, "archived.json"), []byte(`{"archived":false,"at":"2026-12-19T12:01:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ClaudeTranscriptArchived(id1, tp1) {
		t.Fatal("expected archived:false to return false")
	}

	// Fallback to Claude Desktop session metadata file.
	sessFolder := filepath.Join(desktopDir, "acct-1", "org-1")
	if err := os.MkdirAll(sessFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessFolder, "local_abc.json"), []byte(`{"cliSessionId":"`+id2+`","isArchived":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !ClaudeTranscriptArchived(id2, "") {
		t.Fatal("expected Claude Desktop local_*.json isArchived=true to return true")
	}
}

func TestHasCodexBindingAndArchivedOnDisk(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)

	repo := t.TempDir()
	const tid = "01961111-1234-7000-8000-0000000000c1"
	if HasCodexBindingForThreadOrUnclaimedDir(tid, repo) {
		t.Fatal("expected no binding initially")
	}
	bBytes, _ := json.Marshal(CodexManagedBinding{
		Name:      "rex-codex-1",
		Backend:   "rex",
		Directory: repo,
		PID:       os.Getpid(),
		CreatedAt: 100,
	})
	bindingsDir := codexBindingsDir()
	if err := os.MkdirAll(bindingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindingsDir, "rex-codex-1.json"), bBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasCodexBindingForThreadOrUnclaimedDir(tid, repo) {
		t.Fatal("expected unclaimed binding in repo to match")
	}

	// state_5.sqlite archived=1 should be detected even when transcriptPath is empty.
	dbPath := filepath.Join(codexHome, "state_5.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, archived INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO threads(id, archived) VALUES (?, 1)`, tid); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	if !CodexThreadArchivedOnDisk(tid, "") {
		t.Fatal("expected state_5.sqlite archived=1 to be detected")
	}
}
