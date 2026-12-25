# fleet

A self-hosted personal control plane and [Nebula](https://github.com/slackhq/nebula) mesh for running **Claude Code**, **Codex CLI**, and **Antigravity** across your Macs and phone. Manage sessions while away from your machines, let agents coordinate across providers, and hop straight back into the native harness whenever you sit down—with zero third-party servers.

## What Fleet gives you

- **Private Nebula mesh & flexible ingress:** Connect your Macs and phone over a self-hosted [Nebula](https://github.com/slackhq/nebula) mesh using direct UDP 443 port-forwarding (with optional Route 53 DDNS) or an AWS Lightsail WireGuard proxy.
- **Native sessions, zero wrapper lock-in:** Monitor, steer, and spawn Claude, Codex, and Antigravity sessions from your phone or embedded Web PWA, then attach back into the native CLI or desktop app at your desk.
- **Cross-session agent mesh:** Sessions discover, inspect, message, watch, and hand off work across providers and Macs via `fleet node` (`Codex` can talk to `Claude` or `Antigravity` natively).
- **Tool Plane, Event Stream & Shared Memory:** Preferences and repo conventions (`fleet memory`) sync across every Mac and harness with automatic `SessionStart` injection, backed by `events.db` and standalone Cedar-gated Skill Packs (`internal/toolplane`).
- **Core HTTPS, Passkey SSO & Observability:** Opt into Let's Encrypt mesh HTTPS/split-DNS (`--tls-domain`), Passkey OIDC (`--with-auth`), and VictoriaMetrics/VictoriaLogs (`--with-observability`) right inside Layer 1 setup.
- **Single binary & signed OTA:** Runs on an always-on home Mac or Linux host as a single Go binary (`CGO_ENABLED=0`) with optional dual Ed25519 + ML-DSA-87 signed OTA updates.

## Architecture

```
  laptop / office Mac / phone (Claude, Codex, Antigravity + `fleet node` + Mobile Nebula)
                                         │
                             UDP 443 / Nebula mesh
                       (or optional Lightsail WireGuard proxy)
                                         ▼
  home Mac / Linux lighthouse (10.213.0.1)
  ├── fleet serve :7443 / :443   Embedded Svelte 5 PWA, Tool Plane, and mesh control plane
  ├── ~/.fleet/                  fleet.db (PKI/devices), agents.db, events.db, memory.db
  ├── optional core modules      HTTPS/split-DNS (tls), Passkey SSO (pocket-id), Observability
  └── signed OTA mirror          Ed25519 + ML-DSA-87 verified releases (`fleet sync`)
```

## Quick Start (Layer 1 — Fleet Core)

**Requirements:** An always-on macOS or Linux lighthouse, plus either direct UDP 443 port-forwarding (with optional Route 53 DDNS) or an AWS Lightsail UDP proxy (`--ingress lightsail`). Homebrew and `gh` are only needed on macOS if you use `awscli` or host a private OTA release repo.

1. **Install `fleet`** on the lighthouse and target Macs (downloads the SHA-256-verified binary from public GitHub Releases with OTA disabled by default; see [Setup & Operations](docs/setup.md#2-install) for private signed OTA repos or building from source):
   ```bash
   curl -fsSL https://raw.githubusercontent.com/bdatdo0601/fleet/main/install.sh | sh
   ```
2. **Set up Fleet Core** on the lighthouse:
   ```bash
   fleet setup core --host lighthouse.example.com --ingress lightsail --aws-region us-east-1
   # Optional Core modules (run now or anytime later):
   # fleet setup core --tls-domain fleet.example.com --with-auth --with-observability
   ```
3. **Join your devices:**
   ```bash
   # Mac
   fleet join laptop                       # on new Mac -> copy join request
   fleet approve --group admin             # on lighthouse/admin -> paste request, copy response back

   # Phone (Mobile Nebula)
   fleet approve-mobile phone --generate-key # creates phone.nebula.yml -> AirDrop -> Add Site -> From file
   ```
   *(Prefer keeping the private key on your phone? Use `--template` and `--qr`; see [Phones and tablets](docs/setup.md#phones-and-tablets).)*
4. **Open the control plane** at `http://10.213.0.1:7443/` (or `https://fleet.example.com/` when TLS is enabled) and check `fleet setup status`. Core-only deployments land on `#overview` and keep unconfigured optional layers hidden.

See [Setup & Operations](docs/setup.md) for full prerequisites, OTA release signing, Lightsail proxy, Route 53 DDNS, and phone setup.

## Optional Layers (Layers 2 & 3)

Once Layer 1 Core is running, you can add optional layers separately. Full setup instructions and architecture live in [Assistant & Plugins](docs/assistant-and-plugins.md):

- **Layer 2 — Fleet Assistant:** OS-isolated `fleet-assistant` daemon for digest, triage, briefing, chat, actions, and Seatbelt Code Mode.
- **Layer 3 — Fleet Plugins:** Manifest v2 domain plugins (such as `slacker` and custom plugins) that attach to the Core Event Stream, Tool Plane, and Edge proxy.

## Documentation

| Guide | Covers |
|---|---|
| [Setup & Operations](docs/setup.md) | Layer 1 Core setup: prerequisites, signed OTA releases, Lightsail proxy, Route 53 DDNS, TLS/Auth/Observability, joining Macs & phones, and day-to-day ops |
| [Agents, Sessions & Memory](docs/agents-and-sessions.md) | `fleet node` MCP gateway, cross-provider session mesh, `fleet session`, shared browser, `fleet memory`, and `fleet style` |
| [Assistant & Plugins](docs/assistant-and-plugins.md) | Optional Layer 2 (Assistant) and Layer 3 (Plugins) setup, architecture, OS user-space isolation, Seatbelt Code Mode, Event Trust, and built-in `slacker` plugin |
| [Command Reference](docs/commands.md) | Full CLI command table and embedded Web UI overview |
| [Security & FAQ](docs/security-and-faq.md) | Security model, groups & firewall access matrix, operational hardening checklist, and FAQ |

## Design Docs

- [Always-On Assistant Design](docs/assistant-design.md) — OS user-space isolation (`fleet-assistant`), System 1/2 routing, Markdown vault skills, native macOS Seatbelt Code Mode, Permissions & Event Trust UI, and proactive ingestion
- [Fleet Tool Plane Design](docs/tool-plane-design.md) — standalone `internal/toolplane` inside `fleet serve`, Skill Packs across 4 runtimes, Cedar policy & Session Grants, optional Jev risk guard, 1Password + `fltsec_` Fetch Proxy, shared `internal/codemode`, and Manifest v2 plugins
- [Chat Sessions Drawer Design](docs/chat-sessions-drawer-design.md) — unified `Topics | Sessions` drawer in `#chat` and ACP-shaped session projection/control over `/v1/node/ws`
- [Durable Turns Design](docs/durable-turns-design.md) — crash-recoverable assistant runs (`assistant_runs` / `assistant_run_steps`), replay policies, and Code Mode approval continuity
- [Unified Event Filter Stream & Wakeup Queue Design](docs/event-filter-stream-design.md) — two-lane wakeup queue, 4-state digest ledger, trust-isolated batching, and inbox coalescing
- [Mobile KMP Companion & Self-Hosted E2E Push Design](docs/mobile-kmp-push-design.md) — Kotlin Multiplatform Android/iPadOS/Wear OS architecture, `nebulanet` iOS `XCFramework` + local proxy, and zero-port X25519-encrypted APNs/FCM push replacing Discord mirroring
- [Zero-Trust Nebula Layer & Passkey-Gated Rex Access Design](docs/nebula-hardening-design.md) — zero standing peer ports, lighthouse OS-user isolation, Passkey-gated Rex proxying with adaptive posture trust scoring, `gcloud` auth preset bridge, and supply-chain/perimeter hardening

## Development

```bash
make check                                              # web build/lint/test + Go lint/test/cross-compile
make tla                                                # run all *_current*.cfg TLA+ model checks
go vet ./...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./cmd/fleet
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build ./cmd/fleet
shellcheck install.sh bin/ssh-harden specs/tla/run.sh specs/tla/run-per-property.sh
```
