package assistant

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPolishBriefingHeadline(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"strips rss count prefix", "RSS: 3 new items from Lobsters: Compiler deep dives", "Compiler deep dives"},
		{"strips rss source prefix", "RSS [Hacker News]: SQLite WAL internals", "SQLite WAL internals"},
		{"strips slack prefix", "Slack message in #eng: deploy is blocked", "deploy is blocked"},
		{"strips reply prefix", "Re: Fwd: Lease renewal", "Lease renewal"},
		{"keeps markdown label and drops url", "Read [WAL post](https://example.com/wal) today.", "Read WAL post today"},
		{"drops bare url", "CI failed https://github.com/o/r/actions/runs/1", "CI failed"},
		{"unescapes entities", "Q&amp;A with &quot;team&quot;", `Q&A with "team"`},
		{"keeps plain headline", "Release v2.3 blocked on failing e2e suite", "Release v2.3 blocked on failing e2e suite"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := polishBriefingHeadline(tc.in); got != tc.want {
				t.Fatalf("polishBriefingHeadline(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPolishBriefingHeadlineTruncatesAtWord(t *testing.T) {
	in := strings.Repeat("alpha beta gamma ", 12)
	got := polishBriefingHeadline(in)
	if n := utf8.RuneCountInString(got); n > maxBriefingHeadlineRunes {
		t.Fatalf("headline has %d runes, want <= %d", n, maxBriefingHeadlineRunes)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("headline %q should end with ellipsis", got)
	}
	body := strings.TrimSuffix(got, "…")
	for w := range strings.FieldsSeq(body) {
		if w != "alpha" && w != "beta" && w != "gamma" {
			t.Fatalf("headline %q cut a word: %q", got, w)
		}
	}
}

func TestPolishBriefingSummary(t *testing.T) {
	t.Run("drops link-only bullets and keeps prose", func(t *testing.T) {
		in := "Two engineering posts worth reading.\n- [Lobsters] WAL internals (https://example.com/wal)\n- [HN] Go GC (https://example.com/gc)"
		if got, want := polishBriefingSummary(in, "Reading"), "Two engineering posts worth reading."; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("drops summary that repeats headline", func(t *testing.T) {
		if got := polishBriefingSummary("Release v2.3 blocked on e2e.", "Release v2.3 blocked on e2e"); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})
	t.Run("keeps summary that extends headline", func(t *testing.T) {
		in := "Release v2.3 blocked on e2e. The flaky login test failed three times since Friday."
		if got := polishBriefingSummary(in, "Release v2.3 blocked on e2e"); got != in {
			t.Fatalf("got %q, want %q", got, in)
		}
	})
	t.Run("keeps line breaks and strips urls", func(t *testing.T) {
		in := "PR #12 merged.\n\nSee https://github.com/o/r/pull/12 for details."
		if got, want := polishBriefingSummary(in, "Deploy"), "PR #12 merged.\nSee for details."; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestPolishBriefingFacts(t *testing.T) {
	facts := []string{
		"- Build #41 failed on lint",
		"build #41 failed on lint.",
		"https://ci.example.com/41",
		"Release v2.3 blocked",
		"  ",
		"Alice owns the fix",
		"Bob reviews",
	}
	got := polishBriefingFacts(facts, "Release v2.3 blocked", 2)
	want := []string{"Build #41 failed on lint", "Alice owns the fix"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("polishBriefingFacts = %#v, want %#v", got, want)
	}
	if polishBriefingFacts([]string{"https://x.example.com"}, "", 0) != nil {
		t.Fatalf("url-only facts should polish to nil")
	}
}

func TestAppendUniqueBriefingFact(t *testing.T) {
	dst := []string{"Build #41 failed on lint"}
	dst = appendUniqueBriefingFact(dst, "build #41 failed on lint!")
	dst = appendUniqueBriefingFact(dst, "Alice owns the fix")
	if len(dst) != 2 || dst[1] != "Alice owns the fix" {
		t.Fatalf("appendUniqueBriefingFact = %#v", dst)
	}
}
