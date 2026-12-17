# Fleet Always-On Assistant — End-to-End Design

An always-on, sleep-wake personal assistant and second-brain coordinator built natively into `fleet` as a single `CGO_ENABLED=0` Go binary (pure-Go SQLite, zero CGO). Hosted on an always-on lighthouse Mac (16GB) and accessed from any admin Mac or phone over Mobile Nebula via the embedded Fleet Console PWA.

---

## 1. Design Principles & Architecture

1. **Sleep-wake-repeat (0 tokens at rest):** Inspired by Anthropic's *Building always-on agents*, the assistant sleeps almost all the time (~20–30 MB baseline RAM inside `fleet serve`) and wakes only for discrete runs triggered by chat messages, scheduled timers, events, or human approvals.
2. **Nebula mesh identity:** No public HTTP ports or extra auth stack. All `/v1/assistant/*` routes and `/assistant-widget` are admin-only and authenticated via `fleet.Identify` (Nebula source IP) plus `Host`/`Origin` anti-DNS-rebinding checks.
3. **Single binary, auto-synced:** Embedded PWA assets (`go:embed`) + pure-Go SQLite (`modernc.org/sqlite`), updated automatically on the lighthouse via `fleet sync`.
4. **System 1 + System 2 separation:** Cheap, non-generative Decision Models (`typesafe/jev-1.16`, ZDR-eligible) handle routing/triage; OpenRouter LLMs handle reasoning with `zdr: true` and explicit `cache_control` prefix caching.
5. **Zero-exposure secrets & scoped blast radius:** No shell/bash tool is exposed to the assistant. Secrets live in a scoped 1Password vault (`Fleet-Agent`) resolved in memory at runtime and scrubbed from responses.

```text
Phone (Mobile Nebula PWA) / Admin Mac Browser
        │  HTTPS/HTTP + SSE over Nebula (:7443)
        ▼
fleet serve  (internal/server/assistant.go + internal/assistant/)
  ├── Embedded PWA (#chat, #skills, /assistant-widget sandboxed iframe)
  ├── ~/.fleet/assistant.db        (SQLite WAL: channels, messages, inbox, timers, approvals, outbox)
  ├── ~/.fleet/assistant.json      (OpenRouter/ZDR config, model slots, MCP servers, credential aliases)
  ├── ~/.fleet/op-service-account.token  (0600, optional 1Password Service Account token)
  ├── Single-worker Inbox Loop     (concurrency = 1 per wake-up)
  ├── 30s Scheduler                (assistant_timers + digests + pull sources)
  ├── System-1 Decision Router     (OpenRouter /decisions -> fast / balanced / frontier)
  ├── System-2 Streaming Loop      (OpenRouter /chat/completions + cache_control + ZDR)
  ├── In-process Tools             (fleet_*, skill_*, vault_*, timer_*, outbox_notify, render_*, credential_*)
  └── Stdio MCPManager             (external MCP servers: gcal, gmail, search, etc.)
        │
        ▼
Assistant Markdown Vault (default ~/.fleet/assistant-vault; optional Git or obsidian-headless sync)
  ├── _agent/SOUL.md               (static directives)
  ├── _agent/memory/REFLECTIONS.md (condensed durable context, cached prefix)
  ├── _agent/memory/OBSERVATIONS.md (append-only dated Observer log, cached prefix)
  ├── _skills/<name>/SKILL.md      (progressive-disclosure skill library)
  ├── Daily/ · Inbox/              (auto-writable capture folders)
  └── Projects/ · People/ · ...    (read anywhere; writes require HITL approval)
```

---

## 2. The Five Always-On Primitives (`~/.fleet/assistant.db`)

Managed in `internal/assistant/store.go`:

1. **Event Inbox (`assistant_inbox`):** Durable queue with `dedupe_key` (`UNIQUE`). Chat messages, timer ticks, event triggers, and approval resolutions enqueue rows; a single worker (`runWorker`) claims and processes one event at a time so concurrent runs never collide.
2. **Timers (`assistant_timers`):** `runScheduler` ticks every 30 seconds, enqueuing due one-shot (`once`), recurring (`interval`), or 5-field `cron` timers.
3. **Memory (`assistant_messages` + Vault files):** Active tail stays in `(channel_id, context_epoch)` (`Reset Context` bumps `context_epoch` while preserving UI scrollback). Background Observational Memory distills unobserved messages into `_agent/memory/OBSERVATIONS.md` and condenses `_agent/memory/REFLECTIONS.md`.
4. **Permissions & Deferred HITL Approvals (`assistant_approvals`):** Sensitive actions (`fleet_slack_send`, `vault_write`/`vault_append`/`vault_delete` outside `auto_write_dirs`, `http_request_with_credential` when `require_approval=true`, and configured external MCP tools) pause the run cleanly, persist a pending approval row, emit an inline **Approve / Deny** card over SSE, and consume zero tokens while waiting. Approving via `#chat` or `fleet assistant approve <id>` enqueues an `approval` event that executes the tool and resumes the conversation.
5. **Outbox (`assistant_outbox`):** Stores proactive notifications emitted via `outbox_notify` and fans them out over SSE (`outbox` event).

---

## 3. End-to-End Flows

