package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const ttsHTTPTimeout = 45 * time.Second

var (
	ttsCodeBlockRe  = regexp.MustCompile("(?s)```.*?```")
	ttsInlineCodeRe = regexp.MustCompile("`([^`]*)`")
	ttsMDLinkRe     = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	ttsHeadingRe    = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	ttsListMarkerRe = regexp.MustCompile(`(?m)^\s{0,3}(?:[-*+]|\d+\.)\s+`)
	ttsEmphasisRe   = regexp.MustCompile(`(\*{1,3}|_{1,3}|~~)`)
	ttsWhitespaceRe = regexp.MustCompile(`\s+`)
	ttsSpeakBlockRe = regexp.MustCompile(`(?is)<speak>(.*?)</speak>`)
)

// ExtractSpokenText splits an optional <speak>...</speak> block from assistant markdown output.
// The returned displayText has <speak> wrappers stripped; spokenText is empty when no wrapper was used.
func ExtractSpokenText(raw string) (displayText, spokenText string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	matches := ttsSpeakBlockRe.FindAllStringSubmatch(trimmed, -1)
	if len(matches) == 0 {
		return trimmed, ""
	}
	spokenParts := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 {
			if clean := strings.TrimSpace(m[1]); clean != "" {
				spokenParts = append(spokenParts, clean)
			}
		}
	}
	spokenText = strings.TrimSpace(strings.Join(spokenParts, " "))
	stripped := strings.TrimSpace(ttsSpeakBlockRe.ReplaceAllString(trimmed, ""))
	for strings.Contains(stripped, "\n\n\n") {
		stripped = strings.ReplaceAll(stripped, "\n\n\n", "\n\n")
	}
	if stripped == "" {
		return spokenText, spokenText
	}
	return stripped, spokenText
}

// TTSRequest specifies text and optional overrides for speech synthesis.
type TTSRequest struct {
	Text  string  `json:"text"`
	Voice string  `json:"voice,omitempty"`
	Speed float64 `json:"speed,omitempty"`
}

// TTSAudio holds synthesized audio bytes and their MIME content type.
type TTSAudio struct {
	Data        []byte
	ContentType string
	Provider    string
}

// AudioSynthesizer converts text to spoken audio.
type AudioSynthesizer interface {
	Synthesize(ctx context.Context, cfg TTSConfig, req TTSRequest) (TTSAudio, error)
}

// StreamingAudioSynthesizer streams synthesized audio chunks directly to dst as they arrive.
type StreamingAudioSynthesizer interface {
	AudioSynthesizer
	SynthesizeStream(ctx context.Context, cfg TTSConfig, req TTSRequest, dst io.Writer, onHeaders func(contentType, provider string)) error
}

// DefaultAudioSynthesizer supports OpenAI-compatible /audio/speech endpoints and macOS say + ffmpeg.
type DefaultAudioSynthesizer struct {
	httpClient *http.Client
	sayPath    string
	ffmpegPath string
}

// NewDefaultAudioSynthesizer creates the standard Fleet speech synthesizer.
func NewDefaultAudioSynthesizer() *DefaultAudioSynthesizer {
	return &DefaultAudioSynthesizer{
		httpClient: &http.Client{Timeout: ttsHTTPTimeout},
	}
}

// SanitizeTTSText strips markdown formatting and truncates text on a word boundary for speech.
func SanitizeTTSText(raw string, maxChars int) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	text = ttsCodeBlockRe.ReplaceAllString(text, " ")
	text = ttsInlineCodeRe.ReplaceAllString(text, "$1")
	text = ttsMDLinkRe.ReplaceAllString(text, "$1")
	text = ttsHeadingRe.ReplaceAllString(text, "")
	text = ttsListMarkerRe.ReplaceAllString(text, "")
	text = ttsEmphasisRe.ReplaceAllString(text, "")
	text = strings.ReplaceAll(text, ">", " ")
	text = ttsWhitespaceRe.ReplaceAllString(text, " ")
	text = strings.TrimSpace(text)
	if maxChars <= 0 {
		maxChars = DefaultTTSMaxChars
	}
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	cut := strings.TrimSpace(string(runes[:maxChars]))
	if idx := strings.LastIndexAny(cut, ".!? "); idx > maxChars/2 {
		cut = strings.TrimSpace(cut[:idx])
	}
	return cut
}

// Synthesize generates MP3 audio using configured OpenAI-compatible TTS or macOS say + ffmpeg.
func (s *DefaultAudioSynthesizer) Synthesize(ctx context.Context, cfg TTSConfig, req TTSRequest) (TTSAudio, error) {
	var buf bytes.Buffer
	var contentType, provider string
	err := s.SynthesizeStream(ctx, cfg, req, &buf, func(ct, prov string) {
		contentType = ct
		provider = prov
	})
	if err != nil {
		return TTSAudio{}, err
	}
	return TTSAudio{Data: buf.Bytes(), ContentType: contentType, Provider: provider}, nil
}

