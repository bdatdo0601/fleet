package assistant

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestLLMWikiToolsSearchExclusionAndAutoWrite(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("wiki/concepts/nebulamesh.md", "---\ntype: concept\nupdated: 2026-12-13\n---\n# Nebula Mesh\nNebula Mesh uses mutual TLS tunnels across peers.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("wiki/sources/nebula-paper.md", "---\ntype: source\nupdated: 2026-12-13\n---\n# Nebula Source\nNotes on Nebula Mesh routing.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("raw/nebula-clip.md", "# Raw Clip\nNebula Mesh raw clipping text.\n"); err != nil {
		t.Fatal(err)
	}
	eng.SyncAllVaultIndexes(t.Context())

	// 1. syncVaultFiles must never index raw/ chunks into assistant_vault_chunks.
	rawStates, err := eng.Store().VaultIndexFileStates(PrimaryVaultName)
	if err != nil {
		t.Fatal(err)
	}
	for rel := range rawStates {
		if strings.HasPrefix(strings.ToLower(rel), "raw/") {
			t.Fatalf("expected raw/ excluded from vault index, found %q", rel)
		}
	}

	// 2. vault_list tool lists files under prefix cleanly.
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	listedRaw, err := eng.dispatchVaultTool(t.Context(), "vault_list", map[string]any{"prefix": "wiki/concepts/"}, `{"prefix":"wiki/concepts/"}`, tctx)
	if err != nil {
		t.Fatalf("vault_list failed: %v", err)
	}
	listed, ok := listedRaw.([]VaultFileInfo)
	if !ok || len(listed) != 1 || listed[0].Path != "wiki/concepts/nebulamesh.md" {
		t.Fatalf("unexpected vault_list result: %#v", listedRaw)
	}

	// 3. vault_search excludes raw/ by default (FTS index path) and includes raw/ on include_raw or path_prefix="raw/".
	defRes, err := eng.dispatchVaultTool(t.Context(), "vault_search", map[string]any{"query": "Nebula Mesh"}, `{"query":"Nebula Mesh"}`, tctx)
	if err != nil {
		t.Fatalf("vault_search default failed: %v", err)
	}
	for _, h := range defRes.([]VaultSearchHit) {
		if strings.HasPrefix(strings.ToLower(h.Path), "raw/") {
			t.Fatalf("default vault_search must exclude raw/, got %+v", h)
		}
	}
	conceptRes, err := eng.dispatchVaultTool(t.Context(), "vault_search", map[string]any{"query": "Nebula", "path_prefix": "wiki/concepts/"}, `{"query":"Nebula","path_prefix":"wiki/concepts/"}`, tctx)
	if err != nil {
		t.Fatalf("vault_search path_prefix failed: %v", err)
	}
	conceptHits := conceptRes.([]VaultSearchHit)
	if len(conceptHits) != 1 || conceptHits[0].Path != "wiki/concepts/nebulamesh.md" {
		t.Fatalf("expected only nebulamesh.md for wiki/concepts/, got %+v", conceptHits)
	}
	rawOnlyRes, err := eng.dispatchVaultTool(t.Context(), "vault_search", map[string]any{"query": "clipping", "path_prefix": "raw/"}, `{"query":"clipping","path_prefix":"raw/"}`, tctx)
	if err != nil {
		t.Fatalf("vault_search raw/ failed: %v", err)
	}
	rawHits := rawOnlyRes.([]VaultSearchHit)
	if len(rawHits) != 1 || rawHits[0].Path != "raw/nebula-clip.md" {
		t.Fatalf("expected raw/nebula-clip.md for path_prefix=raw/, got %+v", rawHits)
	}
	incRes, err := eng.dispatchVaultTool(t.Context(), "vault_search", map[string]any{"query": "Nebula", "include_raw": true}, `{"query":"Nebula","include_raw":true}`, tctx)
	if err != nil {
		t.Fatalf("vault_search include_raw failed: %v", err)
	}
	foundRaw := false
	for _, h := range incRes.([]VaultSearchHit) {
		if h.Path == "raw/nebula-clip.md" {
			foundRaw = true
		}
	}
	if !foundRaw {
		t.Fatalf("expected raw/nebula-clip.md when include_raw=true, got %+v", incRes)
	}

	// 4. DefaultConfig allows auto-write to wiki/ without HITL while raw/ requires HITL approval.
	if _, err := eng.dispatchVaultTool(t.Context(), "vault_write", map[string]any{
		"path":    "wiki/concepts/auto.md",
		"content": "# Auto\nSaved without HITL.\n",
	}, `{"path":"wiki/concepts/auto.md","content":"# Auto\nSaved without HITL.\n"}`, tctx); err != nil {
		t.Fatalf("expected wiki/ write to auto-succeed under DefaultConfig, got %v", err)
	}
	_, rawWriteErr := eng.dispatchVaultTool(t.Context(), "vault_write", map[string]any{
		"path":    "raw/protected.md",
		"content": "overwrite",
	}, `{"path":"raw/protected.md","content":"overwrite"}`, tctx)
	if _, ok := errors.AsType[*approvalRequiredError](rawWriteErr); !ok {
		t.Fatalf("expected HITL approvalRequiredError for raw/ write, got %v", rawWriteErr)
	}
}