### A. Interactive Chat & Streaming (`#chat`)
1. Browser subscribes to `GET /v1/assistant/stream` (SSE with 25s `: keepalive` comments and sequenced `run.*` / `message.*` events; `web/src/sw.ts` builds to `sw.js` and bypasses cache for `/v1/assistant/stream`).
2. User submits a prompt via `POST /v1/assistant/messages` (optionally selecting a model in the picker or prefixing `/astra`, `/opus`, `/sonnet`, `/muse`, `/deepseek`, `/nano`, `/auto`).
3. `Engine.EnqueueUserMessage` persists the user message, broadcasts `message_created`, enqueues an `inbox` item, and wakes `runWorker`.
4. `Engine.resolveTurnRoute` applies the 5-level override hierarchy:
   1. Leading slash alias in message (`/astra ...`, etc. — stripped from prompt text)
   2. Explicit UI/CLI `model` override
   3. Matching skill `SKILL.md` frontmatter `model:`
   4. Channel default `model` (`general`, `fleet-ops`, `briefing`, or custom)
   5. System role default (background automated turns such as `timer` and `event_digest` use `models.fast`; interactive `chat` defaults to **Hybrid** auto-routing via `routing.mode`: `hybrid` | `gate` | `auto` | `off`). When auto-routing runs, OpenRouter `/api/alpha/decisions` (`typesafe/jev-1.16` with a 2s timeout and `provider: {zdr, data_collection}` when on `openrouter.ai`) evaluates `needs_frontier` (and `same_topic` when a Topic Grant is active) over the prompt + recent tail:
      - `< borderline_prob` (`0.60`): runs immediately on `default_chat` (`claude-haiku-5.5`).
      - `borderline_prob .. gate_prob` (`0.60–0.80`, `hybrid` mode): runs immediately on `default_chat` and attaches a 1-tap `frontier_retry` bar (`Retry with <frontier>` / `Retry + unlock topic`).
      - `>= gate_prob` (`0.80`): auto-approves Frontier if a context-scoped **Topic Grant** is active (same topic, within `grant_max_turns`, `grant_max_cost_usd`, `grant_idle_minutes`, and `daily_soft_cap_usd`); otherwise pauses with an inline HITL escalation card (`Use Frontier (this topic)` / `Once` / `Use Haiku`, no Discord alert). In `auto` mode it escalates unattended; on Decisions API error/timeout it fails open to `default_chat`.
5. `openRouterClient.StreamChat` sends the cache-ordered minimal core prompt (`SOUL.md` + 4-tier Self-Modification ladder + Code Mode instructions + compact Skills Catalog + dynamic runtime state → `REFLECTIONS.md` + `OBSERVATIONS.md` with `cache_control: ephemeral` → active tail) with `zdr: true`, streaming `delta`, `tool_start`, `tool_done`, `approval`, and `message_done` SSE events. Verbose reference guides (`generative-ui`, `self-extension`, `fleet-ops-routing`, `credentials-and-mcp`, `lighthouse-self-config`) live in scaffolded on-demand `SKILL.md` playbooks so the base prompt stays lean while `needs_frontier` routing escalates self-configuration and tool-authoring turns.

### B. Generative UI & Sandboxed Widgets
- **Prompt Contract (`buildPromptMessages`):** Injects a compact Generative UI contract (`ask_form`, `render_table`, `render_dashboard`, `render_ui`, `render_card`, `render_widget`, `render_a2ui`) prohibiting fenced JSON/HTML/DSL in Markdown, noting that attached UI renders below prose, pointing to `skill_read("generative-ui")` for the full catalog/DSL reference, and appending compact `[Attached UI: ...]` markers on prior assistant turns so conversation history stays consistent.
- **Semantic Tools & OpenUI-Style Compact DSL (`internal/assistant/ui_dsl.go`):** `ask_form`, `render_table`, and `render_dashboard` compile typed high-level parameters deterministically into canonical A2UI v0.9 payloads with zero extra LLM latency. `render_ui` (and `render_a2ui(dsl=...)`) also accepts a compact, line-oriented OpenUI-style DSL (`Column`, `Row`, `Card`, `Tabs`, `Tab`, `Form`, `TextField`, `Select`, `MultiSelect`, `CheckBox`, `Slider`, `DateInput`, `Table`, `Metric`, `Badge`, `KeyValue`, `Button`) compiled server-side into validated A2UI v0.9.
- **Dedicated UI Subagent & Built-in Skill (`internal/assistant/ui_subagent.go`, `builtin_skills/generative-ui.md`):** When `render_ui` receives `intent` + `data` without `dsl`, `Models.Fast` runs with the embedded `generative-ui` playbook (also seeded to `_skills/generative-ui/SKILL.md`), compiles DSL or sandboxed HTML, and automatically retries once on validation/CSP failure.
- **Turn Reliability & Fence Recovery:** `runAgentTurn` preserves prose emitted alongside UI tool calls when the following round returns empty or a *"card attached"* stub, and `finishTurnSuccess` rescues any leaked ```` ```render_card ````, ```` ```render_a2ui ````, ```` ```a2ui ````, ```` ```ui ````, ```` ```openui ````, or ```` ```render_widget ```` blocks into validated `WidgetPayload` entries while stripping the raw fences from Markdown.
- **Standardized A2UI v0.9 Native Surfaces (`render_a2ui` / `render_card(kind="a2ui")`):** Flat component graph (`Column`, `Row`, `Card`, `List`, `Tabs`, `Divider`, `Modal`, `Text`, `Icon`, `Image`, `Button`, `TextField`, `CheckBox`, `ChoicePicker`, `Slider`, `DateTimeInput`) plus Fleet extensions (`Badge`, `Metric`, `Table`, `KeyValue`) with reactive JSON Pointer `dataModel` bindings (`{"path":"/x"}`, `"@ /x"`, `{{ /x }}`), server-side cycle/CSP validation (`internal/assistant/a2ui.go`), and native Svelte rendering (`web/src/components/chat/ChatA2UISurface.svelte`, `web/src/lib/chat/a2ui.ts`). In Discord, surfaces with 1–4 prompt buttons and no inputs mirror as embeds + clickable buttons + `"Open in Fleet"`; surfaces with forms, tabs, or >4 buttons render a summary embed with an `"Open in Fleet"` prompt button.
- **Typed Native Cards (`render_card`):** Schema-validated `agents`, `agenda`, `choices`, `key_value`, `markdown`, `mcp_oauth`, and `location_opt_in` rendered directly in Svelte (`web/src/components/chat/ChatMessageWidgets.svelte`, `ChatMCPOAuthCard.svelte`, `ChatApprovalCard.svelte`) so tappable choice buttons send follow-up prompts on mobile.
- **Interactive HTML Widgets, `window.fleet` Bridge & MCP Apps (`internal/assistant/mcp_apps.go`, `web/src/components/chat/ChatWidgetFrame.svelte`, `web/src/lib/chat/widgetBridge.ts`):** Rendered inside `<iframe sandbox="allow-scripts" src="/assistant-widget">` (omitting `allow-same-origin` so scripts run in an opaque `null` origin). `/assistant-widget` omits `X-Frame-Options` and enforces `Content-Security-Policy: default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'self'`, exposing `window.fleet` (`submit`, `sendPrompt`, `callTool`, `updateContext`, `getTheme`, `getToolInput`, `getToolResult`, `onThemeChange`) plus MCP Apps JSON-RPC 2.0 handlers (`ui/initialize`, `ui/message`, `ui/update-model-context`, `ui/notifications/size-changed`, `tools/call`) with slash-command safety via `classifyWidgetAction`. External MCP tools advertising `_meta.ui.resourceUri` (`ui://`) fetch and attach their sandboxed HTML widget automatically via `resources/read`, and `POST /v1/assistant/widget/mcp-call` proxies read-only, non-approval tools strictly against the message's persisted server binding.

