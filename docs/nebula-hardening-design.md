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
        Edge["fleet edge (root): Thin TLS/DNS Reverse Proxy (10.213.0.1:443 & :53)"]
        Hub["_fleet-hub user: fleet serve (127.0.0.1:7443 / hub.sock) + Auth/OIDC/Rex Tunnel"]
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
2. **Exclusive Passkey-gated Rex terminal access:** Every interactive remote terminal flows through `https://rex-<mac>.<domain>` (TLS terminated by thin `root` `fleet edge`, forwarded over loopback to `fleet serve` under `_fleet-hub`, which owns the `yamux` tunnel and lease enforcement) → `fleet node` → local-only `rex/server.sock` during an active human lease, with mandatory CSWSH header blocking.
3. **Strict OS user separation on the lighthouse:** Interactive owner processes, plugins, and `fleet-assistant` cannot read `_fleet-hub` signing keys, session keys, or 1Password tokens; `fleet edge` holds only the TLS leaf cert/key and `edge.token` in memory, and `fleet serve` requires `X-Fleet-Edge-Token` (or `hub.sock` `0660`) on every loopback request with **zero bare `isLocal` trust**.
4. **Zero `0.0.0.0` listeners on the lighthouse:** `fleet serve` binds `127.0.0.1:7443` (or `/var/run/fleet-hub/hub.sock` `0660`) once TLS is active (`10.213.0.1:7443` strictly during pre-TLS bootstrap); `fleet edge` binds `10.213.0.1` and `127.0.0.1` only.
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
  - Update `internal/cli/pki_join.go:86-90`: `FLEET JOIN RESPONSE` is currently unsigned JSON (only `resp.Cert` is CA-signed). Add an Ed25519 signature (by Hub `identity.key`, or a CA-bound join envelope) covering `{name, ip, api, dns_domain, ca_id}` and verify it in `fleet join` before trusting `https://<domain>` (preventing tampered paste blocks from redirecting `fleet sync` to an attacker host).
  - Solve the DNS bootstrap chicken-and-egg when `7443` is removed: on a new Mac, `/etc/resolver/<domain>` is not installed until the first `fleet sync` succeeds, and routers with DNS-rebinding protection strip RFC1918 `10.213.0.1` A records. Have `fleet join` install `/etc/resolver/<domain>` pointing to `10.213.0.1:53` (or dial `10.213.0.1:443` with TLS `ServerName: <domain>`) before the initial `fleet sync` call.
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
  - `workstation` Macs: **90 days** (down from 5-year CA duration; auto-renewed via `fleet sync`).
  - `mobile-admin` & `mobile-watch`: **180–365 days** default until KMP companion auto-renewal ships (mobile clients do not run `fleet sync`, so 90 days forces manual re-import; configurable down to 30–90 days for stricter profiles).
  - CA root: **5 years** (passphrase-encrypted `ca.key`).
- **Mandatory cert-rollback safety net:** Extend `internal/cli/sync_rollback.go` to back up and roll back **`host.crt` and `ca.crt`** (not only `config.yml`) if the 60-second post-reload lighthouse probe fails. Without this, a bad cert renewal on an unattended remote Mac can sever `fleet sync`.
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
| `root` | `nebula`, `fleet sync`, `fleet edge` (thin TLS/DNS reverse proxy) | `/etc/fleet/nebula/` (`0700`), `/etc/fleet/edge/` (`0700`: staged leaf TLS `cert.pem`/`key.pem` + `edge.token`), `/usr/local/libexec/fleet/` | None in `fleet edge` memory *(note: UID 0 retains kernel-level disk privileges, so `root` processes stay minimal and never parse untrusted plugin/OIDC/WS/yamux payloads)* |
| `_fleet-hub` | `fleet serve` (API, OIDC/cookie/JWT auth, Rex lease broker, `/v1/node/rex-tunnel` `yamux` proxy) | `/var/lib/fleet-hub/` (`0700`): `ca.key`, `ca.crt`, `identity.key`, `edge-session.key`, `op-service-account.token`, `proxy.json`, `auth.json`, `plugin-trust.json`, `fleet.db`, `agents.db`, `memory.db`, `events.db` | **Yes (sole owner)** |
| `_fleet-plugins` | Built-in & third-party plugin daemons (`pocket-id`, `slacker`, observability, custom) | `/var/lib/fleet-plugins/<name>/` (`0700`) | **No** |
| `fleet-assistant` | `fleet assistant serve` | `/var/lib/fleet-assistant/` + `/var/run/fleet-assistant/` | **No** (uses scoped `fleet-rpc.sock` + bearer token) |
| `<owner>` | Interactive macOS desktop, local Rex, coding tools, macOS TCC/Aqua plugins (opt-in) | `~/` (normal home dir) | **No** |

