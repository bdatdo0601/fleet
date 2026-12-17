package assistant

import (
	"cmp"
	"net/http"
	"strings"
)

func normalizeTranscribeConfig(t TranscribeConfig) TranscribeConfig {
	t.Command = strings.TrimSpace(t.Command)
	t.ModelPath = strings.TrimSpace(t.ModelPath)
	t.Language = cmp.Or(strings.TrimSpace(t.Language), "auto")
	if t.AutoTranscribe == nil {
		on := true
		t.AutoTranscribe = &on
	}
	t.Vocabulary = normalizeVocabulary(t.Vocabulary, 200)
	return t
}

func normalizeVocabulary(in []string, limit int) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

const (
	// DefaultTTSModel is the default OpenAI-compatible speech model.
	DefaultTTSModel = "tts-1"
	// DefaultTTSVoice is the default OpenAI-compatible speech voice.
	DefaultTTSVoice = "alloy"
	// DefaultTTSMaxChars caps synthesized speech input length per request.
	DefaultTTSMaxChars = 1200
)

func normalizeTTSConfig(t TTSConfig) TTSConfig {
	if t.Enabled == nil {
		on := true
		t.Enabled = &on
	}
	provider := strings.ToLower(strings.TrimSpace(t.Provider))
	switch provider {
	case "", "auto", "openai", "say", "disabled":
	default:
		provider = "auto"
	}
	t.Provider = cmp.Or(provider, "auto")
	t.BaseURL = strings.TrimRight(strings.TrimSpace(t.BaseURL), "/")
	t.APIKey = strings.TrimSpace(t.APIKey)
	t.Model = cmp.Or(strings.TrimSpace(t.Model), DefaultTTSModel)
	t.Voice = cmp.Or(strings.TrimSpace(t.Voice), DefaultTTSVoice)
	t.SayVoice = strings.TrimSpace(t.SayVoice)
	if t.Speed < 0 {
		t.Speed = 0
	} else if t.Speed > 4.0 {
		t.Speed = 4.0
	}
	if t.MaxChars <= 0 {
		t.MaxChars = DefaultTTSMaxChars
	} else {
		t.MaxChars = min(max(t.MaxChars, 64), 4000)
	}
	return t
}

// ValidateTTSConfig validates normalized TTS settings.
func ValidateTTSConfig(t TTSConfig) error {
	norm := normalizeTTSConfig(t)
	if !*norm.Enabled || norm.Provider == "disabled" {
		return nil
	}
	if norm.BaseURL != "" {
		if err := validateHTTPURLField(norm.BaseURL, "tts.base_url"); err != nil {
			return err
		}
	}
	if norm.Provider == "openai" && norm.BaseURL == "" {
		return newErr("tts.base_url is required when tts.provider is \"openai\"", http.StatusBadRequest)
	}
	return nil
}

func (t TTSConfig) view() TTSConfigView {
	norm := normalizeTTSConfig(t)
	return TTSConfigView{
		Enabled:    *norm.Enabled && norm.Provider != "disabled",
		Provider:   norm.Provider,
		BaseURL:    norm.BaseURL,
		APIKeyHint: maskSecret(norm.APIKey),
		Model:      norm.Model,
		Voice:      norm.Voice,
		Speed:      norm.Speed,
		SayVoice:   norm.SayVoice,
		MaxChars:   norm.MaxChars,
	}
}

func normalizeLocalLLMConfig(l LocalLLMConfig) LocalLLMConfig {
	l.BaseURL = strings.TrimRight(cmp.Or(strings.TrimSpace(l.BaseURL), DefaultLocalLLMURL), "/")
	l.Model = cmp.Or(strings.TrimSpace(l.Model), DefaultLocalLLMModel)
	l.KeepAlive = cmp.Or(strings.TrimSpace(l.KeepAlive), DefaultLocalLLMKeepAlive)
	if l.NumCtx <= 0 {
		l.NumCtx = DefaultLocalLLMNumCtx
	} else {
		l.NumCtx = min(max(l.NumCtx, 2048), 65536)
	}
	return l
}

// ValidateLocalLLMConfig checks LocalLLMConfig when enabled.
func ValidateLocalLLMConfig(l LocalLLMConfig) error {
	l = normalizeLocalLLMConfig(l)
	if !l.Enabled {
		return nil
	}
	if err := validateHTTPURLField(l.BaseURL, "local_llm.base_url"); err != nil {
		return err
	}
	if strings.TrimSpace(l.Model) == "" {
		return newErr("local_llm.model is required when local_llm is enabled", http.StatusBadRequest)
	}
	return nil
}
