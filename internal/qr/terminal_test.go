package qr

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRenderTerminal(t *testing.T) {
	pem := "-----BEGIN NEBULA CERTIFICATE-----\nCmAKB3Bob25lLTEK\n-----END NEBULA CERTIFICATE-----"

	plain, err := RenderTerminal(pem, false)
	if err != nil {
		t.Fatalf("RenderTerminal plain failed: %v", err)
	}
	if !strings.ContainsAny(plain, "█▀▄") {
		t.Fatalf("expected half-block QR runes, got:\n%s", plain)
	}
	if strings.Contains(plain, "\x1b[") {
		t.Fatalf("plain output should not contain ANSI escapes")
	}

	lines := strings.Split(strings.TrimSuffix(plain, "\n"), "\n")
	if len(lines) < 10 {
		t.Fatalf("expected >= 10 QR lines, got %d", len(lines))
	}
	wantWidth := utf8.RuneCountInString(lines[0])
	if lines[0] != strings.Repeat(" ", wantWidth) {
		t.Fatalf("expected top quiet zone row of spaces, got %q", lines[0])
	}
	for i, line := range lines {
		if got := utf8.RuneCountInString(line); got != wantWidth {
			t.Fatalf("line %d rune width = %d, want %d", i, got, wantWidth)
		}
		if !strings.HasPrefix(line, "  ") || !strings.HasSuffix(line, "  ") {
			t.Fatalf("line %d missing 2-module left/right quiet zone: %q", i, line)
		}
	}

	ansi, err := RenderTerminal(pem, true)
	if err != nil {
		t.Fatalf("RenderTerminal ansi failed: %v", err)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(ansi, "\n"), "\n") {
		if !strings.HasPrefix(line, "\x1b[30;47m") || !strings.HasSuffix(line, "\x1b[0m") {
			t.Fatalf("expected ANSI black-on-white wrapper on line %q", line)
		}
	}
}

func TestRenderTerminalEmpty(t *testing.T) {
	if _, err := RenderTerminal("", false); err == nil {
		t.Fatal("expected error on empty content")
	}
	if _, err := RenderTerminal("   \n\t ", true); err == nil {
		t.Fatal("expected error on whitespace-only content")
	}
}
