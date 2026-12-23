# Fleet Always-On Assistant — End-to-End Design

An always-on, sleep-wake personal assistant and second-brain coordinator built natively into `fleet` as a single `CGO_ENABLED=0` Go binary (pure-Go SQLite, zero CGO). Hosted on an always-on lighthouse Mac (16GB) and accessed from any admin Mac or phone over Mobile Nebula via the embedded Fleet Console PWA.

---

## 1. Design Principles & Architecture

1. **Sleep-wake-repeat (0 tokens at rest):** Inspired by Anthropic's *Building always-on agents*, the assistant sleeps almost all the time (~20–30 MB baseline RAM inside `fleet serve`) and wakes only for discrete runs triggered by chat messages, scheduled timers, events, or human approvals.
2. **Nebula mesh identity:** No public HTTP ports or extra auth stack. All `/v1/assistant/*` routes and `/assistant-widget` are admin-only and authenticated via `fleet.Identify` (Nebula source IP) plus `Host`/`Origin` anti-DNS-rebinding checks.
3. **Single binary, auto-synced:** Embedded PWA assets (`go:embed`) + pure-Go SQLite (`modernc.org/sqlite`), updated automatically on the lighthouse via `fleet sync`.
4. **System 1 + System 2 separation:** Cheap, non-generative Decision Models (`typesafe/jev-1.16`, ZDR-eligible) handle chat routing (`hybrid` | `gate` | `auto`); deterministic `assistant_triage_rules`, on-demand Packet Compaction, and OpenRouter LLMs handle Triage reasoning with `zdr: true` and explicit `cache_control` prefix caching.
5. **Zero-exposure secrets & scoped blast radius:** No shell/bash tool is exposed to the assistant. Secrets live in a scoped 1Password vault (`Fleet-Agent`) resolved in memory at runtime and scrubbed from responses.

```text
Phone (Mobile Nebula PWA) / Admin Mac Browser
        │  HTTPS/HTTP + SSE over Nebula (:7443)
        ▼
fleet serve  (internal/server/assistant.go + internal/assistant/)
  ├── Embedded PWA (#chat, #agent/triage, #skills, /assistant-widget sandboxed iframe)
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
  ├── _agent/memory/STREAM_PREFS.md (triage stream preferences)
  ├── _agent/memory/TRIAGE_POLICY.md (user-pinned and distilled triage policy)
  ├── _agent/memory/archive/       (lossless legacy pre-v2 archive)
  ├── _skills/<name>/SKILL.md      (progressive-disclosure skill library)
  ├── Daily/ · Inbox/              (auto-writable capture folders)
  └── Projects/ · People/ · ...    (read anywhere; writes require HITL approval)
```

---

## 2. The Five Always-On Primitives (`~/.fleet/assistant.db`)

Managed in `internal/assistant/store.go`:

1. **Event Inbox (`assistant_inbox`):** Durable queue with `dedupe_key` (`UNIQUE`). Chat messages, timer ticks, event triggers, and approval resolutions enqueue rows; a single worker (`runWorker`) claims and processes one event at a time so concurrent runs never collide.
2. **Timers (`assistant_timers`):** `runScheduler` ticks every 30 seconds, enqueuing due one-shot (`once`), recurring (`interval`), or 5-field `cron` timers.
3. **Memory (`assistant_messages` + `memory.db`):** Active topic context uses verbatim tail messages in `(channel_id, context_epoch)` after the latest adopted compaction cut (`assistant_topic_compactions`). Background memory extraction (`assistant_memory_extractions`) writes structured entries into unified `memory.db` (`scope="assistant"`, `channel:*`, `project:*`, `global`, `repo:*`, `device:*`).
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
5. `openRouterClient.StreamChat` sends the cache-ordered minimal core prompt (`SOUL.md` + 4-tier Self-Modification ladder + Code Mode instructions + compact Skills Catalog + dynamic runtime state → unified `memory.db` assistant context + `wiki/index.md` with `cache_control: ephemeral` → compacted summary + active tail) with `zdr: true`, streaming `delta`, `tool_start`, `tool_done`, `approval`, and `message_done` SSE events. Verbose reference guides (`generative-ui`, `self-extension`, `fleet-ops-routing`, `credentials-and-mcp`, `lighthouse-self-config`) live in scaffolded on-demand `SKILL.md` playbooks so the base prompt stays lean while `needs_frontier` routing escalates self-configuration and tool-authoring turns.

