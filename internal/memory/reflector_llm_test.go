package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReflectorRetriesMalformedPlanOnce(t *testing.T) {
	for name, bad := range map[string]string{
		"link":      `{"nodes":[{"key":"partial","body":"ignored","links":["other"]}]}`,
		"wiki":      `{"nodes":[{"key":"partial","body":"ignored"}],"wiki_candidates":["page"]}`,
		"truncated": `{"nodes":[`,
	} {
		t.Run(name, func(t *testing.T) {
			ref := NewReflector(nil, "")
			calls := 0
			ref.SetChat(func(_ context.Context, req ReflectorRequest) (ReflectorResponse, error) {
				calls++
				if calls == 1 {
					return ReflectorResponse{Content: bad}, nil
				}
				if !strings.Contains(req.System, "never a string") {
					t.Error("expected schema reminder")
				}
				return ReflectorResponse{Content: `{"nodes":[{"key":"valid","body":"keep","links":[{"target_key":"other","rel":"references"}]}],"wiki_candidates":[{"slug":"page"}]}`}, nil
			})
			plan, err := ref.callReflectorLLM(t.Context(), "global", nil, nil)
			if err != nil || calls != 2 || len(plan.Nodes) != 1 || plan.Nodes[0].Key != "valid" || len(plan.Nodes[0].Links) != 1 || len(plan.WikiCandidates) != 1 {
				t.Fatalf("plan=%+v calls=%d err=%v", plan, calls, err)
			}
		})
	}
}

func TestReflectorRejectsBadShapes(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"nodes":{}}`, `{"nodes":[null]}`, `{"nodes":[],"wiki_candidates":[42]}`, `{"nodes":[],"wiki_candidates":[null]}`, `{"nodes":[{"key":"x","body":"y","links":[{}]}]}`, `{"nodes":[],"supersede":[{}]}`} {
		if _, err := decodeReflectPlan(raw); err == nil {
			t.Errorf("accepted invalid plan %s", raw)
		}
	}
}

func TestReflectorFailedPlanKeepsObservations(t *testing.T) {
	st := openTestStore(t)
	if _, _, err := st.AddObservation(ObservationParams{Scope: "global", SourceKind: "agent_session", SourceID: "test", Priority: "med", Body: "Keep this observation", ThroughSeq: 1}); err != nil {
		t.Fatal(err)
	}
	ref := NewReflector(st, "")
	calls := 0
	ref.SetChat(func(context.Context, ReflectorRequest) (ReflectorResponse, error) {
		calls++
		return ReflectorResponse{Content: `{"nodes":[{"key":"partial","body":"must not persist"}],"wiki_candidates":[false]}`}, nil
	})
	reports, err := ref.ReflectPending(t.Context(), "global", true)
	if err != nil || calls != 2 || len(reports) != 1 || !strings.Contains(reports[0].Error, "parse reflector plan") {
		t.Fatalf("reports=%+v calls=%d err=%v", reports, calls, err)
	}
	stats, err := st.Stats()
	if err != nil || stats.UnreflectedObservations != 1 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
	if _, err := st.Get("global", "partial", false); err == nil {
		t.Error("stored a partial plan")
	}
}

func TestReflectorDoesNotRetryTransportErrors(t *testing.T) {
	ref := NewReflector(nil, "")
	calls := 0
	ref.SetChat(func(context.Context, ReflectorRequest) (ReflectorResponse, error) {
		calls++
		return ReflectorResponse{}, context.DeadlineExceeded
	})
	if _, err := ref.callReflectorLLM(t.Context(), "global", nil, nil); !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
