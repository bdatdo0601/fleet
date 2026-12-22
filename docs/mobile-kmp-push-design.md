# Mobile KMP Companion & Self-Hosted E2E Push Design

Architecture and phased implementation plan for Fleet's Kotlin Multiplatform (KMP) companion app (Android phone, iPadOS/iOS, and shared Wear OS core) and zero-port self-hosted end-to-end encrypted push notifications replacing Discord mirroring.

> **Status:** **Proposed** — architecture and phased implementation plan for a Kotlin Multiplatform companion app (Android phone + iPadOS/iOS + Wear OS shared core) and zero-port self-hosted E2E push notifications replacing Discord mirroring.

---

## 1. Context, Goals & Non-Goals

### 1.1 Motivation

Fleet currently relies on two workarounds for mobile UX and alerting:

1. **Mobile web PWA over Mobile Nebula VPN** (`web/` + standalone Mobile Nebula app) — functional for reading state, but constrained by browser tab reloads, weaker keyboard/scroll behavior on iOS Safari, and no native lock-screen actions or urgency tiers.
2. **Discord mirroring as a notification relay** (`internal/assistant/discord_mirror.go`, `internal/assistant/discord_sync.go`, `DiscordWebhookNotifier` in `internal/assistant/notify.go`) — requires maintaining a Discord bot/guild, syncing channels, and routing private assistant summaries through Discord plaintext.

Fleet already has a working native foundation:
- `mobile/nebulanet` embeds `slackhq/nebula` with userspace `gvisor/netstack` TCP/IP (no root, no `VpnService`, no OS `tun`).
- `mobile/charm` is a Wear OS Compose voice/approval companion built on `nebulanet.aar`.
- `internal/assistant/alert_policy.go` already separates alert evaluation (`evaluateNotificationFlowchart`) from delivery sinks (`Notifier` in `internal/assistant/notify.go`).

### 1.2 Goals

1. **Native mobile and tablet UX** across Android phones and iPadOS/iOS (adaptive single-pane and split-pane layouts) with direct mesh connectivity via `mobile/nebulanet`, removing the separate Mobile Nebula VPN app.
2. **Self-hosted lighthouse push dispatch with zero new inbound ports.** Only outbound HTTPS to APNs (`api.push.apple.com:443`) and FCM (`fcm.googleapis.com:443`) leaves the lighthouse; device registration, API traffic, SSE, and action callbacks remain strictly inside the existing UDP 443 Nebula mesh.
3. **End-to-end encrypted (E2E) push payloads** sealed with each device's X25519 public key so Apple and Google never see plaintext notification content.
4. **Native notification lifecycle** — lock-screen `Approve` / `Deny`, inline quick reply, urgency tiers mapped to OS interruption levels/channels, and cross-device silent dismissal when an item resolves on desktop, web, or watch.
5. **Shared KMP core (`mobile/core`)** reused by both `mobile/app` (Android + iPadOS/iOS) and `mobile/charm` (Wear OS).

### 1.3 Non-Goals (Why `web/` Stays Svelte 5)

Fleet will **not** migrate the embedded web console (`web/`) to Compose Multiplatform for Web:

- **Rewrite cost vs. value:** `web/src` contains ~367 files (~83.5k non-test lines, ~16.9k test lines) across 13 views, serving a 1.5 MB static bundle embedded via `//go:embed all:web/dist` in `internal/server/ui.go`.
- **Browser ergonomics:** Compose Multiplatform for Web (Kotlin/Wasm) renders to a Skia `<canvas>`. Keeping DOM HTML preserves native text selection across markdown/logs, `Cmd+F`, middle-click links, and password/passkey autofill.
- **Sandboxed widget iframes:** Assistant widgets (`internal/server/assistant_widget.go`) run inside sandboxed `<iframe>` elements with `postMessage` resize. Mixing HTML iframes inside a canvas-rendered scrolling list introduces clipping and scroll jank.
- **Strict CSP and binary size:** `internal/server/ui.go` enforces `script-src 'self'`. Shipping Kotlin/Wasm + Skiko would require `'wasm-unsafe-eval'` and substantially inflate all four cross-compiled `CGO_ENABLED=0` `fleet` binaries.
- **Fast feedback loops:** Existing `make web-lint`, `make web-test`, and `make web-build` run in seconds; Gradle/Wasm builds would slow pre-commit hooks, CI, and agent iteration.
- **No Compose Desktop JVM app:** Desktop users continue using the browser PWA without shipping a bundled JVM runtime.