// SynthesizeStream streams MP3 audio to dst, calling onHeaders once audio bytes are ready.
func (s *DefaultAudioSynthesizer) SynthesizeStream(ctx context.Context, cfg TTSConfig, req TTSRequest, dst io.Writer, onHeaders func(contentType, provider string)) error {
	norm := normalizeTTSConfig(cfg)
	if !*norm.Enabled || norm.Provider == "disabled" {
		return newErr("text-to-speech is disabled", http.StatusServiceUnavailable)
	}
	spoken := SanitizeTTSText(req.Text, norm.MaxChars)
	if spoken == "" {
		return newErr("tts text is required", http.StatusBadRequest)
	}

	switch norm.Provider {
	case "openai":
		return s.streamOpenAI(ctx, norm, req, spoken, dst, onHeaders)
	case "say":
		audio, err := s.synthesizeLocal(ctx, norm, req, spoken)
		if err != nil {
			return err
		}
		if onHeaders != nil {
			onHeaders(audio.ContentType, audio.Provider)
		}
		_, err = dst.Write(audio.Data)
		if fl, ok := dst.(http.Flusher); ok {
			fl.Flush()
		}
		return err
	default:
		if norm.BaseURL != "" {
			return s.streamOpenAI(ctx, norm, req, spoken, dst, onHeaders)
		}
		audio, err := s.synthesizeLocal(ctx, norm, req, spoken)
		if err != nil {
			return err
		}
		if onHeaders != nil {
			onHeaders(audio.ContentType, audio.Provider)
		}
		_, err = dst.Write(audio.Data)
		if fl, ok := dst.(http.Flusher); ok {
			fl.Flush()
		}
		return err
	}
}

func (s *DefaultAudioSynthesizer) streamOpenAI(ctx context.Context, cfg TTSConfig, req TTSRequest, spoken string, dst io.Writer, onHeaders func(contentType, provider string)) error {
	if cfg.BaseURL == "" {
		return newErr("tts.base_url is not configured", http.StatusServiceUnavailable)
	}
	payload := map[string]any{
		"model":           cfg.Model,
		"input":           spoken,
		"voice":           cmp.Or(strings.TrimSpace(req.Voice), cfg.Voice),
		"response_format": "mp3",
	}
	speed := req.Speed
	if speed <= 0 {
		speed = cfg.Speed
	}
	if speed > 0 {
		payload["speed"] = min(max(speed, 0.25), 4.0)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/audio/speech"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: ttsHTTPTimeout}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return newErr(fmt.Sprintf("tts provider request failed: %v", err), http.StatusBadGateway)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return newErr(fmt.Sprintf("tts provider returned %d: %s", resp.StatusCode, truncateTailText(string(errBody), 240)), http.StatusBadGateway)
	}
	ct := cmp.Or(strings.TrimSpace(resp.Header.Get("Content-Type")), "audio/mpeg")
	return copyChunkedAudio(io.LimitReader(resp.Body, 16<<20), dst, func() {
		if onHeaders != nil {
			onHeaders(ct, "openai")
		}
	})
}

func copyChunkedAudio(src io.Reader, dst io.Writer, onFirstChunk func()) error {
	buf := make([]byte, 8192)
	fl, canFlush := dst.(http.Flusher)
	var wroteAny bool
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if !wroteAny {
				wroteAny = true
				onFirstChunk()
			}
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return writeErr
			}
			if canFlush {
				fl.Flush()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if !wroteAny {
		return newErr("tts provider returned empty audio", http.StatusBadGateway)
	}
	return nil
}

func (s *DefaultAudioSynthesizer) resolveSayBinary() string {
	if s.sayPath != "" {
		return s.sayPath
	}
	if runtime.GOOS != "darwin" {
		return ""
	}
	return findExecutable([]string{"say"}, []string{"/usr/bin/say"})
}

func (s *DefaultAudioSynthesizer) resolveFFmpegBinary() string {
	if s.ffmpegPath != "" {
		return s.ffmpegPath
	}
	return findExecutable([]string{"ffmpeg"}, []string{
		"/opt/homebrew/bin/ffmpeg",
		"/usr/local/bin/ffmpeg",
		"/usr/bin/ffmpeg",
	})
}

func (s *DefaultAudioSynthesizer) resolveEspeakBinary() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return findExecutable([]string{"espeak-ng", "espeak"}, []string{
		"/usr/bin/espeak-ng",
		"/usr/bin/espeak",
		"/usr/local/bin/espeak-ng",
		"/usr/local/bin/espeak",
	})
}