### B. Generative UI & Sandboxed Widgets
- **Prompt Contract (`buildPromptMessages`):** Injects a compact Generative UI contract (`ask_form`, `render_table`, `render_dashboard`, `render_ui`, `render_card`, `render_widget`, `render_a2ui`) prohibiting fenced JSON/HTML/DSL in Markdown, noting that attached UI renders below prose, pointing to `skill_read("generative-ui")` for the full catalog/DSL reference, and appending compact `[Attached UI: ...]` markers on prior assistant turns so conversation history stays consistent.
- **Semantic Tools & OpenUI-Style Compact DSL (`internal/assistant/ui_dsl.go`):** `ask_form`, `render_table`, and `render_dashboard` compile typed high-level parameters deterministically into canonical A2UI v0.9 payloads with zero extra LLM latency. `render_ui` (and `render_a2ui(dsl=...)`) also accepts a compact, line-oriented OpenUI-style DSL (`Column`, `Row`, `Card`, `Tabs`, `Tab`, `Form`, `TextField`, `Select`, `MultiSelect`, `CheckBox`, `Slider`, `DateInput`, `Table`, `Metric`, `Badge`, `KeyValue`, `Button`) compiled server-side into validated A2UI v0.9.
- **Dedicated UI Subagent & Built-in Skill (`internal/assistant/ui_subagent.go`, `builtin_skills/generative-ui.md`):** When `render_ui` receives `intent` + `data` without `dsl`, `Models.Fast` runs with the embedded `generative-ui` playbook (also seeded to `_skills/generative-ui/SKILL.md`), compiles DSL or sandboxed HTML, and automatically retries once on validation/CSP failure.
- **Turn Reliability & Fence Recovery:** `runAgentTurn` preserves prose emitted alongside UI tool calls when the following round returns empty or a *"card attached"* stub, and `finishTurnSuccess` rescues any leaked ```` ```render_card ````, ```` ```render_a2ui ````, ```` ```a2ui ````, ```` ```ui ````, ```` ```openui ````, or ```` ```render_widget ```` blocks into validated `WidgetPayload` entries while stripping the raw fences from Markdown.
- **Standardized A2UI v0.9 Native Surfaces (`render_a2ui` / `render_card(kind="a2ui")`):** Flat component graph (`Column`, `Row`, `Card`, `List`, `Tabs`, `Divider`, `Modal`, `Text`, `Icon`, `Image`, `Button`, `TextField`, `CheckBox`, `ChoicePicker`, `Slider`, `DateTimeInput`) plus Fleet extensions (`Badge`, `Metric`, `Table`, `KeyValue`) with reactive JSON Pointer `dataModel` bindings (`{"path":"/x"}`, `"@ /x"`, `{{ /x }}`), server-side cycle/CSP validation (`internal/assistant/a2ui.go`), and native Svelte rendering (`web/src/components/chat/ChatA2UISurface.svelte`, `web/src/lib/chat/a2ui.ts`). In Discord, surfaces with 1–4 prompt buttons and no inputs mirror as embeds + clickable buttons + `"Open in Fleet"`; surfaces with forms, tabs, or >4 buttons render a summary embed with an `"Open in Fleet"` prompt button.
- **Typed Native Cards (`render_card`):** Schema-validated `agents`, `agenda`, `choices`, `key_value`, `markdown`, `mcp_oauth`, and `location_opt_in` rendered directly in Svelte (`web/src/components/chat/ChatMessageWidgets.svelte`, `ChatMCPOAuthCard.svelte`, `ChatApprovalCard.svelte`) so tappable choice buttons send follow-up prompts on mobile.
- **Interactive HTML Widgets, `window.fleet` Bridge & MCP Apps (`internal/assistant/mcp_apps.go`, `web/src/components/chat/ChatWidgetFrame.svelte`, `web/src/lib/chat/widgetBridge.ts`):** Rendered inside `<iframe sandbox="allow-scripts" src="/assistant-widget">` (omitting `allow-same-origin` so scripts run in an opaque `null` origin). `/assistant-widget` omits `X-Frame-Options` and enforces `Content-Security-Policy: default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'self'`, exposing `window.fleet` (`submit`, `sendPrompt`, `callTool`, `updateContext`, `getTheme`, `getToolInput`, `getToolResult`, `onThemeChange`) plus MCP Apps JSON-RPC 2.0 handlers (`ui/initialize`, `ui/message`, `ui/update-model-context`, `ui/notifications/size-changed`, `tools/call`) with slash-command safety via `classifyWidgetAction`. External MCP tools advertising `_meta.ui.resourceUri` (`ui://`) fetch and attach their sandboxed HTML widget automatically via `resources/read`, and `POST /v1/assistant/widget/mcp-call` proxies read-only, non-approval tools strictly against the message's persisted server binding.