### C. Observational Memory & Markdown Vault
- **File layout (`internal/assistant/vault.go`):** Strict path jailing rejects `..`, absolute paths, NUL bytes, and symlink escapes.
- **Two-tier cross-device memory split:**
  - **Fleet shared memory (`~/.fleet/memory.db`):** Standing `global/always` rules and repo/device notes shared with Claude Code, Codex, and Antigravity via `fleet_memory_*`.
  - **Primary Agent Vault (default `~/.fleet/assistant-vault` or configured `vault_path`):** Assistant directives (`_agent/SOUL.md`), skills (`_skills/*/SKILL.md` including the built-in `llm-wiki` playbook + optional companion files and `.fleet-skill.json` provenance, with optional `mcp_servers: [...]` YAML frontmatter to auto-activate `on_demand` MCP servers on `skill_read`), hot-reloadable runtime custom tools (`_tools/<name>/tool.json` + `run.py`/`run.ts`), daily notes (`Daily/`), captures (`Inbox/`), immutable source documents (`raw/` + `raw/assets/`, excluded from `vault_search` by default and protected behind HITL approval), compounding compiled knowledge (`wiki/` with `wiki/index.md`, `wiki/log.md`, `sources/`, `entities/`, `concepts/`, `comparisons/`, listed via `vault_list` and surfaced via cached `wiki/index.md` + proactive `[Relevant Wiki]` turn hints), and Observational Memory (`_agent/memory/OBSERVATIONS.md` + `REFLECTIONS.md`).
  - **Self-Modification & Hot-Reloadable `_tools/` (`internal/assistant/custom_tools.go`):** Follows a 4-tier Runtime vs. Fleet Repo boundary: (1) behavior/playbooks in `_agent/` & `_skills/`, (2) settings/routing/alerting/MCPs via `assistant_config_*` / `mcp_*` / `fleet_notify_job` (`host_access` and `auto_approve` remain Settings/CLI-only), (3) new reusable runtime workflows in `_tools/<name>/` authored via `custom_tool_write` (`custom_admin.write` in Code Mode) and immediately callable as `custom.<name>(...)` inside the Seatbelt sandbox, and (4) core Go/UI/security changes delegated via `fleet_spawn_agent` to an awake Mac on the `fleet` repo. `_tools/` is never auto-writable or deletable by `vault_write`/`vault_append`/`vault_delete`, stores a deterministic SHA-256 bundle digest + permission flags (`internet`, `require_approval`, `allow_background`) in `assistant_custom_tools` (`assistant.db`), stages verified in-memory bytes per run (TOCTOU-free, depth-capped at 3), and blocks execution on any unapproved or externally modified bundle until `custom_tool_approve` runs in direct user chat.
  - **Self-Installing Skill Catalog (`internal/assistant/skill_registry.go`):** Pure-Go registry client parallel to `mcp_*` self-setup: `skill_search` (queries `skills.sh/api/search`), `skill_fetch` (previews `owner/repo@skill`, GitHub URLs, `skills.sh` URLs, or direct HTTPS `SKILL.md` bundles), `skill_install` (direct chat only, HITL-approved with commit-SHA pinning, SSRF public-only egress, `sync_to_fleet` stripping, non-executable `0644` writes, git auto-commit), `skill_read(name, file?)` for companion files, and `skill_remove` (HITL-approved). The `#skills` Web Console also provides **Install from Registry** search and 1-click installation.
  - **Personal Vault Boundary:** Fleet manages only the primary agent vault; personal Obsidian vaults (such as `~/personal-vault`) are configured, indexed, and synced by plugins (for example, `big-boi` via `manifest.config` and `mcp__big-boi__bigboi_vault_*`).
- **Vault hybrid search (`internal/assistant/vault_index.go`):** `assistant_vault_chunks` + `assistant_vault_chunks_fts` incrementally chunks `.md` files in the primary agent vault (H1/H2/H3 aware) on mtime/size changes and fuses FTS5 BM25 + optional cosine vector similarity (`embeddings`, e.g. Ollama `nomic-embed-text`) via Reciprocal Rank Fusion (`k=60`), degrading cleanly to pure FTS5 when offline. Shared `~/.fleet/memory.db` (`internal/memory/embed.go`) supports the same hybrid FTS5 + `memories.embedding` search with async backfill (`fleet memory embed`) and upgraded Ollama curator defaults (`qwen3:8b`, `num_ctx: 8192`).
- **Local LLM routing (`local/<model>`):** `local_llm` lets `/local` turns (plus private roles like `observer` or `reflector`) route to a local Ollama/MLX OpenAI-compatible server (`keep_alive: "2m"` scale-to-zero, `num_ctx: 16384`, flattened system prompt without `cache_control`).
- **Local voice transcription (`internal/assistant/transcribe.go`):** Optional one-shot `ffmpeg` + `whisper-cli` auto-transcribes uploaded voice/audio attachments on arrival (replacing placeholder text before routing) and exposes the `transcribe_audio` tool for sandbox or vault audio files.
- **Observer & Reflector (`RunObserver` / `RunReflector`):** Automatically triggers in three situations: (1) when a channel's unobserved messages exceed `observer_threshold_tokens` (default `3000`), (2) via the background scheduler when a channel has substantive unobserved turns idle for `observer_idle_minutes` (default `30`, `0` disables), and (3) asynchronously when resetting/clearing a channel (`New Chat` / `/reset`) using a pre-delete snapshot so unobserved history is preserved. Distills dated `🔴`/`🟡`/`🟢` bullets into `OBSERVATIONS.md` and marks messages `observed=1`. When `OBSERVATIONS.md` exceeds `reflector_threshold_bytes` (default `24000`), `RunReflector` condenses `REFLECTIONS.md` and archives the raw block to `_agent/memory/archive/YYYY-MM.md`, auto-committing to local `.git` if present.
- **Optional Headless Obsidian Sync:** Fleet works out of the box with any local Markdown directory (plus optional Git auto-commit). If you also want Obsidian Sync, `fleet assistant sync-install` installs the per-user LaunchAgent `io.github.bdatdo0601.fleet.obsidian-sync` running `ob sync --continuous` for the primary agent vault. Personal vaults are synced by their owning plugin (e.g. `big-boi`).

