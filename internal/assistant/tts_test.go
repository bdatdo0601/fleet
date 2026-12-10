package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSanitizeTTSText(t *testing.T) {
	t.Parallel()
	raw := "### Status\nCheck [Fleet Docs](https://example.com) and run `fleet sync`:\n```go\nfmt.Println(1)\n```\n- **All good!**"
	got := SanitizeTTSText(raw, 500)
	if strings.Contains(got, "```") || strings.Contains(got, "**") || strings.Contains(got, "https://") {
		t.Fatalf("expected markdown stripped, got %q", got)
	}
	want := "Status Check Fleet Docs and run fleet sync: All good!"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	truncated := SanitizeTTSText("one two three four five six seven eight nine ten", 18)
	if len(truncated) > 18 || !strings.HasPrefix("one two three four five", truncated) {
		t.Fatalf("unexpected word-boundary truncation: %q", truncated)
	}
}

func TestTTSConfigViewRedactsAPIKeyAndNormalizes(t *testing.T) {
	t.Parallel()
	cfg := Config{
		TTS: TTSConfig{
			Provider: "openai",
			BaseURL:  "https://tts.example.com/v1/",
			APIKey:   "sk-tts-secret-value-1234",
			Speed:    9.0,
			MaxChars: 99999,
		},
	}
	norm := NormalizeConfig(cfg)
	if norm.TTS.BaseURL != "https://tts.example.com/v1" {
		t.Fatalf("expected trimmed base_url, got %q", norm.TTS.BaseURL)
	}
	if norm.TTS.Speed != 4.0 || norm.TTS.MaxChars != 4000 {
		t.Fatalf("expected clamped speed/max_chars, got speed=%v max=%d", norm.TTS.Speed, norm.TTS.MaxChars)
	}
	view := norm.View("/tmp/vault")
	if !view.TTS.Enabled || view.TTS.APIKeyHint == "" || strings.Contains(view.TTS.APIKeyHint, "secret-value") {
		t.Fatalf("unexpected TTS view: %+v", view.TTS)
	}
}

func TestSynthesizeSpeechOpenAICompatibleAndUnavailable(t *testing.T) {
	t.Parallel()
	var authHeader string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/speech" {
			http.NotFound(w, r)
			return
		}
		authHeader = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("ID3-mock-mp3"))
	}))
	defer srv.Close()

	synth := &DefaultAudioSynthesizer{
		httpClient: srv.Client(),
		sayPath:    "",
		ffmpegPath: "",
	}
	audio, err := synth.Synthesize(context.Background(), TTSConfig{
		Provider: "openai",
		BaseURL:  srv.URL,
		APIKey:   "tok-abc",
		Voice:    "nova",
		Speed:    1.1,
	}, TTSRequest{Text: "**Hello** watch!"})
	if err != nil {
		t.Fatalf("Synthesize failed: %v", err)
	}
	if authHeader != "Bearer tok-abc" {
		t.Fatalf("unexpected Authorization header: %q", authHeader)
	}
	if gotBody["input"] != "Hello watch!" || gotBody["voice"] != "nova" || gotBody["response_format"] != "mp3" {
		t.Fatalf("unexpected payload: %+v", gotBody)
	}
	if string(audio.Data) != "ID3-mock-mp3" || audio.ContentType != "audio/mpeg" || audio.Provider != "openai" {
		t.Fatalf("unexpected audio response: %+v", audio)
	}

	disabled := false
	var ae *AssistantError
	if _, err := synth.Synthesize(context.Background(), TTSConfig{Enabled: &disabled}, TTSRequest{Text: "hi"}); !errors.As(err, &ae) || ae.Status != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when disabled, got err=%v", err)
	}
	ae = nil
	if _, err := synth.Synthesize(context.Background(), TTSConfig{Provider: "openai", BaseURL: srv.URL}, TTSRequest{Text: "```code```"}); !errors.As(err, &ae) || ae.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty sanitized text, got err=%v", err)
	}
}

