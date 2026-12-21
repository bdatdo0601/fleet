# Zero-Trust Nebula Layer & Passkey-Gated Rex Access Design

Architectural blueprint for hardening Fleet's Nebula transport layer, lighthouse host isolation, plugin/supply-chain perimeter, and remote terminal access via Passkey-gated local Rex proxying with adaptive posture trust scoring.

> **Status:** **Proposed & Reviewed (Design Only — Implementation Deferred)**
>
> **Explicitly Deferred:** Fleet Session Agent restructuring (per-session capability tokens, `LOCAL_PEERPID` enforcement on `node.sock`, `PeerSummaries` broadcast filtering, and remote spawn policy/workspace jails) is parked for a separate follow-up design. Section 8 documents the integration seams reserved for it.

---

## 1. Threat Model & Current Attack Surface Audit

Today, Fleet relies on Nebula source IP (`10.213.0.x`) as both network transport identity and device-level API/firewall privilege. That creates unnecessary external exposure and large internal blast radius if any peer, plugin, or local process is compromised.

### 1.1 External Ingress Surfaces (Outside → Mesh / Lighthouse)

| Surface | Current State | Risk |
|---|---|---|
| **GitHub plugin auto-updates** | `internal/plugins/release.go` checks `SHA256SUMS` from the same GitHub release with no cryptographic signature. | Compromised upstream plugin repo gains code execution on the lighthouse and pushes bundled skills to every Mac. |
| **Core OTA release signing** | `internal/release/manifest.go` enforces dual Ed25519 + ML-DSA-87 signatures, held in GitHub Actions secrets. | Compromised `main` branch or Actions secrets grants `root` on every Mac via `fleet sync`. |
| **Public AWS webhook inbox** | `infra/inbox.yaml` checks a shared path `IngestToken` in Lambda before enqueueing into SQS, but defers per-source HMAC signature verification to the lighthouse. | Path token can leak in logs; anyone with the path token can enqueue forged/unverified payloads into SQS before lighthouse rejection. |
| **Lightsail UDP proxy** | `infra/lightsail-proxy.yaml` passes `ServerPrivateKey` as a CloudFormation parameter interpolated into `UserData`. | CloudFormation/Lightsail read access exposes the WireGuard server private key. |
| **Lighthouse `0.0.0.0` listeners** | `fleet serve` binds `0.0.0.0:7443` (`internal/server/server.go`) and `fleet edge` binds `0.0.0.0:443` (`internal/tlsdns/edge.go`). | Go handlers reject non-mesh IPs after `Accept`, but the TCP/TLS stacks remain reachable on home LAN/Wi-Fi. |

### 1.2 Internal Blast Radius (Compromised Peer, Plugin, or Local Process)

| Surface | Current State | Risk |
|---|---|---|
| **Standing SSH (`tcp/22`) & VNC (`tcp/5900`)** | `templates/node.yml.tmpl` and `templates/lighthouse.yml.tmpl` allow permanent TCP `22` and `5900` from `group: admin`. | Any compromised `admin` Mac or phone can connect to SSH/VNC on every Mac, including the lighthouse. |
| **Over-broad SSH CA certs** | `internal/auth/ssh_ca.go` issues 8–12h certs with agent/TCP forwarding and `permit-user-rc`, no `source-address` pin, no host scoping, no KRL, and stores `~/.fleet/ssh-user-ca` unencrypted. | One stolen cert or local read of `ssh-user-ca` opens every Mac; port forwarding bypasses Nebula firewall rules. |
| **Lighthouse `~/.fleet/` secret concentration** | `fleet serve` runs as the interactive owner user and keeps `ca.key`, `identity.key`, `edge-session.key`, `admin.token`, `edge.token`, `op-service-account.token`, `proxy.json`, `auth.json`, and `tls/` in `~/.fleet/`. | One compromised plugin or local tool running as the owner user can forge arbitrary human SSO cookies and `X-Fleet-Identity` JWTs mesh-wide. |
| **Shared agent Chrome (`127.0.0.1:9222`)** | `internal/node/browser.go` supervises an unauthenticated Chrome DevTools port on loopback. | Any local process can hijack cookies or Fleet Console / Pocket ID sessions if signed in on that Chrome profile. |
| **Parent-domain plugin SSO cookies** | `internal/plugins/edge_auth.go:64` defaults plugins to `EdgeCookieScopeParent` (`.<domain>`), and `internal/tlsdns/edge_auth.go:223-229` trusts `Origin` from any `*.<domain>` subdomain. | XSS in one unsandboxed plugin weakens CSRF isolation across other subdomains on `*.<domain>`. |
| **5-year Mac certs & stale mobile blocklists** | `internal/core/devices.go` signs Mac certs for the full 5-year CA lifetime; Mobile Nebula and Wear OS (`pw3-charm`) do not auto-sync `pki.blocklist`. | Revocation lags on sleeping Macs and mobile peers; a lost `admin` phone/watch retains blanket network access until peers sync. |
| **Unrestricted lighthouse outbound & unused relay** | `templates/lighthouse.yml.tmpl` allows `outbound: any/any/any` and keeps `relay.am_relay: true`. | A compromised lighthouse has zero Nebula-layer outbound egress limits toward peer Macs, and relay state adds unnecessary surface once peer-to-peer ports are removed. |

---

## 2. Target Architecture & Core Invariants

### 2.1 High-Level Topology

