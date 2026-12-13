package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/session"
)

func TestSyncSessionProvidersWithOptsLogging(t *testing.T) {
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(base, "state", "provider-updates.json")

	claudeScript := `#!/usr/bin/env python3
import json, sys
from pathlib import Path
ver_file = Path(` + `"` + filepath.Join(base, "claude-ver") + `"` + `)
if sys.argv[1:] == ["--version"]:
    print(ver_file.read_text().strip())
    sys.exit(0)
if sys.argv[1:] == ["update"]:
    ver_file.write_text("2.1.341\n")
    sys.exit(0)
sys.exit(1)
`
	if err := os.WriteFile(filepath.Join(base, "claude-ver"), []byte("2.1.339\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(claudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	codexScript := `#!/bin/sh
exit 1
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(codexScript), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "xdg"))
	t.Setenv("FLEET_AGY_APP_DATA_DIR", filepath.Join(base, "agy"))
	t.Setenv("FLEET_SKIP_PROVIDER_UPDATES", "")

	var out, errBuf bytes.Buffer
	cio := &IO{Stdout: &out, Stderr: &errBuf}
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

	syncSessionProvidersWithOpts(cio, "2026-12-13T09:00:00", session.ProviderUpdateOpts{
		StatePath: statePath,
		PathEnv:   binDir + ":/usr/bin:/bin",
		Now:       func() time.Time { return now },
	})

	got := out.String()
	if !strings.Contains(got, "2026-12-13T09:00:00 updated session provider claude (2.1.339 -> 2.1.341)\n") {
		t.Fatalf("expected claude update log, got %q", got)
	}
	if !strings.Contains(got, "2026-12-13T09:00:00 session provider codex update warning:") {
		t.Fatalf("expected codex warning log, got %q", got)
	}
	if strings.Contains(got, "skipped session provider") {
		t.Fatalf("did not expect non-deferred skip log for missing binaries, got %q", got)
	}

	// Second immediate run throttles everything quietly (empty log).
	out.Reset()
	syncSessionProvidersWithOpts(cio, "2026-12-13T09:05:00", session.ProviderUpdateOpts{
		StatePath: statePath,
		PathEnv:   binDir + ":/usr/bin:/bin",
		Now:       func() time.Time { return now.Add(5 * time.Minute) },
	})
	if out.String() != "" {
		t.Fatalf("expected quiet output when throttled, got %q", out.String())
	}
}