---

## 2. System Architecture

```
  Android Phone & iPad                    Pixel Watch (Wear OS)
  ┌──────────────────────────────┐        ┌──────────────────────────┐
  │ mobile/app (CMP UI)          │        │ mobile/charm (Wear UI)   │
  │ + mobile/iosApp (Swift/NSE)  │        │ + watch face complication│
  └──────────────┬───────────────┘        └────────────┬─────────────┘
                 └──────────────────┬──────────────────┘
                                    ▼
                 ┌─────────────────────────────────────┐
                 │ mobile/core (KMP commonMain)        │
                 │ typed API, SSE, state, push crypto  │
                 └──────────────────┬──────────────────┘
                                    ▼
                 ┌─────────────────────────────────────┐
                 │ mobile/nebulanet (gomobile)         │
                 │ .aar (Android/Wear) | .xcframework  │
                 │ + 127.0.0.1 proxy for admin WebView │
                 └──────────────────┬──────────────────┘
                                    │
                  Existing UDP 443 Nebula mesh only
              (API, SSE, /v1/assistant/push/*, actions)
                                    ▼
  home Mac lighthouse (10.213.0.1)
  ├── fleet serve :7443 / :443   Embedded Svelte 5 PWA (`web/`) + control plane
  ├── assistant.db               `assistant_push_devices` + existing tables
  └── internal/assistant/notify_push.go
                  │
                  │ Outbound-only HTTPS (zero new inbound ports)
        ┌─────────┴──────────┐
        ▼                    ▼
  api.push.apple.com:443   fcm.googleapis.com:443
  (E2E ciphertext only)    (E2E ciphertext only)
```

### Layer Responsibilities

| Layer | Technology | Responsibility |
| --- | --- | --- |
| `web/` | Svelte 5 + Tailwind CSS v4 (existing) | Full desktop/admin console (all 13 views), sandboxed widget iframes, PWA |
| `mobile/nebulanet/` | Go `gomobile` (`.aar` + `.xcframework`) | Userspace Nebula transport, HTTP/SSE client, `127.0.0.1` local reverse proxy, X25519 key helpers |
| `mobile/core/` | KMP (`commonMain`, `androidMain`, `iosMain`) | Typed API client & DTOs, SSE stream engine, chat/approval/briefing state machines, `fleet-push-v1` crypto |
| `mobile/app/` + `mobile/iosApp/` | Compose Multiplatform + thin Swift host/NSE | Adaptive phone + iPad UI, native push receivers, lock-screen actions, WebView escape hatch for admin tabs |
| `mobile/charm/` | Wear Compose + Watch Face Format v2 | Round-screen voice orb, approvals, watch face complication backed by `mobile/core` |
| `internal/assistant/notify_push.go` | Go (`Notifier` impl) | Encrypts `Notification` payloads and dispatches outbound HTTPS to APNs HTTP/2 and FCM HTTP v1 |

---

## 3. Zero-Port Self-Hosted E2E Push Protocol

Background push cannot rely on always-on sockets through `mobile/nebulanet` because iOS/iPadOS aggressively suspend background connections and Android Doze throttles them. Fleet therefore uses OS push strictly as a **dumb, encrypted wakeup channel**.

### 3.1 Device Registry & Endpoints

Persist registered push endpoints in `assistant.db` via a new `internal/assistant/store_push.go`:

```sql
CREATE TABLE IF NOT EXISTS assistant_push_devices (
    device_id           TEXT PRIMARY KEY,
    platform            TEXT NOT NULL, -- android_fcm | ios_apns | android_local
    push_token          TEXT NOT NULL,
    x25519_pub_b64      TEXT NOT NULL,
    app_env             TEXT NOT NULL DEFAULT 'production', -- production | sandbox
    bundle_id           TEXT NOT NULL DEFAULT '',
    muted_channels_json TEXT NOT NULL DEFAULT '[]',
    updated_at          INTEGER NOT NULL,
    last_success_at     INTEGER NOT NULL DEFAULT 0,
    last_error          TEXT NOT NULL DEFAULT '',
    disabled            INTEGER NOT NULL DEFAULT 0
);
```