```mermaid
flowchart TD
    subgraph Internet["Public Internet & AWS Edge"]
        Lightsail["Lightsail UDP Proxy (On-Box WG Keygen + WaitCondition Pubkey)"]
        Inbox["API Gateway + Lambda (Verify HMAC/Token via SSM) -> SQS"]
        GH["GitHub Releases (Signed Core + Signed Plugins)"]
    end

    subgraph Lighthouse["Lighthouse Mac (Strict 10.213.0.1 + 127.0.0.1 Only)"]
        Edge["fleet edge (root): Thin TLS/DNS/Rex Proxy (10.213.0.1:443 & :53)"]
        Hub["_fleet-hub user: fleet serve (127.0.0.1:7443) + Auth/OIDC/Keys"]
        Plugins["_fleet-plugins user: Loopback Plugin Services"]
        Asst["fleet-assistant user: Unprivileged Assistant"]
        LHOwner["Owner user: Desktop / Rex (No Hub Secret Access)"]
    end

    subgraph Peers["Peer Macs & Mobile (Zero Standing Inbound Nebula Ports)"]
        MacNode["fleet node (Outbound WSS -> 443)"]
        MacRex["Local-Only Rex Unix Socket (0600)"]
        Chrome["Agent Chrome 9222 (URLBlocklist for Mesh & Admin Loopback)"]
        Phone["Phone (mobile-admin) + Passkey"]
        Watch["Watch (mobile-watch, Voice/Approvals Only)"]
    end

    Lightsail -->|"WireGuard -> UDP 443"| Lighthouse
    Inbox -. "Outbound SQS Poll" .-> Asst
    GH -. "Verified Pull" .-> Hub
    Phone -->|"HTTPS 443 (OIDC + Passkey Lease)"| Edge
    Watch -->|"HTTPS 443 (Scoped Endpoints)"| Edge
    MacNode -->|"Outbound WSS 443"| Edge
    Edge -->|"Loopback Only (edge.token)"| Hub
    Edge -->|"Loopback Only"| Plugins
    Hub -->|"Signed Rex Lease / Auth Preset"| MacNode
    MacNode -->|"Local Policy-Checked Dial"| MacRex
```

### 2.2 Six Non-Negotiable Invariants

1. **Zero standing peer ports on Nebula:** No Mac accepts inbound TCP `22` (SSH), TCP `5900` (VNC), or exposed Rex TCP ports.
2. **Exclusive Passkey-gated Rex terminal access:** Every interactive remote terminal flows through `https://rex-<mac>.<domain>` on Fleet Edge → `fleet node` → local-only `rex/server.sock` during an active human lease, with mandatory CSWSH header blocking.
3. **Strict OS user separation on the lighthouse:** Interactive owner processes, plugins, and `fleet-assistant` cannot read `_fleet-hub` signing keys, session keys, or 1Password tokens; `fleet edge` holds only the TLS leaf cert/key and `edge.token` in memory.
4. **Zero `0.0.0.0` listeners on the lighthouse:** `fleet serve` binds `127.0.0.1:7443` once TLS is active (`10.213.0.1:7443` strictly during pre-TLS bootstrap); `fleet edge` binds `10.213.0.1` and `127.0.0.1` only.
5. **Signed-only code everywhere:** Core `fleet` binaries require dual Ed25519 + ML-DSA-87 signatures; plugins require cryptographic publisher signatures or pinned digests before install or update.
6. **Context scales friction, never bypasses human presence:** Adaptive trust scoring sets Rex lease lifetimes and idle windows, but opening or resuming a lease always requires verified human Passkey/OIDC identity.

---

## 3. Nebula Transport & PKI Hardening

### 3.1 Firewall, Relay & Tunnel Configuration

Changes to `templates/node.yml.tmpl`, `templates/lighthouse.yml.tmpl`, `internal/render/render.go`, and `internal/render/mobile.go`:

- **Remove standing peer services:** Delete inbound `port: 22` (SSH) and `port: 5900` (VNC) from both `node.yml.tmpl` and `lighthouse.yml.tmpl`.
- **Invert `render.OutboundRulesYAML` to default-deny:** Change `internal/render/render.go:56-77` so **every** non-lighthouse group (`workstation`, `mobile-admin`, `mobile-watch`, and legacy `managed`) gets lighthouse-only outbound rules (`443`, `53`, `icmp`), never `any/any/any`.
- **Retire plaintext API port `7443` after TLS bootstrap:**
  - While `tls_enforced=false` (brand-new cluster before `fleet tls setup`), `fleet serve` binds `10.213.0.1:7443` + `127.0.0.1:7443` (never `0.0.0.0`), and Nebula permits `7443` to the lighthouse.
  - Once `fleet tls setup` succeeds, `tls_enforced=true` switches `fleet serve` to `127.0.0.1:7443` only, removes `7443` from rendered Nebula templates, and embeds `https://<domain>` in `FLEET JOIN RESPONSE`.
  - Update `internal/cli/pki_join.go:88-90` so `fleet join` accepts `https://<domain>` only when `<domain>` is explicitly verified against the CA-signed/approved join response and resolves strictly to `10.213.0.1` (preventing tampered paste blocks from redirecting `fleet sync` to an attacker host).
- **Restrict lighthouse outbound & disable peer relay:**
  - Replace `outbound: any/any/any` in `lighthouse.yml.tmpl` with `proto: icmp, host: any` (loopback `127.0.0.1` and local `10.213.0.1` bypass `utunN`, and Nebula underlay `punchy`/lighthouse traffic bypasses overlay firewall rules).
  - Disable `relay.am_relay: false` and `relay.use_relays: false` across templates once all peer-to-peer ports are removed (eliminating unused relay state and stale-relay watchdog failures).
- **Tighten tunnel defaults on all nodes (including mobile):**
  - Set `tun.drop_local_broadcast: true`, `tun.drop_multicast: true`, and `tunnels.inactivity_timeout: 15m` in `node.yml.tmpl`, `lighthouse.yml.tmpl`, and `internal/render/mobile.go`.
  - *Note:* `inactivity_timeout: 15m` reaps idle tunnels; active Macs with persistent `/v1/node/ws` keepalives rely on `pki.disconnect_invalid: true` + `sync_nebula` `SIGHUP` blocklist reload for immediate revocation.

### 3.2 Machine-Role Nebula Groups & Decoupled Hub RBAC

Decouple **Nebula network groups** (machine class) from **Hub RBAC** (human vs. machine lane):