func TestExtractSpokenTextAndWatchModality(t *testing.T) {
	t.Parallel()
	disp, spoken := ExtractSpokenText("<speak>All 3 nodes are healthy.</speak>\n\n- `office`: ok\n- `macbook`: ok")
	if spoken != "All 3 nodes are healthy." {
		t.Fatalf("unexpected spoken text: %q", spoken)
	}
	if disp != "- `office`: ok\n- `macbook`: ok" {
		t.Fatalf("unexpected display text: %q", disp)
	}

	dispOnly, spokenOnly := ExtractSpokenText("<speak>Short reply only.</speak>")
	if dispOnly != "Short reply only." || spokenOnly != "Short reply only." {
		t.Fatalf("expected fallback display=spoken when stripped empty, got disp=%q spoken=%q", dispOnly, spokenOnly)
	}

	plainDisp, plainSpoken := ExtractSpokenText("Already brief.")
	if plainDisp != "Already brief." || plainSpoken != "" {
		t.Fatalf("unexpected plain output: disp=%q spoken=%q", plainDisp, plainSpoken)
	}

	line := formatClientContextLine(
		ResolvedLocation{LocalTime: "2026-12-07 21:00", Timezone: "America/New_York", Status: "unset"},
		"pw3-charm",
		ClientModalityWatch,
		"Fleet", "Nebula", "fleet",
	)
	if !strings.Contains(line, "modality=watch") || !strings.Contains(line, "<speak>") || !strings.Contains(line, "speech_vocabulary_add") {
		t.Fatalf("expected watch mode instructions in %q", line)
	}
	if !strings.Contains(line, "[Speech vocabulary: Fleet, Nebula]") {
		t.Fatalf("expected deduplicated speech vocabulary in %q", line)
	}
}

func TestSpeechVocabularyAddAndFinishTurnSplit(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(
		filepath.Join(tmp, "assistant.db"),
		filepath.Join(tmp, "assistant.json"),
		filepath.Join(tmp, "vault"),
		nil,
	)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = eng.Store().Close() }()

	if _, _, err := eng.dispatchStandaloneTool(context.Background(), "speech_vocabulary_add", map[string]any{
		"terms": []any{"Kokoro", "Nebula", "  WhisperCpp "},
	}, &toolExecContext{ChannelID: "general"}); !errors.Is(err, nil) {
		t.Fatalf("speech_vocabulary_add failed: %v", err)
	}
	hints := eng.SpeechHints()
	if !slices.Contains(hints, "Kokoro") || !slices.Contains(hints, "WhisperCpp") || !slices.Contains(hints, "Charm") {
		t.Fatalf("unexpected SpeechHints: %v", hints)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)
	ch, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.finishTurnSuccess(context.Background(), eng.Config(), *ch, "test-model", "<speak>Ready.</speak>\n\n**Nodes:** all online", StreamUsage{}, nil, turnOptions{}); err != nil {
		t.Fatalf("finishTurnSuccess failed: %v", err)
	}

	msgs, err := eng.Store().ListMessages("general", 5)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("ListMessages failed: %v %v", msgs, err)
	}
	stored := msgs[len(msgs)-1]
	if stored.Content != "**Nodes:** all online" {
		t.Fatalf("expected clean stored content without <speak>, got %q", stored.Content)
	}

	ev := <-sub
	for ev.Type != "run.ended" {
		ev = <-sub
	}
	endMap := ev.Data.(map[string]any)
	doneMsg := endMap["message"].(Message)
	if doneMsg.Content != "**Nodes:** all online" || doneMsg.SpokenText != "Ready." {
		t.Fatalf("unexpected SSE run.ended payload: %+v", doneMsg)
	}
}

func TestSynthesizeStreamFlushesChunks(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/speech" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		fl, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("chunk-1-"))
		if fl != nil {
			fl.Flush()
		}
		_, _ = w.Write([]byte("chunk-2"))
	}))
	defer srv.Close()

	synth := &DefaultAudioSynthesizer{httpClient: srv.Client()}
	rec := httptest.NewRecorder()
	var gotCT, gotProv string
	err := synth.SynthesizeStream(context.Background(), TTSConfig{
		Provider: "openai",
		BaseURL:  srv.URL,
	}, TTSRequest{Text: "Stream check."}, rec, func(ct, prov string) {
		gotCT = ct
		gotProv = prov
	})
	if err != nil {
		t.Fatalf("SynthesizeStream failed: %v", err)
	}
	if gotCT != "audio/mpeg" || gotProv != "openai" || !rec.Flushed {
		t.Fatalf("expected flushed stream headers, got ct=%q prov=%q flushed=%v", gotCT, gotProv, rec.Flushed)
	}
	if rec.Body.String() != "chunk-1-chunk-2" {
		t.Fatalf("unexpected streamed body: %q", rec.Body.String())
	}
}