### C. Unified Memory & Markdown Vault
- **File layout (`internal/assistant/vault.go`):** Strict path jailing rejects `..`, absolute paths, NUL bytes, and symlink escapes.
- **Two-tier cross-device memory split:**
  - **Unified Fleet Memory (`~/.fleet/memory.db`):** Standing `global/always`, `assistant`, `channel:*`, `project:*`, `repo:*`, and `device:*` memories shared across Fleet devices and coding harnesses via `fleet_memory_*` and `memory_remember` / `memory_suppress` / `memory_evidence`.
  - **Primary Agent Vault (default `~/.fleet/assistant-vault` or configured `vault_path`):** Assistant directives (`_agent/SOUL.md`), triage policy and stream preferences (`_agent/memory/TRIAGE_POLICY.md`, `STREAM_PREFS.md`), legacy cutover archive (`_agent/memory/archive/`), frozen agent roles (`_agents/*.md`), skills (`_skills/*/SKILL.md` including the built-in `llm-wiki` playbook + optional companion files and `.fleet-skill.json` provenance, with optional `mcp_servers: [...]` YAML frontmatter to auto-activate `on_demand` MCP servers on `skill_read`), hot-reloadable runtime custom tools (`_tools/<name>/tool.json` + `run.py`/`run.ts`), daily notes (`Daily/`), captures (`Inbox/`), immutable source documents (`raw/` + `raw/assets/`, excluded from `vault_search` by default and protected behind HITL approval), and compounding compiled knowledge (`wiki/` with `wiki/index.md`, `wiki/log.md`, `sources/`, `entities/`, `concepts/`, `comparisons/`, listed via `vault_list` and surfaced via cached `wiki/index.md` + proactive `[Relevant Wiki]` turn hints).
  - **Self-Modification & Hot-Reloadable `_tools/` (`internal/assistant/custom_tools.go`):** Follows a 4-tier Runtime vs. Fleet Repo boundary: (1) behavior/playbooks in `_agent/` & `_skills/`, (2) settings/routing/alerting/MCPs via `assistant_config_*` / `mcp_*` / `fleet_notify_job` (`host_access` and `auto_approve` remain Settings/CLI-only), (3) new reusable runtime workflows in `_tools/<name>/` authored via `custom_tool_write` (`custom_admin.write` in Code Mode) and immediately callable as `custom.<name>(...)` inside the Seatbelt sandbox, and (4) core Go/UI/security changes delegated via `fleet_spawn_agent` to an awake Mac on the `fleet` repo. `_tools/` is never auto-writable or deletable by `vault_write`/`vault_append`/`vault_delete`, stores a deterministic SHA-256 bundle digest + permission flags (`internet`, `require_approval`, `allow_background`) in `assistant_custom_tools` (`assistant.db`), stages verified in-memory bytes per run (TOCTOU-free, depth-capped at 3), and blocks execution on any unapproved or externally modified bundle until `custom_tool_approve` runs in direct user chat.
  - **Self-Installing Skill Catalog (`internal/assistant/skill_registry.go`):** Pure-Go registry client parallel to `mcp_*` self-setup: `skill_search` (queries `skills.sh/api/search`), `skill_fetch` (previews `owner/repo@skill`, GitHub URLs, `skills.sh` URLs, or direct HTTPS `SKILL.md` bundles), `skill_install` (direct chat only, HITL-approved with commit-SHA pinning, SSRF public-only egress, `sync_to_fleet` stripping, non-executable `0644` writes, git auto-commit), `skill_read(name, file?)` for companion files, and `skill_remove` (HITL-approved). The `#skills` Web Console also provides **Install from Registry** search and 1-click installation.
  - **Personal Vault Boundary:** Fleet manages only the primary agent vault; personal Obsidian vaults (such as `~/personal-vault`) are configured, indexed, and synced by plugins (for example, `big-boi` via `manifest.config` and `mcp__big-boi__bigboi_vault_*`).
