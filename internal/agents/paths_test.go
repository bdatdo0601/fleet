package agents

import (
	"testing"
)

func TestPathHelpers(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/", ""},
		{"relative/dir", ""},
		{"~/../escape", ""},
		{"~", "~"},
		{"~/workspace/fleet/", "~/workspace/fleet"},
		{"/Users/alice/workspace/fleet/", "/Users/alice/workspace/fleet"},
	} {
		if got := NormalizeTrackedPath(tc.in); got != tc.want {
			t.Errorf("NormalizeTrackedPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got := ToTildePath("/Users/alice/workspace/fleet"); got != "~/workspace/fleet" {
		t.Errorf("ToTildePath(/Users/...) = %q", got)
	}
	if got := ToTildePath("/home/alice/src/app"); got != "~/src/app" {
		t.Errorf("ToTildePath(/home/...) = %q", got)
	}
	if got := ToTildePath("/opt/app"); got != "" {
		t.Errorf("ToTildePath(/opt/app) = %q, want empty", got)
	}

	if got := WorkspaceSubpath("~/workspace", "/Users/alice/workspace/fleet"); got != "fleet" {
		t.Errorf("WorkspaceSubpath tilde->abs = %q", got)
	}
	if got := WorkspaceSubpath("/Users/alice/src", "~/src/api"); got != "api" {
		t.Errorf("WorkspaceSubpath abs->tilde = %q", got)
	}
	if got := WorkspaceSubpath("~/workspace", "/Users/alice/other/fleet"); got != "" {
		t.Errorf("WorkspaceSubpath outside = %q, want empty", got)
	}
	if got := RepoNameFromPath("~/workspace/my-app/"); got != "my-app" {
		t.Errorf("RepoNameFromPath = %q", got)
	}
}

func TestTrackedPathsHeartbeatAndTildeDedup(t *testing.T) {
	hub := openTestHub(t)

	// 1. Spawn/config records ~/workspace/fleet on laptop.
	if err := hub.RecordPath("laptop", "~/workspace/fleet", "fleet", "spawn", true); err != nil {
		t.Fatal(err)
	}

	// 2. Node event from laptop arrives with resolved /Users/alice/workspace/fleet -> upgrades row without duplicating.
	if _, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "claude",
			RawID:   "sess-1",
			CWD:     "/Users/alice/workspace/fleet/",
			Repo:    "fleet",
			State:   "working",
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Repeated event for same session+cwd does NOT inflate use_count.
	if _, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "claude",
			RawID:   "sess-1",
			CWD:     "/Users/alice/workspace/fleet",
			Repo:    "fleet",
			State:   "idle",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Another spawn with ~/workspace/fleet matches the upgraded absolute row.
	if err := hub.RecordPath("laptop", "~/workspace/fleet", "fleet", "spawn", true); err != nil {
		t.Fatal(err)
	}

	paths, err := hub.ListPaths("laptop", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 {
		t.Fatalf("expected 1 unified path row, got %+v", paths)
	}
	if paths[0].Path != "/Users/alice/workspace/fleet" || paths[0].TildePath != "~/workspace/fleet" || paths[0].Repo != "fleet" || paths[0].UseCount != 2 {
		t.Fatalf("unexpected tracked path row: %+v", paths[0])
	}

	// Delete via tilde alias removes the absolute row.
	deleted, err := hub.DeletePath("laptop", "~/workspace/fleet")
	if err != nil || !deleted {
		t.Fatalf("expected DeletePath via tilde to succeed, deleted=%v err=%v", deleted, err)
	}
	if after, _ := hub.ListPaths("laptop", ""); len(after) != 0 {
		t.Fatalf("expected empty paths after delete, got %+v", after)
	}
}