func TestLLMWikiPromptPrefixAndTurnInjection(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	ch, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Fresh scaffolded wiki/index.md has no non-empty body and is omitted from cached memPrefix.
	msgsEmpty := eng.buildPromptMessages(t.Context(), *ch, []Message{{Role: "user", Content: "hello there"}}, DefaultAliases())
	if strings.Contains(fmt.Sprint(msgsEmpty[0].Content), "## Wiki Index (wiki/index.md)") {
		t.Fatalf("expected empty scaffolded wiki/index.md omitted from system prompt")
	}

	// 2. Populated wiki/index.md appears in cached memPrefix (parts[1]) and truncates past maxPromptWikiIndexBytes.
	var bigIndex strings.Builder
	bigIndex.WriteString("# Wiki Index\n\n## Concepts\n")
	for i := range 120 {
		fmt.Fprintf(&bigIndex, "- [[wiki/concepts/topic-%03d]]: Detailed summary entry number %03d explaining architecture and tradeoffs.\n", i, i)
	}
	if _, err := v.WriteFile("wiki/index.md", bigIndex.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("wiki/log.md", "# Wiki Log\n## [2026-12-13] ingest | Consensus Protocol\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("wiki/concepts/raft-consensus.md", "# Raft Consensus\nRaft elects a single leader using randomized election timeouts and replicated log entries.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("raw/raft-notes.md", "# Raw Raft\nRaw notes mentioning randomized election timeouts.\n"); err != nil {
		t.Fatal(err)
	}
	eng.SyncAllVaultIndexes(t.Context())

	msgs := eng.buildPromptMessages(t.Context(), *ch, []Message{{Role: "user", Content: "Explain Raft leader election timeouts"}}, DefaultAliases())
	parts, ok := msgs[0].Content.([]PromptPart)
	if !ok || len(parts) < 3 {
		t.Fatalf("expected >=3 system prompt parts (static, cached memPrefix, runtime), got %T len=%d", msgs[0].Content, len(parts))
	}
	if parts[1].CacheControl == nil {
		t.Fatalf("expected cached memPrefix in parts[1], got nil CacheControl")
	}
	if !strings.Contains(parts[1].Text, "## Wiki Index (wiki/index.md)") || !strings.Contains(parts[1].Text, "truncated; use vault_read") {
		t.Fatalf("expected truncated Wiki Index in cached memPrefix, got:\n%s", parts[1].Text)
	}

	// 3. Turn user message includes [Relevant Wiki] pointing to wiki/concepts/raft-consensus.md and excludes wiki/index.md, wiki/log.md, and raw/.
	userText, ok := msgs[1].Content.(string)
	if !ok {
		t.Fatalf("expected string user content, got %T", msgs[1].Content)
	}
	if !strings.Contains(userText, "[Relevant Wiki") {
		t.Fatalf("expected [Relevant Wiki] turn injection, got %q", userText)
	}
	if !strings.Contains(userText, "wiki/concepts/raft-consensus.md") {
		t.Fatalf("expected raft-consensus.md in [Relevant Wiki], got %q", userText)
	}
	if strings.Contains(userText, "wiki/index.md") || strings.Contains(userText, "wiki/log.md") || strings.Contains(userText, "raw/raft-notes.md") {
		t.Fatalf("expected index/log/raw excluded from [Relevant Wiki], got %q", userText)
	}
	_, wikiSection, _ := strings.Cut(userText, "[Relevant Wiki")
	if len("[Relevant Wiki"+wikiSection) > proactiveTurnWikiBudgetBytes {
		t.Fatalf("expected [Relevant Wiki] section <= %d bytes, got %d", proactiveTurnWikiBudgetBytes, len("[Relevant Wiki"+wikiSection))
	}

	// 4. Stopword-only prompt skips wiki block cleanly.
	stopMsgs := eng.buildPromptMessages(t.Context(), *ch, []Message{{Role: "user", Content: "ok thanks yes"}}, DefaultAliases())
	if strings.Contains(fmt.Sprint(stopMsgs[1].Content), "[Relevant Wiki") {
		t.Fatalf("expected stopword-only message to skip [Relevant Wiki], got %v", stopMsgs[1].Content)
	}
}