| Group | Nebula Outbound | Nebula Inbound | Machine-Lane Hub Access | Human-Lane Hub Access (OIDC / CLI Session) |
|---|---|---|---|---|
| `lighthouse` | ICMP only (replies via conntrack) | TCP `443`, UDP/TCP `53`, ICMP | Control plane host | Full admin via Passkey/OIDC |
| `workstation` | Lighthouse `443`, `53`, ICMP | ICMP only | Self-device only (`sync`, `node/ws`, own sessions/memory) + `/v1/auth/cli-session/{start,poll}` & `/auth/cli-approve` | Full admin & Rex connect when carrying verified `IdentityClaims` or `X-Fleet-CLI-Session` |
| `mobile-admin` | Lighthouse `443`, `53`, ICMP | ICMP only | Self-device only | Full admin & Rex unlock via Fleet Console OIDC + Passkey |
| `mobile-watch` | Lighthouse `443`, `53`, ICMP | ICMP only | Explicit narrow allowlist: `/v1/assistant/voice*`, `/v1/assistant/approvals*`, `/v1/assistant/tts` | None (cannot unlock Rex or call admin endpoints) |

- **Preventing CLI-login deadlock & RBAC regressions:**
  - Refactor `core.IsAdmin` (`internal/core/core.go:449-451`) and `internal/server/server.go:302` to distinguish **machine-lane device checks** from **human-lane admin authorization** (`verified human OIDC` or `X-Fleet-CLI-Session` on `lighthouse`, `workstation`, or `mobile-admin`).
  - Exempt `/v1/auth/cli-session/start`, `/v1/auth/cli-session/poll`, and `/auth/cli-approve` from machine-lane `adminOnly` so a `workstation` Mac can bootstrap a Passkey CLI session cleanly.
  - Add an explicit route allowlist for `mobile-watch` ahead of `route(true, ...)` on `/v1/assistant/` (`internal/server/assistant_proxy.go:597`).
  - Update `internal/core/mobile.go:44`, `internal/render/mobile.go:103`, `internal/tlsdns/edge.go:315-317`, and `internal/slackerplugin/server.go:111,125` to use the new group names (with temporary legacy alias support for `admin`/`managed` until cutover).

### 3.3 Short-Lived Certificates & Deadlock-Free Renewal

- **Default lifetimes:**
  - `workstation` Macs: **90 days** (down from 5-year CA duration).
  - `mobile-admin` & `mobile-watch`: **90 days** (configurable down to 30 days).
  - CA root: **5 years** (passphrase-encrypted `ca.key`).
- **Deadlock-free `RenewCert` path (must NOT use `ReplaceCert`):**
  - `Registry.ReplaceCert` (`internal/core/devices.go:123-127`) immediately inserts the old fingerprint into `revoked_certs`. Calling it for routine renewal would lock out a sleeping Mac before `fleet sync` can pull the new cert.
  - Add a dedicated `Fleet.RenewCert` / `Registry.RenewCert` flow for same-pubkey routine rotation:
    1. Hub raises a `device.cert_expiring` notification at **14 days** remaining.
    2. Admin runs Passkey-authenticated `fleet cert renew <device>` (or taps **Renew Cert** in Fleet Console and enters the CA passphrase once in memory).
    3. Hub signs the new 90-day cert and stores it as active **without** adding the old fingerprint to `revoked_certs`.
    4. When the Mac wakes, `fleet sync` connects with its still-valid old cert, downloads the new `host.crt`, reloads Nebula via `SIGHUP`, and reports the new fingerprint—at which point the old cert either expires naturally (`<= 14d`) or is blocklisted after confirmed cutover.
- **Offline > 90 days fallback (`fleet recover`):**
  - Fix `cmdRecoverRequest` (`internal/cli/recover.go:84-88`) to extract the public key directly from `/etc/fleet/nebula/host.crt` (or persist `host.pub` during `installNodeFiles` in `internal/cli/pki.go:44-66`) so recovery works without a missing `.pub` file.

---

## 4. Lighthouse Isolation & Strict Listener Binding

### 4.1 Thin Root Edge + Four Unprivileged Users (Option A)

macOS BSD sockets do not support `IP_FREEBIND`, so `launchd` socket activation on `10.213.0.1:443` / `:53` fails at boot (`EADDRNOTAVAIL`) before Nebula creates `utunN` and cannot rebind after Nebula restarts. Therefore, `fleet edge` runs as a **thin `root` proxy** that holds zero auth-signing keys and delegates all OIDC/session/JWT logic to `_fleet-hub` over loopback.

| OS User | Processes | Owned Directories & Secrets | Runtime Access to Hub Signing Keys? |
|---|---|---|---|
| `root` | `nebula`, `fleet sync`, `fleet edge` (thin TLS/DNS/Rex proxy) | `/etc/fleet/nebula/` (`0700`), `/etc/fleet/edge/` (`0700`: staged leaf TLS `cert.pem`/`key.pem` + `edge.token`), `/usr/local/libexec/fleet/` | None in `fleet edge` memory *(note: UID 0 retains kernel-level disk privileges, so `root` processes stay minimal and never parse untrusted plugin/OIDC payloads)* |
| `_fleet-hub` | `fleet serve` (API, OIDC/cookie/JWT auth, Rex lease broker) | `/var/lib/fleet-hub/` (`0700`): `ca.key`, `ca.crt`, `identity.key`, `edge-session.key`, `op-service-account.token`, `proxy.json`, `auth.json`, `plugin-trust.json`, `fleet.db`, `agents.db`, `memory.db`, `events.db` | **Yes (sole owner)** |
| `_fleet-plugins` | Built-in & third-party plugin daemons (`pocket-id`, `slacker`, observability, custom) | `/var/lib/fleet-plugins/<name>/` (`0700`) | **No** |
| `fleet-assistant` | `fleet assistant serve` | `/var/lib/fleet-assistant/` + `/var/run/fleet-assistant/` | **No** (uses scoped `fleet-rpc.sock` + bearer token) |
| `<owner>` | Interactive macOS desktop, local Rex, coding tools, macOS TCC/Aqua plugins (opt-in) | `~/` (normal home dir) | **No** |

