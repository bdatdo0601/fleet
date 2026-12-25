[← Back to README](../README.md)

# Command Reference

## Commands

| Where | Command | What it does |
|---|---|---|
| Lighthouse, once | `fleet init --host H [--name NAME] [--ingress direct\|lightsail] [--route53-zone Z] [--lan-ip IP]` | Creates the CA, the registry and the lighthouse's cert, and starts nebula, the API, sync and (optionally) DNS updates or Lightsail UDP proxy |
| Lighthouse / Admin | `fleet setup [status\|core\|assistant\|plugin] [options]` | Guided, idempotent 3-layer onboarding across Core (mesh + optional TLS, Auth, Observability), Assistant, and Plugins |
| Lighthouse | `fleet ddns setup\|status\|policy` | Keeps the public DNS name pointed at home (Route 53) |
| Lighthouse | `fleet proxy template\|deploy\|redeploy\|configure\|install\|uninstall\|status\|destroy` | Runs an outbound WireGuard tunnel to a DDoS-hardened AWS Lightsail (or custom VPS) UDP proxy with zero router port-forwarding |
| Lighthouse / Admin | `fleet tls setup\|status\|renew\|policy\|disable` | Issues Let's Encrypt cert (Route 53 DNS-01), runs mesh HTTPS (`:443`) + private split-DNS (`:53`) |
| New Mac | `fleet join NAME` | Prints a join request, waits for you to paste the approval, then installs everything |
| Admin device | `fleet approve [--group admin\|managed] [--replace]` | Turns a pasted join request into the response to paste back |
| Admin device | `fleet approve-mobile [NAME] [--generate-key \| --template \| --qr] [--out FILE]` | Issues a one-file Mobile Nebula YAML (`--generate-key`), keyless template (`--template`), or terminal QR codes (`--qr`) |
| Admin device | `fleet ls` | Lists devices: IP, group, last check-in, cert expiry, client runtime, status |
| Admin device | `fleet revoke NAME` | Cuts a device off everywhere within about 5 minutes |
| Admin device | `fleet set NAME --group G` | Moves a device to another group (re-signs its cert, also used to renew one) |
| Admin device | `fleet set-profile NAME --profile personal\|work` | Sets device trust profile (`personal` vs `work`) for MCP/skill exposure |
| Admin device | `fleet set-tags NAME --tags ...` | Sets device node tags for `tagged` MCP/skill routing |
| Any Mac | `fleet node [install\|start\|stop\|status\|logs]` | Runs the per-Mac `fleet node` daemon (persistent WS control plane, provider drivers, and ACP-shaped telemetry collector) |
| Any Mac | `fleet browser [status\|ensure\|stop\|restart\|open\|setup]` | Manages the shared prompt-free agent Chrome supervised by `fleet node` |
| Any Mac | `fleet agents [providers\|ls\|inspect\|events\|artifacts\|note\|follow-up\|handoff\|ask\|spawn\|close\|watch\|...]` | Lists, inspects, follows up on, spawns, or watches AI agent sessions (`claude`, `codex`, `antigravity`) across the fleet |
| Any Mac | `fleet usage [--cached\|--local] [--json] [--harness H]` | Shows quota windows and usage status across `claude`, `codex`, and `antigravity` |
| Any Mac | `fleet session <setup\|claude\|agy\|codex> ...` | Manages persistent Rex/tmux/app agent sessions (`start`, `start-attach`, `start-task`, `resume`, `attach`, `list`, `kill`, `kill-all`, `upgrade`) |
| Any Mac / Admin | `fleet events [ls\|tail\|emit\|inbox-deploy\|inbox-policy\|inbox-configure\|inbox-status]` | Queries, streams, or emits authoritative Fleet Event Bus events and manages the SQS webhook inbox |
| Lighthouse / Any Mac | `fleet assistant <user\|serve\|open\|setup\|doctor\|status\|ask\|approvals\|approve\|deny\|timers\|sandbox-reset\|node-install\|mcp-*>` | Provisions the isolated `fleet-assistant` OS user space, runs the assistant daemon, opens local auth URLs, and manages vault skills, HITL approvals, and MCP OAuth |
| Lighthouse / Admin | `fleet plugin <install\|setup\|update\|check\|config\|restart\|list\|doctor\|remove> ...` | Installs, configures, supervises, and updates Fleet plugins on the lighthouse (including built-in `pocket-id` and `slacker`) |
| Any Mac / Admin | `fleet memory ...` | Manages shared agent memory (`ls`, `search`, `set`, `import`, `promote`, `review`, `curator setup`) |
| Any Mac | `fleet mcp install\|uninstall\|status\|bridge` | Installs or inspects skills and lifecycle hooks for installed agent harnesses, or runs the `stdio` bridge to `fleet node` |
| Any Mac | `fleet status` | Shows the services, whether the lighthouse is reachable, and this device's IP |
| Any Mac | `fleet version` | Prints the compiled binary version, git commit, and platform |

## Web UI

`fleet serve` embeds and serves a mesh-only management console at `http://10.213.0.1:7443/` (also reachable at `http://127.0.0.1:7443/` on the lighthouse and from Mobile Nebula browsers on phones/tablets).

- **Same Nebula identity model:** Access is verified by mesh source IP (`fleet.Identify`) with anti-CSRF/anti-DNS-rebinding `Host` and `Origin` checks. Strangers and revoked devices receive `403`.
- **Role-scoped UI:** `admin` devices (`laptop`, `phone`, `tablet`, `lighthouse`) see the full console — **Chat** (`#chat`), **Inbox** (`#inbox`), **Events** (`#events`), **Overview** (`#overview`), **Skills** (`#skills`), **Plugins** (`#plugins`), **Agents** (`#agents`, including **Harness Usage & Quotas** and spawn/kill/follow-up controls), **Memory** (`#memory`), **Devices** (`#devices`), **Telemetry** (`#telemetry`), and **System** (`#system`). `managed` devices see **Overview**, **Plugins**, **Agents**, and **Memory**.
- **Single binary:** The Svelte 5 + TypeScript + Tailwind CSS v4 frontend (`web/`) builds to `internal/server/web/dist/` and is embedded directly via `go:embed` with zero external CDN or runtime Node dependencies, so `fleet sync` updates the UI automatically with `fleet serve`.

For HTTPS and PWA installation on macOS and iOS/iPadOS, see [HTTPS, Private Mesh DNS & PWA](setup.md#https-private-mesh-dns--pwa).