Expose mesh-authenticated endpoints in `internal/server/assistant_push.go`:

- `POST /v1/assistant/push/register` — upsert device push token, X25519 public key, platform, environment, and muted channels.
- `DELETE /v1/assistant/push/register` — deregister the calling device on sign-out or uninstall cleanup.
- `POST /v1/assistant/push/test` — send a synthetic E2E test notification to confirm round-trip decryption and OS rendering.

### 3.2 Cryptographic Envelope (`fleet-push-v1`)

Encrypt every payload on the lighthouse before it leaves the mesh:

- **Key agreement:** Ephemeral X25519 ECDH between a fresh per-message keypair and the device's registered `x25519_pub_b64`.
- **Key derivation:** HKDF-SHA256 with `info = "fleet-push-v1"` deriving a 32-byte symmetric key.
- **AEAD cipher:** ChaCha20-Poly1305 (or AES-256-GCM), both natively supported in Go, Swift `CryptoKit`, and Android.
- **Wire format (base64url in `fleet_enc`):**

```
version (1 byte = 0x01) || ephemeral_pub (32 bytes) || nonce (12 bytes) || ciphertext || tag (16 bytes)
```

- **Plaintext JSON schema** (capped so plaintext `<= 2.5 KB`, staying safely under the 4 KB APNs/FCM payload limit):

```json
{
  "v": 1,
  "kind": "alert",
  "notification_id": "approval:apr-1234abcd",
  "category": "approval",
  "channel_id": "general",
  "topic_id": "topic-5678",
  "message_id": 42,
  "approval_id": "apr-1234abcd",
  "priority": "urgent",
  "silent": false,
  "title": "Approval needed: slack_send",
  "summary": "Send status update to #ops.",
  "deep_link": "fleet://approval/apr-1234abcd",
  "actions": ["approve", "deny"]
}
```

- `kind`: `"alert"` | `"dismiss"`.
- `notification_id`: deterministic collapse and cancellation key (for example `approval:<id>`, `topic:<id>:msg:<id>`, `outbox:<id>`).
- `actions`: `["approve", "deny"]` for approvals; `["reply", "mark_read"]` for chat/outbox alerts.
- Maintain shared cross-language test vectors in `specs/push-crypto-vectors.json` verified by Go, Kotlin, and Swift unit tests.

### 3.3 Platform Delivery & Constraints

#### iPadOS / iOS (APNs HTTP/2 JWT)

- Sign requests with an APNs `.p8` key stored in 1Password (`op://`), read via Fleet's existing `OPReaderFunc`.
- **Alert push:** Set `mutable-content: 1`, `interruption-level` (`time-sensitive` | `active` | `passive`), `thread-id` (`channel_id` or `topic_id`), `apns-collapse-id: <notification_id>`, and `fleet_enc: <base64url>`.
- **Strict 24 MB Notification Service Extension limit:** Never link or load Go `nebulanet` inside the iOS Notification Service Extension (NSE). The NSE must decrypt `fleet_enc` in pure Swift using `CryptoKit` and the device private key from a shared App Group Keychain (< 5 MB RAM, zero network I/O). Load `nebulanet` only inside the main app process (foreground or background notification action callback).
- **Dismiss push:** Send `apns-push-type: background`, `content-available: 1`, and `kind: "dismiss"`; the handler removes matching entries via `UNUserNotificationCenter.removeDeliveredNotifications(withIdentifiers:)`.
- **Signing prerequisite:** Requires an Apple Developer Program membership ($99/yr) for APNs `.p8` keys and non-7-day provisioning profiles.

#### Android (FCM HTTP v1 OAuth2)

- Authenticate using a Firebase service account JSON stored in 1Password (`op://`) via `OPReaderFunc`.
- Always send **data-only** FCM messages containing `fleet_enc` and `priority` (no plaintext `notification` block).
- Decrypt locally in `FirebaseMessagingService.onMessageReceived`.
- Map `category` / `priority` to Android Notification Channels: `fleet_urgent`, `fleet_approvals`, `fleet_chat`, `fleet_briefings`, and `fleet_silent`.
- Attach `Approve` / `Deny` action intents and inline `RemoteInput` quick-reply actions; cancel by tag/ID when receiving `kind: "dismiss"`.
- **Optional Android-only zero-Google fallback (`android_local`):** A Foreground Service can maintain a persistent SSE connection over `mobile/nebulanet` with zero new inbound ports, trading battery life and a permanent status-bar notification for removing FCM. This does not cover iPadOS.