- **Vault hybrid search (`internal/assistant/vault_index.go`):** `assistant_vault_chunks` + `assistant_vault_chunks_fts` incrementally chunks `.md` files in the primary agent vault (H1/H2/H3 aware) on mtime/size changes and fuses FTS5 BM25 + optional cosine vector similarity (`embeddings`, e.g. Ollama `nomic-embed-text`) via Reciprocal Rank Fusion (`k=60`), degrading cleanly to pure FTS5 when offline. Shared `~/.fleet/memory.db` (`internal/memory/embed.go`) supports the same hybrid FTS5 + `memories.embedding` search with async backfill (`fleet memory embed`) and upgraded Ollama curator defaults (`qwen3:8b`, `num_ctx: 8192`).
- **Local LLM routing (`local/<model>`):** `local_llm` lets `/local` turns (plus private roles like `observer` for background memory extraction and compaction) route to a local Ollama/MLX OpenAI-compatible server (`keep_alive: "2m"` scale-to-zero, `num_ctx: 16384`, flattened system prompt without `cache_control`).
- **Local voice transcription (`internal/assistant/transcribe.go`):** Optional one-shot `ffmpeg` + `whisper-cli` auto-transcribes uploaded voice/audio attachments on arrival (replacing placeholder text before routing) and exposes the `transcribe_audio` tool for sandbox or vault audio files.
- **Background Extraction & Topic Compaction (`memory_extractor.go` / `context_compaction.go`):** Automatically queues extraction jobs in `assistant_memory_extractions` on topic compaction, topic close, idle flush (`observer_idle_minutes`, default `30`, `0` disables), explicit `memory_remember`, and channel reset (with pre-delete in-memory snapshots on `clear_history=true`). Extracts structured memories directly into unified `memory.db` (`MemoryReconcile`) with evidence spans, while excluding `incognito` topics.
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

### Phase 2 — Self-Service MCPs, Automations & VAPID Web Push Alerts (Shipped)
- **Agent self-setup for external & internal MCPs:** `MCPServerConfig` / `MCPManager` support Streamable HTTP/SSE (`transport: "stdio" | "http"`, `url`, `header_refs`) alongside `stdio` (`env_refs`). `mcp_list`, `mcp_test`, and HITL-approved `mcp_configure` / `mcp_remove` (direct user chat only) let the assistant discover 1Password `op://` references via `onepassword_list_items` / `onepassword_get_item_meta`, store non-secret JSON config in `~/.fleet/assistant.json`, and default new servers to `require_approval_tools: ["*"]` until narrowed.
- **VAPID Web Push notifications (PWA on desktop, Android, iOS/iPadOS):**
  - `internal/assistant/store_push.go` persists browser subscriptions in `assistant_push_subscriptions` and auto-generates a single P-256 VAPID keypair in `assistant_meta` (`webpush_vapid_pub`, `webpush_vapid_priv`).
  - `internal/assistant/webpush.go` (`WebPushNotifier`) encrypts payloads per RFC 8291 (`aes128gcm`) and signs requests per RFC 8292 (`ES256` VAPID JWT) using Go stdlib crypto with zero external dependencies and zero inbound ports. It auto-prunes `404`/`410` subscriptions and skips `Silent: true` alerts (except `test`) to comply with iOS/Safari Web Push rules.
  - `internal/server/assistant_push.go` exposes `/v1/assistant/push/vapid-public-key` and `/v1/assistant/push/subscriptions` (GET/POST/DELETE). `web/src/sw.ts` handles `push` and `notificationclick` (focusing an existing tab with `fleet-push-navigate` or opening the target URL). `web/src/lib/stores/appPush.ts` and `appSse.ts` suppress duplicate hidden-tab `Notification` popups when Web Push is active and still drive in-app toasts and `navigator.setAppBadge`.
  - **Batched outbox delivery:** Non-urgent outbox notifications coalesce over `notifications.outbox_batch_minutes` (default `5`, range `0–60`; `0` sends immediately) into one deduplicated Web Push digest tagged `outbox-batch:<ch>` or `outbox-batch:all`, flattening triage rollups and dropping below-`min_priority` or already-read items. Urgent / `time_sensitive` items bypass the batch window with unique `outbox:<id>` tags, and quiet-hours-deferred items flush together as one digest once quiet hours end.
- **Unified notification flowchart:** Turns, outbox items, and approvals evaluate through `evaluateNotificationFlowchart` (`internal/assistant/alert_policy.go`), combining expiration (`expires_at`), read receipts, quiet hours (with optional `AllowQuietHoursBypass` for urgent time-sensitive items), Fleet UI activity (`webPresenceState`), and per-channel `notify_mode` / `channel_notify` policy (legacy `discord_ping` config keys unmarshal seamlessly into `notify_mode`).
- **Scheduled timers + morning briefing:** Scheduled `assistant_timers` and fixed-window `#briefing` digests (Section 8 Lane 3) combine open `#fleet-ops` `needs_user` topics, waiting Fleet agents, Slack threads, and calendar/notes.

