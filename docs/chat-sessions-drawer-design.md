# Chat Sessions Drawer — Feasibility Assessment & Design

Feasibility investigation and phased UX/architecture proposal for adding a responsive **Sessions Drawer** inside the `#chat` web UI (`web/src/`) so the user can spawn, monitor, deep-link, approve, and follow up on Fleet agent sessions from mobile (Pixel 10) and desktop without leaving chat.

> **Status:** **Implemented (Phases 1–4a)** in Svelte 5 + TypeScript (`web/src/components/chat/ChatSessionsDrawer.svelte`, `ChatTopicsDrawer.svelte`, `web/src/views/ChatView.svelte`, `web/src/lib/chat/sessions.ts`, `sessionsDeepLink.ts`, `sessionsDrawerHelpers.ts`, `web/src/app.css`, `web/src/sw.ts`), `internal/agents/` (`protocol.go`, `agents.go`, `sessions.go`), and `internal/node/` (`reconciler.go`, `state.go`, `pty_bridge.go`). Phase 4b (`rexpocket://open` 1-tap pane launch) awaits upstream `BROWSABLE` intent filter support in `leizhiyuan/rexpocket`.

---

## 1. Feasibility Verdict

**Verdict: Highly feasible with low architectural risk.**

- **Phases 1–3 require zero backend API changes.** `fleet serve` already exposes live session state (`GET /v1/sessions`), provider/node capability profiles (`GET /v1/providers`), tracked repo suggestions (`GET /v1/agents/paths`), spawn (`POST /v1/sessions/spawn`), capability-checked follow-ups (`POST /v1/sessions/{id}/follow-up`), remote approvals/answers (`POST /v1/sessions/{id}/respond`), on-demand transcript/diff reads (`GET /v1/sessions/{id}/artifacts/read`), and zero-token SSE updates (`session_progress` and `attention_updated` on `GET /v1/assistant/stream`).
- **The `#chat` UI has a responsive slide-in/bottom-sheet drawer pattern.** `ChatTopicsDrawer.svelte` (`web/src/components/chat/ChatTopicsDrawer.svelte`, `web/src/app.css`) solves desktop push-docking (`>= 1100px`), tablet overlay (`769px–1099px`), and mobile bottom-sheet rendering (`<= 768px`).
- **Phase 4 (Open-in-App deep links) has concrete gaps.** `effective_capabilities.remote_ui` currently emits only a static provider label (`antigravity_app_web`, `codex_remote_control`, `claude_remote_control`, `rex_terminal`, `none`) with no per-session URL or terminal attach target. Claude session URL capture and Rex/SSH attach hints are straightforward to add on the node side; Antigravity conversation-level URLs and Android Rex clients have external platform constraints noted in [Section 5](#5-deep-links--open-in-app-per-provider).

---

## 2. What Exists Today vs. What Is Missing

### 2.1 Frontend Surface (`web/src/`, migrated from original `internal/server/web/*.js`)

| Area | Current Implementation | Architecture Notes |
|---|---|---|
| **Chat shell & drawer** | `ChatView.svelte` + `ChatTopicsDrawer.svelte` + `ChatSessionsDrawer.svelte` + `app.css` | Responsive CSS layout (360px desktop push at `>= 1100px`, right overlay at `769px–1099px`, bottom sheet at `<= 768px`) with `localStorage` persistence for desktop open state and active tab, plus `kb-open` / `--vvh` height adaptation on mobile. |
| **Chat topbar** | `ChatTopbar.svelte` | Unified drawer toggle with highest-priority status dot and count alongside channel selector, `New Chat`, and overflow menu, preserving Pixel 10 (`<= 640px`) width budget. |
| **SSE live stream** | `web/src/lib/stores/appSse.ts` maintains one `EventSource("/v1/assistant/stream")` (`SSE_EVENT_TYPES`) and dispatches `CustomEvent("fleet-sse")` on `window`. Includes `"session_progress"` and `"attention_updated"`. | Reused across `AgentsView.svelte`, `InboxView.svelte`, and `ChatSessionsDrawer.svelte` with zero extra network connections. |
| **Session cards & controls** | `web/src/lib/agents.ts`, `web/src/lib/inbox.ts`, and `web/src/lib/chat/sessions.ts` | Shared helpers (`respondToPendingSession`, `formatSessionLatestText`, `canRemoteApproveAgent`, `bucketAgentSessions`, `sessionCaps`) power both `#agents` modals and inline drawer cards. |
| **Repo & device pickers** | `DevicePoolPicker.svelte` and `web/src/lib/agents.ts` (`buildRepoSuggestions`, `fetchPathsCatalog`) | Reusable inside Quick Spawn. |
| **PWA precache** | `web/src/sw.ts` (built to `dist/sw.js`) | Vite builds and hashes assets into `internal/server/web/dist/` embedded via `go:embed`. |

### 2.2 Existing Backend & Node Capabilities

| Endpoint / Mechanism | Location | What It Already Provides | Gaps for Chat Sessions Drawer |
|---|---|---|---|
| `GET /v1/overview` | `internal/server/admin.go` (`buildAgentSummary`) | Returns `agents` counts (`live`, `working`, `waiting`, `waiting_permission`, `waiting_question`, `waiting_process`, `idle`, `closed`) on `#chat` boot and badge refreshes. | None — enables zero-extra-fetch badge counts while the drawer is closed. |
| `GET /v1/sessions` | `internal/server/sessions.go:69`, `internal/agents/sessions.go:924` | Default (`include_closed` omitted) returns only live sessions (`s.Live == true`), sorted by `updated_at DESC`. Serializes `state`, `state_age_seconds`, `waiting_seconds`, `pending_action`, `effective_capabilities`, `live_progress`, `last_digest`, `summary`, `git_diff_stat`, `full_raw_id`, `repo`, `branch`, `cwd`, `device`, `harness`, `backend`, `name`, `title`, `updated_at`. | Does not carry a `remote_url` or `rex_session` / `rex_block` / SSH attach target. |
| `GET /v1/sessions/{id}` & `/events` | `internal/server/sessions.go:117,145`, `internal/agents/sessions.go:976` | Returns `SessionDetail` (`Session` + `artifacts`, `notes`, recent filtered `events`) and kind-filtered `session_events` (`plan_update`, `diff_summary`, `tool_error`, `turn_digest`, `follow_up`, `handoff`, etc.). | None — ready for on-demand card expansion. |
| `GET /v1/sessions/{id}/artifacts/read` | `internal/server/sessions.go:181` | On-demand RPC read of `kind=git_diff`, `kind=transcript&final_only=1`, `kind=transcript&last_n=12`, or indexed `artifact`. | None. |
| `GET /v1/providers` & `GET /v1/agents/paths` | `internal/server/sessions.go:60`, `internal/server/paths.go:185` | Connected `nodes` (`online`, `live_sessions`, `workspace_dir`, `default_backend`, `providers` matrix) + routing `config` + ranked repo path suggestions. | None. |
| `POST /v1/sessions/spawn` | `internal/server/sessions.go:88`, `internal/core/spawn.go` | Spawns over `/v1/node/ws` (`node.spawn`) with `spawn_dedup`, routing strategy, and optional repo dir creation. | None. |
| `POST /v1/sessions/{id}/follow-up` | `internal/server/sessions.go:256`, `internal/agents/capabilities.go:467` | Capability-checked delivery (`mode`: `auto` \| `wake_idle` \| `queue_next` \| `steer`); returns structured `CapabilityError` (`409`/`422`/`503`) if blocked or unsupported. | None. |
| `POST /v1/sessions/{id}/respond` | `internal/server/sessions.go:273`, `internal/agents/capabilities.go:540` | Remote `approve` / `approve_session` / `deny` / `cancel` / `answer` with `action_id` concurrency check (`409 action_already_resolved`). | None. |
| SSE `session_progress` & `attention_updated` | `internal/core/events_wire.go:32–44` | `session_progress` pushes the full `agents.Session` object on progress updates. | `StateTransition` emits only `attention_updated` (`{kind, session_id, state}`), forcing an open drawer to debounce a `GET /v1/sessions` reload to get updated `last_digest` / `pending_action`. Including the compact `Session` snapshot (or also emitting `session_progress` on transitions) would remove that round-trip. |

### 2.3 Unified ACP v2-Shaped Schema & Projection Model

The repo already defines an ACP v2-shaped session schema and control contract that the drawer should build on directly rather than inventing a parallel state model:

- **Where it lives:**
  - `internal/agents/protocol.go`: `NodeFrame` (`snapshot`, `heartbeat`, `event`, `rpc_req`, `rpc_resp` over `/v1/node/ws`), `SessionSnapshot`, `NodeEventPush`, normalized `SessionEvent` kinds (`state_update`, `turn_digest`, `progress_update`, `plan_update`, `artifact_update`, `diff_summary`, `tool_error`, `note_update`, `handoff`, `follow_up`), `LiveProgress`, `TurnDigest`, `ArtifactInfo`, and RPC payloads (`node.spawn`, `node.follow_up`, `node.respond_pending`, `node.close`, `node.read_artifact`).
  - `internal/agents/capabilities.go`: `ProviderProfile`, `EffectiveCapabilities`, `CapabilityStatus`, `CapabilityError`, `EvaluateFollowUpCapability`, and `EvaluateRespondPendingCapability`.
  - `internal/agents/agents.go` & `internal/agents/sessions.go`: `Hub.ApplyNodeEvent` / `ReconcileNodeSnapshot` project `SessionSnapshot` + `NodeEventPush` into `~/.fleet/agents.db` (`sessions`, `session_events` capped at `200` per session, `session_artifacts`, `session_notes`), keeping `progress_update` on `sessions.live_progress_json` without bloating `session_events`.
- **What it covers vs. what it does NOT cover:**
  - **Covers:** Normalized lifecycle state (`working`, `idle`, `waiting_permission`, `waiting_question`, `waiting_process`, `closed`), `pending_action`, `live_progress`, `last_digest`, indexed artifacts, filtered `session_events`, `effective_capabilities`, and capability-checked `follow-up` / `respond` / `read_artifact` / `close` RPCs with typed `CapabilityError` responses (`409` / `422` / `503`, `supported_alternatives`, `pending_action`).
  - **Does NOT cover:**
    1. **Browser access to `/v1/node/ws`:** `/v1/node/ws` is exclusively node-to-lighthouse. Web clients must never connect to node WS directly.
    2. **Live SSE fan-out for all 10 `SessionEvent` kinds:** `internal/core/events_wire.go` currently broadcasts only `session_progress` (when `EventProgressUpdate` or `LiveProgress != nil`) and `attention_updated` (on `StateTransition`) over `/v1/assistant/stream` (and coarse `agent.transition` / `agent.watch` bus events on `/v1/events/stream`). Event kinds like `plan_update`, `artifact_update`, `diff_summary`, `tool_error`, `note_update`, `handoff`, and `follow_up` are persisted in `session_events` for pull queries (`GET /v1/sessions/{id}/events`), not pushed live to browsers.
    3. **Fleet-level spawn routing & dedup:** `POST /v1/sessions/spawn` uses `core.SpawnAgentRequest` (`internal/core/spawn.go`) for device pool selection, strategy, and `spawn_dedup` before translating to `agents.NodeSpawnParams`.
    4. **Provider deep-link metadata:** `SessionSnapshot` / `Session` lacks `remote_url`, `rex_session`, `rex_block`, or host SSH attach metadata.
- **How the drawer should consume it (Web -> Lighthouse Projection):**
  - **Primary card state:** Consume `GET /v1/sessions` (`agents.Session`, which already projects `live_progress`, `last_digest`, `pending_action`, and `effective_capabilities`) patched in-place by `/v1/assistant/stream` `session_progress` + debounced `attention_updated`.
  - **Capability-aware controls & errors:** Drive button states from `effective_capabilities` (`sessionCaps`) and render structured `CapabilityError` JSON (`supported_alternatives`, `reason`) inline using `CapErrorBanner.svelte`.
  - **ACP v2 event history on demand:** Fetch `GET /v1/sessions/{id}` or `GET /v1/sessions/{id}/events?kinds=plan_update,diff_summary,tool_error,follow_up,handoff` only when a user expands a card's details/activity view.
  - **Phase 4 optimization:** Have `internal/core/events_wire.go` emit the compact `Session` (or `SessionEvent`) payload on `attention_updated` / transitions so the drawer reflects `turn_digest`, `pending_action`, and `tool_error` transitions in real time without a follow-up `GET /v1/sessions` request.

---

## 3. Recommended UX & Responsive Layout

### 3.1 Placement, Entry Point & Persistence

1. **Single unified topbar toggle (`#chat` header):** Replace the standalone `topicsBtn` in `.chat-topbar-right` with one compact drawer toggle button (tucked away cleanly next to `New Chat` and `⋯` so the topbar stays uncluttered):
   - Shows the highest-priority status dot across Topics and Sessions (`warn` when any session is `waiting_*` or topic `needs_user`, `accent` when running/working, `ok` when open/idle, hidden when `0`) plus a compact combined count.
   - Desktop keyboard shortcut: `Cmd+J` / `Ctrl+J` toggles the unified drawer.
2. **In-drawer segmented switcher (`Topics | Sessions`):**
   - The drawer header renders a two-segment tab switcher (**`Topics`** and **`Sessions`**), each displaying its own attention dot/count.
   - The right side of the header shows the context-sensitive primary action (`+ New` on Topics, `+ Spawn` on Sessions) alongside `×` close.
   - Using one unified toggle instead of two separate topbar buttons avoids horizontal crowding on Pixel 10 (`<= 640px`, 390–412px wide).
3. **`localStorage` persistence:**
   - `fleet_chat_drawer_open` (`"1"` \| `"0"`): persisted whenever the user opens or closes the drawer; restored automatically on desktop (`>= 1100px`) on page load. On mobile/tablet (`< 1100px`), the drawer always starts tucked away (closed) on load so the bottom sheet or overlay does not obscure the chat thread.
   - `fleet_chat_drawer_tab` (`"topics"` \| `"sessions"`): remembered across reloads on both desktop and mobile.

### 3.2 Desktop vs. Mobile Geometry

```text
Desktop (>= 1100px) — 360px right push drawer (open state persisted)
┌──────────────────────────────────────┬──────────────────────────┐
│ #general  ●         [Drawer 5] [+]⋯  │ [Topics 2 | Sessions 3]  │
├──────────────────────────────────────┤  [+ Spawn]          [×]  │
│                                      ├──────────────────────────┤
│   Assistant Chat Stream              │ ┌ Quick Spawn (optional) │
│   (stays interactive side-by-side)   │ │ Repo chips · Harness   │
│                                      │ ├────────────────────────┤
│                                      │ │ NEEDS ACTION (1)       │
│                                      │ │ ● fix-auth  claude:rex │
│                                      │ │   Bash: git push ...   │
│                                      │ │   [Approve][Deny][Open]│
├──────────────────────────────────────┤ ├────────────────────────┤
│ [+] Message assistant…        [Send] │ │ WORKING (1) · IDLE (1) │
└──────────────────────────────────────┴──────────────────────────┘

Mobile (Pixel 10, <= 768px) — Bottom sheet (starts closed; top: 14%; full height when kb-open)
┌──────────────────────────────────────┐
│ ☰ [general ▾] ●      [☰ 5] [+] [⋯]  │
├──────────────────────────────────────┤
│   (dimmed backdrop)                  │
├──────────────────────────────────────┤
│ ══ [Topics 2 | Sessions 3] [+Spawn]× │
│ [All] [Waiting 1] [Working 1] [Idle] │
│ ┌──────────────────────────────────┐ │
│ │ ● fix-auth  claude:rex · laptop  │ │
│ │   Bash: git push origin feat     │ │
│ │   [Approve] [Deny] [Open ↗]      │ │
│ └──────────────────────────────────┘ │
│ ┌──────────────────────────────────┐ │
│ │ ○ api-refactor  codex:rex · mini │ │
│ │   "Updated 3 handlers; tests ok" │ │
│ │   [Reply] [Open ↗] [···]         │ │
│ └──────────────────────────────────┘ │
└──────────────────────────────────────┘
```

- **Desktop (`>= 1100px`):** `.chat-shell.drawer-open` (replacing `.topics-drawer-open`) applies `margin-right: 360px` to `.chat-topbar`, `.chat-status-bar`, `.topic-focus-bar`, `.chat-messages`, and `.chat-composer`, and restores `fleet_chat_drawer_open` on load.
- **Tablet (`769px–1099px`):** Right-side overlay (`width: min(380px, 92vw)`) with backdrop; starts closed on load.
- **Mobile (`<= 768px`):** Bottom sheet starting at `top: 14%` with `border-radius: 14px 14px 0 0` and `44px` minimum touch targets on buttons/chips; starts closed on load.
- **Mobile soft-keyboard adaptation (`kb-open`):** When a user taps the Quick Spawn prompt or an inline Reply input inside the drawer on Pixel 10, `window.visualViewport` shrinks (`html.kb-open`). The mobile drawer should expand to `top: max(8px, env(safe-area-inset-top))` and constrain `max-height: calc(var(--vvh, 100dvh) - 8px)` so the active input and Submit button remain visible above the Android keyboard.

### 3.3 Drawer Structure & Interaction Model

1. **Header:** Unified **`Topics | Sessions`** segmented switcher with per-tab attention dots/counts, context-sensitive **`+ New`** / **`+ Spawn`** toggle button, manual **`↻`** refresh (on Sessions), **`×`** close.
2. **Collapsible Inline Quick Spawn Card (minimal friction):**
   - Toggled open/closed via **`+ Spawn`** (fetches `/v1/providers`, `/v1/agents/paths`, `/v1/devices` lazily on first open and caches briefly).
   - **4 primary controls:**
     1. **Repo / Directory:** horizontal scrollable chip row (`buildRepoSuggestions` from `/v1/agents/paths`, remembering last-used repo) + compact input with datalist.
     2. **Harness:** 3 segmented tap pills (`Claude`, `Agy`, `Codex`) defaulting to last-used harness in `localStorage`.
     3. **Device:** segmented tap chips (`Auto` + online nodes with `(N)` live counts; offline nodes muted).
     4. **Prompt:** 2–3 row auto-growing textarea (`Optional prompt…`) + **`Spawn`** button.
   - **Advanced (`▸`) disclosure:** `Backend` (`auto`, `app`, `rex`, `tmux`, filtered/annotated by selected harness + node availability), `Policy` (`default`, `auto`, `bypass`, `safe`), `Strategy`, and `Session Name`.
   - On submit: calls `POST /v1/sessions/spawn`, closes the spawn form, shows a toast, and immediately refreshes/inserts the new session card.
3. **Status Filter Chips & Grouped Session List:**
   - Chips: `All`, `Waiting`, `Working`, `Idle` (plus compact search input when `> 4` sessions).
   - Buckets match `bucketAgentSessions` (`web/src/lib/agents.ts`):
     1. **Needs Action** (`waiting_permission`, `waiting_question`) — highlighted border, sorted by `waiting_seconds DESC`.
     2. **Working** (`working`, `waiting_process`).
     3. **Idle / Ready** (`idle`).
     4. **Closed** — collapsed disclosure at the bottom; only fetches `?include_closed=true` when the user expands it.
4. **Compact Session Card Anatomy:**
   - **Line 1:** State dot + session `name` (fallback `title` / `session_id`) + `harness:backend` badge + relative age (`StateAgeSeconds` / `updated_at`).
   - **Line 2:** `device · repo@branch` + optional `git_diff_stat` summary.
   - **Line 3 (1–2 line clamped preview via `formatSessionLatestText`):**
     - *Waiting:* `pending_action.tool: pending_action.detail`
     - *Working:* `live_progress.last_error || live_progress.phase || live_progress.recent_text`
     - *Idle:* `last_digest.final_assistant || summary`
   - **Line 4 (contextual actions):**
     - *Waiting + `remote_approve.ok`:* **`Approve`** / **`Deny`** (for `waiting_permission`) or option pills / inline answer input (for `waiting_question`) via `POST /v1/sessions/{id}/respond`.
     - *Waiting + `!remote_approve.ok` (e.g., `antigravity:app`):* primary **`Open in Antigravity`** action.
     - *Not waiting + follow-up capable:* **`Reply`** button toggles an inline compact composer directly inside the card (`POST /v1/sessions/{id}/follow-up`, `mode: "auto"`), labeling the effective path (`will wake idle`, `will queue`, or `will steer`).
     - **`Open ↗`** button (provider deep link or attach popover; see [Section 5](#5-deep-links--open-in-app-per-provider)).
     - **`Details ▾`** (or tapping card header): expands inline full `last_digest.final_assistant`, `Final Reply` / `Git Diff` on-demand artifact buttons (`GET /v1/sessions/{id}/artifacts/read`), **`Ask in Chat`** (immediately sends a prompt referencing `session_id`, `name`, `device`, `harness`, `state`, and latest summary/pending action into `#chat` via `sendMessage`, auto-closing the drawer on `<= 900px` screens so the assistant response is immediately visible), and **`Close`**.

---

## 4. Fetching & Live Synchronization Strategy

1. **Closed drawer (zero extra polling):** The unified topbar toggle's combined dot/count reads `appStore.overview.agents` alongside `channelTopics`, which `app.svelte.ts` fetches on load and refreshes when `attention_updated` arrives.
2. **Open drawer (on `Sessions` tab):**
   - Calls `GET /v1/sessions` (live sessions only) on drawer open.
   - Subscribes to `window` `"fleet-sse"` events:
     - `session_progress`: merges `ev.detail.payload.data` directly into the matching cached session row and updates that session card.
     - `attention_updated` (`kind === "agent"`): triggers a `350ms`-debounced `GET /v1/sessions` refresh so transitions to `idle` / `waiting_*` / `closed` bring fresh `last_digest` and `pending_action` payloads.
   - Cleans up listeners automatically on component/effect teardown in Svelte 5.
3. **Why not `/v1/assistant/attention` alone?** `/v1/assistant/attention` excludes `working` sessions and acked `idle` sessions. `GET /v1/sessions` shows every live session (`waiting`, `working`, `idle`) with full `last_digest`, `live_progress`, and `effective_capabilities`.

---

## 5. Deep Links / Open-in-App Per Provider

Today, `effective_capabilities.remote_ui` (`internal/agents/capabilities.go`) only names the surface (`antigravity_app_web`, `codex_remote_control`, `claude_remote_control`, `rex_terminal`, `none`). Below is what works today vs. what Phase 4 needs for **Pixel 10 (Android)** and **Desktop (macOS)**:

| `remote_ui` / Provider | Current Data in `Session` | Mobile (Pixel 10) Action | Desktop (macOS) Action | Gap / Verification Needed |
|---|---|---|---|---|
| `antigravity_app_web` (`antigravity:app`) | `full_raw_id` (conversation UUID), `remote_url` (resolved from `GetRemoteControlInfo` on the local Antigravity hub, falling back to `antigravity_state.pbtxt` `<installation_uuid>-v2` on RPC/discovery error). | Open `https://antigravity.google.com/r/<instance-id>?p=c%2F<conversation-id>` (matches iOS Universal Links and Android App Links for native Antigravity Mobile; never emits `antigravity.google` without `.com`). Fallback: `https://antigravity.google.com` + copied `full_raw_id`. | Open the same `https://antigravity.google.com/r/<instance-id>?p=c%2F<conversation-id>` URL (or dashboard fallback). | Verified against live `apple-app-site-association` (`EQHXZ8M8AV.com.google.Antigravity`) and `assetlinks.json` (`com.google.android.apps.antigravity`). Only `/r/?*`, `/u/?*/r/?*`, `/remote/?*`, and `/u/?*/remote/?*` on `antigravity.google.com` trigger the native app; root `/` opens browser/PWA. |
| `antigravity_remote_control` (`antigravity:rex`, `antigravity:tmux`) | `full_raw_id`, `remote_url` (probed from hook-captured CLI LS `GetRemoteControlInfo` or PTY scan of `--remote-control` output), optional `rex_session` / `rex_block`. | Primary: open `https://antigravity.google.com/r/<instance-id>?p=c%2F<conversation-id>` so tapping opens the native Antigravity Mobile app ahead of Rex/RexPocket/PWA. Rex/SSH remain inside `Details ▾`. | Primary: open `https://antigravity.google.com/r/<instance-id>?p=c%2F<conversation-id>`; Rex/SSH remain inside `Details ▾`. | CLI sessions use their own per-session instance ID; `fleet node` never falls back to the desktop hub or desktop `antigravity_state.pbtxt` for `rex`/`tmux`. |
| `claude_remote_control` (`claude:rex`, `claude:tmux`) | `name` (passed to `--remote-control <name>` in `internal/session/spec.go:329`), `full_raw_id`. | Primary: open captured `https://claude.ai/code/session_...` URL (Android App Links routes directly into Claude app; fallback `https://claude.ai/code`). | Open captured `https://claude.ai/code/session_...` (fallback `https://claude.ai/code`) + secondary copyable attach command. | **Backend gap:** `fleet node` does not yet parse/store the `https://claude.ai/code/session_...` URL printed by Claude `--remote-control` at startup. |
| `codex_remote_control` (`codex:rex`, `codex:tmux`) | `full_raw_id` (Codex thread UUID); `codex remote-control start` pairs the host (`internal/session/lifecycle.go:59`). | Open `https://chatgpt.com` (or ChatGPT Android app -> Codex/Remote tab). Most actions (`Approve`, `Reply`, `Steer`) already work inline in Fleet without leaving the drawer. | Open `https://chatgpt.com` or copy `fleet session codex attach <name>`. | **Unverified:** Codex Remote Control does not document a public per-thread `https://` deep link from `full_raw_id`; landing page + copyable thread/name is the safe fallback. |
| `rex_terminal` (fallback for non-Antigravity Rex sessions) | `device`, `harness`, `name`, `rex_session`, `rex_block` (persisted in `agents.db`). | **Android (Pixel 10, RexPocket):** Emits `rexpocket://open?host=<ip>&device=<dev>&session=<rex_session>&block=<rex_block>`. **Upstream gap:** `leizhiyuan/rexpocket` `AndroidManifest.xml` still needs an `ACTION_VIEW` + `CATEGORY_BROWSABLE` intent filter wiring `rexpocket://open` to `AlertTarget` / `RexViewModel.openAlert`; SSH attach & `ssh://` remain available in `Details ▾`.<br>**iPadOS / iOS (official Rex app, `com.superlogical.rex`):** Emits `rex://` 1-tap launcher (detecting iPadOS Safari desktop-mode UAs via `maxTouchPoints > 1`) and copies `rex_session` to clipboard + displays `Rex host · session · block` (`RexURLRouter` currently only registers `rex://settings/server`, with no per-session path). | **macOS (official Rex app / SSH):** Emits `rex://` 1-tap launcher + copies `rex_session` to clipboard and provides `Copy Session`, `Copy SSH` (`ssh <device> -t 'fleet session <h> attach <name>'`), and `ssh://` inside `Details ▾`. | **External app gaps:** `leizhiyuan/rexpocket` needs a `BROWSABLE` `rexpocket://open` intent filter for 1-tap Android pane jump; Superlogical's official `Rex` app needs per-session URL routing beyond `rex://`. |
| `none` (`*:tmux`, `claude:standalone`) | `device`, `harness`, `name`. | Copyable SSH attach command + optional `ssh://<nebula_ip>` link. | Copyable `ssh <device> -t 'fleet session <h> attach <name>'`. | Same as above. |

---

## 6. Phased Implementation Plan & Rough Scope

### Phase 1: Read-Only Live Status Drawer (Frontend Only)
- **Files:** `web/src/components/chat/ChatSessionsDrawer.svelte`, `ChatTopicsDrawer.svelte`, `ChatView.svelte`, `web/src/lib/chat/sessions.ts`, `web/src/app.css`, `web/src/sw.ts`, `web/src/views/ChatView.test.ts`.
- **Behavior:** Unified topbar drawer toggle with combined live/waiting dot & count; `localStorage` persistence (`fleet_chat_drawer_open` restored on `>= 1100px`, `fleet_chat_drawer_tab` remembered across reloads); in-drawer `Topics | Sessions` segmented switcher; `All`/`Waiting`/`Working`/`Idle` filters; live `session_progress` + debounced `attention_updated` updates; expandable inline turn summary + on-demand `Final Reply` and `Git Diff` reads; **`Ask in Chat`** button that sends immediately into the active `#chat` topic.

### Phase 2: Inline Quick Approvals & Follow-Up (Frontend Only)
- **Files:** `web/src/components/chat/ChatSessionsDrawer.svelte`, `web/src/components/chat/sessions/*`, `web/src/lib/agents.ts`, `web/src/lib/inbox.ts` (shared `respondToPendingSession`, `formatSessionLatestText`, `canRemoteApproveAgent`).
- **Behavior:** Inline 1-tap `Approve` / `Deny` / `Answer` controls on `waiting_*` cards (`POST /v1/sessions/{id}/respond`) and inline expandable `Reply` box (`POST /v1/sessions/{id}/follow-up`, `mode: "auto"`) with capability hints and mobile `kb-open` viewport sizing.

### Phase 3: Inline Quick Spawn from Drawer (Frontend Only)
- **Files:** `web/src/components/chat/sessions/*`, `web/src/lib/chat/sessions.ts`, `web/src/app.css`, `web/src/views/ChatView.test.ts`.
- **Behavior:** Collapsible Quick Spawn card at the top of the drawer (`Repo` chips + `Harness` pills + `Device` pills + `Prompt`, plus `Advanced ▾` for `Backend`/`Policy`/`Strategy`/`Name`) backed by `/v1/providers`, `/v1/agents/paths`, `/v1/devices`, and `POST /v1/sessions/spawn`.

### Phase 4: Provider Deep Links & Rich Transition Events (Backend + Node + Frontend)
- **Files:**
  - `internal/agents/agents.go`, `internal/agents/sessions.go`, `internal/agents/protocol.go`: add `remote_url`, `rex_session`, and `rex_block` (and optional `attach_hint`) columns/fields to `sessions` and `SessionSnapshot`.
  - `internal/node/daemon.go`, `internal/node/pty_bridge.go`: detect and capture Claude `--remote-control` `https://claude.ai/code/session_...` URLs from initial PTY/transcript output; include `rex_session` and `rex_block` in snapshots.
  - `internal/core/events_wire.go`, `internal/assistant/attention.go`: include compact `Session` snapshot on `attention_updated` (or emit `session_progress` on transitions) to eliminate follow-up `GET /v1/sessions` reloads.
  - `web/src/lib/chat/sessionsDeepLink.ts` and `web/src/components/chat/sessions/*` (plus `AgentsView.svelte` / `InboxView.svelte`): render `Open ↗` deep-link button (including `rexpocket://open?...` when enabled) + SSH/attach copy sheet.
  - *(External dependency for 1-tap RexPocket pane launch)*: upstream/fork change in `leizhiyuan/rexpocket` adding `ACTION_VIEW` + `CATEGORY_BROWSABLE` for `rexpocket://open` wired to `Alerts` / `RexViewModel.openAlert`.

---

## 7. Risks & Mitigations

1. **Mobile keyboard crushes bottom-sheet inputs (Pixel 10):** If the unified drawer stays anchored at `top: 14%` when Android's soft keyboard opens, the textarea gets pushed off-screen. **Mitigation:** when `html.kb-open` is active and focus is inside the drawer, switch the sheet to full-height (`top: max(8px, env(safe-area-inset-top))`, `height: calc(var(--vvh, 100dvh) - 8px)`).
2. **Mobile topbar crowding (`<= 640px`):** Eliminated by replacing `topicsBtn` with one unified drawer toggle (`Topics | Sessions` segmented inside the drawer), keeping the Pixel 10 topbar at the exact same button count as today.
3. **RexPocket deep-link dependency (Phase 4b):** Upstream `leizhiyuan/rexpocket` currently lacks a `BROWSABLE` intent filter in `AndroidManifest.xml`. **Mitigation:** ship Phase 4a first with `rex_session` / `rex_block` + copyable `ssh` / `ssh://<nebula_ip>` attach hints (works with unmodified RexPocket over SSH/Tailscale/LAN), then wire `rexpocket://open` once the app intent filter is added.
4. **Claude Remote Control URL capture fragility:** Claude Code prints `https://claude.ai/code/session_...` asynchronously to PTY output after startup and may redraw via TUI escapes. **Mitigation:** strip ANSI escapes before regex matching in `fleet node`, store only validated `https://claude.ai/code/...` URLs, and always retain `https://claude.ai/code` as fallback.
5. **Assistant vs. direct UI divergence:** Users can spawn/message sessions either via Assistant chat tools (`fleet_*`) or directly from the drawer. **Mitigation:** both paths share `agents.db` and `session_progress`/`attention_updated` SSE broadcasts, so Assistant-spawned sessions appear immediately in the drawer and vice versa.
6. **Swarm / closed-session noise:** Long-running instances accumulate closed sessions in SQLite. **Mitigation:** query `GET /v1/sessions` (live only) by default and defer `include_closed=true` until the user expands the `Closed` section.

---

## 8. Resolved Decisions & Remaining Phase 4 Check

| Decision | Chosen Behavior | Notes |
|---|---|---|
| **1. Topbar entry** | **Single unified drawer toggle** (`Topics \| Sessions` segmented header inside drawer) | Keeps mobile Pixel 10 topbar compact and uncluttered (`Cmd/Ctrl+J`). |
| **2. Open-state persistence** | **Persist in `localStorage`** (`fleet_chat_drawer_open`, `fleet_chat_drawer_tab`) | Auto-restore open state on desktop (`>= 1100px`); start tucked away (closed) on mobile/tablet (`< 1100px`) while remembering last tab. |
| **3. Mobile terminal app (`rex_terminal`)** | **RexPocket** (Android) + **official Rex app** (iPadOS/iOS/macOS, `com.superlogical.rex`) | Fleet detects Android, iOS/iPadOS (including desktop-mode iPad Safari), and macOS: emits `rexpocket://open?...` on Android and `rex://` (with `rex_session` clipboard copy + `Rex host` details) on iPad/iOS/macOS; 1-tap Android pane routing awaits the upstream `leizhiyuan/rexpocket` `BROWSABLE` intent filter. |
| **4. `Ask in Chat` action** | **Send immediately** | Dispatches directly into the active `#chat` topic and auto-closes the drawer on narrow screens (`<= 900px`). |

**Antigravity Mobile deep-link verification (completed):**
- Confirmed against `antigravity.google.com/.well-known/apple-app-site-association` and `antigravity.google.com/.well-known/assetlinks.json` that `/r/<instance-id>?p=c%2F<conversation-id>` routes directly to the Antigravity iOS/Android app.
- Fleet probes `GetRemoteControlInfo` (with `antigravity_state.pbtxt` `<installation_uuid>-v2` fallback only on desktop RPC/discovery error, never when explicitly disabled) for `antigravity:app`, and hook LS RPC or PTY capture for `antigravity:rex` / `antigravity:tmux`.
- `antigravity:rex` and `antigravity:tmux` now advertise `remote_ui: "antigravity_remote_control"` and surface `Antigravity ↗` as the primary link ahead of Rex/SSH (which stay inside `Details ▾`).