### 3.4 Server Integration (`internal/assistant/`)

1. **Configuration (`internal/assistant/config.go`, `internal/assistant/config_notifications.go`):**
   - Add `Push PushNotificationsConfig` to `NotificationsConfig` with `enabled`, `apns` (`key_op_ref`, `key_id`, `team_id`, `bundle_id`, `sandbox`), and `fcm` (`service_account_op_ref`, `project_id`).
2. **Notifier composition (`internal/assistant/notify_push.go`, `internal/assistant/engine_outbox.go`):**
   - Implement `PushNotifier` satisfying `Notifier`.
   - Wrap active sinks in a `MultiNotifier` inside `Engine.activeNotifier` so push runs alongside Discord during migration and cleanly replaces it afterward.
3. **Alert policy decoupling (`internal/assistant/alert_policy.go`):**
   - Update `evaluateNotificationFlowchart` and callers (`engine_outbox.go`, `read_receipts.go`, `triage_dispatch.go`) so delivery is not gated on `HasDiscordCh` when push is enabled.
4. **Cross-device dismissal:**
   - Emit `kind: "dismiss"` pushes on approval resolution (`DecideApprovalWithScope` in `internal/assistant/hitl.go`), topic read acknowledgments, and briefing item dismissal/completion.
5. **Token hygiene:**
   - Automatically mark a device `disabled = 1` on APNs `410 Unregistered` or FCM `UNREGISTERED`, and record `last_error` for transient failures.

---

## 4. `mobile/nebulanet` Multiplatform Evolution

Build on the existing `mobile/nebulanet` Go module:

1. **iOS `XCFramework` build script:**
   - Add `mobile/scripts/build-xcframework.sh` alongside `mobile/charm/scripts/build-aar.sh`:
     ```sh
     gomobile bind -target=ios,iossimulator -iosversion 16.0 -o "$OUT/Nebulanet.xcframework" .
     ```
2. **Loopback reverse proxy (`StartLocalProxy`):**
   - Bind an ephemeral HTTP/SSE/WebSocket reverse proxy on `127.0.0.1:<port>` forwarding through the userspace Nebula tunnel.
   - Protect it with a per-launch random bearer/cookie token and strict origin validation so unrelated local processes/tabs cannot reach the mesh.
   - Used by embedded `WebView` / `WKWebView` screens for admin views and interactive assistant widgets (`internal/server/assistant_widget.go`).
3. **Push crypto helper:**
   - Expose raw 32-byte X25519 public key export/derivation matching `fleet-push-v1` (reusing existing PEM helpers in `mobile/nebulanet/mobile.go`).
4. **Mobile lifecycle hooks:**
   - Support explicit suspend/resume methods to close idle sockets on OS backgrounding and reconnect rapidly when the app foregrounds or executes a notification action callback.

---

## 5. KMP & Adaptive UI Structure (`mobile/`)

### 5.1 Module Layout

```
mobile/
├── nebulanet/             # Existing Go userspace Nebula + new StartLocalProxy & XCFramework target
├── scripts/
│   └── build-xcframework.sh
├── core/                  # New KMP module (commonMain, androidMain, iosMain)
│   ├── api/               # Typed DTOs & HTTP/SSE client over nebulanet expect/actual
│   ├── crypto/            # fleet-push-v1 envelope decryption & vector tests
│   └── state/             # Chat, Topics, Approvals, Briefing, Sessions state machines
├── app/                   # New Compose Multiplatform app (Android + iOS shared UI)
├── iosApp/                # Thin Swift/Xcode host (App Group Keychain + pure-Swift NSE)
└── charm/                 # Existing Wear OS app, migrated incrementally onto mobile/core
```

### 5.2 Adaptive Layouts

- **Android phone (compact width):** Bottom/drawer navigation with single-pane screens.
- **iPadOS (regular/expanded width via `WindowSizeClass`):** Persistent left navigation rail with split-pane master-detail layouts (for example Topics/Sessions list beside active Chat/Inspector).

### 5.3 Native v1 Screens vs. Admin WebView