#### Operational Contracts for Five-User Separation
- **Retire bare `isLocal` loopback trust & `admin.token` on lighthouse:** Today `resolvePeerIP` (`internal/server/server.go:170-172`) sets `isLocal = true` for direct calls to `127.0.0.1:7443`, `checkCLIAdminSession` (`internal/server/auth.go:96`) skips CLI session checks when `isLocal` is true, and `checkAdminRouteToken` (`internal/server/server.go:251`) enforces `admin.token` on any `caller.Kind == "lighthouse"` request (even via `fleet edge`). Under five-user separation, keeping `admin.token` locks out `<owner>` CLI and lighthouse `fleet node`, while removing it lets `_fleet-plugins`, `fleet-assistant`, or `<owner>` agents call `127.0.0.1:7443` directly and bypass `fleet edge` + Passkey auth.
  - Eliminate bare `isLocal` trust in `fleet serve`: require `X-Fleet-Edge-Token` on **every** `127.0.0.1:7443` request (or bind a `0660` Unix socket `/var/run/fleet-hub/hub.sock` owned by `_fleet-hub:wheel` and accessible only to `_fleet-hub` and `root`).
  - Remove `admin.token` gating for `caller.Kind == "lighthouse"`; authorize lighthouse `<owner>` CLI mutations via `X-Fleet-CLI-Session` through `fleet edge`. Never grant machine-lane admin rights to loopback (`127.0.0.1` / `10.213.0.1`) callers.
- **Edge ↔ Hub auth delegation:** `fleet edge` terminates TLS 1.3 on `10.213.0.1:443`, strips spoofed headers, stamps `X-Fleet-Client-IP` + `X-Fleet-Edge-Token`, and forwards all HTTP/WS traffic (including `rex-<mac>.<domain>` and `/v1/node/rex-tunnel`) over loopback / `hub.sock` to `fleet serve` (`_fleet-hub`). `fleet edge` polls `/v1/dns/records` and `/v1/edge/events` using `edge.token` (retiring its dependency on `admin.token` in `internal/tlsdns/edge.go:157-172`).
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
  3. `fleet node` dials `wss://<domain>/v1/node/rex-tunnel?lease_id=<id>` (TLS terminated by thin `root` `fleet edge`, proxied verbatim over loopback/`hub.sock` to `fleet serve` under `_fleet-hub`) and starts a `yamux` stream multiplexer over it (isolating terminal byte streams from `/v1/node/ws` JSON control frames and keeping `yamux` out of UID 0).
  4. When a request for `https://rex-<mac>.<domain>/*` arrives:
     - **Mandatory CSWSH defense (fast-rejected at `fleet edge` and enforced in `fleet serve`):** Immediately reject with `403` any request carrying `Sec-Fetch-Site`, `Sec-Fetch-Mode`, or a non-empty `Origin` header. This prevents any webpage opened in mobile Safari or an in-app WebView from hijacking an active mobile lease via `new WebSocket("wss://rex-<mac>.<domain>/...")`.
     - `fleet serve` (`_fleet-hub`) validates the active lease against the caller directly in memory (eliminating edge↔hub revocation races).
     - `fleet serve` opens a `yamux` stream over `<mac>`'s active `rex-tunnel`.
     - `fleet node` accepts the stream and dials `unix:///Users/<user>/Library/Application Support/rex/server.sock`.
  5. **Hard cutoff:** On lease expiry, idle timeout, manual **Lock**, or device revocation, both `fleet serve` and `fleet node` independently close the `yamux` session and all active proxy sockets immediately. Local Rex sessions stay alive inside `rex server`.