### D. Zero-Exposure 1Password Credentials & External MCPs
- **Lighthouse Service Account:** `fleet assistant op-setup` delivers a scoped `OP_SERVICE_ACCOUNT_TOKEN` (limited to your `Fleet-Agent` vault) over Nebula into `~/.fleet/op-service-account.token` (`0600`).
- **OpenRouter key without plaintext on disk:** Passing `--api-key-op-ref "op://Fleet-Agent/OpenRouter/credential"` stores only the `op://` reference in `assistant.json` and resolves the key into memory (5-minute cache).
- **1Password HTTP proxy (`http_request_with_credential`):** Looks up a configured `CredentialPolicy` alias, validates URL host against `allowed_hosts`, injects the header in memory, and scrubs the secret (and URL-encoded variant) from any response or error before returning to the LLM.
- **Stdio & HTTP MCP Manager (`internal/assistant/mcpclient.go`, `mcp_oauth.go`):** Spawns stdio servers or connects to Streamable HTTP/SSE servers (`2025-03-26`, cursor-paginated `tools/list`) from `mcp_servers` lazily, resolving `env_refs`/`header_refs` (`op://...`) in memory and supporting OAuth 2.0/2.1 Authorization Code + PKCE (`S256`) with automatic token refresh + `401` retry (persisting tokens in `assistant_mcp_oauth_tokens` and scrubbing all secrets from errors). Exposes tools as `mcp__<server>__<tool>` (with optional per-tool HITL approval gating via `require_approval_tools`). Supports `load_mode: "default" | "on_demand"`: `default` servers load their tool schemas on every turn, while `on_demand` servers stay dormant (zero schema tokens, zero connections) until dynamically injected into the active topic via `skill_read` (when bound in `SKILL.md` `mcp_servers` frontmatter) or `mcp_activate`, persisting across turns and HITL approval resumes on that topic until archived/reset. Supports partial `mcp_configure` updates so the assistant can reorganize servers between `default` and `on_demand` alongside `skill_write`, as well as live `mcp_restart` (`POST /v1/assistant/mcp/{name}/restart`, `fleet assistant mcp-restart <name>`, and Settings **Restart** button) to stop/reconnect an MCP server, re-discover newly added capabilities, and inject updated tool schemas into the next turn/round without restarting `fleet serve`.

#### Google Workspace Official MCP Setup
Google's official hosted Workspace MCP servers (`https://workspacemcp.googleapis.com/mcp/v1self`, `https://gmailmcp.googleapis.com/mcp/v1`, `https://calendarmcp.googleapis.com/mcp/v1`, etc.; use `/mcp/v1self` when form elicitation is not needed) require a Google Cloud OAuth 2.0 Client ID with **"Use this client for an AI-powered agent"** enabled under **Google Auth Platform → Clients**:
1. Store your OAuth client secret in 1Password (e.g. `op://Fleet-Agent/Google-MCP/client_secret`).
2. Configure the server in `#chat` → **Settings** (or via `mcp_configure`), using `"provider": "google"` (auto-detected for `*.googleapis.com` when `auth_url`/`token_url` are omitted, defaulting `access_type=offline&prompt=consent`):
   ```json
   [
     {
       "name": "gworkspace",
       "transport": "http",
       "url": "https://workspacemcp.googleapis.com/mcp/v1self",
       "enabled": true,
       "oauth": {
         "enabled": true,
         "provider": "google",
         "client_id": "<YOUR_AGENT_CLIENT_ID>.apps.googleusercontent.com",
         "client_secret_op_ref": "op://Fleet-Agent/Google-MCP/client_secret",
         "scopes": [
           "https://www.googleapis.com/auth/gmail.modify",
           "https://www.googleapis.com/auth/calendar"
         ]
       },
       "require_approval_tools": ["*"]
     }
   ]
   ```
3. Complete the one-time consent flow:
   - **In-chat interactive card (recommended):** Ask the assistant to configure or connect the server (`mcp_configure` / `mcp_oauth_connect`); it attaches a native `mcp_oauth` Generative UI card directly in `#chat` supporting 1-click browser sign-in, automatic callback updates, and inline callback URL/code paste (for Desktop loopback clients) plus a **Verify & Continue** button.
   - **Desktop OAuth client (CLI):** run `fleet assistant mcp-auth gworkspace` on your Mac (uses a local `http://127.0.0.1:<port>/oauth2callback` redirect while exchanging tokens on the lighthouse).
   - **Web OAuth client (with `fleet tls` HTTPS):** add `https://<your-fleet-domain>/v1/assistant/mcp/oauth/callback` as an authorized redirect URI in Google Cloud Console and click **Connect with Google** in `#chat` (or **Connect OAuth** in `#chat` → **Settings**).

---

## 4. Setup & Verification Runbook

1. **Update lighthouse & Macs:**
   ```bash
   fleet sync
   ```
2. **Configure 1Password headless auth (recommended on lighthouse + admin Mac):**
   - Install `op` on the lighthouse (`brew install 1password-cli`) and create a Service Account scoped strictly to your `Fleet-Agent` vault.
   - From any admin Mac:
     ```bash
     fleet assistant op-setup --op-ref "op://Private/Fleet-Agent Service Account/credential"
     ```
3. **Optional: Link Obsidian Sync on the lighthouse** (skip if using a local Markdown directory or Git):
   ```bash
   npm install -g obsidian-headless
   ob login
   mkdir -p ~/agent-ob-vault && cd ~/agent-ob-vault
   ob sync-setup --vault "Agent Vault"
   fleet assistant sync-install --vault ~/agent-ob-vault
   ```
4. **Configure the assistant & verify all subsystems:**
   ```bash
   fleet assistant setup \
     --api-key-op-ref "op://Fleet-Agent/OpenRouter/credential" \
     --vault '~/vault' \
     --enable

   fleet assistant doctor
   ```
5. **Open Fleet Console:** Visit `http://10.213.0.1:7443/#chat` and `#skills` on your phone (Mobile Nebula) or laptop.

---

## 5. Implementation Status (Phases 1–4 Shipped)