- **Native Compose Multiplatform screens (v1):**
  - **Chat & Topics:** Streaming SSE responses, markdown rendering, voice input / TTS playback, inline approval cards, and embedded WebView cards for interactive assistant widgets.
  - **Approvals & Triage Briefing:** Pending HITL queue with `Approve`/`Deny` actions and briefing triage cards.
  - **Sessions:** Monitor, steer, and spawn Claude, Codex, and Antigravity sessions.
  - **Notifications & Onboarding:** Nebula QR/file onboarding, push registration status, test-push button, and per-channel alert policies.
- **Embedded WebView escape hatch (via `nebulanet` `127.0.0.1` proxy):**
  - Long-tail admin views remain in `web/`: `Devices`, `Plugins`, `System`, `Telemetry`, `Skills`, `Events`, and `Memory`.

### 5.4 API Contract Hygiene

`mobile/charm/app/src/main/kotlin/com/fleet/charm/CharmController.kt` currently parses server JSON manually with `org.json` across ~1,684 lines. Before expanding into a second Kotlin client, establish a versioned JSON/OpenAPI contract snapshot shared across `internal/server/`, `web/`, and `mobile/core` so Kotlin DTOs (`kotlinx.serialization`) stay drift-free.

---

## 6. Phased Delivery Plan & Verification Gates

| Phase | Scope | Verification Gate |
| --- | --- | --- |
| **Phase 0: Prerequisites & Contract** | Provision Apple Developer `.p8` key + Firebase service account in 1Password (`op://`); author `specs/push-crypto-vectors.json`; snapshot mobile API schemas | Vectors reviewed; credentials readable via `op://` refs |
| **Phase 1: Server Self-Hosted E2E Push** | `assistant_push_devices` (`store_push.go`), `/v1/assistant/push/*` (`assistant_push.go`), `PushNotifier` (APNs + FCM) + `MultiNotifier`, `alert_policy.go` decoupling, `dismiss` emission, `410`/`UNREGISTERED` cleanup | Go `-race` tests pass against mock APNs/FCM HTTP servers; crypto vector test passes |
| **Phase 2: `mobile/nebulanet` iOS + Local Proxy** | `build-xcframework.sh`, `StartLocalProxy` with per-launch token + origin check, suspend/resume hooks | `mobile/nebulanet` `-race` tests pass; `.aar` and `.xcframework` build cleanly |
| **Phase 3: `mobile/core` KMP + Push Spike** | `mobile/core` API/SSE/crypto; Android FCM receiver + iPad Swift NSE (`CryptoKit`); lock-screen `Approve`/`Deny` via `nebulanet`; cross-device silent dismiss | Dogfood on Android + iPad for 1 week; disable Discord mirroring |
| **Phase 4: Adaptive CMP UI** | Phone single-pane + iPad split-pane UI for Chat/Topics, Approvals/Briefing, Sessions, Notifications/Onboarding, plus admin WebView fallback | End-to-end flows pass on Android phone + iPad simulator/device |
| **Phase 5: Wear OS Unification & Cleanup** | Migrate `mobile/charm` onto `mobile/core` (retiring manual `org.json` parsing); remove legacy Discord mirroring code once unused | Watch builds/runs against `mobile/core`; `make check` green |

---

## 7. Risks, Mitigations & CI Strategy

| Risk | Mitigation |
| --- | --- |
| **Apple Developer membership & signing** ($99/yr, certificate renewal) | Use TestFlight / ad-hoc provisioning with `.p8` APNs keys (no annual push cert rotation); document renewal in `docs/setup.md` when implemented. |
| **iOS 24 MB Notification Service Extension OOM** | Strictly forbid linking Go `nebulanet` into the NSE target. Decrypt `fleet_enc` in pure Swift `CryptoKit` from App Group Keychain with zero network calls. |
| **Loopback `127.0.0.1` proxy exposure** | Bind exclusively to `127.0.0.1` ephemeral port, require per-launch random auth token, and validate `Origin`/`Host` headers on every request and WebSocket upgrade. |
| **Payload size exceeding 4 KB APNs/FCM limit** | Truncate `summary` server-side so plaintext JSON is `<= 2.5 KB` before encryption; fetch full content lazily over `nebulanet` on open. |
| **CI latency from Gradle / Xcode builds** | Keep existing `make check` and `.github/workflows/ci.yml` scoped to Go + `web/`. Add a separate path-filtered workflow (`mobile/**`) for KMP, Android, and iOS builds. |