### 5.2 Caller Flows

#### Mobile (`mobile-admin` phone + Rex Mobile App)
1. Steady state: `https://rex-<mac>.<domain>` returns `403 Forbidden`.
2. User opens Fleet Console PWA → **Devices → `<mac>` → Unlock Rex** → views computed trust score and max TTL.
3. User confirms with **Face ID / Touch ID Passkey**.
4. Hub binds the lease to `{caller_device: "phone", caller_ip: "10.213.x.y", target_device: "<mac>", auth_mode: "ip_bound_mobile"}` (if Phase 0 confirms Rex mobile supports a bearer header or URL token, prefer token-bound auth over IP-only since other phone apps can make non-browser calls over Nebula).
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

#### Phase 0 Empirical Results (2026-12-21, `rex 0.1.0-preview.23` + live Pocket ID)

Verified read-only on `laptop` against `unix:///Users/datdo/Library/Application Support/rex/server.sock` (API revision 19) and `https://auth.fleet.datbdo.com/.well-known/openid-configuration`:

| Probe | Observed Result | Design Impact |
|---|---|---|
| **HTTP `httputil.ReverseProxy` + WS** (`whoami`, `ls`) | **PASS (`exit 0`).** `rex` opens `GET /api/control` (`Upgrade: websocket`, subprotocol `rex.control.v1`, JSON RPC messages). | Standard Go HTTP/WS reverse proxying works cleanly. |
| **HTTPS TLS 1.3** (`SSL_CERT_FILE=<cert>`) | **PASS (`exit 0`).** Without trusted CA, fails with `x509: certificate signed by unknown authority` (`exit 4`). | `fleet edge` TLS 1.3 with Let's Encrypt cert works natively. |
| **CSWSH header check** (`rex` CLI) | `Origin`, `Sec-Fetch-Site`, `Sec-Fetch-Mode`, and `Authorization` are all **absent** (`User-Agent: Go-http-client/1.1`). | Blocking `Origin` / `Sec-Fetch-*` does not break `rex` CLI. |
| **WS extensions & idle frames** (`events`, 6s) | Negotiates `permessage-deflate; client_no_context_takeover; server_no_context_takeover` (large payloads arrive compressed). Zero C→S ping/keepalive frames observed during 6s idle. | Strip `Sec-WebSocket-Extensions` if inspecting JSON payloads, or track uncompressed RFC 6455 header/C→S frames. Capture > 30s to rule out slower keepalives. |
| **Locked `403` UX** | **PASS.** JSON `{"error":"rex lease locked"}` prints `Error: server refused the connection: rex lease locked` (`exit 4`). | Return structured JSON `error` messages on locked/expired leases. |
| **URL userinfo auth** (`http://user:pass@...`) | **REJECTED (`exit 2`):** `server endpoint ... must not include a password`. | URL userinfo cannot carry lease tokens in `rex` CLI; keep `fleet rex connect`'s local-socket + in-memory token design. |
| **Unix → HTTP → Unix double-hop** | **PASS (`exit 0`).** `server.whoami` reports `uid 501 over unix` (peer credentials of `fleet node` dialing `server.sock`). | Confirms `fleet rex connect` → `fleet serve` → `yamux` → `fleet node` → `server.sock` works end-to-end. |
| **Pocket ID OIDC discovery** | Advertises `amr`, `auth_time`, and `prompt_values_supported: ["none","login","consent","select_account"]`. **Does not advertise `acr`.** Live JWKS signs with `RS256` (`kid: "xCjspdStPLM"`). | Parse `amr` + `auth_time` and pass `prompt=login`; treat `acr` as optional. |

- **Remaining interactive checks:** Test **Rex Mobile** (iOS/Android) and **Rex Desktop** (`/Applications/Rex.app`, installed on `laptop`) for `Origin`/`Sec-Fetch-*` headers, `403` reconnect UX, and > 30s keepalives, plus inspect a live Pocket ID ID token's `amr` array values after a Passkey tap.

---