### Phase 3 — Full Delegation & Host Self-Configuration (Shipped)
- **Unified Fleet spawn + assistant tools:** `internal/core` provides shared spawn/kill orchestration, exposed via `fleet_list_paths`, `fleet_spawn_agent` (approval-gated by default), and `fleet_kill_agent`.
- **Event-driven delegation lifecycle:** Originally prototyped as `assistant_delegations`, now superseded by authoritative `agent_watches` (Section 7) and `fleet_handoff` / `agent.watch` bus events so the assistant sleeps at 0 tokens while coding agents run and wakes automatically on transitions or handoffs.
- **Vault diff & revision browser:** `#skills` (`web/src/views/SkillsView.svelte`) surfaces `.git` commits, diffs, and 1-click rollback (`GET /v1/assistant/vault/diff`, `POST /v1/assistant/vault/rollback`), plus `sync_to_fleet: true` skill distribution via `fleet sync`.
- **Lighthouse Host Node (host self-configuration):** `fleet assistant node-install` (and `node-uninstall`) installs and starts `io.github.bdatdo0601.fleet.node` (`fleet node`) inside the lighthouse's `gui/<uid>` session (defaulting to the Antigravity desktop app for `agy` and Rex/tmux for `claude`/`codex`), while keeping the lighthouse device out of `default_devices` so normal coding spawns route to laptops/workstations. `_skills/lighthouse-self-config/SKILL.md` guides HITL-gated host dependency installs (`uv`, `node`, `brew` formulae) via `fleet_spawn_agent(device="<lighthouse>", harness="agy", repo_path="~")`. `fleet session start` pre-trusts target folders, and `fleet serve` / `MCPManager` merge `~/.local/bin` and common toolchain paths.

### Phase 4 — Direct Two-Way Discord Gateway Bot (Shipped, No Mirroring/Notifications)
- **Two-way Discord Gateway Bot (`DiscordConfig`):** Outbound `wss://gateway.discord.gg/?v=10` WebSocket connection (`internal/assistant/discord.go`, `internal/ws`, `assistant_discord_state` startup catch-up cursor) supports direct Discord conversations, slash commands, attachments, and channel sync (`auto_sync_channels` under the **`Fleet Assistant`** category).
- **Direct-turn scope only:** Discord receives assistant replies and interactive approval buttons **only** for turns that originated in Discord (`TriggerSource == "discord"`). Fleet Console/web turns, background timers, triage briefings, outbox items, and non-Discord approvals do not mirror or send notifications to Discord; outbound Discord webhooks are removed in favor of Web Push.
- **Watch-first Generative UI & topic/message deep links:** Discord replies render `render_card` (`choices`) and eligible A2UI surfaces as clickable buttons, render HTML widgets with plain-text `summary` embeds, and attach `Open in Fleet` Link Buttons. `/new` in Discord starts a new context epoch while preserving Discord history.
- **Privacy boundary:** Outbound Web Push and Discord payloads remain concise summaries + Fleet Console deep links (never raw secrets, vault note contents, or sensitive tool arguments).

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
  - Proposals (`host_acl_grant`) are direct-chat-only, Web/CLI-only (never Discord-approvable), `once`-only, and gated on `fleet serve` by 60-second single-use HMAC approval tickets (`ApprovalTicketSigner`). Direct host shell execution is not exposed as a tool; use targeted self-configuration tools (`assistant_config_*`, `mcp_*`, `skill_*`, `custom_tool_*`, `action_*`), the assistant's user-space sandbox (`sandbox_*` / `code_exec`), or `fleet_spawn_agent` for host commands.
- **Domain-Scoped Grants & Event Trust View (`/v1/assistant/permissions/*`):**
  - Multi-turn approvals grant only their narrow domain (`vault`, `sandbox`, `agents`, `external_mcp`, `config_tools`; never `host`), replacing legacy full-scope grants.
  - Owner policy in `~/.fleet/assistant-policy.json` stores deterministic `(source, type, actor)` event trust rules alongside an optional `"Scan & Suggest (jev)"` advisor (`POST /v1/assistant/permissions/event-trust/suggest`), POSIX ACL grants, and `untrusted_allow_network`.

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
   - `#events`: read-only live stream of every Event Bus entry (0 background extraction tokens, excluded from Discord sync and browser toast noise).
   - `#fleet-ops`: operational triage channel woken for watched agents (`agent.watch`), Slacker/agent error triage, usage warnings, and curator failures.
   - `#briefing`: scheduled timers and digests.
   - `#general`: kept calm and high-signal; receives `escalate_topic` alerts and critical infrastructure/quota outages via the unified Event -> Digest -> 3-stage Triage -> Delivery pipeline.