All phases below are implemented and running on `main` (see also Sections 6–8, [Durable Turns](durable-turns-design.md), and [Chat Sessions Drawer](chat-sessions-drawer-design.md)).

### Day 1 Setup (Shipped)
- Run `fleet sync` on the lighthouse Mac, connect 1Password Service Account (`op-setup`) and optionally `obsidian-headless` (`sync-install`), run `fleet assistant setup` + `fleet assistant doctor`, and pin `http://10.213.0.1:7443/#chat` to your iPhone Home Screen.

### Phase 2 — Self-Service MCPs, Automations & Simple PWA Alerts (Shipped)
- **Agent self-setup for external & internal MCPs:** `MCPServerConfig` / `MCPManager` support Streamable HTTP/SSE (`transport: "stdio" | "http"`, `url`, `header_refs`) alongside `stdio` (`env_refs`). `mcp_list`, `mcp_test`, and HITL-approved `mcp_configure` / `mcp_remove` (direct user chat only) let the assistant discover 1Password `op://` references via `onepassword_list_items` / `onepassword_get_item_meta`, store non-secret JSON config in `~/.fleet/assistant.json`, and default new servers to `require_approval_tools: ["*"]` until narrowed.
- **Simple PWA notifications (desktop / open tab):** `web/src/lib/stores/appSse.ts` and `appPush.ts` wire `outbox` and `approval` SSE events globally to in-app banners/toasts, the browser `Notification` API (over HTTPS via `fleet tls`), and `navigator.setAppBadge`.
- **Scheduled timers + morning briefing:** Scheduled `assistant_timers` and fixed-window `#briefing` digests (Section 8 Lane 3) combine open `#fleet-ops` `needs_user` topics, waiting Fleet agents, Slack threads, and calendar/notes.

### Phase 3 — Full Delegation & Host Self-Configuration (Shipped)
- **Unified Fleet spawn + assistant tools:** `internal/core` provides shared spawn/kill orchestration, exposed via `fleet_list_paths`, `fleet_spawn_agent` (approval-gated by default), and `fleet_kill_agent`.
- **Event-driven delegation lifecycle:** Originally prototyped as `assistant_delegations`, now superseded by authoritative `agent_watches` (Section 7) and `fleet_handoff` / `agent.watch` bus events so the assistant sleeps at 0 tokens while coding agents run and wakes automatically on transitions or handoffs.
- **Vault diff & revision browser:** `#skills` (`web/src/views/SkillsView.svelte`) surfaces `.git` commits, diffs, and 1-click rollback (`GET /v1/assistant/vault/diff`, `POST /v1/assistant/vault/rollback`), plus `sync_to_fleet: true` skill distribution via `fleet sync`.
- **Lighthouse Host Node (host self-configuration):** `fleet assistant node-install` (and `node-uninstall`) installs and starts `io.github.bdatdo0601.fleet.node` (`fleet node`) inside the lighthouse's `gui/<uid>` session (defaulting to the Antigravity desktop app for `agy` and Rex/tmux for `claude`/`codex`), while keeping the lighthouse device out of `default_devices` so normal coding spawns route to laptops/workstations. `_skills/lighthouse-self-config/SKILL.md` guides HITL-gated host dependency installs (`uv`, `node`, `brew` formulae) via `fleet_spawn_agent(device="<lighthouse>", harness="agy", repo_path="~")`. `fleet session start` pre-trusts target folders, and `fleet serve` / `MCPManager` merge `~/.local/bin` and common toolchain paths.

### Phase 4 — Outbound-Only Discord Webhook & Two-Way Gateway Bot (Shipped)
- **Outbound-only Discord Webhook (`NotificationsConfig`):** `DiscordWebhookNotifier` (`internal/assistant/notify.go`, `op://Fleet-Agent/...` webhook URL in 1Password) posts summary embeds + deep links into dedicated Discord alert channel(s) with zero public inbound ports.
- **Two-way Discord Gateway Bot (`DiscordConfig`):** Outbound `wss://gateway.discord.gg/?v=10` WebSocket connection (`internal/assistant/discord.go`, `internal/ws`, `assistant_discord_state` startup catch-up cursor) keeps `assistant_messages` (`source`, `external_id`) as the single source of truth across `#chat` and Discord:
  - **Category-level All Messages + `flags: 4096` attention control:** `auto_sync_channels` (default `true`) creates/adopts the **`Fleet Assistant`** category and 1-to-1 workspace channels (`#general`, `#fleet-ops`, `#briefing`, etc.).
  - **Unified notification flowchart (`flags: 4096`):** Turns, outbox items, and approvals evaluate through one shared decision tree (`evaluateNotificationFlowchart`) combining expiration (`expires_at`), read receipts, quiet hours (with optional `AllowQuietHoursBypass` for urgent time-sensitive items), Fleet UI activity (`webPresenceState`), and channel policy. Non-qualifying messages post with `SUPPRESS_NOTIFICATIONS` (`flags: 4096`); loud multi-chunk replies omit `flags: 4096` only on chunk 0, and `mirrorWebUserPrompt` always sets `flags: 4096`.
  - **Watch-first Generative UI & topic/message deep links:** Replies keep line 1 concise (`<= 80–100 chars`), place topic tags (`-# $slug`) in subtext, render `render_card` (`choices`) and eligible A2UI surfaces as clickable Discord buttons, render HTML widgets with plain-text `summary` embeds, and attach `Open in Fleet` Link Buttons.
  - `/new` in Discord (or `New Chat` in Web) starts a new context epoch while preserving Discord history.
  - Pending HITL approvals post directly in the synced channel (falling back to `#general` if unmapped, suppressed when Web UI handles them during the read-receipt grace window) with interactive **Approve / Deny** buttons (`INTERACTION_CREATE`) + `Open in Fleet` link, and `outbox_notify` delivers directly via the bot when enabled.
- **Privacy boundary:** Outbound payloads remain concise summaries + Fleet Console deep links (never raw secrets, vault note contents, or sensitive tool arguments).

### Remaining Follow-Up
- **Android Rex deep-link target (Phase 4b of [Chat Sessions Drawer](chat-sessions-drawer-design.md)):** 1-tap `rexpocket://open` pane launch from `#chat` awaits upstream `BROWSABLE` intent filter support in `leizhiyuan/rexpocket`.

---

## 6. OS User-Space Isolation (`fleet-assistant`) & Native Seatbelt Code Mode