## 6. Adaptive Posture Trust Score & 12-Hour `gcloud` Auth Bridge

### 6.1 Deterministic Trust Score (0–100)

The Hub evaluates an explicit, verifiable posture score on every lease request and extension. Every signal maps directly to Hub-observable facts (no reliance on peer WAN IPs masqueraded behind Lightsail `wg0`).

#### Required Auth Prerequisite (`internal/auth/oidc.go`, `internal/auth/session.go`)
- Extend `IDTokenClaims` and `SessionData` to parse and persist `amr` and `auth_time` (verified in Pocket ID discovery; treat `acr` as optional for generic OIDC providers, and confirm live `amr` values on a Passkey tap).
- Extend `auth.BuildAuthURL` (`internal/auth/oidc.go:209-229`) to support `prompt=login` and `max_age=0` so Break-Glass / Lighthouse leases force a fresh Passkey tap (`auth_time <= 2m`).
- Extend `/v1/sync` and `NodeHello` to report the installed pinned `nebula` binary version alongside `ClientVersion` (`fleet` binary version).

#### Positive Signals (Max 100)

| Signal | Points | Verification Source |
|---|---|---|
| Verified Passkey / WebAuthn (`user_verified=true` via `amr` / optional `acr`, or fresh `auth_time`) | `+25` | Pocket ID OIDC ID token claims |
| Known, non-revoked caller running current `fleet` & `nebula` versions | `+20` | Device registry (`ClientVersion` + reported `NebulaVersion`) |
| Caller is `mobile-admin` (hardware-biometric phone, no coding agents) | `+20` | Device cert group (`workstation` receives `+15`) |
| Local home-LAN underlay path (optional, via loopback-only Nebula `sshd` `list-hostmap` distinguishing RFC1918 LAN vs `10.99.0.1` Lightsail proxy) | `+15` | Lighthouse local Nebula hostmap (`0` if unavailable or via Lightsail proxy) |
| Recent human OIDC session on same device (`<= 4h`, current revocation epoch) | `+10` | `_fleet-hub` session claims |
| Clean target Mac posture (`fleet sync` healthy, `node-policy.json` intact) | `+10` | Latest node heartbeat / health report |

#### Hard Penalties & Ceilings (Cannot Be Outscored)

| Condition | Effect |
|---|---|
| Missing human OIDC/Passkey identity (machine lane) | Score forced to `0` → **denied** |
| Target device is `lighthouse` | Hard cap: **15–30m max TTL**, **10m idle**, fresh Passkey (`prompt=login` / `auth_time <= 2m`) |
| Confirmed roaming underlay (arriving via Lightsail proxy `10.99.0.1` or non-LAN public IP) | `-10` *(avoids double-penalizing the lost `+15` LAN bonus)* |
| Recent failed auth (`>= 3` in 15m), device revoked in last 24h, or outdated `fleet`/`nebula` binary | `-50` |
| Target local `/etc/fleet/node-policy.json` ceiling | Always wins (`min(hub_ttl, node_policy_ttl)`) |

*Arithmetic check (all positive signals present):* Home `mobile-admin` = **`100`**, Home `workstation` = **`95`** (Trusted Workday `85–100`); Roaming `mobile-admin` = **`75`**, Roaming `workstation` = **`70`** (Standard / Roaming `60–84`); any `-50` penalty or `lighthouse` target → Break-Glass (`< 60`).

### 6.2 Adaptive Lease Tiers & Idle Tracking

| Score | Tier | Hard Max TTL | Idle Auto-Lock | Active-Session & Resume Behavior |
|---|---|---|---|---|
| **85–100** | **Trusted Workday** | **8–12 hours** | **30–60 min idle** | Active client input slides the idle deadline up to the hard max TTL. After idle lock, 1-tap Touch ID / Face ID re-opens a lease while OIDC session is valid and score stays `>= 85`. |
| **60–84** | **Standard / Roaming** | **1–2 hours** | **15–30 min idle** | Requires fresh Passkey check (`auth_time <= 15m`). |
| **< 60** or **Lighthouse** | **Break-Glass** | **15 minutes** | **5–10 min idle** | Requires fresh Passkey (`prompt=login`, `auth_time <= 2m`) + explicit confirmation dialog. |

