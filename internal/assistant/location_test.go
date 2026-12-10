package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocationConfigNormalizeAndValidate(t *testing.T) {
	t.Parallel()
	def := DefaultLocationConfig()
	if def.Precision != LocationPrecisionCoarse || def.TTLMinutes != DefaultLocationTTLMinutes || def.ReverseGeocode == nil || !*def.ReverseGeocode {
		t.Fatalf("unexpected DefaultLocationConfig: %+v", def)
	}

	norm := normalizeLocationConfig(LocationConfig{
		Precision:       "EXACT",
		HomeLabel:       "  Boston, MA ",
		HomeAirports:    []string{" bos ", "BOS", "mht", ""},
		DefaultTimezone: " America/New_York ",
		TTLMinutes:      99999,
	})
	if norm.Precision != LocationPrecisionExact || norm.HomeLabel != "Boston, MA" || norm.TTLMinutes != MaxLocationTTLMinutes {
		t.Fatalf("unexpected normalized LocationConfig: %+v", norm)
	}
	if len(norm.HomeAirports) != 2 || norm.HomeAirports[0] != "BOS" || norm.HomeAirports[1] != "MHT" {
		t.Fatalf("unexpected HomeAirports: %+v", norm.HomeAirports)
	}

	lat, lng := 42.3601, -71.0589
	badCases := []LocationConfig{
		{Precision: "precise"},
		{HomeLat: &lat},
		{HomeLat: new(95.0), HomeLng: &lng},
		{HomeAirports: []string{"TOO_LONG"}},
		{DefaultTimezone: "Mars/Olympus"},
	}
	for i, tc := range badCases {
		if err := ValidateLocationConfig(tc); err == nil {
			t.Fatalf("case %d expected validation error, got nil for %+v", i, tc)
		}
	}

	// Partial UpdateConfig preserves existing Location settings.
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Location = LocationConfig{
		Precision:       LocationPrecisionCoarse,
		HomeLabel:       "Cambridge, MA",
		HomeAirports:    []string{"BOS"},
		DefaultTimezone: "America/New_York",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	next := DefaultConfig()
	next.Location = LocationConfig{} // zero value should preserve existing
	view, err := eng.UpdateConfig(next, false)
	if err != nil {
		t.Fatal(err)
	}
	if view.Location.HomeLabel != "Cambridge, MA" || len(view.Location.HomeAirports) != 1 || view.Location.HomeAirports[0] != "BOS" {
		t.Fatalf("expected UpdateConfig to preserve Location, got %+v", view.Location)
	}
}

func TestLocationQuantizeAndReverseGeocodeCache(t *testing.T) {
	t.Parallel()
	lat, lng := 42.364789, -71.054321
	qCoarse, err := quantizeUserLocation(UserLocation{Lat: &lat, Lng: &lng, AccuracyM: 18}, LocationConfig{Precision: LocationPrecisionCoarse})
	if err != nil {
		t.Fatal(err)
	}
	if *qCoarse.Lat != 42.36 || *qCoarse.Lng != -71.05 || qCoarse.AccuracyM != 1100 || qCoarse.Precision != LocationPrecisionCoarse {
		t.Fatalf("unexpected coarse quantization: %+v", qCoarse)
	}

	qExact, err := quantizeUserLocation(UserLocation{Lat: &lat, Lng: &lng, AccuracyM: 18}, LocationConfig{Precision: LocationPrecisionExact})
	if err != nil {
		t.Fatal(err)
	}
	if *qExact.Lat != 42.3648 || *qExact.Lng != -71.0543 || qExact.AccuracyM != 18 || qExact.Precision != LocationPrecisionExact {
		t.Fatalf("unexpected exact quantization: %+v", qExact)
	}

	// Test Nominatim HTTP reverse-geocode parser against httptest.NewServer.
	var hits atomic.Int32
	nomSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Query().Get("lat") != "42.36" || r.URL.Query().Get("lon") != "-71.05" {
			t.Fatalf("unexpected nominatim query: %s", r.URL.RawQuery)
		}
		if r.Header.Get("User-Agent") == "" {
			t.Fatalf("expected non-empty User-Agent")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"address":{"city":"Boston","ISO3166-2-lvl4":"US-MA","country_code":"us"}}`)
	}))
	defer nomSrv.Close()

	lbl, err := reverseGeocodeNominatimURL(t.Context(), nomSrv.Client(), nomSrv.URL, 42.36, -71.05)
	if err != nil || lbl != "Boston, MA, US" {
		t.Fatalf("reverseGeocodeNominatimURL got (%q, %v)", lbl, err)
	}

	// Graceful failure on HTTP 500.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "oops", http.StatusInternalServerError)
	}))
	defer errSrv.Close()
	if badLbl, badErr := reverseGeocodeNominatimURL(t.Context(), errSrv.Client(), errSrv.URL, 42.36, -71.05); badErr == nil || badLbl != "" {
		t.Fatalf("expected error on 500, got (%q, %v)", badLbl, badErr)
	}

	// Engine-level coarse-cell cache avoids duplicate lookups for nearby points in the same 0.01° cell.
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	var probeCalls atomic.Int32
	eng.Probes.ReverseGeocode = func(_ context.Context, cLat, cLng float64) (string, error) {
		probeCalls.Add(1)
		if cLat == 42.36 && cLng == -71.05 {
			return "Boston, MA, US", nil
		}
		return "", errors.New("not found")
	}

	res1, err := eng.SetUserLocation(t.Context(), UserLocation{Lat: new(42.361), Lng: new(-71.051), Source: "web_gps", Device: "iphone"})
	if err != nil || res1.Location == nil || res1.Location.Label != "Boston, MA, US" {
		t.Fatalf("SetUserLocation 1 failed: %+v err=%v", res1, err)
	}
	res2, err := eng.SetUserLocation(t.Context(), UserLocation{Lat: new(42.364), Lng: new(-71.054), Source: "web_gps", Device: "iphone"})
	if err != nil || res2.Location == nil || res2.Location.Label != "Boston, MA, US" {
		t.Fatalf("SetUserLocation 2 failed: %+v err=%v", res2, err)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("expected 1 reverse geocode call due to coarse-cell cache, got %d", probeCalls.Load())
	}
}

func TestLocationThreeTierResolution(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// 1. Unset when nothing stored and no home configured.
	unset := eng.ResolveUserLocation(nil)
	if unset.Available || unset.Status != "unset" || unset.OptInHint == "" {
		t.Fatalf("expected unset status with opt-in hint, got %+v", unset)
	}

	// 2. Configure home fallback -> home_default.
	cfg := DefaultConfig()
	cfg.Location = LocationConfig{
		Precision:       LocationPrecisionCoarse,
		TTLMinutes:      60,
		HomeLabel:       "Boston, MA",
		HomeLat:         new(42.3601),
		HomeLng:         new(-71.0589),
		HomeAirports:    []string{"BOS"},
		DefaultTimezone: "America/New_York",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	homeRes := eng.ResolveUserLocation(nil)
	if !homeRes.Available || homeRes.Status != "home_default" || homeRes.Location == nil || *homeRes.Location.Lat != 42.36 || len(homeRes.HomeAirports) != 1 {
		t.Fatalf("expected home_default resolution, got %+v", homeRes)
	}

	// 3. Save a cached fix -> cached within TTL, home_default with Stale=true after TTL.
	captured := time.Now().UTC().Add(-20 * time.Minute)
	if _, err := eng.SetUserLocation(t.Context(), UserLocation{
		Lat:        new(37.7749),
		Lng:        new(-122.4194),
		Label:      "San Francisco, CA, US",
		Device:     "iphone",
		CapturedAt: captured.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	cachedRes := eng.resolveUserLocationAt(nil, captured.Add(20*time.Minute))
	if !cachedRes.Available || cachedRes.Status != "cached" || cachedRes.AgeMinutes != 20 || cachedRes.Location.Label != "San Francisco, CA, US" {
		t.Fatalf("expected cached resolution, got %+v", cachedRes)
	}

	expiredHome := eng.resolveUserLocationAt(nil, captured.Add(90*time.Minute))
	if expiredHome.Status != "home_default" || !expiredHome.Stale {
		t.Fatalf("expected stale home_default after TTL, got %+v", expiredHome)
	}

	// 4. Clear stored location and remove home fallback, verify stale without home fallback.
	if _, err := eng.SetUserLocation(t.Context(), UserLocation{
		Label:      "Tokyo, JP",
		CapturedAt: captured.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	cfg.Location.HomeLabel = ""
	cfg.Location.HomeLat = nil
	cfg.Location.HomeLng = nil
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	staleRes := eng.resolveUserLocationAt(nil, captured.Add(90*time.Minute))
	if staleRes.Available || staleRes.Status != "stale" || !staleRes.Stale || staleRes.OptInHint == "" {
		t.Fatalf("expected stale status, got %+v", staleRes)
	}

	// 5. Live per-turn ClientContext takes highest priority.
	liveRes := eng.ResolveUserLocation(&ClientContext{
		Device:   "laptop",
		Timezone: "America/Los_Angeles",
		Location: &UserLocation{Lat: new(47.6062), Lng: new(-122.3321), Label: "Seattle, WA, US"},
	})
	if !liveRes.Available || liveRes.Status != "live" || liveRes.Timezone != "America/Los_Angeles" || *liveRes.Location.Lat != 47.61 {
		t.Fatalf("expected live resolution, got %+v", liveRes)
	}
}

func TestLocationPromptInjectionAndDiscordCommands(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var capturedRequests [][]ChatMessage
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream   bool          `json:"stream"`
			Messages []ChatMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"Coffee Nearby"}}]}`)
			return
		}
		mu.Lock()
		capturedRequests = append(capturedRequests, req.Messages)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Found spots nearby.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer llmSrv.Close()

	mockDisc := newMockDiscordServer(t)
	defer mockDisc.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.discordAPIBase = mockDisc.APIURL()
	eng.discordGatewayURL = mockDisc.WSURL()
	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://Fleet-Agent/DiscordBot/token" {
			return "disc-tok", nil
		}
		return "", errors.New("missing")
	})
	eng.Probes.ReverseGeocode = func(_ context.Context, _, _ float64) (string, error) {
		return "Cambridge, MA, US", nil
	}

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "sk-or-test"
	cfg.Routing.Mode = RoutingModeOff
	cfg.Location.HomeAirports = []string{"BOS"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())

	// Web turn with live ClientContext -> injects [Client context: ...] on user turn, not DB message content.
	msg, _, err := eng.EnqueueUserMessageWithTopic("general", "coffee near me", UserMessageOptions{
		Source: "web",
		ClientContext: &ClientContext{
			Device:   "iphone",
			Timezone: "America/New_York",
			Location: &UserLocation{Lat: new(42.3736), Lng: new(-71.1097), Source: "web_gps"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.Content, "42.37") || strings.Contains(msg.Content, "Client context") {
		t.Fatalf("stored user message must not contain raw location/client context: %q", msg.Content)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(capturedRequests)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	if len(capturedRequests) < 1 {
		mu.Unlock()
		t.Fatalf("expected LLM request captured")
	}
	firstReq := capturedRequests[0]
	mu.Unlock()

	sysBytes, _ := json.Marshal(firstReq[0].Content)
	if strings.Contains(string(sysBytes), "42.37") || strings.Contains(string(sysBytes), "Cambridge, MA, US") {
		t.Fatalf("system prompt should stay cache-stable and not contain user coordinates/city: %s", string(sysBytes))
	}
	lastMsg, _ := firstReq[len(firstReq)-1].Content.(string)
	if !strings.Contains(lastMsg, "[Client context:") || !strings.Contains(lastMsg, "Cambridge, MA, US") || !strings.Contains(lastMsg, "42.37,-71.11") || !strings.Contains(lastMsg, "home_airports=BOS") {
		t.Fatalf("expected [Client context: ...] on user turn, got %q", lastMsg)
	}

	// Subsequent Discord turn (without ClientContext) inherits cached location.
	if _, _, _, err := eng.EnqueueExternalMessage("general", "check flights tomorrow", "discord", "disc-msg-1", nil); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(capturedRequests)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	if len(capturedRequests) < 2 {
		mu.Unlock()
		t.Fatalf("expected second LLM request for Discord turn")
	}
	secondLast, _ := capturedRequests[1][len(capturedRequests[1])-1].Content.(string)
	mu.Unlock()
	if !strings.Contains(secondLast, "Cambridge, MA, US") || !strings.Contains(secondLast, "cached") {
		t.Fatalf("expected Discord turn to inherit cached location, got %q", secondLast)
	}

	// Verify render_card(kind="location_opt_in") and its Discord embed.
	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Widgets: &widgets}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "loc_card",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_card", Arguments: `{"kind":"location_opt_in","data":{"reason":"Need your city for local transit","follow_up":"transit near me"}}`},
	}, tctx); err != nil {
		t.Fatalf("render_card location_opt_in failed: %v", err)
	}
	if len(widgets) != 1 || widgets[0].Kind != "location_opt_in" {
		t.Fatalf("unexpected widgets: %+v", widgets)
	}
	emb, _ := widgetToDiscordEmbed(widgets[0], false)
	if emb == nil || !strings.Contains(emb["description"].(string), "/loc") {
		t.Fatalf("expected Discord embed mentioning /loc, got %+v", emb)
	}

	// Test Discord /loc slash commands.
	if handled := eng.handleDiscordSlashCommand(t.Context(), "disc-tok", "general", "dc-1", "/loc 42.3611,-71.0571", nil); !handled {
		t.Fatalf("expected /loc coords handled")
	}
	if handled := eng.handleDiscordSlashCommand(t.Context(), "disc-tok", "general", "dc-1", "/loc Seattle, WA", nil); !handled {
		t.Fatalf("expected /loc city handled")
	}
	if res := eng.ResolveUserLocation(nil); res.Location == nil || res.Location.Label != "Seattle, WA" || res.Location.Source != "discord_manual" {
		t.Fatalf("expected Seattle, WA from /loc, got %+v", res)
	}
	if handled := eng.handleDiscordSlashCommand(t.Context(), "disc-tok", "general", "dc-1", "/loc clear", nil); !handled {
		t.Fatalf("expected /loc clear handled")
	}
	if res := eng.ResolveUserLocation(nil); res.Status != "unset" {
		t.Fatalf("expected unset after /loc clear, got %+v", res)
	}
}

