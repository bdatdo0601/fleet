package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	ReflectorInfo    = "info"
	ReflectorProbe   = "test"
	ReflectorObserve = "observe"
	ReflectorReflect = "reflect"
)

// ReflectorRequest selects a fixed assistant role and token budget by action.
type ReflectorRequest struct {
	Action string `json:"action"`
	System string `json:"system,omitempty"`
	User   string `json:"user,omitempty"`
}

type ReflectorResponse struct {
	ReflectorModels
	Content string `json:"content,omitempty"`
}

type ReflectorChat func(context.Context, ReflectorRequest) (ReflectorResponse, error)

type observedBullet struct {
	Priority     string `json:"priority"`
	ReferencedAt string `json:"referenced_at,omitempty"`
	Body         string `json:"body"`
}

type reflectNodePlan struct {
	Scope      string      `json:"scope,omitempty"`
	Key        string      `json:"key"`
	Kind       string      `json:"kind"`
	Status     string      `json:"status,omitempty"`
	ValidUntil string      `json:"valid_until,omitempty"`
	Summary    string      `json:"summary"`
	Body       string      `json:"body"`
	Reason     string      `json:"reason,omitempty"`
	Links      []EdgeInput `json:"links,omitempty"`
}

type reflectSupersedePlan struct {
	NewScope string `json:"new_scope,omitempty"`
	NewKey   string `json:"new_key"`
	OldScope string `json:"old_scope,omitempty"`
	OldKey   string `json:"old_key"`
	Reason   string `json:"reason,omitempty"`
}

type reflectPlan struct {
	Nodes          []reflectNodePlan         `json:"nodes"`
	Supersede      []reflectSupersedePlan    `json:"supersede,omitempty"`
	WikiCandidates []WikiGraduationCandidate `json:"wiki_candidates,omitempty"`
}

func (r *Reflector) request(ctx context.Context, req ReflectorRequest) (ReflectorResponse, error) {
	r.mu.Lock()
	chat := r.chat
	r.mu.Unlock()
	if chat == nil {
		return ReflectorResponse{}, newMemoryErr("assistant bridge unavailable", 503)
	}
	return chat(ctx, req)
}

func (r *Reflector) callChatJSON(ctx context.Context, req ReflectorRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	out, err := r.request(ctx, req)
	return stripJSONCodeFence(out.Content), err
}

func stripJSONCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

func (r *Reflector) callObserverLLM(ctx context.Context, scope, transcript string) ([]observedBullet, error) {
	sys := `You are the Fleet Memory Observer (Mastra Observational Memory style).
Distill the raw conversation/tool transcript into 1-6 concise, dated observations as JSON:
{"observations":[{"priority":"high|med|low","referenced_at":"optional YYYY-MM-DD","body":"concrete observation"}]}.
Capture decisions, constraints, preferences, commitments, errors fixed, and state changes.
Drop verbose tool dumps, greetings, and ephemeral chatter.`
	user := fmt.Sprintf("Scope: %s\nToday (UTC): %s\n\nTranscript:\n%s",
		scope, time.Now().UTC().Format("2006-01-02"), TruncateRunes(transcript, 14000))
	raw, err := r.callChatJSON(ctx, ReflectorRequest{Action: ReflectorObserve, System: sys, User: user})
	if err != nil {
		return nil, err
	}
	var out struct {
		Observations []observedBullet `json:"observations"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out.Observations, nil
}

func (r *Reflector) callReflectorLLM(ctx context.Context, scope string, obs []Observation, existing []Item) (reflectPlan, error) {
	sys := `You are the Fleet Memory Reflector. Consolidate unreflected observations into durable typed graph nodes and edges.
Return strict JSON:
{
  "nodes": [
    {
      "scope": "global|assistant|repo:<name>|channel:<id>|device:<name>",
      "key": "short-kebab-slug",
      "kind": "preference|constraint|decision|procedure|project|commitment|person",
      "valid_until": "optional RFC3339 for time-boxed commitments",
      "summary": "<=180 chars one-line summary",
      "body": "concise durable knowledge",
      "reason": "why created/updated",
      "links": [{"rel":"supersedes|overrides|derived_from|requires|supports|contradicts|references|part_of","target_scope":"optional","target_key":"slug","reason":"short"}]
    }
  ],
  "supersede": [{"new_scope":"optional","new_key":"new-slug","old_scope":"optional","old_key":"old-slug","reason":"why replaced"}],
  "wiki_candidates": [{"slug":"short-slug","title":"Title","section":"concepts|comparisons|entities","summary":"when 5+ rich facts warrant a wiki page"}]
}
Use [] for empty arrays. Links and wiki candidates must be objects, never strings.
Update existing keys instead of creating duplicates. Promote standing cross-project preferences/constraints to scope "global". Never store trivial one-off chatter.`

	var b strings.Builder
	fmt.Fprintf(&b, "Target scope: %s\n\nExisting memories:\n", scope)
	for _, it := range existing {
		pinTag := ""
		if it.Pinned {
			pinTag = " [PINNED]"
		}
		fmt.Fprintf(&b, "- %s/%s (%s, %s%s): %s\n", it.Scope, it.Key, it.Kind, it.Status, pinTag, it.Summary)
	}
	b.WriteString("\nUnreflected observations:\n")
	for _, o := range obs {
		fmt.Fprintf(&b, "- [%s %s %s/%s] %s\n", o.ObservedAt, o.Priority, o.SourceKind, o.SourceID, o.Body)
	}
	req := ReflectorRequest{Action: ReflectorReflect, System: sys, User: b.String()}
	var decodeErr error
	for range 2 {
		raw, err := r.callChatJSON(ctx, req)
		if err != nil {
			return reflectPlan{}, err
		}
		plan, err := decodeReflectPlan(raw)
		if err == nil {
			return plan, nil
		}
		decodeErr = err
		req.System += "\nThe previous response did not match the schema. Return a nodes array. Each links and wiki_candidates entry must be a JSON object, never a string. Use [] when empty."
	}
	return reflectPlan{}, fmt.Errorf("parse reflector plan: %w", decodeErr)
}

func decodeReflectPlan(raw string) (reflectPlan, error) {
	var plan reflectPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return reflectPlan{}, err
	}
	if plan.Nodes == nil {
		return reflectPlan{}, fmt.Errorf("expected nodes array")
	}
	for i, node := range plan.Nodes {
		if strings.TrimSpace(node.Key) == "" || strings.TrimSpace(node.Body) == "" {
			return reflectPlan{}, fmt.Errorf("nodes[%d] requires key and body", i)
		}
		for j, link := range node.Links {
			if strings.TrimSpace(link.TargetKey) == "" || strings.TrimSpace(link.Rel) == "" {
				return reflectPlan{}, fmt.Errorf("nodes[%d].links[%d] requires target_key and rel", i, j)
			}
		}
	}
	for i, sup := range plan.Supersede {
		if strings.TrimSpace(sup.NewKey) == "" || strings.TrimSpace(sup.OldKey) == "" {
			return reflectPlan{}, fmt.Errorf("supersede[%d] requires new_key and old_key", i)
		}
	}
	for i, wiki := range plan.WikiCandidates {
		if strings.TrimSpace(wiki.Slug) == "" {
			return reflectPlan{}, fmt.Errorf("wiki_candidates[%d] requires slug", i)
		}
	}
	return plan, nil
}