func (s *DefaultAudioSynthesizer) synthesizeLocal(ctx context.Context, cfg TTSConfig, req TTSRequest, spoken string) (TTSAudio, error) {
	if runtime.GOOS == "linux" {
		return s.synthesizeLinuxEspeak(ctx, cfg, req, spoken)
	}
	return s.synthesizeMacOSSay(ctx, cfg, req, spoken)
}

func (s *DefaultAudioSynthesizer) synthesizeLinuxEspeak(ctx context.Context, cfg TTSConfig, req TTSRequest, spoken string) (TTSAudio, error) {
	espeakBin := s.resolveEspeakBinary()
	if espeakBin == "" {
		return TTSAudio{}, newErr("tts unavailable (no tts.base_url configured and espeak-ng/espeak not found)", http.StatusServiceUnavailable)
	}
	ffmpegBin := s.resolveFFmpegBinary()
	if ffmpegBin == "" {
		return TTSAudio{}, newErr("ffmpeg not found (install ffmpeg or configure tts.base_url)", http.StatusServiceUnavailable)
	}
	runCtx, cancel := context.WithTimeout(ctx, ttsHTTPTimeout)
	defer cancel()

	tmpDir, err := os.MkdirTemp("", "fleet-tts-*")
	if err != nil {
		return TTSAudio{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	wavPath := filepath.Join(tmpDir, "speech.wav")
	mp3Path := filepath.Join(tmpDir, "speech.mp3")

	args := make([]string, 0, 5)
	voice := cmp.Or(strings.TrimSpace(req.Voice), cfg.SayVoice)
	if voice != "" && voice != DefaultTTSVoice {
		args = append(args, "-v", voice)
	}
	args = append(args, "-w", wavPath, "--stdin")

	espeakCmd := exec.CommandContext(runCtx, espeakBin, args...)
	espeakCmd.Stdin = strings.NewReader(spoken)
	if out, err := espeakCmd.CombinedOutput(); err != nil {
		return TTSAudio{}, newErr(fmt.Sprintf("espeak failed: %v (%s)", err, truncateTailText(string(out), 240)), http.StatusInternalServerError)
	}

	ffOut, ffErr := exec.CommandContext(runCtx, ffmpegBin, "-y", "-i", wavPath, "-ac", "1", "-ar", "24000", "-b:a", "48k", mp3Path).CombinedOutput()
	if ffErr != nil {
		return TTSAudio{}, newErr(fmt.Sprintf("ffmpeg tts encoding failed: %v (%s)", ffErr, truncateTailText(string(ffOut), 240)), http.StatusInternalServerError)
	}
	mp3Data, err := os.ReadFile(mp3Path)
	if err != nil {
		return TTSAudio{}, err
	}
	return TTSAudio{Data: mp3Data, ContentType: "audio/mpeg", Provider: "espeak"}, nil
}

func (s *DefaultAudioSynthesizer) synthesizeMacOSSay(ctx context.Context, cfg TTSConfig, req TTSRequest, spoken string) (TTSAudio, error) {
	sayBin := s.resolveSayBinary()
	if sayBin == "" {
		return TTSAudio{}, newErr("tts unavailable (no tts.base_url configured and macOS say binary not found)", http.StatusServiceUnavailable)
	}
	ffmpegBin := s.resolveFFmpegBinary()
	if ffmpegBin == "" {
		return TTSAudio{}, newErr("ffmpeg not found (install ffmpeg or configure tts.base_url)", http.StatusServiceUnavailable)
	}

	runCtx, cancel := context.WithTimeout(ctx, ttsHTTPTimeout)
	defer cancel()

	tmpDir, err := os.MkdirTemp("", "fleet-tts-*")
	if err != nil {
		return TTSAudio{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	aiffPath := filepath.Join(tmpDir, "speech.aiff")
	mp3Path := filepath.Join(tmpDir, "speech.mp3")

	args := make([]string, 0, 7)
	voice := cmp.Or(strings.TrimSpace(req.Voice), cfg.SayVoice)
	if voice != "" && voice != DefaultTTSVoice {
		args = append(args, "-v", voice)
	}
	args = append(args, "-f", "-", "-o", aiffPath)

	sayCmd := exec.CommandContext(runCtx, sayBin, args...)
	sayCmd.Stdin = strings.NewReader(spoken)
	if out, err := sayCmd.CombinedOutput(); err != nil {
		return TTSAudio{}, newErr(fmt.Sprintf("macOS say failed: %v (%s)", err, truncateTailText(string(out), 240)), http.StatusInternalServerError)
	}

	ffOut, ffErr := exec.CommandContext(runCtx, ffmpegBin, "-y", "-i", aiffPath, "-ac", "1", "-ar", "24000", "-b:a", "48k", mp3Path).CombinedOutput()
	if ffErr != nil {
		return TTSAudio{}, newErr(fmt.Sprintf("ffmpeg tts encoding failed: %v (%s)", ffErr, truncateTailText(string(ffOut), 240)), http.StatusInternalServerError)
	}
	mp3Data, err := os.ReadFile(mp3Path)
	if err != nil {
		return TTSAudio{}, err
	}
	return TTSAudio{Data: mp3Data, ContentType: "audio/mpeg", Provider: "say"}, nil
}

// StreamSpeech synthesizes speech and streams audio bytes directly to dst as they become available.
func (e *Engine) StreamSpeech(ctx context.Context, req TTSRequest, dst io.Writer, onHeaders func(contentType, provider string)) error {
	synth := e.synthesizer
	if synth == nil {
		synth = NewDefaultAudioSynthesizer()
	}
	cfg := e.Config().TTS
	norm := normalizeTTSConfig(cfg)
	started := time.Now()
	var usedProvider string
	wrappedHeaders := func(contentType, provider string) {
		usedProvider = provider
		if onHeaders != nil {
			onHeaders(contentType, provider)
		}
	}
	var err error
	if streaming, ok := synth.(StreamingAudioSynthesizer); ok {
		err = streaming.SynthesizeStream(ctx, cfg, req, dst, wrappedHeaders)
	} else {
		var audio TTSAudio
		audio, err = synth.Synthesize(ctx, cfg, req)
		if err == nil {
			wrappedHeaders(audio.ContentType, audio.Provider)
			_, err = dst.Write(audio.Data)
		}
	}
	if *norm.Enabled && norm.Provider != "disabled" {
		isLocal := usedProvider == "say" || (usedProvider == "" && norm.Provider == "say")
		prov := telemetry.InferProviderName(norm.BaseURL, isLocal, cmp.Or(usedProvider, norm.Provider))
		if isLocal {
			prov = "local"
		}
		rec := telemetry.InferenceCall{
			Source:     "assistant",
			CreatedAt:  time.Now().UTC().Format(time.RFC3339Nano),
			Lane:       "foreground",
			Module:     "tts",
			Stream:     "tts.synthesize",
			CallKind:   "tts",
			Provider:   prov,
			Model:      cmp.Or(norm.Model, norm.Provider, "tts"),
			IsLocal:    isLocal,
			Status:     "ok",
			DurationMS: time.Since(started).Milliseconds(),
		}
		if err != nil {
			rec.Status = telemetry.ClassifyErrorStatus(ctx, err)
			rec.ErrorText = err.Error()
		}
		e.recordInferenceCall(rec)
	}
	return err
}

var defaultSpeechVocabulary = []string{"Fleet", "Charm", "Nebula", "Rex"}

// SpeechHints returns a deduplicated vocabulary list for STT biasing (custom terms, defaults, devices, channels).
func (e *Engine) SpeechHints() []string {
	var raw []string
	raw = append(raw, e.Config().Transcribe.Vocabulary...)
	raw = append(raw, defaultSpeechVocabulary...)
	if dl, ok := e.deps.(interface{ ListDeviceNames() []string }); ok && dl != nil {
		raw = append(raw, dl.ListDeviceNames()...)
	}
	if e.store != nil {
		if channels, err := e.store.ListChannels(); err == nil {
			for _, ch := range channels {
				if title := strings.TrimSpace(ch.Title); title != "" {
					raw = append(raw, title)
				}
				if id := strings.TrimSpace(ch.ID); id != "" {
					raw = append(raw, id)
				}
			}
		}
	}
	return normalizeVocabulary(raw, 100)
}

// AddSpeechVocabulary appends custom domain terms to assistant transcribe vocabulary config.
func (e *Engine) AddSpeechVocabulary(terms []string) ([]string, error) {
	clean := normalizeVocabulary(terms, 50)
	if len(clean) == 0 {
		return e.SpeechHints(), nil
	}
	e.configWriteMu.Lock()
	defer e.configWriteMu.Unlock()
	cfg := e.Config()
	merged := make([]string, 0, len(cfg.Transcribe.Vocabulary)+len(clean))
	merged = append(merged, cfg.Transcribe.Vocabulary...)
	merged = append(merged, clean...)
	cfg.Transcribe.Vocabulary = normalizeVocabulary(merged, 200)
	if _, err := e.updateConfigLocked(cfg, false); err != nil {
		return nil, err
	}
	return e.SpeechHints(), nil
}
