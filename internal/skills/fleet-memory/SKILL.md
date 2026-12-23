---
name: fleet-memory
description: >-
  Search, read, save, link, reinforce, and archive shared Fleet graph memories
  synced across devices and harnesses (claude, codex, antigravity). Fluid,
  zero-approval memory with automatic activation decay, Mastra observations,
  and linked wiki resources.
---

# Fleet Memory CLI (v3)

Pass `--session <id>` from `SessionStart` so repo scope resolves accurately, and pass `--json` for structured output. All scopes are writable directly (zero approval gates); every mutation writes an immutable revision for 1-click undo.

## Commands

- **Search memories (hybrid BM25 + vector + 1-hop graph expansion):**
  `fleet memory search QUERY [--scope current|global|repo:<name>|device:<name>|wiki:agent|all] [--kind preference|constraint|decision|procedure|project|commitment|person|resource] [--pinned] [--session SID] [--limit 20] [--json]`
- **List recent memories:**
  `fleet memory ls [--scope S] [--kind K] [--pinned] [--session SID] [--all] [--limit 30] [--json]`
- **Read full memory node (with graph links, evidence, usage, and optional history):**
  `fleet memory get TARGET [--scope S] [--history] [--json]`
- **Create or update a memory node:**
  `fleet memory set TARGET [BODY] [--scope S] [--kind K] [--summary S] [--pinned] [--source fleet] [--session SID] [--stdin] [--json]`
- **Link two memory nodes with a typed edge:**
  `fleet memory link SRC_SCOPE/KEY REL DST_SCOPE/KEY [--reason R]`
  (`REL`: `supersedes|overrides|derived_from|requires|supports|contradicts|references|part_of`)
- **Record usefulness or fault (MeaCulpa) feedback:**
  `fleet memory feedback TARGET helpful|corrected [--scope S] [--note N]`
- **Inspect graph neighborhood / contradictions:**
  `fleet memory graph [CENTER_SCOPE/KEY] [--scope S] [--kind K] [--rel R] [--json]`
- **Run Observer, Reflector, or Decay sweep:**
  `fleet memory observe`, `fleet memory reflect`, `fleet memory decay`
- **Archive (soft-delete) or revert a memory:**
  `fleet memory rm TARGET [--scope S]`, `fleet memory revert TARGET --rev N`

## Rules

- Save standing cross-fleet preferences or invariants with `--scope global --kind preference|constraint --pinned`.
- Save architectural choices with `--kind decision` and link them to constraints or `wiki:agent/...` resources.
- Call `fleet memory feedback TARGET corrected` when a recalled memory turns out stale or wrong.
- Never save ephemeral task state or code facts derivable from git; update existing keys instead of duplicating.