func TestClientModalityUnit(t *testing.T) {
	t.Parallel()
	if got := normalizeClientModality(" VOICE "); got != ClientModalityVoice {
		t.Fatalf("expected voice, got %q", got)
	}
	if got := normalizeClientModality("Text"); got != ClientModalityText {
		t.Fatalf("expected text, got %q", got)
	}
	if got := normalizeClientModality("video"); got != "" {
		t.Fatalf("expected empty for unknown modality, got %q", got)
	}

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	voiceOnly := eng.sanitizeClientContextForPayload(&ClientContext{Modality: " voice "})
	if voiceOnly == nil || voiceOnly.Modality != ClientModalityVoice {
		t.Fatalf("expected voice-only ClientContext retained, got %+v", voiceOnly)
	}
	if stripped := eng.sanitizeClientContextForPayload(&ClientContext{Modality: "hologram"}); stripped != nil {
		t.Fatalf("expected unknown-modality-only ClientContext dropped, got %+v", stripped)
	}

	unsetLoc := ResolvedLocation{LocalTime: "2026-12-07 20:00", Timezone: "America/New_York", Status: "unset"}
	staleLoc := ResolvedLocation{LocalTime: "2026-12-07 20:00", Timezone: "America/New_York", Status: "stale", AgeMinutes: 180, Location: &UserLocation{Label: "Boston, MA"}}

	voiceUnset := formatClientContextLine(unsetLoc, "pw3-charm", ClientModalityVoice)
	if !strings.Contains(voiceUnset, "modality=voice") || !strings.Contains(voiceUnset, "[Voice mode:") {
		t.Fatalf("expected voice directives in %q", voiceUnset)
	}
	if strings.Contains(voiceUnset, "location_opt_in") {
		t.Fatalf("voice unset line should not suggest render_card location_opt_in, got %q", voiceUnset)
	}

	voiceStale := formatClientContextLine(staleLoc, "pw3-charm", ClientModalityVoice)
	if strings.Contains(voiceStale, "location_opt_in") {
		t.Fatalf("voice stale line should not suggest render_card location_opt_in, got %q", voiceStale)
	}

	textUnset := formatClientContextLine(unsetLoc, "laptop", ClientModalityText)
	if !strings.Contains(textUnset, "modality=text") || strings.Contains(textUnset, "[Voice mode:") || !strings.Contains(textUnset, "render_card") {
		t.Fatalf("unexpected text line: %q", textUnset)
	}

	defaultUnset := formatClientContextLine(unsetLoc, "laptop", "")
	if strings.Contains(defaultUnset, "modality=") || strings.Contains(defaultUnset, "[Voice mode:") || !strings.Contains(defaultUnset, "render_card") {
		t.Fatalf("unexpected default line: %q", defaultUnset)
	}
}

