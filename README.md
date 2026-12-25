# fleet

A self-hosted personal control plane and [Nebula](https://github.com/slackhq/nebula) mesh for running **Claude Code**, **Codex CLI**, and **Antigravity** across your Macs and phone. Manage sessions while away from your machines, let agents coordinate across providers, and hop straight back into the native harness whenever you sit down—with zero third-party servers.

## What Fleet gives you

- **Native sessions, zero wrapper lock-in:** Monitor, steer, and spawn Claude, Codex, and Antigravity sessions from your phone, embedded Web PWA, or Slack, then attach back into the native CLI or desktop app at your desk.
- **Cross-session agent mesh:** Sessions discover, inspect, message, watch, and hand off work across providers and Macs via `fleet node` (`Codex` can talk to `Claude` or `Antigravity` natively).
- **Always-on chief-of-staff assistant:** An OS-isolated macOS user (`fleet-assistant`) runs continuously with macOS Seatbelt Code Mode sandboxing, Markdown vault skills, durable turns, and human approval gates.
- **Shared context & memory:** Preferences and repo conventions (`fleet memory`) sync across every Mac and harness with automatic `SessionStart` injection and optional async curation.
- **Self-hosted plugins on a private mesh:** Extensible plugins (`slacker`, `pocket-id`, and custom plugins) run on an always-on home Mac as a single Go binary (`CGO_ENABLED=0`) with dual Ed25519 + ML-DSA-87 signed OTA updates.

## Architecture

```
  laptop / office Mac / phone (Claude, Codex, Antigravity + `fleet node` + Mobile Nebula)
                                         │
                             UDP 443 / Nebula mesh
                       (or optional Lightsail WireGuard proxy)
                                         ▼
  home Mac lighthouse (10.213.0.1)
  ├── fleet serve :7443 / :443   Embedded Svelte 5 PWA + mesh control plane
  ├── ~/.fleet/                  fleet.db (PKI/devices), agents.db, memory.db
  ├── fleet-assistant            OS-isolated chief-of-staff + Seatbelt Code Mode
  ├── plugins                    Built-in slacker, pocket-id, and custom plugins
  └── signed OTA mirror          Ed25519 + ML-DSA-87 verified releases (`fleet sync`)
```

## Quick Start

Fleet onboarding is modular across three independent layers:

1. **Layer 1 — Fleet Core:** Nebula mesh, ingress (`direct` or `lightsail`), `fleet serve`, `fleet node`, Event Stream, Tool Plane, and Memory — plus opt-in HTTPS/split-DNS, Passkey SSO (`pocket-id` + `auth`), and Observability (`VictoriaMetrics`/`VictoriaLogs`).
2. **Layer 2 — Fleet Assistant (optional):** OS-isolated `fleet-assistant` daemon for Chat, Digest, Briefing, Triage, and Actions.
3. **Layer 3 — Fleet Plugins (optional):** Manifest v2 domain plugins (such as `slacker` or your own custom plugins).

**Requirements:** An always-on macOS or Linux lighthouse, plus either direct UDP 443 port-forwarding (with optional Route 53 DDNS) or an AWS Lightsail UDP proxy (`--ingress lightsail`). Homebrew and `gh` are only needed on macOS if you use `awscli` or host a private OTA release repo.

1. **Install `fleet`** on the lighthouse and target Macs (downloads the SHA-256-verified binary from public GitHub Releases with OTA disabled by default; see [Setup & Operations](docs/setup.md#2-install) for private signed OTA repos or building from source):
   ```bash
   curl -fsSL https://raw.githubusercontent.com/bdatdo0601/fleet/main/install.sh | sh
   ```
2. **Layer 1 — Set up Fleet Core** on the lighthouse:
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
4. **Layer 2 & Layer 3 (optional):**
   ```bash
   fleet setup assistant                  # Layer 2: isolated assistant user, vault, LLM provider, doctor
   fleet setup plugin slacker             # Layer 3: install, configure secrets, and doctor a plugin
   fleet setup status                     # inspect readiness across all 3 layers
   ```
5. **Open the control plane** at `http://10.213.0.1:7443/` (or `https://fleet.example.com/` when TLS is enabled). Core-only deployments land on `#overview` and hide unconfigured assistant views until Layer 2 is active.

See [Setup & Operations](docs/setup.md) for full prerequisites, OTA release signing, Lightsail proxy, Route 53 DDNS, and phone setup.

## Documentation

| Guide | Covers |
|---|---|
| [Setup & Operations](docs/setup.md) | Prerequisites, signed OTA releases, Lightsail proxy, Route 53 DDNS, joining Macs & phones, HTTPS/PWA, and day-to-day ops |
| [Agents, Sessions & Memory](docs/agents-and-sessions.md) | `fleet node` MCP gateway, cross-provider session mesh, `fleet session`, shared browser, `fleet memory`, and `fleet style` |
| [Assistant & Plugins](docs/assistant-and-plugins.md) | Always-on `fleet-assistant` OS user space, Seatbelt Code Mode, Event Trust, and built-in plugins (`slacker`, `pocket-id`) |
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
