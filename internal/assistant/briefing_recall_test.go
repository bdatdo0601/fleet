package assistant

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestBriefingMuteIsolation(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	mail := events.Event{ID: 101, Type: "bigboi.gsuite.email.received", Subject: "generic:gsuite", Title: "Payment scheduled", Payload: map[string]any{"account": "personal", "threadId": "one"}}
	other := mail
	other.ID = 102
	other.Payload = map[string]any{"account": "personal", "threadId": "two"}
	cal := events.Event{ID: 103, Type: "bigboi.gsuite.calendar.upcoming", Subject: mail.Subject, Title: "Flight", Payload: map[string]any{"account": "personal", "eventId": "one"}}
	login := other
	login.ID = 104
	login.Subject = "gsuite:email:personal:three"
	login.Title = "Your passkey has been created"
	login.Payload = map[string]any{"account": "personal", "threadId": "three"}
	legacy := muteIngressRuleFromMute(EventMuteRule{Subject: mail.Subject})
	rules := normalizeIngressRules([]EventIngressRule{legacy})
	if rules[0].Enabled == nil || *rules[0].Enabled {
		t.Fatal("shared subject rule still enabled")
	}
	for _, ev := range []events.Event{mail, cal, login} {
		cfg := EventsConfig{IngressRules: []EventIngressRule{legacy, {Sink: IngressSinkNoise, MatchQuery: "type:bigboi.gsuite.*"}}}
		if r, ok := evaluateIngressRules(cfg, ev, now); ok {
			t.Fatalf("broad rule %v dropped %s", r, ev.Title)
		}
	}
	var cards []DigestItem
	for _, ev := range []events.Event{mail, other, cal, login} {
		saved, err := e.recordOpenDigest(t.Context(), "general", ev.Subject, ev.Title, "", "digest", []events.Event{ev}, "info")
		if err != nil {
			t.Fatal(err)
		}
		if saved.EventCount != 1 {
			t.Fatalf("unrelated items coalesced: %+v", saved)
		}
		cards = append(cards, saved)
	}
	if _, err := e.store.MergeDigestItems(cards[1].ID, cards[0].ID, formatTimerUTC(now)); err == nil {
		t.Fatal("merged distinct email threads")
	}
	for _, idx := range []int{0, 2, 3} {
		card := cards[idx]
		stored, err := e.store.GetDigestItem(card.ID)
		if err != nil || stored.IgnoreItemTarget != card.TraceKey || stored.IgnoreSourceTarget != card.TraceKey {
			t.Fatalf("wrong preview: %+v %v", stored, err)
		}
		if _, err = e.MuteDigestItemWithScope(card.ID, 24, "source"); err != nil {
			t.Fatal(err)
		}
		for j, ev := range []events.Event{mail, other, cal, login} {
			_, ok := evaluateIngressRules(e.Config().Events, ev, now)
			if ok != (j <= idx && j != 1) {
				t.Fatalf("muted %s, event %d matched=%v", card.TraceKey, ev.ID, ok)
			}
		}
	}
}

func TestAmbiguousMuteLeavesCardAndConfigAlone(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	for i, subject := range []string{"", "generic:gsuite", "other", "other:*", "a,b", "event:42", "slack::channel:root"} {
		it, err := e.store.UpsertDigestItem(DigestItem{ID: fmt.Sprintf("unsafe-%d", i), Category: "other", Subject: subject, Title: "Unscoped item", Status: DigestStatusOpen})
		if err != nil {
			t.Fatal(err)
		}
		for _, scope := range []string{"item", "source", "briefing_only", ""} {
			if _, err := e.MuteDigestItemWithScope(it.ID, 0, scope); err == nil {
				t.Fatalf("accepted %q scope=%s", subject, scope)
			}
		}
		if e.store.IsDigestRead(it.ID) {
			t.Fatal("marked ambiguous item done")
		}
	}
	if len(e.Config().Events.IngressRules) > 0 {
		t.Fatal("created a persistent rule")
	}
}