For document reading, spreadsheets/PDF generation, audio transcription, and autonomous tool scripting, the assistant runs in a dedicated non-admin macOS user (`fleet-assistant`, provisioned via `fleet assistant user create`) with permissions rebuilt around the OS boundary:

- **Process Split & IPC Sockets (`/var/run/fleet-assistant` `1770 owner:fleet-assistant`):**
  - `fleet serve` runs as the owner LaunchDaemon, holds `admin.token`, `op-service-account.token`, `assistant-approval.key`, and `assistant-rpc.token` (`0600`), resolves `op://` secrets purely in memory over `fleet-rpc.sock` (`0660`), reverse-proxies `/v1/assistant/*`, `/v1/personal/*`, `/v1/style-guide`, and `/assistant-widget` to `assistant.sock`, and hardens loopback/`10.213.0.1` `/v1/*` routes behind `X-Fleet-Admin-Token` or the `fleet_admin_session` cookie (`fleet assistant open` or `GET /v1/auth/local?token=...`).
  - `fleet assistant serve` runs as `UserName = fleet-assistant` (`io.github.bdatdo0601.fleet.assistant`), stores `~/.fleet-assistant/` state + `~/.local/venv` packages (`openpyxl`, `pandas`, `pypdf`, `pdfplumber`, `pymupdf`, `python-docx`, `python-pptx`, `reportlab`, `weasyprint`, `matplotlib`, `pillow`, `duckdb`, `tabulate`) + GGML Whisper models, and listens on `assistant.sock` (`0660`).
- **Native macOS Seatbelt Code Mode (`LocalSeatbeltRunner`):**
  - **Trusted turns:** Full read/write inside the assistant's workspace, **outbound internet enabled by default**, zero HITL for `code_exec` and `sandbox_*`.
  - **Untrusted event turns:** Executed inside a fresh ephemeral `mktemp -d` under `sandbox/.ephemeral/` (removed immediately on exit and swept on startup), Seatbelt write-jailed to that ephemeral directory + `/tmp`, and **offline by default** (`(deny network-outbound)` except `(remote ip "localhost:*")` for the in-turn `codeToolBridge`) unless `untrusted_allow_network` is toggled on in **Permissions & Trust** or `fleet assistant setup --untrusted-network`. Zero HITL for `code_exec`.
  - **Secret Shield:** Seatbelt explicitly denies reading/writing `rpc.token`, `assistant.db*`, `assistant.json`, `op-service-account.token`, `admin.token`, `edge.token`, `assistant-approval.key`, `assistant-rpc.token`, and `fleet-rpc.sock` in every sandbox profile.
- **End-to-end `#chat` file loop:**
  - `POST /v1/assistant/files` stages uploaded files into `/work/in/` and attaches them to user messages.
  - `sandbox_publish_file` copies generated artifacts from `/work/out/` into `~/.fleet-assistant/assistant-files/`, registers them in `assistant_files`, and renders downloadable/previewable `files` cards via `GET /v1/assistant/files/{id}`.
  - `sandbox_vault_bridge` imports vault files into `/work/in/` or exports text results through `execVaultWriteTool` (preserving vault write/HITL policies).

### Scoped Host Access, POSIX ACLs & Domain-Scoped Permissions

- **Agent-Proposed POSIX ACLs (`host_request_path_access`) & CLI (`fleet assistant user grant-path|revoke-path`):**
  - The assistant can propose `read_only` or `read_write` macOS POSIX ACL access (`chmod +a`) on an owner directory (e.g. an Obsidian vault or workspace folder). Sensitive paths (`~/.fleet`, `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.kube`, `Keychains`, `1Password`, `/System`, etc.) are hard-denied.
  - Proposals (`host_acl_grant`) and rare owner `host_exec` calls are direct-chat-only, Web/CLI-only (never Discord-approvable), `once`-only, and gated on `fleet serve` by 60-second single-use HMAC approval tickets (`ApprovalTicketSigner`).
  - Owner `host_exec` also requires the owner-policy capability `capabilities.owner_host_exec` (default on). `fleet serve` checks it on `/rpc/v1/host/exec` before it verifies the ticket. `fleet-assistant` reads it over `/rpc/v1/deps/OwnerPolicy` and refuses `host_exec` before it asks for approval when the capability is off. Toggle it in **Permissions & Trust** → **Boundary & Grants** → **Owner Host Exec** (`PUT /v1/assistant/permissions/owner-host-exec`) or with `fleet assistant setup --owner-host-exec=true|false`.
- **Domain-Scoped Grants & Event Trust View (`/v1/assistant/permissions/*`):**
  - Multi-turn approvals grant only their narrow domain (`vault`, `sandbox`, `agents`, `external_mcp`, `config_tools`; never `host`), replacing legacy full-scope grants.
  - Owner policy in `~/.fleet/assistant-policy.json` stores deterministic `(source, type, actor)` event trust rules alongside an optional `"Scan & Suggest (jev)"` advisor (`POST /v1/assistant/permissions/event-trust/suggest`), POSIX ACL grants, `untrusted_allow_network`, and `capabilities.owner_host_exec`.

---

## 7. Unified Event Bus, Virtual `assistant` Peer & Personal Trust Profiles (v2 Architecture)

1. **Authoritative Event Bus (`internal/events`, `~/.fleet/events.db`):**
   - Captures all Fleet and assistant lifecycle signals in one append-only SQLite log (14-day retention) with SSE/pub-sub fanout (`GET /v1/events`, `POST /v1/events`, `GET /v1/events/stream`, `fleet events [ls|tail|emit]`):
     - `agent.transition`, `agent.watch`, `agent.message`
     - `usage.threshold` (85% warning / 95% critical crossings)
     - `slack.*` (`slack.delegation`, `slack.reaction_unmapped`, etc.), `memory.proposal`, `memory.curator_failed`
     - `infra.nebula_restart`, `infra.tls_error`, `infra.tls_renewed`, `infra.cert_expiring`
     - `mcp.oauth`, `external.event`
2. **Unified Peer Messaging & Watches (`internal/agents`):**
   - Virtual peer target `assistant` (defaults to `#general`) and `assistant:<channel>` (e.g. `assistant:fleet-ops`, `assistant:briefing`) work directly in `fleet_follow_up`, `fleet_handoff`, `fleet_ask_agent`, and `fleet agents follow-up|handoff|ask`, routing peer messages through the Event Bus (`agent.message`).
   - Authoritative `agent_watches` (`POST/GET/DELETE /v1/agents/watches`, `fleet_watch_agent`, `fleet agents watch|watches|unwatch`) replace the standalone `assistant_delegations` table; spawning an agent from the assistant automatically registers an `agent_watches` subscription for that channel, and `SweepStaleSessions` triggers watched exit events on dead/stale sessions.