#### Operational Contracts for Five-User Separation
- **Edge ↔ Hub auth delegation:** `fleet edge` terminates TLS 1.3 on `10.213.0.1:443`, strips spoofed headers, stamps `X-Fleet-Client-IP` + `X-Fleet-Edge-Token`, and calls a lightweight loopback verification endpoint on `fleet serve` (`127.0.0.1:7443`) for plugin SSO/OIDC and Rex lease lookup. `fleet edge` polls `/v1/dns/records` and `/v1/edge/events` using `edge.token` (retiring its dependency on `admin.token` in `internal/tlsdns/edge.go:157-172`).
- **Root ↔ Hub IPC triggers:** Move `sync-now.req`, `nebula-restart.req`, and `nebula-restart-status.json` from `StateDir` into a dedicated `/var/run/fleet-hub/` directory (`_fleet-hub` owned/grouped) and remove `node.Owner` UID/GID assumptions in `internal/cli/sync.go:130`.
- **Lighthouse `<owner>` CLI & `fleet node`:** Retire `<owner>` disk reads of `admin.token` (`internal/client/client.go:149-187`). Interactive CLI commands on the lighthouse call `https://<domain>` using a Passkey-issued `X-Fleet-CLI-Session` (`fleet auth cli-login`), and the lighthouse `fleet node` connects to `wss://<domain>/v1/node/ws` like any other workstation.
- **ACME Route 53 credentials:** Store Route 53 DNS-01 credentials inside `_fleet-hub`'s own config or 1Password service-account token (`op://...`) instead of calling `aws --profile` against `<owner>`'s `~/.aws/credentials` (`internal/tlsdns/route53.go:127`).
- **Owner-host RPCs (`host_exec` / `GrantPathACL`):** Because `_fleet-hub` cannot `chmod +a` `<owner>`'s home directory (`internal/server/assistant_rpc_host.go:28-95`), either delegate owner-host ACL/exec actions to `<owner>`'s local `fleet node` (explicitly opt-in) or disable them on the lighthouse when isolated.
- **macOS TCC/Aqua plugins:** Default all plugins to `_fleet-plugins`. Allow an explicit manifest opt-in (`run_as: owner`) strictly for macOS Aqua/TCC plugins requiring `macos_full_disk_access` or `macos_automation` (`internal/plugins/manifest_validation.go:176-184`), visually badged in Fleet Console.

### 4.2 Strict Listener Binding & `utun` Rebind Resilience

- **`fleet serve`:** Bind `127.0.0.1:7443` when `tls_enforced=true` (and `10.213.0.1:7443` + `127.0.0.1:7443` strictly during pre-TLS bootstrap). Never bind `0.0.0.0`.
- **`fleet edge`:** Bind strictly to **`10.213.0.1:443` + `127.0.0.1:443`** (HTTPS) and **`10.213.0.1:53` + `127.0.0.1:53`** (DNS). Never bind `0.0.0.0`.
- **Interface-change watcher:** Replace the one-shot bind loop in `internal/tlsdns/dnsserver.go:530-558` with a continuous watcher (shared by HTTPS and DNS listeners) that:
  1. Binds `127.0.0.1:443` and `127.0.0.1:53` immediately at startup.
  2. Polls/watches `net.Interfaces()` every 2 seconds to bind `10.213.0.1:443` and `10.213.0.1:53` as soon as Nebula assigns `10.213.0.1` to `utunN`.
  3. Detects when `utunN` is torn down and recreated during Nebula restarts, cleanly closing stale listeners and rebinding `10.213.0.1`.

### 4.3 Retiring SSH CA & `sshd`

- Remove automatic `ssh-user-ca` creation from `fleet auth setup` (`internal/cli/auth.go:104`) and stop syncing `TrustedUserCAKeys` in `internal/cli/sync_auth.go`.
- Remove `/v1/auth/ssh-cert` and `fleet ssh-login` once Phase 4 cutover completes.
- Disable macOS Remote Login (`sshd`) and Screen Sharing (`5900`) on all Macs after verifying Rex end-to-end.

---

## 5. Passkey-Gated Rex Proxy (Exclusive Remote Terminal)

### 5.1 DNS, Subdomain Reservation & Stream Multiplexing

Every Mac runs `rex server` strictly on its local UID-authenticated Unix socket (`unix:///Users/<user>/Library/Application Support/rex/server.sock`, mode `0600`), with no TCP listener and never `--allow-anonymous`.

