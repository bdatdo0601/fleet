package assistant

import (
	"strings"
	"testing"
	"time"
)

func TestCodeSessionDataAtomicCommitRollbackAndUntrusted(t *testing.T) {
	t.Parallel()
	eng, _, _ := setupCodeModeTestEngine(t, true)
	tctx := &toolExecContext{
		ChannelID: "general",
		TopicID:   "top-sess-1",
		Source:    "chat",
		Config:    eng.Config(),
	}

	// 1. Exit 0 commits staged SessionData atomically.
	res1, err := eng.execCodeExecTool(t.Context(), map[string]any{
		"lang": "python",
		"code": "session.set('count', 42)\nsession.set('items', ['a', 'b'])\nRESULT = {'keys': session.keys(), 'count': session.get('count')}",
	}, "{}", tctx)
	if err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	m1 := res1.(map[string]any)
	if m1["exit_code"] != 0 {
		t.Fatalf("expected exit 0, got %v stderr=%v", m1["exit_code"], m1["stderr"])
	}

	// 2. Subsequent run reads committed state; non-zero exit rolls back draft.
	res2, err := eng.execCodeExecTool(t.Context(), map[string]any{
		"lang": "python",
		"code": "assert session.get('count') == 42\nsession.set('count', 999)\nsession.delete('items')\nraise RuntimeError('boom')",
	}, "{}", tctx)
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	m2 := res2.(map[string]any)
	if m2["exit_code"] == 0 {
		t.Fatalf("expected non-zero exit on exception")
	}

	// 3. Third run verifies prior committed values remained intact.
	res3, err := eng.execCodeExecTool(t.Context(), map[string]any{
		"lang": "python",
		"code": "RESULT = {'count': session.get('count'), 'items': session.get('items')}",
	}, "{}", tctx)
	if err != nil {
		t.Fatalf("run 3 failed: %v", err)
	}
	m3 := res3.(map[string]any)
	if m3["exit_code"] != 0 {
		t.Fatalf("expected exit 0, got %v stderr=%v", m3["exit_code"], m3["stderr"])
	}
	r3, _ := m3["result"].(map[string]any)
	if r3["count"] != float64(42) {
		t.Fatalf("expected rolled-back count=42, got %+v", r3)
	}

	// 4. Untrusted turn stays ephemeral: cannot read or overwrite committed data.
	untrustedCtx := &toolExecContext{
		ChannelID:         "general",
		TopicID:           "top-sess-1",
		Source:            "event_batch",
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		ApprovedReplay:    true,
		Config:            eng.Config(),
	}
	resU, err := eng.execCodeExecTool(t.Context(), map[string]any{
		"lang": "python",
		"code": "prev = session.get('count')\nsession.set('count', 777)\nprint(json.dumps({'prev': prev, 'cur': session.get('count')}))",
	}, "{}", untrustedCtx)
	if err != nil {
		t.Fatalf("untrusted run failed: %v", err)
	}
	mU := resU.(map[string]any)
	if mU["exit_code"] != 0 {
		t.Fatalf("expected untrusted exit 0, got %v stderr=%v", mU["exit_code"], mU["stderr"])
	}
	if got := mU["stdout"].(string); !strings.Contains(got, `"prev": null`) || !strings.Contains(got, `"cur": 777`) {
		t.Fatalf("expected ephemeral untrusted session stdout, got %q", got)
	}
	res4, err := eng.execCodeExecTool(t.Context(), map[string]any{
		"lang": "python",
		"code": "RESULT = session.get('count')",
	}, "{}", tctx)
	if err != nil {
		t.Fatalf("run 4 failed: %v", err)
	}
	if res4.(map[string]any)["result"] != float64(42) {
		t.Fatalf("expected trusted count still 42 after untrusted run, got %+v", res4)
	}
}

func TestCodeExecTimerPausesDuringSlowBridgedTool(t *testing.T) {
	t.Parallel()
	eng, _, _ := setupCodeModeTestEngine(t, true)
	origExec := eng.deps
	_ = origExec
	slowDeps := &slowHealthDeps{FleetDeps: &fakeDeps{}, delay: 1400 * time.Millisecond}
	eng.deps = slowDeps

	tctx := &toolExecContext{
		ChannelID: "general",
		TopicID:   "top-pause-1",
		Source:    "chat",
		Config:    eng.Config(),
	}
	// timeout_sec is 1s, bridged tool waits 1.4s; because timer pauses during invokeTool, script succeeds.
	res, err := eng.execCodeExecTool(t.Context(), map[string]any{
		"lang":        "python",
		"timeout_sec": 1,
		"code":        "RESULT = fleet.system_health()",
	}, "{}", tctx)
	if err != nil {
		t.Fatalf("expected slow bridged tool to succeed with paused timer, got %v", err)
	}
	m := res.(map[string]any)
	if m["exit_code"] != 0 {
		t.Fatalf("expected exit 0, got %v stderr=%v", m["exit_code"], m["stderr"])
	}
}

type slowHealthDeps struct {
	FleetDeps
	delay time.Duration
}

func (s *slowHealthDeps) SystemHealth() (map[string]any, error) {
	time.Sleep(s.delay)
	return map[string]any{"ok": true}, nil
}