4. **Device Trust Profiles, Exposure Ceilings & Node-Hosted MCP (`personal` vs `work`):**
   - Every Fleet device carries a server-authoritative `profile` (`personal` default vs `work`, managed via `POST /v1/set-profile`, `fleet approve --profile`, `fleet set-profile`, and Web Console `#devices`).
   - `fleet mcp bridge --harness <name>` forwards stdio MCP requests to `fleet node` (`node.sock`), which filters dynamic tools (`fleet_tools_search` / `fleet_tool_call`) and synced skills (`fleet_skill`) by device `profile`, node `tags`, and skill/plugin `exposure` ceilings (`all_devices`, `personal_devices`, `tagged`, `assistant_only`). External/plugin MCP servers and skills requiring `personal_devices` (such as `big-boi`) are blocked for `work`-profile devices and routed through domain-scoped HITL approvals when required.
5. **Channel-Agnostic Topics, Explicit Reopen & Exclusive Session Ownership (`assistant_topics` v4):**
   - Schema v4 (`schema_v4_topic_rearch`) adds `origin`, `continued_from_topic_id`, and `closing_summary` on `assistant_topics`, strict normalized narrow entity bindings in `assistant_topic_keys(topic_id, entity_key, kind)` (rejecting broad repo/channel keys), and exclusive 0-or-1 session ownership in `assistant_session_owners(session_id PRIMARY KEY, owner_kind, owner_id, explicit_watch, attached_by)`.
   - **Pre-Send Composer Assist, Auto-Refs & Compound Auto-Split:** `ComposerAssist` (`POST /v1/assistant/composer/assist`) runs a single debounced `jev-1.16` `DecideState` pass before Send over ongoing topics (`idle_seconds`, `assistant_asked_question`, recent turns), active run state, live Fleet peers, devices, repos, and cold on-demand MCP servers to surface pre-send topic verification (including `triage:<id>` briefing matches and `referenced_topic_ids`), frontier tier hints, Steer/Queue/Stop-and-Send hints, missing-slot/prep nudges, speculative MCP warm-up, and direct fast-paths (`POST /v1/assistant/composer/fastpath` for direct agent spawns/follow-ups without waking the chat LLM; direct actions without `TopicID` remain topicless per `#258`). Post-send `resolveChatOrNonChatTopic` skips Jev and uses explicit pre-send/override `topic_id`, `briefing_digest_id`, `split_compound`, or an ongoing-only 10-minute recency / new-topic fallback so fast sends never wait on assist. Genuinely multi-topic compound asks (`>= 0.78`) split via `Models.Fast` into isolated `source="split"` topic runs while keeping one user bubble (`Split into: $a · $b`).
   - **Strict Zero-Revival, Continuation Topics & Explicit Reopen:** Automated paths (events, Stage 0–2 triage, watches, briefing actions, chat follow-ups, fast-path, `UpdateTopic`, `MergeTopics`) never reopen `done`/`archived` topics (`UpdateTopic`, `MergeTopics`, and `topic_reassign` onto closed topics return HTTP 409). Follow-ups targeting closed topics or `$slug` create a fresh `ongoing` continuation topic with `continued_from_topic_id`, copy active Briefing links, and inject read-only `[Continued from closed topic ...]` context while keeping the predecessor closed. Reopening a closed topic is explicit only via `POST /v1/assistant/topics/{id}/reopen`, `/reopen [$slug]`, or the UI **Reopen** control (`Engine.ReopenChannelTopic`).
   - **Explicit `$slug` Overrides, Progressive Naming & Seamless Merge:** `/new <prompt>` forces a fresh topic; leading `$slug` routes deterministically to an ongoing topic or starts a continuation topic from a closed predecessor; mid-message `$slug` injects read-only cross-topic context while leaving currency (`$50`), `$ENV`, and code spans untouched. `maybeRefineTopicTitle` refines titles progressively at dialog checkpoints (initial long/truncated turn 1, then 4, 10, 20, and every +12 messages, plus after merges) returning `KEEP` unless the scope has shifted, locks user renames (`title_locked`), and preserves old slugs in `assistant_topic_aliases`. Topics can be merged transactionally via drawer drag-and-drop, 1-tap `Merge ▾` picker, `POST /v1/assistant/topics/{id}/merge`, or `/merge $source $target`.
   - **Fleet Session 0-or-1 Ownership & Lifecycle Policies:** Each Fleet session has 0 (`standalone`) or 1 direct owner (`topic:<id>` or `briefing:<id>`), managed via `POST/DELETE /v1/assistant/topics/{id}/sessions`, `POST/DELETE /v1/assistant/briefing/{id}/sessions`, `GET /v1/assistant/session-owners`, and UI ownership controls (`SessionOwnershipBar.svelte`). **Policy #1 (Demote on Topic Close):** closing an `ongoing` Topic demotes live (`working`, `waiting_permission`, `waiting_question`, `waiting_process`) or `explicit_watch` sessions from `topic:<T>` to an existing linked Briefing or a newly created `watching` Briefing (unless closed from Briefing `done`/clear with `allowCreateBriefing=false`), while `idle`/`closed` unwatched sessions detach and delete default spawn watches. **Policy #2 (Unified Session Event Routing):** `agent.handoff`, `agent.watch`, and `agent.waiting_dwell` escalate into `topic:<T>` only when `has_active_topic` (`TopicRouter`); otherwise they route to Briefing and call `AttachSessionIfUnowned`, while `agent.handoff` `status=progress` silently updates owned Topic (`agent_progress`) or live Briefing (`live_status`) and drops unowned progress as noise. Closing a Topic never auto-resolves linked Briefings; Briefings track `1:N` linked Topics (`ongoing`, `needs_user`, `done`, `archived`) and live direct + transitive `attached_sessions`.
   - **Slide-in Drawer & Discord Continuity:** `#chat` provides a non-obstructive slide-in Topics drawer (`Topics N`, `⌘J`/`Ctrl+J`) sorted by attention (`needs_user` > `running` > `queued` > `waiting_agent` > `open`), independent per-topic live streaming cards with **Stop**, **Reopen**, session pills, 1-tap message Move/Split, and composer `$` autocomplete. Discord records mirrored bot chunk IDs in `assistant_external_message_refs` so native replies to *any* bot chunk stay linked to that topic, alongside `/topics`, `/done [$slug]`, `/reopen [$slug]`, `/merge [$src] $dst`, and `/new <prompt>`.
   - **Smart `1h` + System-1 Auto-Archive:** Unpinned idle topics (`topics.auto_archive_minutes`, default `60`) with no active run, queue, pending approval, or matching agent watch are evaluated via `should_archive` (`typesafe/jev-1.16`, backoff `+4h` -> `+12h` -> `+24h` when still active, conservative skip when offline), flush topic-scoped Observational Memory (`MarkMessageIDsObserved`) on archive/done, and trigger Policy #1 session demotion.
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
3. **Single-Path Event -> Digest -> Triage -> Split Briefing (`event_router.go`, `event_triage.go`, `triage_rules.go`, `briefing_store.go`, `prompts.go`):**
   - **Single-Path Digest Packeting:** Non-audit events (and `kind == "audit"` when `events.triage.ingest_audit_events = true`) enter bounded `assistant_digests` packets (`collecting -> triaging -> deferred -> triaged`) grouped by `trace_key` (fallback `category + subject`) without ingress noise drops or STAR synthesis. `agent.transition` updates live session UI (`attention_updated` SSE + stale approval cancellation) outside Briefing.
   - **Three-Stage Triage Pipeline:** Stage 0 evaluates opt-in ordered `assistant_triage_rules` (`user` and `agent`-created rules, empty by default, 0 LLM tokens, editable via `#agent/triage` or `assistant_config_alerts`). Stage 1 compacts oversized packets (`compaction_model`) on demand into `packet_summary_json` (`headline`, `facts`, `open_loops`, `actors`, `signal_hint`). Stage 2 runs the Triage LLM against the packet plus session ownership context, matching rolling Briefing context (`assistant_briefing_items`, linked via `assistant_briefing_digests` and `assistant_briefing_topics`), and explicit `triage_instructions` to emit `noise`, `defer`, `create_briefing`, `update_briefing`, `resolve_briefing`, `research_briefing`, or `escalate_topic` with `notify_mode` (`silent | notify | urgent`).
   - **Multi-Track Briefings & 3-Tier Cross-Stream Correlation (`briefing_tracks_*.go`, `briefing_correlation.go`, `correlation_rules_store.go`):** Each `assistant_briefing_items` goal coordinates `1..N` upstream `assistant_briefing_tracks` (`agent`, `pr`, `ci` folded into PR, `release`, `slack`, `mail`, `calendar`, `incident`) grouped under primary domain (`gh:owner/repo` once code/PR/repo-session attaches). Packets correlate across streams via narrow deterministic keys (`assistant_briefing_keys` + opt-in `assistant_correlation_rules`), Jev System-1 confidence bands (auto-attach `>= 0.85` / 1-click link suggestion chip `0.55–0.85`, with `suggest_only` gating on untrusted events and competing PR guards), and Stage 2 consolidation (`absorb_briefing_ids`), while user `Split`/`Merge`/suggestion feedback logs to `assistant_briefing_link_events` and negative `assistant_briefing_exclusions` for assistant self-calibration via `assistant_config_alerts`.
   - **Scheduled Briefings & Evidence Workers (`briefing_worker.go`, `alert_policy.go`):** Visible Triage Policy (`digest_times`, FYI TTLs, board cap, watch cadence) drives scheduled sweeps and delivery (`flags: 4096` quiet-hours/Web-active control), while read-only Evidence Workers emit `triage.research_finding` Digests back through Triage instead of mutating Briefing directly.
   - **Verbosity & Bias to Action:** `buildTurnVerbositySection` enforces a 1-line watch-friendly headline (`<= 80 chars`) + `<= 3` short bullets on autonomous/ops turns and supports `NO_REPLY` suppression across `agent_watch`, `event`, `event_batch`, `event_digest`, and `timer`. `_agent/SOUL.md` and `buildPromptMessagesWithTurnContext` direct the assistant to run read-only inspection first without asking, invoke HITL-gated tools directly, and offer 1-tap `render_card` (`choices`) next actions.