func TestVoiceModalityPerTurnInjection(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var capturedRequests [][]ChatMessage
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream   bool          `json:"stream"`
			Messages []ChatMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"Watch Chat"}}]}`)
			return
		}
		mu.Lock()
		capturedRequests = append(capturedRequests, req.Messages)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"All nodes are healthy.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer llmSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "sk-or-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())

	msg, _, err := eng.EnqueueUserMessageWithTopic("general", "how is the fleet", UserMessageOptions{
		Source: "web",
		ClientContext: &ClientContext{
			Device:   "pw3-charm",
			Modality: "voice",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.Content, "[Voice mode:") || strings.Contains(msg.Content, "modality=voice") {
		t.Fatalf("stored user message must not contain voice directive: %q", msg.Content)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(capturedRequests)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	if len(capturedRequests) < 1 {
		mu.Unlock()
		t.Fatalf("expected first LLM request captured")
	}
	firstReq := capturedRequests[0]
	mu.Unlock()

	sysBytes, _ := json.Marshal(firstReq[0].Content)
	if strings.Contains(string(sysBytes), "[Voice mode:") || strings.Contains(string(sysBytes), "modality=voice") {
		t.Fatalf("system prompt must stay cache-stable, got %s", string(sysBytes))
	}
	firstLast, _ := firstReq[len(firstReq)-1].Content.(string)
	if !strings.Contains(firstLast, "device=pw3-charm") || !strings.Contains(firstLast, "modality=voice") || !strings.Contains(firstLast, "[Voice mode:") {
		t.Fatalf("expected voice client context on user turn, got %q", firstLast)
	}

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "show details", UserMessageOptions{
		Source:  "web",
		TopicID: msg.TopicID,
		ClientContext: &ClientContext{
			Device: "laptop",
		},
	}); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(capturedRequests)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	if len(capturedRequests) < 2 {
		mu.Unlock()
		t.Fatalf("expected second LLM request captured")
	}
	secondLast, _ := capturedRequests[1][len(capturedRequests[1])-1].Content.(string)
	mu.Unlock()
	if strings.Contains(secondLast, "[Voice mode:") || strings.Contains(secondLast, "modality=voice") {
		t.Fatalf("voice modality leaked into subsequent non-voice turn: %q", secondLast)
	}
}

func TestEmbedContextSanitizationAndTurnLine(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// Empty / invalid-only embed sanitizes to nil.
	if got := sanitizeEmbedContext(&EmbedContext{URL: "javascript:alert(1)"}); got != nil {
		t.Fatalf("expected nil embed when only unsafe URL set, got %+v", got)
	}

	// Collapses newlines/control chars, caps summary/metadata, keeps safe relative URL.
	rawMeta := map[string]any{
		"nested": map[string]any{"skip": true},
	}
	for i := range 15 {
		rawMeta[string(rune('a'+i))] = strings.Repeat("x", 200)
	}
	san := eng.sanitizeClientContextForPayload(&ClientContext{
		Embed: &EmbedContext{
			Plugin:   "big-boi\n\t",
			View:     "blog-editor\r\n",
			Title:    "Draft:\nMy\x00Post",
			URL:      "/studio/blogs/go-ssg",
			EntityID: "go-ssg",
			Summary:  strings.Repeat("s", 700),
			Metadata: rawMeta,
		},
	})
	if san == nil || san.Embed == nil {
		t.Fatalf("expected ClientContext with Embed preserved, got %+v", san)
	}
	if san.Embed.Plugin != "big-boi" || san.Embed.View != "blog-editor" || san.Embed.Title != "Draft: My Post" {
		t.Fatalf("unexpected sanitized embed fields: %+v", san.Embed)
	}
	if len([]rune(san.Embed.Summary)) > 600 {
		t.Fatalf("summary exceeded 600 runes: %d", len([]rune(san.Embed.Summary)))
	}
	if len(san.Embed.Metadata) != 12 {
		t.Fatalf("expected metadata capped at 12 scalar entries, got %d", len(san.Embed.Metadata))
	}
	if _, hasNested := san.Embed.Metadata["nested"]; hasNested {
		t.Fatal("expected non-scalar nested metadata to be dropped")
	}

	line := eng.buildTurnClientContextLine("web", turnOptions{
		ClientContext: &ClientContext{
			Device: "macbook",
			Embed: &EmbedContext{
				Plugin:   "big-boi",
				View:     "resume",
				EntityID: "backend-ai",
				Title:    "Backend & AI Resume",
				URL:      "https://bigboi.fleet.datbdo.com/resume/backend-ai",
			},
		},
	})
	if !strings.Contains(line, "[Active embedded view (untrusted page metadata):") || !strings.Contains(line, "plugin=big-boi") || !strings.Contains(line, "view=resume") || !strings.Contains(line, "entity_id=backend-ai") {
		t.Fatalf("expected active embedded view line in turn context, got %q", line)
	}
}
