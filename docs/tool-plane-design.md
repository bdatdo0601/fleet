# Fleet Tool Plane Design

Fleet's unified Tool Plane (`internal/toolplane`) runs inside `fleet serve` and operates standalone with or without `fleet-assistant`. It replaces split MCP registries, stateless `_tools/` scripts, and per-daemon approval logic with one Skill Pack catalog, Cedar policy engine, optional fast Jev risk guard, first-class 1Password + `fltsec_` Fetch Proxy, unified HITL approvals, and shared Seatbelt/`bwrap` Code Mode.

## Architecture (Strictly Acyclic)

- `internal/vault` — owns the primary Obsidian vault (`SOUL.md`, `STYLE.md`, `TRIAGE_POLICY.md`, `STREAM_PREFS.md`, `_agents/`, `Daily/`, `Inbox/`, `wiki/`, `raw/`).
- `internal/codemode` — shared pure-Go Seatbelt/`bwrap` sandbox runner, Secret Shield, `EgressProxy`, `PausableTimer`, Python 3 / Bun TS shims, and loopback bridge. Zero imports of `internal/toolplane` or `internal/assistant`.
- `internal/toolplane` — Skill Pack catalog, Cedar policy (`cedar-go`), optional Jev guard (`typesafe/jev-1.16`), 1Password client, Accounts & `fltsec_` Fetch Proxy, unified `tool_approvals` / `tool_grants` / `tool_audit_log` store (`toolplane.db`), and 4 runtimes (`daemon`, `bundle`, `openapi`/`graphql`, `mcp`). Never imports `internal/assistant`.
- `fleet-assistant` — runs its own local `internal/codemode` composite bridge (local `ui.*`, `topic_*`, `timer_*`, `goal_*`, `role_*`, `host_*`, `sandbox.*` in-process) and forwards Tool Plane pack calls and directives one-way over `toolplane.sock`.
- `fleet node` — exposes a 10-tool MCP gateway (`fleet_peers`, `fleet_message`, `fleet_watch`, `fleet_spawn` with `grant`, `fleet_skill`, `fleet_tools_search`, `fleet_tools_describe`, `fleet_tool_call`, `fleet_code_exec`, `fleet_tool_resume`).

## Plugin Manifest v2 (`packs[]`)

Daemon plugins (`slacker`, `observability`, `big-boi`, `fleet-desktop`, `big-boi-home`) declare `tool_provider` and multi-pack `packs[]` with independent `skill_dir`, `endpoint`, `match_tools`, `exposure` (`profile`, boolean `tags: { any, all, not }`, `repos`), and `approval` (`default`, `require_approval_tools`, `rules`).

## Policy Floor, Session Grants & Relaxation Guard

- Default floor (`default.cedar`): `work` devices cannot discover/invoke `personal` packs; untrusted assistant turns cannot modify policy/accounts or auto-approve mutations; trusted assistants and admins run queries automatically; mutations and cross-machine `fleet.spawn`/`fleet.message` default to `ASK`.
- Named Session Grants (`--grant`) compile into Cedar `forbid` rules that can only narrow a device's ceiling.
- Tightening policies via `fleet-policy` applies immediately in direct chat; relaxing policies or removing `forbid` rules requires a Web/Passkey `web_only` approval (`/#tools/approvals/<id>`).
- Optional fast Jev risk guard (`typesafe/jev-1.16`) inspects high-leverage inputs (`fleet.spawn`, `fleet.message`, `code_exec`) and fails closed to `ASK`.

## CLI & Web UI

- CLI: `fleet tools <packs|read|search|describe|call|exec|resume|grants|accounts|policy|simulate|approvals|migrate>`.
- Web UI: `#tools` (Skill Packs, Playground & Code Mode, Policy & Access Simulator, Accounts & Grants, Approvals & Audit) and `#tools/approvals/<id>`.
