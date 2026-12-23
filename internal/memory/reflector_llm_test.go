package memory

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestObserverReasoningEffort(t *testing.T) {
	for _, tc := range []struct{ provider, model, observer, want string }{
		{"ollama", "qwen3:8b", "", "none"},
		{"ollama", "other", "Qwen3:4b", "none"},
		{"ollama", "qwen3:8b", "other", ""},
		{"custom", "qwen3:8b", "", ""},
	} {
		t.Run(tc.provider+"/"+tc.model+"/"+tc.observer, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Effort string `json:"reasoning_effort"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Effort != tc.want {
					t.Errorf("reasoning_effort=%q, want %q, err=%v", body.Effort, tc.want, err)
				}
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"observations\":[{\"priority\":\"med\",\"body\":\"Observed\"}]}"}}]}`))
			}))
			defer srv.Close()
			ref := NewReflector(nil, "")
			cfg := ReflectorConfig{Provider: tc.provider, BaseURL: srv.URL, Model: tc.model, ObserverModel: tc.observer}
			items, err := ref.callObserverLLM(t.Context(), cfg, "global", "transcript")
			if err != nil || len(items) != 1 || items[0].Body != "Observed" {
				t.Fatalf("items=%+v err=%v", items, err)
			}
		})
	}
}
