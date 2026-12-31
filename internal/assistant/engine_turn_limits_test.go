package assistant

import (
	"path/filepath"
	"testing"
)

func openTurnLimitsEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "assistant.json")
	eng, err := Open(filepath.Join(tmp, "assistant.db"), cfgPath, filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, cfgPath
}

func TestEffectiveMaxToolRoundsForTurn(t *testing.T) {
	t.Parallel()
	eng, _ := openTurnLimitsEngine(t)
	cases := []struct {
		name       string
		source     string
		decision   string
		wantByDflt int
		wantTuned  int // with background_max_tool_rounds=75
	}{
		{"direct chat", "chat", "", 1000, 1000},
		{"approval", "approval", "", 1000, 1000},
		{"timer", "timer", "", 40, 75},
		{"quiet prep", "timer", "quiet_prep", 4, 4},
		{"fyi", "timer", "fyi", 1, 1},
		{"agent handoff", "agent_handoff", "", 20, 20},
		{"conversation delegation", "conversation_delegation", "", 20, 20},
		{"briefing enrich", briefingEnrichSource, "", DefaultTriageWorkerMaxToolRounds, DefaultTriageWorkerMaxToolRounds},
	}
	for _, tc := range cases {
		if got := eng.effectiveMaxToolRoundsForTurn(tc.source, tc.decision); got != tc.wantByDflt {
			t.Errorf("%s: default limit = %d, want %d", tc.name, got, tc.wantByDflt)
		}
	}

	cfg := eng.Config()
	cfg.BackgroundMaxToolRounds = 75
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		if got := eng.effectiveMaxToolRoundsForTurn(tc.source, tc.decision); got != tc.wantTuned {
			t.Errorf("%s: tuned limit = %d, want %d", tc.name, got, tc.wantTuned)
		}
	}

	eng.maxToolRoundsOverride = 2
	if got := eng.effectiveMaxToolRoundsForTurn("timer", ""); got != 2 {
		t.Errorf("engine override: limit = %d, want 2", got)
	}
	var nilEng *Engine
	if got := nilEng.effectiveMaxToolRoundsForTurn("timer", ""); got != 40 {
		t.Errorf("nil engine: limit = %d, want 40", got)
	}
}

func TestNormalizeConfigClampsBackgroundMaxToolRounds(t *testing.T) {
	t.Parallel()
	for in, want := range map[int]int{-1: 40, 0: 40, 1: 4, 4: 4, 40: 40, 200: 200, 201: 200} {
		if got := NormalizeConfig(Config{BackgroundMaxToolRounds: in}).BackgroundMaxToolRounds; got != want {
			t.Errorf("NormalizeConfig(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestBackgroundMaxToolRoundsConfigUpdate(t *testing.T) {
	t.Parallel()
	eng, cfgPath := openTurnLimitsEngine(t)
	update := func(args string) error {
		_, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "limit",
			Type:     "function",
			Function: ToolCallFunction{Name: "assistant_config_update", Arguments: args},
		}, &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true})
		return err
	}
	for _, step := range []struct {
		args string
		want int
	}{
		{`{"background_max_tool_rounds":60}`, 60},
		{`{"background_max_tool_rounds":1}`, 4},
		{`{"background_max_tool_rounds":500}`, 200},
		{`{"background_max_tool_rounds":null}`, 40},
		{`{"background_max_tool_rounds":80}`, 80},
	} {
		if err := update(step.args); err != nil {
			t.Fatalf("%s: %v", step.args, err)
		}
		if got := eng.effectiveMaxToolRoundsForTurn("timer", ""); got != step.want {
			t.Errorf("%s: timer limit = %d, want %d", step.args, got, step.want)
		}
	}
	if err := update(`{"background_max_tool_rounds":"many"}`); err == nil {
		t.Error("expected a non-integer limit to be rejected")
	}

	// Settings and CLI clients that omit the field must not reset a tuned limit.
	next := eng.Config()
	next.BackgroundMaxToolRounds = 0
	view, err := eng.UpdateConfig(next, false)
	if err != nil {
		t.Fatal(err)
	}
	if view.BackgroundMaxToolRounds != 80 {
		t.Errorf("view limit after omitted field = %d, want 80", view.BackgroundMaxToolRounds)
	}
	saved, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BackgroundMaxToolRounds != 80 {
		t.Errorf("persisted limit = %d, want 80", saved.BackgroundMaxToolRounds)
	}
}