3. **4-Channel Smart Alerting & Zero-Token `#events` Feed (`assistant.db` v2):**
   - `#events`: read-only live stream of every Event Bus entry recorded with `Observed: true` (0 Observer/Reflector tokens, excluded from Discord sync and browser toast noise).
   - `#fleet-ops`: operational triage channel woken for watched agents (`agent.watch`), Slacker/agent error triage, usage warnings, and curator failures.
   - `#briefing`: scheduled timers and digests.
   - `#general`: kept calm and high-signal; receives `escalate_to_general` alerts and critical infrastructure/quota outages via the 3-stage Event Router (Stage 0 deterministic rules -> Stage 1 System-1 triage -> Stage 2 cooldown/quiet-hours gate).
4. **Device Trust Profiles, Exposure Ceilings & Node-Hosted MCP (`personal` vs `work`):**
   - Every Fleet device carries a server-authoritative `profile` (`personal` default vs `work`, managed via `POST /v1/set-profile`, `fleet approve --profile`, `fleet set-profile`, and Web Console `#devices`).
   - `fleet mcp bridge --harness <name>` forwards stdio MCP requests to `fleet node` (`node.sock`), which filters dynamic tools (`fleet_tools_search` / `fleet_tool_call`) and synced skills (`fleet_skill`) by device `profile`, node `tags`, and skill/plugin `exposure` ceilings (`all_devices`, `personal_devices`, `tagged`, `assistant_only`). External/plugin MCP servers and skills requiring `personal_devices` (such as `big-boi`) are blocked for `work`-profile devices and routed through domain-scoped HITL approvals when required.
5. **Channel-Agnostic Topics, Smart-Continue & Concurrency (`assistant_topics`):**
   - Interactive channels support lightweight ongoing topics (`assistant_topics`), `topic_id`/`reply_to_id` linkage, and topic-scoped `(channel_id, topic_id)` `FrontierGrant`s.
   - **Pre-Send Composer Assist, Auto-Refs & Compound Auto-Split:** `ComposerAssist` (`POST /v1/assistant/composer/assist`) runs a single debounced `jev-1.16` `DecideState` pass before Send over ongoing topics (`idle_seconds`, `assistant_asked_question`, recent turns), active run state, live Fleet peers, devices, repos, and cold on-demand MCP servers to surface pre-send topic verification (including `triage:<id>` briefing matches and `referenced_topic_ids`), frontier tier hints, Steer/Queue/Stop-and-Send hints, missing-slot/prep nudges, speculative MCP warm-up, and direct fast-paths (`POST /v1/assistant/composer/fastpath` for direct agent spawns/follow-ups without waking the chat LLM). Post-send `resolveChatOrNonChatTopic` skips Jev and uses explicit pre-send/override `topic_id`, `briefing_digest_id`, `split_compound`, or a 10-minute recency / new-topic fallback so fast sends never wait on assist. Genuinely multi-topic compound asks (`>= 0.78`) split via `Models.Fast` into isolated `source="split"` topic runs while keeping one user bubble (`Split into: $a · $b`).
   - **Explicit `$slug` Overrides, Progressive Naming & Seamless Merge:** `/new <prompt>` forces a fresh topic; leading `$slug` deterministically routes and un-archives a topic; mid-message `$slug` injects read-only cross-topic context while leaving currency (`$50`), `$ENV`, and code spans untouched. `maybeRefineTopicTitle` refines titles progressively at dialog checkpoints (initial long/truncated turn 1, then 4, 10, 20, and every +12 messages, plus after merges) returning `KEEP` unless the scope has shifted, locks user renames (`title_locked`), and preserves old slugs in `assistant_topic_aliases`. Topics can be merged transactionally via drawer drag-and-drop, 1-tap `Merge ▾` picker, `POST /v1/assistant/topics/{id}/merge`, or `/merge $source $target`.
   - **Slide-in Drawer & Discord Continuity:** `#chat` provides a non-obstructive slide-in Topics drawer (`Topics N`, `⌘J`/`Ctrl+J`) sorted by attention (`needs_user` > `running` > `queued` > `waiting_agent` > `open`), independent per-topic live streaming cards with **Stop**, 1-tap message Move/Split, and composer `$` autocomplete. Discord records mirrored bot chunk IDs in `assistant_external_message_refs` so native replies to *any* bot chunk stay linked to that topic, alongside `/topics`, `/done [$slug]`, `/merge [$src] $dst`, and `/new <prompt>`.
   - **Smart `1h` + System-1 Auto-Archive:** Unpinned idle topics (`topics.auto_archive_minutes`, default `60`) with no active run, queue, pending approval, or matching agent watch are evaluated via `should_archive` (`typesafe/jev-1.16`, backoff `+4h` -> `+12h` -> `+24h` when still active, conservative skip when offline), and flush topic-scoped Observational Memory (`MarkMessageIDsObserved`) on archive/done.
   - **Lighthouse 16GB Concurrency Caps:** Up to `8` concurrent `(channel_id, topic_id)` inbox workers (FIFO within each topic), `12` parallel tool calls per round, native macOS Seatbelt Code Mode runs in the `fleet-assistant` user space, and a `2`-slot `localSem` semaphore bounding local Ollama/MLX LLM + Whisper transcription.

---

## 8. Proactive Event Inbox & Push/Pull Ingestion (`infra/inbox.yaml`, `internal/assistant/inbox_*.go`, `event_proactive.go`)

