package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestReflectorOpenRouterRoles(t *testing.T) {
	eng := openActionTestEngine(t, &fakeDeps{})
	cfg := DefaultConfig()
	cfg.APIKeyOPRef = "op://FleetAgent/OpenRouterAPI/credential"
	cfg.LocalLLM.Enabled = true
	cfg.Models.Reflector = " "
	cfg.Models.Observer = "example/observer"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	reads := 0
	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref != cfg.APIKeyOPRef {
			t.Fatalf("unexpected ref %q", ref)
		}
		reads++
		return "resolved-key", nil
	})
	ref := memory.NewReflector(nil, "")
	ref.SetChat(eng.ReflectorChat)
	const wantDefault = "deepseek/deepseek-v4.1-flash-1214"
	if st := ref.Status(t.Context()); st.Model != wantDefault || st.Provider != "openrouter" || !st.Configured || reads != 0 {
		t.Fatalf("status=%+v reads=%d", st, reads)
	}
	var calls []telemetry.InferenceCall
	eng.Store().SetInferenceTelemetrySink(func(rec telemetry.InferenceCall) { calls = append(calls, rec) })
	want := wantDefault
	eng.llm.streamHTTP = &http.Client{Transport: testRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != DefaultOpenRouterURL+"/chat/completions" || r.Header.Get("Authorization") != "Bearer resolved-key" {
			t.Fatal("unexpected endpoint or authorization")
		}
		var body struct {
			Model     string            `json:"model"`
			Format    map[string]string `json:"response_format"`
			Provider  map[string]any    `json:"provider"`
			Reasoning map[string]string `json:"reasoning"`
			Options   map[string]any    `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Model != want || body.Format["type"] != "json_object" || body.Options != nil || body.Provider["zdr"] != true || body.Provider["data_collection"] != "deny" {
			t.Fatalf("unexpected request %+v", body)
		}
		if want == wantDefault && body.Reasoning["effort"] != "none" {
			t.Fatalf("reasoning=%v", body.Reasoning)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"stop","message":{"content":"{}"}}],"usage":{"cost":0.001}}`))}, nil
	})}
	for i, action := range []string{memory.ReflectorProbe, memory.ReflectorObserve, memory.ReflectorReflect} {
		switch action {
		case memory.ReflectorObserve:
			want = cfg.Models.Observer
		case memory.ReflectorReflect:
			want = "example/override"
			if _, err := eng.UpdateModels(t.Context(), ModelUpdate{Reflector: &want}, false); err != nil {
				t.Fatal(err)
			}
		}
		out, err := eng.ReflectorChat(t.Context(), memory.ReflectorRequest{Action: action, System: "Return JSON", User: "test"})
		if err != nil || out.Content != "{}" {
			t.Fatalf("%s: %+v err=%v", action, out, err)
		}
		if len(calls) != i+1 {
			t.Fatalf("expected telemetry for %s", action)
		}
		rec := calls[i]
		if rec.Source != "memory" || rec.Stream != "memory_reflector."+action || rec.Model != want || rec.IsLocal || rec.CostUSD <= 0 {
			t.Fatalf("unexpected telemetry %+v", rec)
		}
	}
	if reads != 1 || len(calls) != 3 {
		t.Fatalf("reads=%d calls=%d", reads, len(calls))
	}
	if st := ref.Status(t.Context()); st.Model != want {
		t.Fatalf("status after update=%+v", st)
	}
	local := "local/default"
	if _, err := eng.UpdateModels(t.Context(), ModelUpdate{Reflector: &local}, false); err == nil {
		t.Fatal("accepted a local reflector model")
	}
}
