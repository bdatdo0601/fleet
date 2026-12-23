package toolplane

import (
	"errors"
	"net/http"
	"testing"
)

func TestCallToolWithOptionsNoAskRejectsWithoutCreatingApproval(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	svc, err := Open(Opts{StateRoot: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	pk := Pack{
		Slug:     "test-mut",
		Runtime:  RuntimeBuiltin,
		Enabled:  true,
		Exposure: ExposureSpec{Profile: "personal", Tags: TagSelector{Any: []string{"personal"}}},
		Approval: ApprovalDefaultSpec{Default: "writes_only"},
		Tools: []ToolDef{{
			ID:          "test-mut.delete",
			Name:        "delete",
			Pack:        "test-mut",
			Effect:      EffectMutation,
			Destructive: true,
		}},
	}
	svc.mu.Lock()
	svc.packs[pk.Slug] = pk
	svc.tools[pk.Tools[0].ID] = pk.Tools[0]
	svc.mu.Unlock()
	if err := svc.policy.Rebuild([]Pack{pk}, nil, nil); err != nil {
		t.Fatal(err)
	}

	p := Principal{Kind: PrincipalAssistant, ID: "general", Channel: "general", TrustTier: "trusted"}
	_, err = svc.CallToolWithOptions(t.Context(), p, "test-mut.delete", map[string]any{"id": "1"}, CallToolOptions{NoAsk: true})
	if err == nil {
		t.Fatal("expected CallToolWithOptions(NoAsk: true) to reject DecisionAsk tool")
	}
	var tpErr *Error
	if !errors.As(err, &tpErr) || tpErr.Status != http.StatusForbidden || tpErr.Code != "not_auto_allowed" {
		t.Fatalf("expected 403 not_auto_allowed, got %T %v", err, err)
	}
	pending, err := svc.approvals.List("pending", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("expected 0 pending approval rows created with NoAsk=true, got %+v", pending)
	}
}