1. **Public Webhook Pipe (`HTTP API v2 -> Lambda -> SQS`, e.g. `inbox.fleet.example.com`):**
   - Deployed via a single embedded CloudFormation template (`infra/inbox.yaml`, `fleet events inbox-deploy`): ACM DNS-validated cert + Route 53 Alias + HTTP API v2 (`$default` stage with rate throttling) + inline Python Lambda (`InboxIngestFunction`, `python3.12`, 128 MB) + encrypted SQS queue (`fleet-inbox-events`, 14-day retention, 20s long-polling, DLQ after 5 receives).
   - Parameterized source routes (`POST /in/{token}/github`, `POST /in/{token}/slack`, `POST /in/{token}/generic`, and `POST /in/{token}/{source}`) invoke `InboxIngestFunction`, which checks the `NoEcho` `IngestToken` in constant time (`hmac.compare_digest`, keeping the token out of API Gateway route metadata), enforces non-empty payloads <= 240 KB, strips invalid XML/SQS control characters from allowlisted headers (4096-char cap, up to 10 SQS `MessageAttributes`), packs them into structured `v:<value>` SQS `MessageAttributes` (preventing JSON/attribute injection and empty-attribute rejections), and calls `sqs.send_message`. Any plugin-declared `push_sources` name (such as `gsuite` for Gmail Pub/Sub push) routes via `/in/<token>/<source>` through SQS to its loopback `forward_url` with `Authorization` and `X-Goog-*` headers preserved.
   - `fleet serve` long-polls SQS outbound via pure-Go SigV4 (`inbox_sqs.go`, zero external AWS SDK deps), verifies HMAC-SHA256 signatures (`X-Fleet-Signature` / `X-Hub-Signature-256`) using 1Password `op://` secrets (or delegates verification to the owning `forward_only` plugin when no `webhook_secret_op_ref` is configured), forwards plugin webhooks to loopback `forward_url` (e.g., `/in/<token>/github` -> `big-boi`, which verifies `X-Hub-Signature-256` and emits `bigboi.github.*`), and normalizes generic/non-forwarded payloads (`inbox_normalizers.go`) into `events.db`.
   - **Standardized Event Source Pattern (`<provider>:<transport>[:<qualifier>]`):** `events.db` `source` values follow a clean hierarchical scheme so `fleet events ls --source <prefix>` matches prefixes cleanly (e.g., `--source slack` matches both `slack:socket:work` and `slack:webhook`):
     - `github` / `plugin:big-boi` (SQS `/in/<token>/github` forwarded `forward_only` to `big-boi`, emitting `bigboi.github.*`)
     - `slack:socket:<account>` (built-in `slacker` plugin Socket Mode forwarding DMs, mentions, and mapped-channel messages into `plugin_streams`) and `slack:webhook` (SQS push)
     - `generic:webhook` / `generic:<name>` (SQS push) and `pull:<name>` (`http_json` / `plugin_pull` pollers)
2. **Scheduled Pull Adapters (`inbox_pull.go`):**
   - `events.inbox.pull_sources` runs periodic pollers (`http_json`, `plugin_pull`, `rss`, `assistant`) inside `runSchedulerTick` using `assistant_meta` cursors and shares the same `events.db` deduplication and normalizer pipeline.
3. **3-Lane Single-Owner Proactive Router & Verbosity Contracts (`event_proactive.go`, `prompts.go`, `vault.go`):**
   - **Lane 0 (Noise Suppression):** `agent.watch` `note` / `stale_timeout` transitions route directly to `#events` (`events_only`). Routine `slack.self`, `(bigboi.)github.push`, `(bigboi.)github.ci.succeeded`, `(bigboi.)github.pr.merged`, `(bigboi.)github.ping`, non-terminal GitHub CI events (`(bigboi.)github.workflow_job*`, `(bigboi.)github.workflow_run.*`, `(bigboi.)github.check_run.*`, `(bigboi.)github.check_suite.*`), repo-less `(bigboi.)github.security_advisory` events, and `agent.transition` events carry `0.0` salience weight and skip proactive batching.
   - **Lane 1 (Immediate + Burst Debounce):** Actionable `agent.watch` transitions and `critical` infra wake immediately; repeated non-`agent.watch` bursts on the same `subject` within `immediate_debounce_seconds` (45s) coalesce into the batch.
   - **Lane 2 (Salience-Batched System-1 Triage & Persistent `needs_user` Attention):** Solo actionable events (`github.ci.failed=5.5`, `github.pr.review_requested=5.0`, `github.pr.changes_requested=5.0`, `slack.mention=5.0`, `slack.dm=5.0`) clear `salience_threshold` (`5.0`) within `batch_debounce_seconds` (`120s`), while low-salience batches expire silently at `batch_max_wait_minutes` instead of waking an LLM. Batches respect quiet hours and `max_wakes_per_hour` / `max_general_pings_per_hour`, run one `jev-1.16` batch triage (`sleep` | `quiet_prep` | `suggest` | `escalate`) with single-owner delivery, and mark `assistant_topics.needs_user=1` when user action is awaited (`suggest`/`escalate` or autonomous turns with choice cards, never `quiet_prep`) so Fleet Console displays passive `#chat`/channel attention badges and guards against 60m auto-archive for 24h until replied to or dismissed (`status="done"`). Subject-based matching resumes matching `assistant_topics`, and `fleet_events_mute` supports `snooze` / `mute` / `unmute`.
   - **Lane 3 (Fixed-Window `#briefing` Digest):** Scheduled `digest_times` slots (default `["08:30", "17:30"]`, silent `flags: 4096` for FYI digests, loud channel alert when actionable outside quiet hours or `digest_ping: true`) filter out handled (`events_handled_ids`), muted, `slack.self`, and noisy GitHub events, roll up open unacted `#fleet-ops` `needs_user` topics, and skip the LLM completely when both are empty.
   - **Verbosity & Bias to Action:** `buildTurnVerbositySection` enforces a 1-line watch-friendly headline (`<= 80 chars`) + `<= 3` short bullets on autonomous/ops turns and supports `NO_REPLY` suppression across `agent_watch`, `event`, `event_batch`, `event_digest`, and `timer`. `_agent/SOUL.md` and `buildPromptMessagesWithTurnContext` direct the assistant to run read-only inspection first without asking, invoke HITL-gated tools directly, and offer 1-tap `render_card` (`choices`) next actions.
4. **Setup Runbook (`fleet events inbox-*`):**
   - `fleet events inbox-deploy --domain inbox.fleet.example.com --region <aws-region>` (deploys CloudFormation stack and prints private webhook URLs)
   - `fleet events inbox-policy` (prints least-privilege SQS reader IAM JSON for 1Password credentials)
   - `fleet events inbox-configure --queue-url ... --aws-access-key-op-ref ... --aws-secret-key-op-ref ... --enable`
   - `fleet events inbox-status` (inspects live SQS consumer state and counters)

