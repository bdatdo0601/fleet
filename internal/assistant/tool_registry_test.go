package assistant

import "testing"

func TestBuiltInToolRegistryCompleteness(t *testing.T) {
	t.Parallel()
	seenDefs := make(map[string]struct{}, len(builtInToolDefs))
	for _, def := range builtInToolDefs {
		if def.Name == "" {
			t.Fatal("builtInToolDefs contains entry with empty Name")
		}
		if _, dup := seenDefs[def.Name]; dup {
			t.Fatalf("duplicate entry %q in builtInToolDefs", def.Name)
		}
		seenDefs[def.Name] = struct{}{}
		if def.ReplayPolicy == "" && def.ReplayFn == nil {
			t.Fatalf("tool %q must define ReplayPolicy or ReplayFn", def.Name)
		}
		if def.CodeNamespace == "" && !def.CodeExcluded {
			t.Fatalf("tool %q must define CodeNamespace or CodeExcluded", def.Name)
		}
	}

	var allSpecs []ToolSpec
	allSpecs = append(allSpecs, fleetToolSpecs()...)
	allSpecs = append(allSpecs, configToolSpecs()...)
	allSpecs = append(allSpecs, skillToolSpecs()...)
	allSpecs = append(allSpecs, customAdminToolSpecs()...)
	allSpecs = append(allSpecs, actionAdminToolSpecs()...)
	allSpecs = append(allSpecs, credentialAndMCPToolSpecs()...)
	allSpecs = append(allSpecs, sandboxToolSpecs()...)
	allSpecs = append(allSpecs, hostFileToolSpecs()...)
	allSpecs = append(allSpecs, hostExecToolSpec())
	allSpecs = append(allSpecs, transcribeToolSpec())
	allSpecs = append(allSpecs, codeModeToolSpecs()...)
	allSpecs = append(allSpecs, sandboxLifecycleToolSpecs()...)

	for _, sp := range allSpecs {
		name := sp.Function.Name
		def, ok := builtInToolIndex[name]
		if !ok {
			t.Fatalf("built-in tool spec %q is missing from builtInToolDefs", name)
		}
		ns, method, callPath := splitToolNamespace(name)
		if ns == "" || method == "" || callPath != ns+"."+method {
			t.Fatalf("unexpected code catalog split for %q: ns=%q method=%q callPath=%q", name, ns, method, callPath)
		}
		if def.CodeNamespace != "" && ns != def.CodeNamespace {
			t.Fatalf("namespace mismatch for %q: got %q, want %q", name, ns, def.CodeNamespace)
		}
	}

	if got := toolReplayPolicy("fleet_memory_proposals", `{"action":"list"}`); got != ReplayPolicySafe {
		t.Fatalf("expected fleet_memory_proposals list to be safe, got %q", got)
	}
	if got := toolReplayPolicy("fleet_memory_proposals", `{"action":"approve"}`); got != ReplayPolicyUnsafe {
		t.Fatalf("expected fleet_memory_proposals approve to be unsafe, got %q", got)
	}
	if !isExcludedFromCodeCatalog("code_exec") || !isDirectOnlyCodeTool("sandbox_reset") {
		t.Fatal("expected code catalog exclusion and direct-only metadata from registry")
	}
}
