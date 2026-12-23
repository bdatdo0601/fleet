package system

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readGzipFile(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip.NewReader(%s): %v", path, err)
	}
	defer func() { _ = gz.Close() }()

	data, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("read gzip %s: %v", path, err)
	}
	return data
}

func TestRotateLogFileMissingBelowThresholdAndSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Missing file is a no-op.
	missing := filepath.Join(dir, "missing.log")
	if rotated, err := RotateLogFile(missing, 64, 3); err != nil || rotated {
		t.Fatalf("missing file: rotated=%v err=%v, want false/nil", rotated, err)
	}

	// Below-threshold file is untouched.
	small := filepath.Join(dir, "small.log")
	if err := os.WriteFile(small, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rotated, err := RotateLogFile(small, 64, 3); err != nil || rotated {
		t.Fatalf("small file: rotated=%v err=%v, want false/nil", rotated, err)
	}
	if _, err := os.Stat(small + ".1.gz"); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup for small file: %v", err)
	}

	// Symlinks are refused without touching target.
	target := filepath.Join(dir, "target.log")
	payload := bytes.Repeat([]byte("a"), 128)
	if err := os.WriteFile(target, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if rotated, err := RotateLogFile(link, 64, 3); err == nil || rotated {
		t.Fatalf("expected symlink refusal, got rotated=%v err=%v", rotated, err)
	}
	gotTarget, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(gotTarget, payload) {
		t.Fatalf("symlink target was modified: err=%v len=%d", err, len(gotTarget))
	}
}

func TestRotateLogFileSingleOversizedAndGenerations(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "nebula.log")

	// Exact single rotation preserves full content in .1.gz and truncates live file.
	orig := bytes.Repeat([]byte("line-one\n"), 12) // 108 bytes
	if err := os.WriteFile(logPath, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	rotated, err := RotateLogFile(logPath, 64, 3)
	if err != nil || !rotated {
		t.Fatalf("single rotation failed: rotated=%v err=%v", rotated, err)
	}
	// Note: orig is > maxBytes (108 > 64), so check single rotation with maxBytes >= len first,
	// and check oversized tail capping explicitly below.
	got1 := readGzipFile(t, logPath+".1.gz")
	if !bytes.Equal(got1, orig[len(orig)-64:]) {
		t.Fatalf("oversized single rotation mismatch: got %d bytes, want tail 64 bytes", len(got1))
	}
	info, err := os.Stat(logPath)
	if err != nil || info.Size() != 0 {
		t.Fatalf("expected truncated live log, got size=%d err=%v", info.Size(), err)
	}

	// Oversized flood (> 2*maxBytes) compresses only the newest maxBytes tail.
	flood := append(bytes.Repeat([]byte("OLD!"), 40), bytes.Repeat([]byte("NEW!"), 16)...)
	if err := os.WriteFile(logPath, flood, 0o644); err != nil {
		t.Fatal(err)
	}
	if rotated, err := RotateLogFile(logPath, 64, 3); err != nil || !rotated {
		t.Fatalf("flood rotation failed: rotated=%v err=%v", rotated, err)
	}
	if got := readGzipFile(t, logPath+".1.gz"); !bytes.Equal(got, flood[len(flood)-64:]) {
		t.Fatalf("flood tail mismatch: got %q, want %q", got, flood[len(flood)-64:])
	}

	// Multi-generation shifts (.1 -> .2 -> .3) and never leaves .4.gz.
	gen3 := bytes.Repeat([]byte("G3__"), 16) // 64 bytes
	gen4 := bytes.Repeat([]byte("G4__"), 16) // 64 bytes
	if err := os.WriteFile(logPath, gen3, 0o644); err != nil {
		t.Fatal(err)
	}
	if rotated, err := RotateLogFile(logPath, 64, 3); err != nil || !rotated {
		t.Fatalf("gen3 rotation failed: rotated=%v err=%v", rotated, err)
	}
	if err := os.WriteFile(logPath, gen4, 0o644); err != nil {
		t.Fatal(err)
	}
	if rotated, err := RotateLogFile(logPath, 64, 3); err != nil || !rotated {
		t.Fatalf("gen4 rotation failed: rotated=%v err=%v", rotated, err)
	}

	if got := readGzipFile(t, logPath+".1.gz"); !bytes.Equal(got, gen4) {
		t.Fatalf(".1.gz mismatch: got %q", got)
	}
	if got := readGzipFile(t, logPath+".2.gz"); !bytes.Equal(got, gen3) {
		t.Fatalf(".2.gz mismatch: got %q", got)
	}
	if got := readGzipFile(t, logPath+".3.gz"); !bytes.Equal(got, flood[len(flood)-64:]) {
		t.Fatalf(".3.gz mismatch: got %q", got)
	}
	if _, err := os.Stat(logPath + ".4.gz"); !os.IsNotExist(err) {
		t.Fatalf("expected no .4.gz beyond backups=3, got err=%v", err)
	}
}

func TestRotateLogFileExactContentAndAppendWriter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "live.log")

	writer, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()

	before := strings.Repeat("before-rotation\n", 8) // 128 bytes
	if _, err := writer.WriteString(before); err != nil {
		t.Fatal(err)
	}

	rotated, err := RotateLogFile(logPath, 128, 3)
	if err != nil || !rotated {
		t.Fatalf("RotateLogFile failed: rotated=%v err=%v", rotated, err)
	}
	if got := string(readGzipFile(t, logPath+".1.gz")); got != before {
		t.Fatalf("exact archive mismatch: got %q, want %q", got, before)
	}

	after := "after-rotation-line\n"
	if _, err := writer.WriteString(after); err != nil {
		t.Fatal(err)
	}
	liveBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(liveBytes) != after {
		t.Fatalf("O_APPEND writer left wrong content or NUL hole: got %q, want %q", liveBytes, after)
	}
}

func TestRotateLogFilesBatchAndErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := filepath.Join(dir, "a.log")
	b := filepath.Join(dir, "b.log")
	bad := filepath.Join(dir, "dir.log")

	if err := os.WriteFile(a, bytes.Repeat([]byte("A"), 80), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}

	rotated, err := RotateLogFiles([]string{"", a, b, bad}, 64, 2)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s:", bad)) {
		t.Fatalf("expected joined error for %s, got %v", bad, err)
	}
	if len(rotated) != 1 || rotated[0] != a {
		t.Fatalf("expected only [%s] rotated, got %v", a, rotated)
	}
}