- **Idle enforcement design:** Based on Phase 0 wire-protocol capture (`rex` negotiates `permessage-deflate` and sent no C→S pings during 6s idle):
  - `fleet serve` (`_fleet-hub`) parses WebSocket frame headers (keeping parsing out of `root` `fleet edge`), ignoring RFC 6455 Ping/Pong control frames and any Rex keepalive messages discovered in > 30s capture, to advance the idle timer only on real user input. Strip `Sec-WebSocket-Extensions` during upgrade if inspecting JSON text frames, or track uncompressed frame headers only.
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
- Add `curl` and `ca-certificates` explicitly to `apt-get install` (`infra/lightsail-proxy.yaml:125`) before signaling the presigned S3 URL.
- Add an `AWS::CloudFormation::WaitConditionHandle` + `AWS::CloudFormation::WaitCondition` to `infra/lightsail-proxy.yaml`, and rotate the `WaitConditionHandle` / `WaitCondition` logical IDs (tied to a per-deploy instance nonce/timestamp in `fleet proxy deploy` / `fleet proxy redeploy`, `internal/cli/proxy.go:166-195`). Static wait handles do not re-signal on in-place stack updates, which would leave `ServerPublicKey` stale during `fleet proxy redeploy`.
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

## 9. Phased Implementation Plan & Zero-Lockout Migration

### Phase 0: Rex & Pocket ID Compatibility Spike (CLI Complete; Mobile/Desktop Pending)
- ✅ Local CLI & Pocket ID discovery spike completed (results in Section 5.4).
- ⏳ Remaining interactive checks: Rex Mobile app (iOS/Android), Rex Desktop app (`/Applications/Rex.app`), > 30s idle keepalive capture, and live Pocket ID `amr` array values on a Passkey tap.

### Phase 1: Lighthouse Isolation & Nebula Hardening
- Add `_fleet-hub` and `_fleet-plugins` user setup, `/var/lib/fleet-hub/` + `/var/run/fleet-hub/` layout, thin `root` `fleet edge` auth delegation over `edge.token`, zero bare `isLocal` trust (`X-Fleet-Edge-Token` or `hub.sock` `0660`), and `10.213.0.1` + `127.0.0.1` binding with continuous `utun` rebind watching.
- Update Nebula templates (invert `OutboundRulesYAML` to default-deny, remove `5900`, disable `am_relay`/`use_relays`, enable `drop_local_broadcast`/`drop_multicast`, add `inactivity_timeout: 15m` including `mobile.go`, restrict lighthouse outbound to ICMP).
- Decouple machine-role Nebula groups (`workstation`, `mobile-admin`, `mobile-watch`) from human-lane Hub RBAC, add `mobile-watch` assistant route allowlist, and default `RequireCLIAdminSession: true`.
- Add `FLEET JOIN RESPONSE` envelope signing + pre-sync DNS bootstrap (`/etc/resolver/<domain>` or SNI dial to `10.213.0.1:443`) before retiring port `7443`.
- Add 90-day Mac cert TTLs (180–365d configurable default for mobile until KMP auto-renewal), deadlock-free `RenewCert` (without immediate blocklisting), `host.crt`/`ca.crt` rollback in `internal/cli/sync_rollback.go`, expiry alerts, and fix `fleet recover` pubkey extraction from `host.crt`.

### Phase 2: Passkey-Gated Rex Proxy, Trust Score & `gcloud` Auth Bridge
- Synthesize `rex-<dev>.<domain> -> 10.213.0.1` in `Fleet.DNSRecords()` and reserve the `rex-` prefix for devices and plugins.
- Implement Hub `RexLease` store, Ed25519 `RexLeaseTicket` signing, OIDC `amr`/`auth_time` + `prompt=login` support (optional `acr`), deterministic 0–100 trust scorer (fixed roaming math), idle tracker inside `fleet serve` (handling `permessage-deflate`), and audit events.
- Add `https://rex-<mac>.<domain>` passthrough in thin `fleet edge` (fast-rejecting `Origin`/`Sec-Fetch-*`) and `/v1/node/rex-tunnel` (`yamux` → `server.sock`) + lease verification + CSWSH enforcement inside `fleet serve` (`_fleet-hub`), plus `/etc/fleet/node-policy.json` enforcement in `fleet node`.
- Add `fleet rex connect <mac>` (PID-verified socket under `~/.local/state/fleet-rex/<rand>/`) and Fleet Console **Unlock / Lock Rex** UI.
- Implement proactive `gcloud` expiry detection (`access_tokens.db`) and Passkey-gated `cli_auth_preset` flow over local Rex.

