package agents

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveHelpersAndSessionLookup(t *testing.T) {
	t.Parallel()
	if !IsWaitingState("waiting_permission") || !IsWaitingState("waiting_question") || IsWaitingState("waiting_process") {
		t.Fatal("unexpected IsWaitingState result")
	}
	if !IsValidStateFilter("waiting") || !IsValidState("closed") || IsValidState("bogus") {
		t.Fatal("unexpected IsValidState/Filter result")
	}
	if got := TruncateRunes("héllo world", 4); got != "héll" {
		t.Fatalf("TruncateRunes = %q, want %q", got, "héll")
	}
	sid, short, err := MakeSessionID("macbook", "claude", "abc!def@123456789")
	if err != nil || short != "abcdef123456" || sid != "macbook:claude:abcdef123456" {
		t.Fatalf("MakeSessionID = (%q, %q, %v)", sid, short, err)
	}
	if got := SlugifyName("  Fix: Auth Bug #42! Next Step ", 3, 20); got != "fix-auth-bug" {
		t.Fatalf("SlugifyName = %q", got)
	}
	if ch, ok := ParseAssistantTarget("assistant:ops"); !ok || ch != "ops" {
		t.Fatalf("ParseAssistantTarget = (%q, %v)", ch, ok)
	}
	if ch, ok := ParseAssistantTarget("assistant"); !ok || ch != "general" {
		t.Fatalf("ParseAssistantTarget default = (%q, %v)", ch, ok)
	}
	if AssistantSessionID("ops") != "assistant:ops" {
		t.Fatalf("unexpected AssistantSessionID")
	}
	if _, err := validateSessionName("all"); err == nil {
		t.Fatal("expected reserved name 'all' rejected")
	}

	hub, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	if _, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "claude", Backend: BackendRex, RawID: "raw-1",
			Name: "shared-name", ExplicitName: true, CWD: "~/ws/app-one", State: "working",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.ApplyNodeEvent("office", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "claude", Backend: BackendRex, RawID: "raw-2",
			Name: "shared-name", ExplicitName: true, CWD: "~/ws/app-two", State: "working",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Ambiguous short name returns 409; device/name disambiguates cleanly.
	if _, err := hub.GetSession("shared-name"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguous 409 error, got %v", err)
	}
	gotOffice, err := hub.GetSession("office/shared-name")
	if err != nil || gotOffice.Device != "office" {
		t.Fatalf("GetSession(office/shared-name) = (%+v, %v)", gotOffice, err)
	}

	// ResolveCallerSession blocks cross-device explicit session and matches CWD for own device.
	otherExplicit := "office/shared-name"
	if _, err := hub.ResolveCallerSession("laptop", "claude", &otherExplicit, ""); err == nil || !strings.Contains(err.Error(), "another device") {
		t.Fatalf("expected cross-device ResolveCallerSession rejection, got %v", err)
	}
	if gotCWD, err := hub.ResolveCallerSession("laptop", "claude", nil, "~/ws/app-one/"); err != nil || gotCWD != "laptop:claude:raw-1" {
		t.Fatalf("ResolveCallerSession by CWD = (%q, %v)", gotCWD, err)
	}
	if fallback, err := hub.ResolveCallerSession("newbox", "codex", nil, ""); err != nil || fallback != "newbox:codex:cli" {
		t.Fatalf("ResolveCallerSession fallback = (%q, %v)", fallback, err)
	}
}