4. **Setup Runbook (`fleet events inbox-*`):**
   - `fleet events inbox-deploy --domain inbox.fleet.example.com --region <aws-region>` (deploys CloudFormation stack and prints private webhook URLs)
   - `fleet events inbox-policy` (prints least-privilege SQS reader IAM JSON for 1Password credentials)
   - `fleet events inbox-configure --queue-url ... --aws-access-key-op-ref ... --aws-secret-key-op-ref ... --enable`
   - `fleet events inbox-status` (inspects live SQS consumer state and counters)

---

## Unified Memory v2 & Runtime Upgrades

- **Full cutover from flat-file observational memory:** `_agent/memory/OBSERVATIONS.md`, `_agent/memory/REFLECTIONS.md`, and `assistant_messages.observed = 0` tail eviction are retired. On first startup, `RunLegacyMemoryCutover` archives legacy notes losslessly to `_agent/memory/archive/legacy-pre-v2-cutover.md` and runs one idempotent extraction into `memory.db` (`scope="assistant"`, `source="legacy_cutover"`).
- **What stays in the Agent Vault:** `_agent/SOUL.md`, `_agent/STYLE.md`, `_agent/memory/TRIAGE_POLICY.md`, `_agent/memory/STREAM_PREFS.md`, `_agent/memory/archive/`, `_skills/`, `_agents/` (role definitions), `_tools/`, `wiki/`, `raw/`, `Daily/`, `Inbox/`, `Projects/`, and `People/`.
- **Unified Memory scopes & evidence:** All authenticated Fleet devices share `global`, `assistant`, `channel:*`, `project:*`, and `repo:*` (no work-profile separation); `device:<other>` remains isolated. Supports `commitment` and `person` kinds, `suppressed` status, CAS `expected_revision` (HTTP 409), evidence spans (`memory_evidence`), bulk actions, and global policy toggles (`enabled`, `agent_read_enabled`).
- **Compaction, Handoff, Recall FTS & Incognito:** Topics use `Prepare -> Candidate -> Adopt` compaction boundaries (`assistant_topic_compactions`) with route-calibrated token estimates (`soft_compact_ratio=0.65`, `hard_compact_ratio=0.82`, `min_verbatim_tail_msgs=8`), model-switch handoff blocks, watermarked FTS5 `topic_recall`, and immutable `incognito` topics excluded from extraction and cross-topic recall.
- **Code Mode 2.0:** `code_exec` pauses its script timer during bridged `/v1/call` execution (15m hard wall-clock ceiling) and exposes copy-on-write `session.get/set/delete/keys` backed by `assistant_code_session_data` (committed atomically on exit 0; ephemeral on untrusted turns).
- **Goals, Proactive Discovery & Frozen Agent Roles:** Token/cost-budgeted `assistant_goals` park in `budget_limited` with `#chat` action cards. Bounded `assistant_discovery_plans` default to `read_only`, enforce a global single-slot lock until step cleanup confirms, require HITL listing exact widened tools, and hand off findings into Briefing. Agent roles resolve `.fleet/agents` -> `.agents/agents` -> Vault `_agents`, intersect caller permission ceilings, and freeze immutable `applied_role_json` (`role_sha256`) on session owners.