### Phase 3: Supply-Chain, Plugin, Browser & AWS Perimeter Hardening
- Implement `plugin-trust.json` signature/digest verification and disable unsigned plugin auto-updates.
- Switch plugin defaults to `cookie_scope: host` (with single-callback OIDC handoff) and `exposure: admin_only`; tighten `sameOriginOrAllowedAncestor`.
- Add Chrome `URLBlocklist` / loopback proxy blocking for `*.<mesh-domain>`, `10.213.0.0/16`, and lighthouse admin/IdP loopback ports in `internal/node/browser.go`.
- Update `infra/lightsail-proxy.yaml` (on-box WireGuard keygen, `curl`/`ca-certificates`, rotated `WaitCondition` logical IDs for `redeploy`) and `infra/inbox.yaml` (Lambda edge HMAC/token verification via SSM + `inbox-sync-secrets`).

### Phase 4: Zero-Lockout Rolling Cutover (Remote-Safe for Unattended Macs like `mbpppf2`)

> **Do NOT use clean-slate CA re-init** when an unattended remote Mac (`mbpppf2`, `10.213.0.6`) has no physical access. Preserving the existing CA and migrating in stages keeps `mbpppf2` reachable with automatic rollback at every step.

#### Pre-Cutover Safety Gates
1. Ship `host.crt` and `ca.crt` rollback protection in `internal/cli/sync_rollback.go` **before** changing any certificates, groups, or firewall rules.
2. Verify `mbpppf2` preconditions remotely: `/etc/fleet/node.json` points to `https://<domain>` (not `:7443`), `rex server install` is active and persistent, and `/etc/fleet/node-policy.json` is installed.
3. **Pre-login / reboot caveat (unattended remote Macs):** `nebula` and `fleet sync` run as root LaunchDaemons (available at boot after disk unlock), whereas `fleet node` and `rex server` run as User LaunchAgents (only start after GUI login). If `mbpppf2` reboots to the macOS login window after `sshd` is disabled, Rex will be unreachable until GUI login. Before disabling `sshd` on `mbpppf2`, either confirm auto-login / authenticated-reboot handling or defer SSH teardown (or add a root-triggered break-glass recovery path) on unattended remote Macs.

