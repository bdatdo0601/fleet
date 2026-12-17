package agents

import (
	"testing"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestNormalizeGitRemoteWebURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"git@github.com:org/repo.git", "https://github.com/org/repo"},
		{"git@gitlab.com:group/sub/repo.git", "https://gitlab.com/group/sub/repo"},
		{"ssh://git@github.com/org/repo.git", "https://github.com/org/repo"},
		{"ssh://git@github.com:22/org/repo.git", "https://github.com/org/repo"},
		{"https://oauth2:secret-token@github.com/org/repo.git", "https://github.com/org/repo"},
		{"https://github.com/org/repo/", "https://github.com/org/repo"},
		{"http://github.com/org/repo", ""},
		{"file:///tmp/repo", ""},
		{"git://github.com/org/repo.git", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeGitRemoteWebURL(tc.in); got != tc.want {
			t.Fatalf("NormalizeGitRemoteWebURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildSessionDerivedLinksAndAddSessionLinks(t *testing.T) {
	t.Parallel()
	digest := &TurnDigest{
		TurnNumber:     2,
		UserPrompt:     "Please review https://github.com/org/repo/pull/155",
		FinalAssistant: "Updated PR; also filed https://github.com/org/repo/issues/19",
	}
	derived := BuildSessionDerivedLinks("git@github.com:org/repo.git", "feat/external-links", digest)
	if len(derived) < 4 {
		t.Fatalf("expected branch, repo, PR, and issue links, got %+v", derived)
	}
	if derived[0].URL != "https://github.com/org/repo/tree/feat/external-links" {
		t.Fatalf("unexpected branch link: %+v", derived[0])
	}

	hub := openTestHub(t)
	sess, err := hub.ApplySpawnSnapshot("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:      "claude",
			Backend:      BackendRex,
			RawID:        "sess-links-1",
			State:        "working",
			Branch:       "feat/external-links",
			GitRemoteURL: "git@github.com:org/repo.git",
			LastDigest:   digest,
		},
	})
	if err != nil {
		t.Fatalf("ApplySpawnSnapshot failed: %v", err)
	}
	if sess.GitRemoteURL != "https://github.com/org/repo" {
		t.Fatalf("expected normalized GitRemoteURL, got %q", sess.GitRemoteURL)
	}

	updated, err := hub.AddSessionLinks(sess.SessionID, []events.EventLink{{
		Rel:      "source",
		Provider: "slack",
		Label:    "Slack #eng",
		URL:      "https://acme.slack.com/archives/C123/p1700000001100000",
		AppURLs:  map[string]string{"default": "slack://channel?team=T123&id=C123"},
	}})
	if err != nil {
		t.Fatalf("AddSessionLinks failed: %v", err)
	}
	if len(updated.ExternalLinks) != 5 || updated.ExternalLinks[0].Rel != "source" || updated.ExternalLinks[0].Provider != "slack" {
		t.Fatalf("expected source Slack link capped alongside derived links, got %+v", updated.ExternalLinks)
	}

	// Subsequent node snapshot without git_remote_url or external_links preserves stored values.
	afterSnap, err := hub.ApplySpawnSnapshot("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness: "claude",
			Backend: BackendRex,
			RawID:   "sess-links-1",
			State:   "idle",
		},
	})
	if err != nil {
		t.Fatalf("subsequent ApplySpawnSnapshot failed: %v", err)
	}
	if afterSnap.GitRemoteURL != "https://github.com/org/repo" {
		t.Fatalf("expected GitRemoteURL preserved across snapshot, got %q", afterSnap.GitRemoteURL)
	}
	if len(afterSnap.ExternalLinks) == 0 || afterSnap.ExternalLinks[0].URL != "https://acme.slack.com/archives/C123/p1700000001100000" {
		t.Fatalf("expected spawn-origin external link preserved across snapshot, got %+v", afterSnap.ExternalLinks)
	}
}
