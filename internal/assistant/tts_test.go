package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSanitizeTTSText(t *testing.T) {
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