#### Staged Rollout
- **Stage 4A — Lighthouse In-Place User Migration (`mini`):** Create `_fleet-hub` and `_fleet-plugins`. Migrate (copy and `chown`, do **not** wipe) existing `ca.key`, `ca.crt`, `fleet.db`, `memory.db`, `agents.db`, `events.db`, `identity.key`, `auth.json`, `proxy.json`, and Pocket ID state into `/var/lib/fleet-hub/` and `/var/lib/fleet-plugins/`. Keep legacy `admin`/`managed` group aliases active during transition. Confirm all Macs including `mbpppf2` stay online.
- **Stage 4B — Signed OTA Binary Rollout:** Release a signed binary containing cert rollback, `RenewCert`, Rex tunnel, and legacy group aliases. Confirm `laptop`, `mbp`, and `mbpppf2` all auto-upgrade via `fleet sync`.
- **Stage 4C — Local Canary Cutover (`laptop` → `mbp`):** Rotate `laptop` and `mbp` to `workstation` + 90-day certs via deadlock-free `RenewCert` (old cert is not blocklisted). Verify default-deny Nebula rules, Passkey-gated `fleet rex connect`, mobile Rex unlock, and `gcloud` preset on both local Macs.
- **Stage 4D — Remote `mbpppf2` Cutover (With SSH Still Open):** Keep TCP `22` temporarily allowed while running `RenewCert` (`admin` → `workstation`, 90-day TTL) on `mbpppf2`. Confirm `fleet sync` applies the new `host.crt` cleanly (guarded by rollback), then verify `fleet rex connect mbpppf2`, mobile Rex unlock, `fleet agents`, and `gcloud` preset.
- **Stage 4E — Mobile Devices (`phone`, `ipadpro`, `mobile-pixel-10`, `oppo-pad-mini`, `pw3-charm`):** Re-issue `mobile-admin` and `mobile-watch` configs, then remove legacy `admin`/`managed` aliases.
- **Stage 4F — SSH & VNC Teardown (Local First, Remote Last):** Remove TCP `5900` and disable Screen Sharing everywhere. Remove `ssh-user-ca` / `TrustedUserCAKeys` and disable `sshd` on local Macs (`mini`, `laptop`, `mbp`) first. Only disable `sshd` / TCP `22` on `mbpppf2` after verifying Rex survives a `fleet node` restart and resolving the pre-login reboot caveat above.
- **Stage 4G — Optional Dual-CA Rotation (Only if Replacing the Existing Nebula CA):** Require multi-CA bundle support in `internal/pki/pki.go`, then execute: (1) add `new-ca.crt` to the trusted CA bundle and sync to every Mac including `mbpppf2`; (2) confirm every active Mac reports the updated bundle; (3) re-sign certs with `new-ca` via `RenewCert` + rollback guard; (4) remove `old-ca.crt` only after every active Mac reports a `new-ca` cert fingerprint.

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
8. **Lightsail, Inbox, Chrome, and Trust-Score realities:** Added CloudFormation `WaitCondition` for on-box WireGuard pubkey return, SSM secret sync + non-HMAC source support for Lambda inbox verification, Chrome `URLBlocklist`/proxy instead of no-op IP `--host-resolver-rules`, and Hub-observable trust signals accounting for Lightsail `wg0` NAT masquerading and Pocket ID `amr`/`prompt=login`.
9. **Trust-score roaming math bug:** Fixed double-counted roaming penalty (`-35` on top of losing `+15` home-LAN bonus) that made the `60–84` Standard/Roaming tier unreachable; adjusted `workstation` to `+15` and roaming penalty to `-10` (home `mobile-admin`=`100`, home `workstation`=`95`, roaming `mobile-admin`=`75`, roaming `workstation`=`70`).
10. **Loopback `isLocal` bypass vs. lighthouse `<owner>` lockout:** Retired bare `isLocal` trust (`internal/server/server.go:170-172`, `internal/server/auth.go:96`) and `admin.token` gating on `caller.Kind == "lighthouse"` (`internal/server/server.go:251`), requiring `X-Fleet-Edge-Token` (or `hub.sock` `0660`) on every loopback call.
11. **Thin root edge boundary:** Moved `/v1/node/rex-tunnel` `yamux` multiplexing, lease verification, and WS frame idle parsing out of `root` `fleet edge` into `_fleet-hub` `fleet serve`.
12. **Join envelope signing & DNS bootstrap:** Documented that `FLEET JOIN RESPONSE` is currently unsigned JSON (requires envelope signature) and solved `/etc/resolver/<domain>` DNS-rebinding bootstrap before retiring port `7443`.
13. **Lightsail `redeploy` & `WaitCondition`:** Added `WaitCondition` logical ID rotation on instance replacement (so `fleet proxy redeploy` refreshes `ServerPublicKey`) and explicit `curl`/`ca-certificates` installation.
14. **Phase 0 empirical spike & zero-lockout `mbpppf2` migration:** Recorded live `rex 0.1.0-preview.23` (`permessage-deflate`, rejected URL userinfo, clean `403`, absent `Origin`/`Sec-Fetch-*`, working TLS 1.3 and Unix double-hop) and Pocket ID discovery (`amr`/`auth_time`/`prompt=login`, no `acr`), and replaced clean-slate CA re-init with a rolling zero-lockout migration guarded by `host.crt`/`ca.crt` rollback and explicit pre-login reboot handling for `mbpppf2`.
