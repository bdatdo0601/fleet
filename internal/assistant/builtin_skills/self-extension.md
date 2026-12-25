---
name: self-extension
description: 4-tier self-modification ladder, _tools/ authoring in Python/TS, and sandbox toolkit.
tags: [self-mod, custom-tools, runtime, code-mode]
---
# Self-Modification & Custom Tools (`_tools/`)

## 1. The 4-Tier Self-Modification Ladder
1. **Behavior & Playbooks (Assistant Vault):** Edit `_agent/SOUL.md` or `_skills/<name>/SKILL.md` via `vault_write` / `skill_write` (`vault.write` / `skill.write` in Code Mode). Keep cross-domain playbooks and user overrides here; domain tool manuals belong in plugin `skills/`.
2. **Settings, Routing, Alerts & Stateless Ad-Hoc MCPs:** Use `assistant_config_get` / `assistant_config_update` (`config.get` / `config.update`), `assistant_config_alerts`, `mcp_configure` / `mcp_activate` / `mcp_restart` (`mcp_admin.*`), and `fleet_events_trace`. Use `mcp_configure` for stateless external connectors (docs, public APIs, experiments). Note: `host_access`, `auto_approve`, `events.trust_rules`, and `events.inbox` are Settings/CLI-only.
3. **New Reusable Tools (Hot-Reloaded Runtime Extensions):** Author `_tools/<name>/` using `custom_tool_write` (`custom_admin.write` in Code Mode). Immediately after approval, `custom.<name>(...)` runs inside the isolated `fleet-assistant` Seatbelt sandbox with zero restart.
4. **Domain Plugins & Core Fleet (`slacker`, custom plugins, `fleet`):** For account-bound, stateful, event-emitting, or UI-backed integrations (e.g., personal Google Workspace/DoorDash/GitHub/home automation in a personal/domain plugin, Slack in `slacker`, or a new Fleet plugin), or for Fleet bugs/schemas/UI, spawn a coding agent via `fleet_spawn_agent` on an awake Mac (`laptop` / `office`) targeting the plugin or `fleet` repo.

## 2. Authoring `_tools/<name>/` Custom Tools
- **Naming:** snake_case matching `^[a-z][a-z0-9_]{0,47}$`.
- **Runtime:** Python (`lang="python"`, default, `run.py`) or TypeScript (`lang="ts"`, `run.ts`).
- **Inputs & Outputs:**
  - Read input parameters from `ARGS` (dict in Python; `Record<string, any>` in TS).
  - Return structured data via the final expression or `RESULT = ...` in Python (`return ...` in TS).
  - Call any Fleet/MCP/Vault/UI/Credential API inside your tool (`fleet.*`, `vault.*`, `mcp.*`, `creds.*`, `ui.*`, `custom.*`).
  - Companion helper modules passed via `files={"helper.py": "..."}` are importable from `$FLEET_CUSTOM_TOOL_DIR` (`sys.path[0]` in Python).
- **Security & Approval:**
  - `_tools/` is never auto-writable or deletable via `vault_write` / `vault_delete`. Every `custom_tool_write` or `custom_tool_approve` stores a cryptographic SHA-256 digest of all bundle files in local `assistant.db`.
  - If a file in `_tools/<name>/` is edited externally (e.g. via Git or Obsidian Sync), execution fails closed until you inspect with `custom_tool_read` and re-approve with `custom_tool_approve`.
  - Set `internet=true` only if external HTTP egress proxy access is required; set `allow_background=true` only when safe for unattended timer/event runs.
  - Pre-installed `fleet-assistant` OS user-space toolkit: Python 3 venv (`pypdf`, `pdfplumber`, `pymupdf`, `weasyprint`, `reportlab`, `python-docx`, `openpyxl`, `python-pptx`, `pandas`, `duckdb`, `matplotlib`, `pillow`, `tabulate`), Bun TypeScript (`bun`), `pandoc`, `poppler-utils`, `tesseract`, `sqlite3`, `jq`, `ripgrep`, `uv` (update packages via `fleet assistant user update`).

## 3. Example (`code_exec` Python)
```python
custom_admin.write(
    name="triage_prs",
    description="Summarize open Fleet sessions and recent GitHub events",
    parameters={"type": "object", "properties": {"limit": {"type": "integer"}}},
    code="""
limit = ARGS.get("limit", 10)
agents = fleet.list_agents()
events = fleet.events_list(limit=limit)
RESULT = {"agents": len(agents), "events": len(events)}
""",
)
custom.triage_prs(limit=5)
```

## 4. Authoring Composer Actions (`action_admin.*`)
- Register zero-assistant-wake quick actions in SQLite so short chat inputs match via Stage 1 (Jev), extract inputs via Stage 2 (Clairic / Jev / Fast — which automatically receives recent visible chat stream messages, reply target, and linked briefing metadata), prompt missing fields via embedded A2UI `ui_dsl`, and submit Stage 3 directly.
- Bind existing MCP tools (`target_kind="mcp"`, `target_ref="mcp.<server>.<tool>"`) or pair `custom_admin.write` + `action_admin.write` (`target_kind="custom_tool"`, `target_ref="custom.<name>"`) inside one `code_exec` block.
- Always dry-run new actions with `action_admin.test(id=..., utterances=[...])` to verify retrieval, Jev routing, schema extraction, and `ui_dsl` compilation.

```python
action_admin.write(
    id="reminders.add",
    label="Add Apple Reminder",
    trigger="User wants to add an item to Apple Reminders",
    examples=["add eggs to my reminders", "remind me in apple reminders to call Alex"],
    input_schema={
        "type": "object",
        "properties": {
            "title": {"type": "string", "title": "Title"},
            "due": {"type": "string", "title": "Due date", "format": "date-time"},
        },
        "required": ["title"],
    },
    extract_fields={
        "title": {"type": "text", "instructions": "Reminder task title"},
        "due": {"type": "datetime", "instructions": "Optional due date/time, null if omitted"},
    },
    ui_dsl='Form("", [TextField("title", "Title"), DateTimeInput("due", "Due")], submit="Add Reminder", action="submit_action")',
    target_kind="mcp",
    target_ref="mcp.apple-reminders.create_reminder",
    execution_policy="auto",
    transcript_mode="compact_log",
)
action_admin.test(id="reminders.add", utterances=["add buy milk to apple reminders"])
```