func TestFollowUpSurvivesClosureAndResume(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	seedNotifiedDigestItem(t, e, DigestItem{ID: "question", Category: "slack", Subject: "slack:team:eng:1", Title: "Will reprocessing refill the labels?", Status: DigestStatusNotified, SuggestedChannel: "general"})
	res, err := e.ExecuteDigestActionWithOptions(t.Context(), "question", DigestActionOptions{Action: "open_thread", ChannelID: "general"})
	if err != nil {
		t.Fatal(err)
	}
	done := TopicStatusDone
	tid, _ := res["topic_id"].(string)
	if _, err = e.UpdateChannelTopic(t.Context(), tid, TopicPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	board, err := e.GetLiveBriefingBoard(now)
	if err != nil || len(board.Items) != 1 || board.Items[0].BriefingState != "needs_input" || board.Items[0].TopicID != "" {
		t.Fatalf("lost follow-up: %+v err=%v", board, err)
	}
	if _, err = e.ExecuteDigestActionWithOptions(t.Context(), "question", DigestActionOptions{Action: "done"}); err != nil {
		t.Fatal(err)
	}
	e.syncBriefingsOnTopicClosed(t.Context(), tid, done)
	board, err = e.GetLiveBriefingBoard(now)
	if err != nil || len(board.Items) != 0 {
		t.Fatalf("explicit Done did not stick: %+v %v", board, err)
	}
	_, err = e.store.UpsertDigestItem(DigestItem{ID: "finding", Category: "agent", SessionID: "s1", Title: "Totals diverge", HoldUntil: formatTimerUTC(now.Add(time.Hour)), Status: DigestStatusOpen})
	if err != nil {
		t.Fatal(err)
	}
	e.resolveOpenDigestBySession(t.Context(), "s1", "working", now)
	it, err := e.store.GetDigestItem("finding")
	if err != nil || it.Status != DigestStatusOpen {
		t.Fatalf("lost pending finding: %+v %v", it, err)
	}
}

func TestReviewRetryAndMorningCatchUp(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	items := make([]DigestItem, 17)
	items[0].ID = "first"
	e.bumpTriageRetryCount("first")
	if n := len(e.limitTriageRetryBatch(items)); n != 5 {
		t.Fatalf("retry size=%d", n)
	}
	cfg := EventsConfig{Timezone: "America/New_York", QuietHoursStart: "22:00", QuietHoursEnd: "07:00"}
	now := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	rows := []LiveBriefingItem{
		{DigestID: "late", CreatedAt: "2026-12-16T03:00:00Z", Urgency: "action"},
		{DigestID: "review", CreatedAt: "2026-12-16T11:59:59Z", GroupKey: reviewGroup},
		{DigestID: "day", CreatedAt: "2026-12-16T12:00:00Z", Urgency: "action"},
		{DigestID: "routine", CreatedAt: "2026-12-16T10:00:00Z", Urgency: "fyi"},
	}
	if got := morningCatchUp(cfg, rows, now); !slices.Equal(got, []string{"late", "review"}) {
		t.Fatalf("morning=%v", got)
	}
	if len(morningCatchUp(cfg, rows, now.Add(4*time.Hour))) != 0 {
		t.Fatal("catch-up after noon")
	}
}

func TestConfirmedStreamMute(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	ev := events.Event{ID: 200, Type: "bigboi.gsuite.email.received", Title: "New login", Subject: "generic:gsuite"}
	card, err := e.recordOpenDigest(t.Context(), "general", ev.Subject, ev.Title, "", "digest", []events.Event{ev}, "info")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := e.store.GetDigestItem(card.ID)
	if err != nil || stored.IgnoreStreamTarget != ev.Type || stored.IgnoreItemTarget != "" {
		t.Fatalf("preview: %+v %v", stored, err)
	}
	for _, scope := range []string{"stream:", "stream:bigboi.gsuite.*", "stream:bigboi.gsuite.calendar.upcoming"} {
		if _, err = e.MuteDigestItemWithScope(card.ID, 24, scope); err == nil {
			t.Fatal("accepted stale or wildcard stream")
		}
	}
	if _, err = e.ExecuteDigestActionWithOptions(t.Context(), card.ID, DigestActionOptions{Action: "ignore_events", Scope: "stream:" + ev.Type, Hours: 24}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, typ := range []string{ev.Type, ev.Type + ".extra", "bigboi.gsuite.calendar.upcoming"} {
		other := ev
		other.Type = typ
		want := typ == ev.Type
		if _, ok := evaluateIngressRules(e.Config().Events, other, now); ok != want || eventMatchesMutes(other, e.loadEventMutes(now)) != want {
			t.Fatalf("unexpected stream match for %s", typ)
		}
	}
	if _, ok := evaluateIngressRules(e.Config().Events, ev, now.Add(25*time.Hour)); ok {
		t.Fatal("stream did not expire")
	}
}

func TestIgnoreLearnsScopedRoutinePreference(t *testing.T) {
	t.Parallel()
	req := make(chan string, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		req <- string(b)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"pattern\":\"scheduled payment confirmations\"}"}}]}`)
	}))
	defer srv.Close()
	e := openInboxTestEngine(t, &fakeDeps{})
	cfg := e.Config()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := e.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	first := events.Event{ID: 210, Type: "bigboi.gsuite.email.received", Subject: "generic:gsuite", Title: "Payment scheduled for Friday", Actor: "Billing <billing@example.com>", Payload: map[string]any{"account": "personal", "threadId": "one"}}
	second := first
	second.ID++
	second.Payload = map[string]any{"account": "personal", "threadId": "two"}
	save := func(ev events.Event) DigestItem {
		it, err := e.recordOpenDigest(t.Context(), "general", ev.Subject, ev.Title, "", "digest", []events.Event{ev}, "info")
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	a, b := save(first), save(second)
	if _, err := e.MuteDigestItem(a.ID, 24); err != nil {
		t.Fatal(err)
	}
	select {
	case prompt := <-req:
		close(release)
		if !strings.Contains(prompt, "Payment scheduled for Friday") || !strings.Contains(prompt, "Ignore these events") {
			t.Fatalf("missing preference signal %s", prompt)
		}
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatalf("no consolidation request for %+v", a)
	}
	now := time.Now()
	if _, ok := evaluateIngressRules(e.Config().Events, first, now); !ok {
		t.Fatal("exact mute missing")
	}
	if _, ok := evaluateIngressRules(e.Config().Events, second, now); ok {
		t.Fatal("preference widened deterministic rule")
	}
	e.wg.Wait()
	hint, ok := e.buildTriageCardViews([]DigestItem{b})[0]["active_mute"].(*mutePreference)
	if !ok || hint.Scope != "same_sender" || hint.Pattern != "scheduled payment confirmations" {
		t.Fatalf("missing hint %+v", hint)
	}
	raw, _ := e.store.ListDigestRawEvents(b.ID)
	prefs := e.activeMutePreferences(now)
	rule := prefs[0]
	if e.activeMutePreferences(now.Add(25*time.Hour)).match(b, raw) != nil {
		t.Fatal("expired preference")
	}
	other := b
	other.TraceKey = "email:work:two"
	if prefs.match(other, raw) != nil {
		t.Fatal("cross-account hint")
	}
	other = b
	other.Title = "Payment failed"
	if prefs.match(other, raw) != nil {
		t.Fatal("failure received mute hint")
	}
	raw[0].Actor = "unrelated@example.com"
	if prefs.match(b, raw) != nil {
		t.Fatal("cross-sender hint")
	}
	if _, _, err := e.RemoveEventMute(rule.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	if e.saveMutePattern(rule, "scheduled payment confirmations") || len(e.activeMutePreferences(now)) != 0 {
		t.Fatal("late response restored removed rule")
	}
}