- **Explicit private mesh DNS & namespace reservation:**
  - `internal/tlsdns/dnsserver.go:150-167` (`resolveZoneIP`) performs exact lookups in `snap.Records` with no wildcard fallback. Update `Fleet.DNSRecords()` (`internal/core/network_config.go:112-132`) to synthesize `rex-<dev.Name>.<domain> -> 10.213.0.1` for every active `mac` and `lighthouse` device so Macs resolve it over private mesh DNS (phones also resolve it via Route 53's existing wildcard A record `*.<domain> -> 10.213.0.1`).
  - Reserve the `rex-` prefix in plugin subdomain validation (`internal/plugins/edge_auth.go:158`) and device name validation (`internal/core/devices.go:18`) to prevent collisions.
- **On-demand multiplexed tunnel (`/v1/node/rex-tunnel`):**
  1. Hub creates a signed `RexLease` and pushes a `rex_lease_open` control frame to `<mac>` over `/v1/node/ws`, carrying a `RexLeaseTicket` signed by `_fleet-hub`'s `identity.key`.
  2. `<mac>`'s `fleet node` verifies:
     - Signature against the pinned Hub public key (`/etc/fleet/hub-identity.pub`, synced via `fleet sync`).
     - `target_device == local_device`, `now < exp`, and `lease_id` not revoked.
     - Local root-owned `/etc/fleet/node-policy.json` has `allow_rex_tunnel: true` and clamps `exp`/`idle_timeout` to local ceilings.
  3. `fleet node` dials `wss://<domain>/v1/node/rex-tunnel?lease_id=<id>` and starts a `yamux` stream multiplexer over it (isolating terminal byte streams from `/v1/node/ws` JSON control frames).
  4. When `fleet edge` receives an HTTP or WebSocket request for `https://rex-<mac>.<domain>/*`:
     - **Mandatory CSWSH defense:** Immediately reject with `403` any request carrying `Sec-Fetch-Site`, `Sec-Fetch-Mode`, or a non-empty `Origin` header. This prevents any webpage opened in mobile Safari or an in-app WebView from hijacking an active mobile lease via `new WebSocket("wss://rex-<mac>.<domain>/...")`.
     - Validates the active lease against the caller (via Hub loopback check or synced lease state).
     - Opens a `yamux` stream over `<mac>`'s active `rex-tunnel`.
     - `fleet node` accepts the stream and dials `unix:///Users/<user>/Library/Application Support/rex/server.sock`.
  5. **Hard cutoff:** On lease expiry, idle timeout, manual **Lock**, or device revocation, both `fleet edge` and `fleet node` independently close the `yamux` session and all active proxy sockets immediately. Local Rex sessions stay alive inside `rex server`.

### 5.2 Caller Flows

#### Mobile (`mobile-admin` phone + Rex Mobile App)
1. Steady state: `https://rex-<mac>.<domain>` returns `403 Forbidden`.
2. User opens Fleet Console PWA → **Devices → `<mac>` → Unlock Rex** → views computed trust score and max TTL.
3. User confirms with **Face ID / Touch ID Passkey**.
4. Hub binds the lease to `{caller_device: "phone", caller_ip: "10.213.x.y", target_device: "<mac>", auth_mode: "ip_bound_mobile"}` (upgrading to IP + token if Phase 0 confirms Rex mobile supports userinfo/headers).
5. User switches to the **Rex mobile app** and taps saved host `https://rex-<mac>.<domain>`.
   - Mobile Safari / WebViews are blocked from reaching `rex-<mac>.<domain>` by the mandatory `Origin` / `Sec-Fetch-*` rejection rule.
6. User taps **Lock Rex** when done, or lets idle auto-lock terminate the tunnel.

#### Laptop (`workstation` Mac + `rex` CLI / Desktop App)
1. User runs `fleet rex connect <mac> [--ttl ...]`.
2. Browser opens Passkey approval (`internal/server/auth_cli_login.go`).
3. Hub mints a lease bound to `{caller_device: "laptop", caller_ip: "10.213.x.z", target_device: "<mac>", auth_mode: "bearer_token", token_hash: sha256(lease_token)}`.
   - Workstation leases always require the per-lease bearer token (never ambient Nebula IP alone).
4. `fleet rex connect` keeps `lease_token` strictly in memory, creates an unguessable `0700` per-invocation directory under `~/.local/state/fleet-rex/<rand>/rex.sock` (`0600`), and verifies peer credentials via `LOCAL_PEERPID`:
   - In CLI mode (`fleet rex connect <mac> -- <rex-args>`), `fleet` spawns `rex` directly and admits **only** its direct child PID (preventing same-UID coding agents from hijacking the open socket).
   - In desktop-app mode (`--allow-app`), `fleet` verifies the peer executable path matches the signed Rex desktop app bundle and enforces single-client attachment.
5. Exiting `fleet rex connect` (or idle timeout) revokes the lease and removes the socket directory.

### 5.3 Target Mac Local Policy (`/etc/fleet/node-policy.json`)

Root-owned (`root:wheel`, mode `0644`, never writable by `fleet node` or Hub RPCs):

```json
{
  "version": 1,
  "allow_rex_tunnel": true,
  "max_rex_lease_ttl_minutes": 720,
  "max_rex_idle_timeout_minutes": 60,
  "rex_socket_path": "",
  "allowed_auth_presets": ["gcloud", "gcloud-adc", "gh", "aws-sso"],
  "auth_preset_ttl_minutes": 10
}
```

- On the lighthouse, set `"max_rex_lease_ttl_minutes": 30` and `"max_rex_idle_timeout_minutes": 10` locally so even a compromised Hub cannot mint a long-lived lighthouse lease.

### 5.4 Pre-Implementation Compatibility Spike (Phase 0)

Before implementing the full lease and Edge proxy stack, verify four concrete behaviors with a throwaway local reverse proxy against your running `server.sock`:

1. **HTTP + WS proxy compatibility:** Confirm `rex -S https://...`, Rex desktop app, and Rex mobile app work cleanly through Go's `httputil.ReverseProxy` over TLS 1.3.
2. **Locked-state & reconnect UX:** Confirm how Rex mobile behaves when hitting `403` and reconnecting after unlock, and confirm Rex native clients send no `Origin` or `Sec-Fetch-*` headers.
3. **Wire-protocol keepalive inspection:** Capture Rex WebSocket frames to determine whether Rex clients emit periodic client→server pings/heartbeats (needed to design accurate idle detection in Section 6.2).
4. **Mobile auth & Pocket ID OIDC claims:** Check whether Rex mobile forwards URL userinfo (`https://<token>@rex-<mac>.<domain>`) or custom headers, and inspect Pocket ID's actual ID token claims (`amr`, `acr`, `auth_time`) under `prompt=login` / `max_age=0`.

---

## 6. Adaptive Posture Trust Score & 12-Hour `gcloud` Auth Bridge

### 6.1 Deterministic Trust Score (0–100)

The Hub evaluates an explicit, verifiable posture score on every lease request and extension. Every signal maps directly to Hub-observable facts (no reliance on peer WAN IPs masqueraded behind Lightsail `wg0`).

#### Required Auth Prerequisite (`internal/auth/oidc.go`, `internal/auth/session.go`)
- Extend `IDTokenClaims` and `SessionData` to parse and persist `amr`/`acr` (verified against Pocket ID in Phase 0).
- Extend `auth.BuildAuthURL` (`internal/auth/oidc.go:209-229`) to support `prompt=login` and `max_age=0` so Break-Glass / Lighthouse leases force a fresh Passkey tap (`auth_time <= 2m`).
- Extend `/v1/sync` and `NodeHello` to report the installed pinned `nebula` binary version alongside `ClientVersion` (`fleet` binary version).

#### Positive Signals (Max 100)

| Signal | Points | Verification Source |
|---|---|---|
| Verified Passkey / WebAuthn (`user_verified=true` via `amr`/`acr`, or fresh `auth_time`) | `+25` | Pocket ID OIDC ID token claims |
| Known, non-revoked caller running current `fleet` & `nebula` versions | `+20` | Device registry (`ClientVersion` + reported `NebulaVersion`) |
| Caller is `mobile-admin` (hardware-biometric phone, no coding agents) | `+20` | Device cert group (`workstation` receives `+10`) |
| Local home-LAN underlay path (optional, via loopback-only Nebula `sshd` `list-hostmap` distinguishing RFC1918 LAN vs `10.99.0.1` Lightsail proxy) | `+15` | Lighthouse local Nebula hostmap (`0` if unavailable or via Lightsail proxy) |
| Recent human OIDC session on same device (`<= 4h`, current revocation epoch) | `+10` | `_fleet-hub` session claims |
| Clean target Mac posture (`fleet sync` healthy, `node-policy.json` intact) | `+10` | Latest node heartbeat / health report |

#### Hard Penalties & Ceilings (Cannot Be Outscored)

| Condition | Effect |
|---|---|
| Missing human OIDC/Passkey identity (machine lane) | Score forced to `0` → **denied** |
| Target device is `lighthouse` | Hard cap: **15–30m max TTL**, **10m idle**, fresh Passkey (`prompt=login` / `auth_time <= 2m`) |
| Roaming underlay (arriving via Lightsail proxy `10.99.0.1` or non-LAN public IP) | `-35` |
| Recent failed auth (`>= 3` in 15m), device revoked in last 24h, or outdated `fleet`/`nebula` binary | `-50` |
| Target local `/etc/fleet/node-policy.json` ceiling | Always wins (`min(hub_ttl, node_policy_ttl)`) |

### 6.2 Adaptive Lease Tiers & Idle Tracking

| Score | Tier | Hard Max TTL | Idle Auto-Lock | Active-Session & Resume Behavior |
|---|---|---|---|---|
| **85–100** | **Trusted Workday** | **8–12 hours** | **30–60 min idle** | Active client input slides the idle deadline up to the hard max TTL. After idle lock, 1-tap Touch ID / Face ID re-opens a lease while OIDC session is valid and score stays `>= 85`. |
| **60–84** | **Standard / Roaming** | **1–2 hours** | **15–30 min idle** | Requires fresh Passkey check (`auth_time <= 15m`). |
| **< 60** or **Lighthouse** | **Break-Glass** | **15 minutes** | **5–10 min idle** | Requires fresh Passkey (`prompt=login`, `auth_time <= 2m`) + explicit confirmation dialog. |

- **Idle enforcement design:** Based on Phase 0 wire-protocol capture:
  - If Rex WebSockets carry distinguishable data vs. ping/heartbeat frames, `fleet edge` parses WS frame headers (ignoring RFC 6455 Ping/Pong control frames and Rex keepalive messages) to advance the idle timer only on real user input.
  - Otherwise, fall back to strict connection-inactivity timeout (closing idle sockets once no client data frames arrive) plus a shorter hard cap when connected continuously.
  - `fleet node` always enforces the lease's hard `exp` independently.
- **Full auditability:** Fleet Console displays the exact score breakdown on the unlock sheet, and Hub emits `rex.lease_granted`, `rex.lease_extended`, `rex.lease_revoked`, and `rex.lease_expired` events (with score and factors) to `events.db`.

### 6.3 Proactive 12-Hour `gcloud` / CLI Auth Preset Bridge

Replaces `shell/gauth.zsh` so routine 12-hour GCP refreshes never require opening a full shell lease:

1. **Expiry detection:** `fleet node` checks local `gcloud` token expiry periodically (reading `~/.config/gcloud/access_tokens.db` or `gcloud auth print-access-token` metadata, plus catching agent reauth errors) and emits `cli.auth_expiring` when `< 30m` remain.
2. **One-tap trigger:** Fleet sends a notification / Fleet Console card: **`mbpppf2`: GCP credentials expire in 15m — [Refresh Now]**.
3. **Human step-up:** User taps **Refresh Now** and confirms with **Face ID / Passkey**.
4. **Scoped preset execution:** Hub sends a signed, single-use `cli_auth_preset` ticket (`preset: "gcloud"`, `ttl: 10m`) to `fleet node`.
5. **Local Rex execution (no shell):**
   - `fleet node` verifies the ticket signature and confirms `"gcloud"` is in `/etc/fleet/node-policy.json`'s `allowed_auth_presets`.
   - `fleet node` runs the hardcoded preset (`gcloud auth login --no-launch-browser` + `gcloud auth application-default login --no-launch-browser`) inside an isolated, temporary local Rex block (10-minute hard TTL).
   - `fleet node` reads `rex capture`, extracts the `https://accounts.google.com/...` URL (same pattern as `extractClaudeRemoteURL` in `internal/node/pty_bridge.go`), and returns it to Fleet Console / CLI.
6. **Code handoff & teardown:** User taps **Open Google Login**, completes SSO in Safari/Chrome, and pastes the verification code into Fleet Console. `fleet node` sends the code via `rex send`, verifies `gcloud auth list`, kills the temporary Rex block, and reports success.

---

## 7. Supply-Chain, Plugin, Browser & AWS Perimeter Hardening

### 7.1 Signed / Pinned Plugin Updates

- Add `/var/lib/fleet-hub/plugin-trust.json` mapping each allowed GitHub repo (`owner/repo`) to its trusted Ed25519 publisher public key(s) (or pinned exact `tag` + `sha256`).
- Require `SHA256SUMS.sig` verification against `plugin-trust.json` in `internal/plugins/release.go` before extracting any plugin tarball or installing bundled skills.
- Disable background auto-updates (`auto_update: false`) for plugins without a pinned trusted signing key; surface update-available notifications for explicit human approval instead.

### 7.2 Plugin Runtime & Host-Scoped Cookie Isolation

- Run installed plugin daemons under `_fleet-plugins` (`/var/lib/fleet-plugins/<name>/`, mode `0700`), with an explicit `run_as: owner` opt-in strictly for macOS TCC/Aqua plugins.
- Change defaults in `internal/plugins/edge_auth.go:64` and `internal/server/auth.go`:
  - Default `cookie_scope` to `host` (`EdgeCookieScopeHost`) and `exposure` to `admin_only` (`EdgeExposureAdminOnly`).
  - **Single-callback OIDC handoff for `host` cookies:** Keep one registered Pocket ID redirect URI (`https://<domain>/_fleet/auth/callback`). After authenticating on `<domain>`, Hub issues a single-use, 30-second handoff code redirecting to `https://<plugin>.<domain>/_fleet/auth/handoff?code=...`, which sets `__Host-fleet_sso` strictly on `<plugin>.<domain>`—avoiding per-plugin redirect URI registration in Pocket ID.
  - Tighten `sameOriginOrAllowedAncestor` (`internal/tlsdns/edge_auth.go:215-232`) to allow only exact same-origin or explicitly declared `frame_ancestors` (automatically including `https://<domain>` when `AllowParentDomainFraming` is `true`), removing the blanket `strings.HasSuffix(oh, "."+dom)` wildcard allow rule.

### 7.3 Shared Agent Chrome (`127.0.0.1:9222`) Guardrails

Chromium ignores `--host-resolver-rules` for IP literals (`10.213.0.1`, `127.0.0.1`), so use policy/proxy enforcement instead:

- Thread the mesh `DNSDomain` into `BrowserManager` (`internal/node/browser.go`).
- Configure Chrome's `URLBlocklist` policy (or a lightweight loopback PAC/proxy filter inside `fleet node` passed via `--proxy-server`) on the managed agent Chrome profile to block:
  - `*.<mesh-domain>` and `<mesh-domain>`
  - `10.213.0.0/16`
  - Lighthouse loopback admin/IdP ports (`127.0.0.1:7443`, `127.0.0.1:443`, `127.0.0.1:1411`, `localhost:7443`)
- *Scope note:* This prevents accidental human OIDC/Pocket ID login inside the CDP-exposed browser; full isolation of coding-agent processes from loopback services belongs to the deferred Session Agent track.

### 7.4 Lightsail UDP Proxy (`infra/lightsail-proxy.yaml`)

Lightsail instances have no IAM instance profile, no EC2 `GetConsoleOutput`, and no SSH access when `SSHAllowedCidr: ""`. To generate the WireGuard keypair on-box with TCP `22` closed:

- Remove `ServerPrivateKey` from CloudFormation `Parameters` and `UserData`.
- Add an `AWS::CloudFormation::WaitConditionHandle` + `AWS::CloudFormation::WaitCondition` to `infra/lightsail-proxy.yaml`.
- In `UserData`:
  1. Generate keys locally (`umask 077 && wg genkey | tee /etc/wireguard/server.key | wg pubkey > /etc/wireguard/server.pub`).
  2. Configure `/etc/wireguard/wg0.conf` using only `ClientPublicKey` from parameters and the locally generated `server.key`.
  3. `curl -X PUT` a CloudFormation success signal containing **only** the public key (`server.pub`, non-secret) to the presigned `WaitConditionHandle` URL.
- Expose `ServerPublicKey` as a CloudFormation stack `Output`, which `fleet proxy deploy` (`internal/cli/proxy.go:52`) reads automatically without ever opening TCP `22`.

### 7.5 AWS Event Inbox (`infra/inbox.yaml`)

- Add a `fleet events inbox-sync-secrets` command (and hook it into `inbox-configure` and `plugin setup`) that mirrors webhook secrets from 1Password (`op://...`) into AWS SSM Parameter Store (`SecureString` under `/fleet/inbox/<stack>/<source>`).
- Grant `InboxIngestRole` (`infra/inbox.yaml:62-87`) least-privilege `ssm:GetParameter` (scoped to `/fleet/inbox/${AWS::StackName}/*`) and `kms:Decrypt`.
- Update `InboxIngestFunction` (Lambda) to verify provider authentication at AWS edge **before** calling `sqs.send_message`:
  - GitHub (`X-Hub-Signature-256`), Slack (`X-Slack-Signature` + 5-minute timestamp replay window), and generic/HMAC plugins (`X-Fleet-Signature`).
  - Google push webhooks (`x-goog-channel-token` constant-time match against SSM secret).
  - Explicit `forward_only_unverified: true` opt-in only for plugins without a shared secret.
- Keep existing lighthouse verification in `internal/assistant/inbox_sqs.go` as defense-in-depth.
- Move `IngestToken` into `X-Fleet-Ingest-Token` header for generic/custom sources (retaining per-source random path slugs only for providers that cannot set custom headers, backed by mandatory HMAC verification).

---

## 8. Integration Seam for Deferred Session-Agent Track

To keep the future Fleet Session Agent restructuring clean without rework, this design reserves three explicit seams:

1. **`/etc/fleet/node-policy.json`:** Versioned root-owned schema ready to add `allowed_spawn_roots`, `max_remote_spawn_policy`, `allow_remote_respond_pending`, and `allow_remote_artifact_read`.
2. **Separate control vs. Rex tunnels:** `/v1/node/ws` stays dedicated to session state/RPCs, while Rex byte streams use `/v1/node/rex-tunnel`, so adding per-session capability JWTs and `LOCAL_PEERPID` checks on `node.sock` will not touch the Rex proxy path.
3. **Hard machine-lane boundary:** The trust-score engine already enforces score `= 0` for non-human callers, guaranteeing that future session-agent tokens remain strictly isolated from human Rex leases and admin mutations.

---

## 9. Phased Implementation Plan & Clean-Slate Cutover

### Phase 0: Rex & Pocket ID Compatibility Spike (1–2 hours)
- Run a local Go TLS reverse proxy pointing at `unix:///Users/<user>/Library/Application Support/rex/server.sock`.
- Verify HTTP + WebSocket upgrades with `rex -S`, Rex desktop app, and Rex mobile app, including `403` locked-state, reconnect, header behavior (`Origin`/`Sec-Fetch-*`), client keepalive frames, and mobile token/userinfo support.
- Verify Pocket ID ID-token `amr`/`acr` claims under `prompt=login` and `max_age=0`.

### Phase 1: Lighthouse Isolation & Nebula Hardening
- Add `_fleet-hub` and `_fleet-plugins` user setup, `/var/lib/fleet-hub/` + `/var/run/fleet-hub/` layout, thin `root` `fleet edge` auth delegation over `edge.token`, and `10.213.0.1` + `127.0.0.1` binding with continuous `utun` rebind watching.
- Update Nebula templates (invert `OutboundRulesYAML` to default-deny, remove `5900`, disable `am_relay`/`use_relays`, enable `drop_local_broadcast`/`drop_multicast`, add `inactivity_timeout: 15m` including `mobile.go`, restrict lighthouse outbound to ICMP).
- Decouple machine-role Nebula groups (`workstation`, `mobile-admin`, `mobile-watch`) from human-lane Hub RBAC, add `mobile-watch` assistant route allowlist, and default `RequireCLIAdminSession: true`.
- Add 90-day cert TTLs, deadlock-free `RenewCert` (without immediate blocklisting), expiry alerts, and fix `fleet recover` pubkey extraction from `host.crt`.

### Phase 2: Passkey-Gated Rex Proxy, Trust Score & `gcloud` Auth Bridge
- Synthesize `rex-<dev>.<domain> -> 10.213.0.1` in `Fleet.DNSRecords()` and reserve the `rex-` prefix for devices and plugins.
- Implement Hub `RexLease` store, Ed25519 `RexLeaseTicket` signing, OIDC `amr`/`acr` + `prompt=login` support, deterministic 0–100 trust scorer, idle tracker, and audit events.
- Add `https://rex-<mac>.<domain>` routing in `fleet edge` (with mandatory `Origin`/`Sec-Fetch-*` CSWSH rejection) and `/v1/node/rex-tunnel` (`yamux` → `server.sock`) + `/etc/fleet/node-policy.json` enforcement in `fleet node`.
- Add `fleet rex connect <mac>` (PID-verified socket under `~/.local/state/fleet-rex/<rand>/`) and Fleet Console **Unlock / Lock Rex** UI.
- Implement proactive `gcloud` expiry detection (`access_tokens.db`) and Passkey-gated `cli_auth_preset` flow over local Rex.

### Phase 3: Supply-Chain, Plugin, Browser & AWS Perimeter Hardening
- Implement `plugin-trust.json` signature/digest verification and disable unsigned plugin auto-updates.
- Switch plugin defaults to `cookie_scope: host` (with single-callback OIDC handoff) and `exposure: admin_only`; tighten `sameOriginOrAllowedAncestor`.
- Add Chrome `URLBlocklist` / loopback proxy blocking for `*.<mesh-domain>`, `10.213.0.0/16`, and lighthouse admin/IdP loopback ports in `internal/node/browser.go`.
- Update `infra/lightsail-proxy.yaml` (on-box WireGuard keygen + `WaitCondition` pubkey output) and `infra/inbox.yaml` (Lambda edge HMAC/token verification via SSM + `inbox-sync-secrets`).

### Phase 4: Clean-Slate Cutover & SSH Teardown
1. Back up `memory.db` and Pocket ID state (optional if preserving existing memories and passkeys).
2. Re-initialize Nebula CA cleanly under `_fleet-hub` (`/var/lib/fleet-hub/`) with 90-day cert TTLs and remove `ssh-user-ca` + `TrustedUserCAKeys`.
3. Re-join Macs (`workstation`), phone (`mobile-admin`), and watch (`mobile-watch`).
4. Verify Rex mobile unlock, `fleet rex connect`, `gcloud` preset refresh, and `fleet sync` auto-repair of `fleet node` on every Mac.
5. Remove TCP `22` from Nebula templates and disable macOS Remote Login (`sshd`) and Screen Sharing (`5900`) on all Macs.

---

## 10. Design Review Resolution Log

Key security and systems defects caught during codebase review and resolved in this spec:

1. **macOS `launchd` socket activation on `10.213.0.1`:** Replaced unworkable `launchd` socket activation (no `IP_FREEBIND` on macOS, no rebind on Nebula restart) with Option A (thin `root` `fleet edge` + continuous `utun` rebind loop + loopback auth delegation to `_fleet-hub`).
2. **Mobile CSWSH & laptop socket hijack:** Added mandatory `Origin`/`Sec-Fetch-*` rejection on `rex-<mac>.<domain>` (blocking Safari/WebView WebSocket hijacking of IP-bound mobile leases) and `LOCAL_PEERPID` enforcement on randomized laptop Rex socket paths.
3. **90-day cert renewal deadlock:** Added `RenewCert` (same-pubkey rotation without immediate `revoked_certs` blocklisting) so sleeping Macs can wake and pull renewed certs; fixed `fleet recover` to read pubkey from `host.crt`.
4. **Private mesh DNS `NXDOMAIN` & collisions:** Added explicit `rex-<dev>.<domain>` synthesis in `Fleet.DNSRecords()` and `rex-` prefix reservation for devices and plugins.
5. **Group RBAC & CLI-login deadlock:** Decoupled machine-lane Nebula groups from human-lane OIDC/CLI-session admin rights, inverted `OutboundRulesYAML` to default-deny, and added explicit `mobile-watch` route allowlisting.
6. **Pre-TLS bootstrap & five-user operational gaps:** Preserved `10.213.0.1:7443` strictly while `tls_enforced=false`, moved root↔hub IPC triggers to `/var/run/fleet-hub/`, switched `fleet edge` polling to `edge.token`, moved ACME Route 53 creds into `_fleet-hub`, and added `run_as: owner` opt-in for macOS TCC/Aqua plugins.
7. **Host-scoped cookie OIDC break:** Added single-callback one-time handoff code to set `__Host-fleet_sso` on plugin subdomains without per-plugin Pocket ID redirect URI registration.
8. **Lightsail, Inbox, Chrome, and Trust-Score realities:** Added CloudFormation `WaitCondition` for on-box WireGuard pubkey return, SSM secret sync + non-HMAC source support for Lambda inbox verification, Chrome `URLBlocklist`/proxy instead of no-op IP `--host-resolver-rules`, and Hub-observable trust signals accounting for Lightsail `wg0` NAT masquerading and Pocket ID `amr`/`acr`/`prompt=login`.
