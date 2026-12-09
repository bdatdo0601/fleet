# fleet

A self-hosted [Nebula](https://github.com/slackhq/nebula) network for your Macs and phones, run from
an always-on Mac at home. You register each device once by pasting two short blocks of text. After that,
every device keeps the same mesh IP on any network, and your admin devices can SSH or screen-share
into it from anywhere. No third-party servers are involved.

```
                         internet: only UDP 443 is forwarded, to the lighthouse
                                         │
 laptop   (admin)   ─┐                   ▼
 office   (managed) ─┼── Nebula ──► home Mac (lighthouse) 10.213.0.1   relay + CA
 phone    (admin)   ─┘   tunnels   ├─ ~/.fleet/fleet.db  registry (SQLite): devices, IPs, certs, revocations
                                   ├─ /usr/local/libexec/fleet/release/  signed release mirror (root-owned)
                                   └─ fleet serve :7443  API reachable only from inside the mesh
 GitHub CI:  every push to main builds darwin/arm64 + darwin/amd64 and signs manifest.json (ed25519 + mldsa87)
 lighthouse: `fleet sync` downloads the latest signed release, verifies it, checks `fleet serve` health,
             and mirrors it to the other Macs
 every Mac:  `fleet sync` (launchd, every 5 min) pulls its config, cert, revocations, and the signed `fleet`
             release over Nebula, verifies the signature itself, and restarts nebula only if something changed
```

- **No IPs to choose and no device files.** The registry assigns the next free IP in `10.213.0.0/16`,
  signs the certificate, and keeps the revocation list.
- **Private keys never leave their device.** Join requests and responses contain only public keys,
  certificates and config. That makes it safe to pass them by clipboard, AirDrop or Messages.
- **Admin from anywhere.** Admin devices approve, revoke and list devices through the mesh. Signing
  needs the CA passphrase, which you type each time; it is never stored.
- **Central policy.** Firewall rules and revocations live on the lighthouse, and every Mac picks up
  changes within about 5 minutes.
- **Single Go binary.** Compiled with `CGO_ENABLED=0` (pure-Go SQLite, embedded templates). `fleet` installs a pinned,
  SHA-256-verified upstream `nebula` / `nebula-cert` into `/usr/local/libexec/fleet/`. No Mac builds code; every Mac
  installs only CI-signed releases.

## Contents

[Commands](#commands) · [Setup](#setup) · [Adding devices](#adding-devices) ·
[Groups and access](#groups-and-access) · [Day to day](#day-to-day) · [Security model](#security-model) ·
[FAQ](#faq) · [Development](#development)

## Commands

| Where | Command | What it does |
|---|---|---|
| Lighthouse, once | `fleet init --host H [--name NAME] [--ingress direct\|lightsail] [--route53-zone Z] [--lan-ip IP]` | Creates the CA, the registry and the lighthouse's cert, and starts nebula, the API, sync and (optionally) DNS updates or Lightsail UDP proxy |
| Lighthouse | `fleet ddns setup\|status\|policy` | Keeps the public DNS name pointed at home (Route 53) |
| Lighthouse | `fleet proxy template\|deploy\|redeploy\|configure\|install\|uninstall\|status\|destroy` | Runs an outbound WireGuard tunnel to a DDoS-hardened AWS Lightsail (or custom VPS) UDP proxy with zero router port-forwarding |
| Lighthouse / Admin | `fleet tls setup\|status\|renew\|policy\|disable` | Issues Let's Encrypt cert (Route 53 DNS-01), runs mesh HTTPS (`:443`) + private split-DNS (`:53`) |
| New Mac | `fleet join NAME` | Prints a join request, waits for you to paste the approval, then installs everything |
| Admin device | `fleet approve [--group admin\|managed] [--replace]` | Turns a pasted join request into the response to paste back |
| Admin device | `fleet approve-mobile NAME` | Signs a public key from the Mobile Nebula app |
| Admin device | `fleet ls` | Lists devices: IP, group, last check-in, cert expiry, client runtime, status |
| Admin device | `fleet revoke NAME` | Cuts a device off everywhere within about 5 minutes |
| Admin device | `fleet set NAME --group G` | Moves a device to another group (re-signs its cert, also used to renew one) |
| Any Mac | `fleet node [install\|start\|stop\|status\|logs]` | Runs the per-Mac `fleet node` daemon (persistent WS control plane, provider drivers, and ACP-shaped telemetry collector) |
| Any Mac | `fleet agents [providers\|ls\|inspect\|events\|artifacts\|note\|follow-up\|handoff\|ask\|spawn\|close\|watch\|...]` | Lists, inspects, follows up on, spawns, or watches AI agent sessions (`claude`, `codex`, `antigravity`) across the fleet |
| Any Mac | `fleet usage [--cached\|--local] [--json] [--harness H]` | Shows quota windows and usage status across `claude`, `codex`, and `antigravity` |
| Any Mac | `fleet session <setup\|claude\|agy\|codex> ...` | Manages persistent Rex/tmux/app agent sessions (`start`, `start-attach`, `start-task`, `resume`, `attach`, `list`, `kill`, `kill-all`, `upgrade`) |
| Any Mac / Admin | `fleet events [ls\|tail\|emit\|inbox-deploy\|inbox-policy\|inbox-configure\|inbox-status]` | Queries, streams, or emits authoritative Fleet Event Bus events and manages the SQS webhook inbox |
| Lighthouse / Any Mac | `fleet assistant <user\|serve\|open\|setup\|doctor\|status\|ask\|approvals\|approve\|deny\|timers\|sandbox-reset\|node-install\|mcp-*>` | Provisions the isolated `fleet-assistant` OS user space, runs the assistant daemon, opens local auth URLs, and manages Obsidian skills, HITL approvals, and MCP OAuth |
| Lighthouse / Any Mac | `fleet slacker <manifest\|setup\|listen\|worker\|...>` | Lighthouse-hosted Slack Socket Mode reaction dispatcher and per-Mac pull workers |
| Any Mac / Admin | `fleet memory ...` | Manages shared agent memory (`ls`, `search`, `set`, `import`, `promote`, `review`, `curator setup`) |
| Any Mac | `fleet mcp status\|install\|uninstall\|serve` | Checks or manages MCP + lifecycle hook configs for installed agent harnesses, or runs the `stdio` MCP server |
| Any Mac | `fleet status` | Shows the services, whether the lighthouse is reachable, and this device's IP |
| Any Mac | `fleet version` | Prints the compiled binary version, git commit, and platform |

**Design docs:**
- [Always-On Assistant Design](docs/assistant-design.md) — OS user-space isolation (`fleet-assistant`), System 1/2 routing, Obsidian vault skills, native macOS Seatbelt Code Mode, Permissions & Event Trust UI, and proactive ingestion
- [Chat Sessions Drawer Design](docs/chat-sessions-drawer-design.md) — unified `Topics | Sessions` drawer in `#chat` and ACP-shaped session projection/control over `/v1/node/ws`
- [Durable Turns Design](docs/durable-turns-design.md) — crash-recoverable assistant runs (`assistant_runs` / `assistant_run_steps`), replay policies, and Code Mode approval continuity

## Setup

### 1. Prerequisites (lighthouse)

- **An always-on Mac** with Homebrew and the GitHub CLI (`brew install gh`).
  In Energy settings, turn on "Prevent automatic sleeping" and "Start up automatically after a power failure".
- **Ingress path (choose one):**
  - **Option A — Direct router port-forward (free):** Reserve the Mac's LAN IP and forward **UDP 443** to it. Check for CGNAT: the router's WAN IP must equal `curl ifconfig.me`. Your home IP appears in DNS and absorbs any direct traffic.
  - **Option B — AWS Lightsail UDP proxy (~\$5/mo, zero router port-forwarding, DDoS-hardened):** An embedded CloudFormation stack (`infra/lightsail-proxy.yaml`) provisions a `nano_3_0` Lightsail instance with AWS Shield Standard + `nftables` per-IP/global rate limits, and your Mac connects outbound over WireGuard (`fleet proxy`). Requires an AWS account and `aws` CLI credentials during deploy/destroy ([step 3b](#3b-aws-credentials-for-lightsail-proxy-option-b)). Works behind CGNAT and keeps your home IP off public DNS.
- **A DNS name** that points at your lighthouse entry, e.g. `lighthouse.example.com`. If your DNS is on Route 53, `fleet`
  can keep it updated itself ([step 3](#3-dns-updates-route-53-optional)) or point it automatically at your Lightsail proxy static IP.

### 2. Install

On the lighthouse (and on any new Mac before `fleet join`):
```bash
arch=$(uname -m | sed 's/x86_64/amd64/')
gh release download --repo bdatdo0601/fleet --pattern "fleet-darwin-$arch" --dir /tmp
sudo install -d -m 755 /usr/local/libexec/fleet
sudo install -m 755 "/tmp/fleet-darwin-$arch" /usr/local/libexec/fleet/fleet
rm "/tmp/fleet-darwin-$arch"
ln -s /usr/local/libexec/fleet/fleet /opt/homebrew/bin/fleet
```
`fleet init` / `fleet join` download the pinned Nebula release and install it root-owned. After that, `fleet sync`
on the lighthouse fetches the latest GitHub release, verifies both `manifest.json.sig` (Ed25519) and
`manifest.json.mldsa.sig` (ML-DSA-87) against the public keys compiled into the running binary, installs it,
checks `fleet serve` health (rolling back on failure), and mirrors the release to the other Macs
(`GET /v1/sync`, `GET /v1/binary`). Each Mac verifies both signatures again before it installs anything.
`sudo fleet sync --force-update` re-downloads and republishes the latest release.

#### Release signing (once per fork)

Dual signing with both **Ed25519** and **ML-DSA-87** is mandatory (`internal/release/sign.go`); `fleet sync` rejects any release unless both signatures verify against `internal/release/trust.json`.

1. Generate both signing keys:
   ```bash
   fleet release keygen --alg ed25519 --out ~/fleet-release.key
   fleet release keygen --alg mldsa87 --out ~/fleet-release-mldsa.key
   ```
   Each command prints its public key to stdout and writes the private key (`0600`) to `--out`.
2. Put the Ed25519 public key in `internal/release/trust.json` under `"keys"`, put the ML-DSA-87 public key under `"mldsa_keys"`, and set `"repo"` to your fork.
3. Upload both private keys as GitHub Actions secrets, back them up in your password manager, and delete the local key files:
   ```bash
   gh secret set FLEET_RELEASE_SIGNING_KEY < ~/fleet-release.key
   gh secret set FLEET_RELEASE_SIGNING_KEY_MLDSA < ~/fleet-release-mldsa.key
   rm -f ~/fleet-release.key ~/fleet-release-mldsa.key
   ```

CI signs every push to `main` with both keys (`.github/workflows/ci.yml`, job `release`). To rotate either algorithm, add the new public key next to the old one in `"keys"` or `"mldsa_keys"`, let one signed release roll out, then switch the GitHub secret and remove the old key.

### 3. DNS updates (Route 53, optional)

For **Option A (direct ingress)**, `fleet ddns` checks every 5 minutes whether your public IP still matches what the zone's own nameservers answer.
Only when it differs does it update the A record (TTL 60). After your home IP changes, devices reconnect within
about 6 minutes, and connections that are already open keep working.

1. **Find the hosted zone ID.** In the console: Route 53 → Hosted zones → your domain → *Hosted zone details*. Or with the CLI:
   `aws route53 list-hosted-zones-by-name --dns-name example.com --query 'HostedZones[0].Id' --output text`.
2. **Create an IAM user** `fleet-ddns`: no console access and no managed policies. Give it one **inline policy**, which
   `fleet ddns policy --zone-id Z… --name lighthouse.example.com` prints for you. The policy allows only an
   UPSERT of that single A record, so a stolen key can't touch the rest of the zone.
3. **Create an access key** for that user on its *Security credentials* tab (use case: "Application running outside AWS").
4. **Configure the lighthouse** with the key:
   ```bash
   brew install awscli
   aws configure --profile fleet-ddns     # paste the key; region us-east-1
   ```

### 3b. AWS credentials for Lightsail proxy (Option B)

If you use **Option B (Lightsail proxy)**, `fleet init --ingress lightsail`, `fleet proxy deploy`, and `fleet proxy destroy`
invoke your local `aws` CLI to manage the CloudFormation stack and optional Route 53 record.

1. **Install the AWS CLI** if not already installed:
   ```bash
   brew install awscli
   ```
2. **Ensure your AWS identity has permissions** to deploy and delete the stack:
   - **CloudFormation:** `cloudformation:CreateStack`, `UpdateStack`, `DeleteStack`, `DescribeStacks`, `DescribeStackEvents`, `CreateChangeSet`, `DescribeChangeSet`, `ExecuteChangeSet`, `GetTemplateSummary`
   - **Lightsail:** `lightsail:*` (provisions the `AWS::Lightsail::Instance` and `AWS::Lightsail::StaticIp`)
   - **Route 53 (optional):** `route53:ListHostedZonesByName` and `route53:ChangeResourceRecordSets` on your hosted zone so `fleet proxy deploy` can point your hostname `A` record at the proxy's static IP (omit by passing `--no-dns`)

   > **Important:** The narrow `fleet-ddns` profile from [step 3](#3-dns-updates-route-53-optional) only allows updating one Route 53 `A` record and cannot deploy or delete Lightsail CloudFormation stacks.
3. **Configure credentials on your Mac** using either AWS IAM Identity Center (SSO) or IAM access keys:
   ```bash
   # Option 1: AWS IAM Identity Center (SSO, short-lived credentials)
   aws configure sso --profile fleet-proxy
   aws sso login --profile fleet-proxy

   # Option 2: IAM user access keys (stored in ~/.aws/credentials; or omit --profile for default)
   aws configure --profile fleet-proxy
   # Alternatively export AWS_PROFILE=fleet-proxy (or AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_REGION)
   ```
   Verify that the `aws` CLI can authenticate:
   ```bash
   aws sts get-caller-identity --profile fleet-proxy
   ```
4. **Know which flag each command uses:**
   - `fleet init --ingress lightsail` uses your default AWS CLI profile (`default` / `AWS_PROFILE`) unless you pass `--aws-profile <name>`.
   - `fleet proxy deploy` and `fleet proxy destroy` accept `--profile <name>` (or use your default AWS CLI profile / environment variables).
5. **No runtime AWS credentials required:** Once deployed, the LaunchDaemon (`fleet proxy run`) needs **zero AWS credentials**—it keeps only WireGuard keys and the proxy endpoint in `~/.fleet/proxy.json` (`0600`). You can let an SSO session expire after `deploy`, or even deploy from another machine via `fleet proxy template` and import the endpoint/keys with `fleet proxy configure`.

### 4. Create the fleet

Option A (direct router port-forward + optional Route 53 DDNS):
```bash
fleet init --host lighthouse.example.com --ingress direct --route53-zone Z… --lan-ip 192.168.1.50
```

Option B (AWS Lightsail DDoS-protected UDP proxy, zero router port-forwarding):
```bash
fleet init --host lighthouse.example.com --ingress lightsail --aws-region us-east-1 [--aws-profile fleet-proxy] --lan-ip 192.168.1.50
```
*(Interactive `fleet init --host ...` prompts you to choose between `direct` and `lightsail` if `--ingress` is omitted. You can also switch an existing lighthouse anytime with `fleet proxy deploy --region us-east-1 [--profile fleet-proxy]`, replace the immutable Lightsail VM in place after template updates while keeping your static IP via `fleet proxy redeploy`, configure any WireGuard VPS such as Oracle Always Free or OVHcloud with `fleet proxy configure`, or remove the stack with `fleet proxy destroy --region us-east-1 [--profile fleet-proxy]`.)*
`init` first checks that `aws` is installed (and checks Route 53 access when `--route53-zone` is given for Option A), so nothing is created if prerequisites are missing. If Lightsail deployment fails later during `init`, fix your AWS credentials and run `fleet proxy deploy`.
Then it:
1. asks you to set a **CA passphrase**, typed twice. Store it in your password manager; you'll need it for every approval.
2. asks for sudo.
3. creates the CA and registry in `~/.fleet`.
4. installs and starts the services.
5. points DNS at your public IP.
6. prints the **CA id**.

Back up `~/.fleet`. To confirm it worked:
```bash
fleet status        # nebula, sync, serve and ddns/proxy loaded; lighthouse reachable as 10.213.0.1
fleet ddns status   # Option A: public IP == DNS answer
fleet proxy status  # Option B: Lightsail static IP, DNS check, and WireGuard tunnel status
fleet ls            # one device: lighthouse
```

## Adding devices

### Your first admin device (at home)

```bash
# laptop
fleet join laptop                    # prints a FLEET JOIN REQUEST block and waits
# lighthouse
fleet approve --group admin          # paste it; check the request id matches; type the passphrase
# laptop: paste the FLEET JOIN RESPONSE block. Check the CA id matches what init printed.
```
To move the blocks between the two Macs, use Universal Clipboard, AirDrop or Messages. From now on the laptop can
run `fleet approve`, `fleet ls` and the rest from any network. You don't need to log in to the lighthouse again.

### More Macs, from anywhere

On the new Mac, run `fleet join office` and send the request block to an admin device. There, run `fleet approve`,
adding `--group admin` only if this Mac should be able to manage others, and paste the response back.
The approval travels through the mesh to the lighthouse, and the new Mac joins right away.

### Phones and tablets

1. In **Mobile Nebula** (Defined Networking), add a site, have it generate a key, and copy the **public key**.
2. On an admin Mac, run `fleet approve-mobile phone` and paste the key. It prints a certificate, the CA and the lighthouse address.
3. Paste the certificate and CA into the app. Under **Hosts**, add `10.213.0.1`, marked as a **lighthouse**, with address `lighthouse.example.com:443`. Under **Relays**, also add `10.213.0.1` so Macs can initiate a fresh relay back if a mobile relay goes stale.
4. In an SSH client (Blink, Termius), create a key and authorize it on the Macs you want to reach.

### Making a Mac reachable

- **SSH:** turn on System Settings → General → Sharing → **Remote Login**, then run `~/fleet/bin/ssh-harden`.
  It allows key-only logins, accepted only from mesh addresses. Add your admin devices' public keys to
  `~/.ssh/authorized_keys`.
- **Screen sharing:** turn on **Screen Sharing**, limited to your user, and connect a VNC client to `<mesh IP>:5900`.
  Leave "VNC viewers may control screen with password" off.

## Groups and access

Each certificate carries one group. The CA signs it into the certificate, so a device can't claim a different one.

| From ↓ / To → | lighthouse | admin Mac | managed Mac | phone |
|---|---|---|---|---|
| **admin** (laptop, phone) | SSH, VNC, ping, API | SSH, VNC, ping | SSH, VNC, ping | ping¹ |
| **managed** | ping, API (sync only) | ping | ping | ping¹ |
| **lighthouse** | — | ping | ping | ping¹ |

¹ Phones use the Mobile Nebula app's own firewall settings.

- Through the API, **admin** devices (and the lighthouse itself) can approve, revoke, list and regroup devices.
  **managed** devices can only pull their own config.
- Every other port is dropped. Traffic relayed through the lighthouse is checked by the same rules at the destination.
- To change the rules, edit [`templates/`](templates/) and push. Every Mac applies the new rules on its next sync.
- To move a device to another group, run `fleet set NAME --group admin|managed`.

## Day to day

- `ssh you@10.213.0.2`, or connect a VNC client to `10.213.0.2:5900`. Run `fleet ls` to see every device's IP.
- **gcloud login from a phone:** add `source ~/fleet/shell/gauth.zsh` to the target Mac's `~/.zshrc`. Then, over SSH,
  run `gauth`: open the URL on the phone, sign in, and paste the code back. Running `gauth` again reattaches if the connection drops.
- **Lost a device:** run `fleet revoke NAME`, and remove its SSH key from `authorized_keys` wherever you added it.
- **Reinstalled a Mac:** run `fleet join NAME --force` on it, then `fleet approve --replace`. It keeps its IP.
- **Logs:** `/var/log/fleet-sync.log` (every Mac), `~/.fleet/serve.log` and `~/.fleet/ddns.log` (lighthouse),
  `/var/log/fleet-nebula.log`. `fleet sync` rotates system and owner logs in place at 10 MiB, keeping up to 3 gzipped backups.

## Web UI

`fleet serve` embeds and serves a mesh-only management console at `http://10.213.0.1:7443/` (also reachable at `http://127.0.0.1:7443/` on the lighthouse and from Mobile Nebula browsers on phones/tablets).

- **Same Nebula identity model:** Access is verified by mesh source IP (`fleet.Identify`) with anti-CSRF/anti-DNS-rebinding `Host` and `Origin` checks. Strangers and revoked devices receive `403`.
- **Role-scoped UI:** `admin` devices (`laptop`, `phone`, `tablet`, `lighthouse`) see the full console — **Overview**, **Devices & PKI** (approve Mac/mobile blocks, change groups/renew certs, revoke, inspect configs & blocklist), **Agents & Messages** (including live **Harness Usage & Quotas** across Claude, Codex, and Antigravity, plus spawn/kill/kill-by-type/kill-all agent controls), **Shared Memory & Curator**, **Slacker** (Slack reaction dispatcher config & job queue), and **Lighthouse System** (PKI, published binaries, Route 53 DDNS check/sync/IAM policy, and service logs). `managed` devices see **Overview**, **Agents & Messages**, and **Shared Memory**.
- **Single binary:** All HTML/CSS/JS assets are embedded directly via `go:embed` with zero external CDN or Node runtime dependencies, so `fleet sync` updates the UI automatically with `fleet serve`.

### HTTPS, Private Mesh DNS & PWA

To install the Web UI as a PWA on macOS and iOS/iPadOS, browsers require `https://` with a system-trusted certificate. `fleet tls` wires up **both** a Route 53 `A` record (`fleet.<yourdomain> -> 10.213.0.1`) and an embedded private split-DNS server inside Nebula (`10.213.0.1:53`), paired with an auto-renewing Let's Encrypt certificate via Route 53 DNS-01:

1. **Grant Route 53 IAM permissions** (for `_acme-challenge.<domain>` `TXT` + `<domain>` `A`, alongside your DDNS record if configured):
   ```bash
   fleet tls policy --zone-id Z… --domain fleet.example.com
   ```
2. **Run setup on the lighthouse** (as your normal user, not `sudo`):
   ```bash
   fleet tls setup --domain fleet.example.com
   ```
   This upserts `fleet.example.com -> 10.213.0.1` in Route 53, obtains a Let's Encrypt certificate via DNS-01 (no inbound ports opened), starts `fleet edge` (`io.github.bdatdo0601.fleet.edge`, root daemon serving HTTPS `:443` + mesh-only DNS `:53`), opens TCP `443` + UDP/TCP `53` in Nebula's lighthouse firewall, and configures `/etc/resolver/fleet.example.com`.
3. **Sync Macs:** `fleet sync` automatically manages `/etc/resolver/fleet.example.com -> 10.213.0.1` on every Mac, so `fleet.example.com` and `<device>.fleet.example.com` resolve over Nebula even on networks with DNS-rebinding protection.
4. **Install PWA on iPhone/iPad/Mac:** Connect Mobile Nebula (optionally configure DNS `10.213.0.1` / match domain `fleet.example.com` if on a DNS-rebinding network), open `https://fleet.example.com/` in Safari or Chrome, and choose **Add to Home Screen** / **Install Fleet**.
5. **Inspect or renew anytime:** `fleet tls status`, `fleet tls renew [--force]`, or `fleet tls disable`.

## Always-On Assistant OS User Space (`fleet assistant user`)

On the lighthouse, the always-on assistant runs in its own unprivileged macOS user space (`fleet-assistant`, state in `~fleet-assistant/.fleet-assistant/`) separate from the owner's `fleet serve` daemon:

- **Provision & onboard on the lighthouse:**
  ```sh
  fleet assistant user create --obsidian-vault ~/Documents/Vault   # creates fleet-assistant user, Python venv, LaunchDaemon, and vault ACL
  fleet assistant user status [--json]                             # inspect OS user, shared sockets, tokens, venv, and ACL grants
  fleet assistant user grant-path ~/Projects/notes --mode read_write
  fleet assistant user revoke-path ~/Projects/notes
  fleet assistant user update                                      # repair permissions, Python packages, and LaunchDaemons
  fleet assistant user remove --yes [--purge]                      # unload daemons, revoke POSIX ACLs, and delete OS user
  ```
- **Hardened local boundary & secrets:** `fleet serve` holds `~/.fleet/admin.token`, `op-service-account.token`, `assistant-approval.key`, and `assistant-rpc.token` (`0600`), resolves `op://` secrets strictly in memory over `fleet-rpc.sock` (`0660`), proxies assistant HTTP/SSE traffic over `assistant.sock` (`0660`), and gates loopback/`10.213.0.1` API calls behind `X-Fleet-Admin-Token` or the `fleet_admin_session` cookie (`fleet assistant open`).
- **Native Seatbelt Code Mode & Event Trust:** Trusted turns get full assistant-workspace r/w and outbound internet by default; untrusted event turns run in ephemeral temp dirs with outbound internet blocked unless `untrusted_allow_network` is toggled on. Manage event trust rules (`Scan & Suggest (jev)`), host POSIX ACLs, active domain grants, and untrusted network access in **Permissions & Trust** (`#chat` → `•••` → **Permissions & Trust**).

## Agent sessions & `fleet node` (MCP)

`fleet serve` brokers live session discovery, ACP v2-shaped filtered events, on-demand artifact/transcript reads, watches, and capability-checked control in `~/.fleet/agents.db` on the lighthouse across all active Macs (`admin` and `managed` alike).

- **`fleet node` per-Mac daemon:** Each Mac runs `fleet node` (`fleet node install`, per-user `gui/<uid>` LaunchAgent `io.github.bdatdo0601.fleet.node`) maintaining a persistent WebSocket control plane (`/v1/node/ws`) to the lighthouse, receiving local UDS lifecycle hooks (`fleet agent-hook`), reconciling live provider state (`claude`, `codex`, `antigravity` across `app`, `rex`, and `tmux` backends), and serving on-demand diff/artifact/transcript RPCs (`node.read_artifact`, `node.follow_up`, `node.respond_pending`, `node.spawn`, `node.close`).
- **Auto-configured everywhere:** `fleet init`, `fleet join`, and `fleet sync` register `fleet mcp bridge --harness <name>` as a thin stdio-to-UDS MCP forwarder alongside lifecycle hook handlers and canonical core skills (`~/.local/share/fleet/skills`) for whichever harnesses exist on each Mac (**Claude Code**, **Codex CLI**, and **Antigravity**). Run `fleet mcp status` or `fleet mcp install` to inspect or refresh manually. In Codex CLI, approve new hook entries once via `/hooks` when prompted.
- **Friendly session names & titles:** Sessions automatically pick up harness titles (Claude `customTitle`/`aiTitle`, Codex `thread_name`, Antigravity `conversation_summaries`) and derive short handles (`name`), or can be renamed anytime with `fleet agents rename`. Peer tools accept `name`, `device/name`, `title`, short ID, or `session_id`.
- **Permission, question & capability tracking:** Sessions report `working`, `waiting_permission`, `waiting_question`, `waiting_process`, `idle`, or `closed`, alongside `pending_action` metadata, last `TurnDigest`, and `effective_capabilities` (`follow_up_idle`, `queue_while_busy`, `steer_mid_turn`, `remote_approve`, `live_stream`, `turn_reply_capture`). Follow-ups validate against live provider capabilities upfront and return structured error JSON (`capability_unsupported`, `capability_unavailable`, `session_blocked`, `device_offline`, `session_closed`, `action_already_resolved`) when a path is unavailable.
- **Slim 7-tool gateway hosted on `fleet node` (`node.sock`):**
  - **Session coordination:** `fleet_peers`, `fleet_message` (follow-up, question reply, permission approval, session note/rename), `fleet_watch`, `fleet_spawn` (also supports `close`)
  - **On-demand skills & dynamic Fleet tools:** `fleet_skill` (reads synced skill instructions/scripts and attaches any declared `mcp_tools`), `fleet_tools_search`, `fleet_tool_call` (proxies tag-matched external MCP tools through `/v1/fleet/mcp/*`, gated by node tags via `fleet set-tags`)
  - **CLI & core skills:** Core capabilities (`fleet-agents`, `fleet-browser`, `fleet-memory`, `fleet-slack`) use progressive-disclosure skills backed by `fleet` CLI commands so session startup stays compact.
  - **Shared agent browser (`fleet browser`):** Run `fleet browser setup` to have `fleet node` supervise a single prompt-free Chrome instance on CDP `127.0.0.1:9222` (non-default `--user-data-dir`) shared by Claude Code, Codex CLI, Antigravity, and Playwright MCP (`fleet browser status|ensure|open|restart|stop`).
- **CLI inspection & control:** Run `fleet agents providers` to check node/backend capabilities, `fleet agents ls [--waiting] [--state ...]` to list sessions, `fleet agents inspect TARGET` / `fleet agents events TARGET` / `fleet agents artifacts TARGET` to inspect state and transcripts, `fleet agents follow-up TARGET "..."` or `fleet agents handoff "..."` to send follow-ups or hand off back to `assistant`, `fleet agents ask TARGET "..."` to wait on a `TurnDigest` reply, `fleet agents rename [TARGET] NAME` to rename a session, or `fleet agents watch TARGET [--wait]` to subscribe or block on lifecycle transitions.

## Shared agent memory

`fleet serve` stores a shared, cross-harness agent memory space in `~/.fleet/memory.db` (SQLite + FTS5 + revision history) on the lighthouse, scoped by `global`, `repo:<name>` (resolved from `git origin` so checkouts and worktrees share one scope), and `device:<name>`.

- **Automatic `SessionStart` injection:** Every new `claude`, `codex`, or `antigravity` session receives standing `always` preferences and a compact index of recent `searchable` notes at `SessionStart`, cached locally in `~/.fleet-cache/` for offline fallback.
- **Cross-harness MCP tools:** All three harnesses expose `fleet_memory_search`, `fleet_memory_get`, `fleet_memory_set`, and `fleet_memory_delete`.
- **One-way local backup:** `fleet memory import` (and automatic `fleet sync`) harvests local `~/.claude/projects/*/memory/*.md` (and `~/.codex/memories/*.md`) up to the lighthouse without overwriting `human`-edited or `locked` entries.
- **Async LLM curator (optional):** Configure an OpenRouter or OpenAI-compatible curator on the lighthouse from an admin Mac using 1Password (`fleet memory curator setup --provider openrouter --model openai/gpt-6-luna --op-ref "op://Vault/OpenRouter/credential"`). It runs automatically in the background to filter noise, merge duplicates, and auto-apply `global` promotions by default (opt out of any rule with `fleet memory rm`, or pass `--review-global` during setup to stage `global` promotions into `fleet memory review` / `approve` / `reject`).
- **Human CLI curation:** `fleet memory ls|search|get|set|edit|rm|promote|history|revert|context`.

## Shared communication style guide (`fleet style`)

The lighthouse stores a canonical communication style guide at `_agent/STYLE.md` in the Assistant vault (seeded with an engineering-adapted ASD-STE100 guide and included in the Assistant's system prompt).

- **View or update from any admin Mac or the Web Console:** Edit `_agent/STYLE.md` in Web UI `#skills` (`Agent` tab) or use `fleet style show|set|edit` (`GET /v1/style-guide` and admin `PUT /v1/style-guide`).
- **One-off machine rollout with conflict detection:**
  ```sh
  fleet style check               # inspect local targets and flag drift or existing style rules
  fleet style diff                # preview unified diffs before writing
  fleet style install             # inject into ~/.claude/CLAUDE.md, ~/.codex/AGENTS.md, and Antigravity plugin
  fleet style uninstall           # cleanly remove Fleet-managed blocks and plugin
  ```
- **Safe coexistence:** Claude and Codex use fenced `<!-- fleet:style-guide:start -->` ... `<!-- fleet:style-guide:end -->` blocks that preserve surrounding rules, while Antigravity installs a dedicated `fleet-style` global plugin (`~/.gemini/config/plugins/fleet-style/`). Conflicts prompt interactively (`[a]pply`, `[e]dit`, `[s]kip`, `[q]uit`) or require `--force` in non-interactive mode.

## Session management (`fleet session`)

`fleet session` replaces the chezmoi `claude-session` and `agy-session` shell scripts with native Go session management for **Claude Code** (`claude`), **Antigravity** (`agy` / `antigravity`), and **Codex CLI** (`codex`).

- **Prerequisite check & setup:**
  ```bash
  fleet session setup --check    # inspect tmux, rex, CLIs, tmux extended-keys, and hooks
  fleet session setup            # install missing tmux via brew and configure hooks
  ```
- **Interactive sessions (`agy` defaults to the Antigravity desktop app so sessions sync to desktop & phone, with `--rex` / `--tmux` optional; `claude` and `codex` default to Rex with a split terminal pane in the same directory, or `--tmux`):**
  ```bash
  fleet session agy start my-task ~/workspace/repo       # Antigravity app (syncs to desktop & phone)
  fleet session agy start --rex my-task ~/workspace/repo # Rex CLI session (optional)
  fleet session claude start my-task ~/workspace/repo
  fleet session codex start --tmux my-task ~/workspace/repo
  fleet session claude attach my-task
  fleet session claude list
  fleet session claude resume my-task ~/workspace/repo <SESSION_UUID>
  fleet session claude kill my-task
  fleet session claude kill-all
  fleet session claude upgrade   # stops sessions, upgrades CLI, resumes exact conversations in place
  ```
- **Task-seeded sessions (`start-task`):** Reads a multiline prompt from stdin and launches safely:
  - `claude`: `--permission-mode manual --remote-control <NAME>` (manual tool approvals)
  - `agy`: submits a native conversation to the Antigravity app by default (or `--sandbox --mode plan --remote-control --prompt-interactive <PROMPT>` with `--rex` / `--tmux`)
  - `codex`: `-s workspace-write -a on-request` (workspace-write sandbox, on-request approvals) and automatically starts `codex remote-control` (sharing `codex app-server daemon` with the mobile app; disable Remote Control in Codex Desktop Settings if Desktop holds the host's slot)

### Cutover from shell launchers (`claude-session` / `agy-session`)

`fleet session` preserves the exact tmux session prefixes (`claude-`, `agy-`), Rex labels, and pane metadata options (`@claude_session`, `@agy_session`, `@claude_exit_option`, `@agy_exit_option`, `@agy_managed`) used by the chezmoi scripts.

1. Upgrade `fleet` everywhere (`fleet sync` on the lighthouse and target Macs).
2. Run `fleet session setup` on each Mac to update `~/.gemini/config/hooks.json` (`agy-session` entry) to call `fleet session agy __hook`.
3. Replace `~/.customscripts/claude-session` and `~/.customscripts/agy-session` (or add shell aliases/shims):
   ```sh
   alias claude-session='fleet session claude'
   alias agy-session='fleet session agy'
   ```
   Once `fleet session` is verified, remove the old bash scripts from `~/.local/share/chezmoi/dot_customscripts/` and apply chezmoi.

## Slack reaction dispatcher (`fleet slacker`)

`fleet slacker` runs one supervised Socket Mode listener per configured Slack account on the lighthouse (`fleet slacker listen` via `io.github.bdatdo0601.fleet.slacker`) and pull-based workers on target Macs (`fleet slacker worker` via a per-user `Aqua` LaunchAgent `io.github.bdatdo0601.fleet.slacker-worker`) so launched sessions run as the logged-in user.

### Setup (where to run each step)

1. **Update `fleet` everywhere (lighthouse first, then each target Mac):**
   Run `fleet sync` on the **lighthouse**, then run `fleet sync` on **every other Mac** (`laptop`, `office`, etc.). This builds/installs the updated binary and refreshes each harness's MCP config with `fleet_slack_channels`, `fleet_slack_read`, and `fleet_slack_send`.
2. **Install session prerequisites (each Mac that runs sessions):**
   ```bash
   fleet session setup --check    # inspect tmux, rex, claude/agy/codex CLIs, and hooks
   fleet session setup            # installs missing tmux via Homebrew & updates hooks
   ```
3. **Create Slack app(s) and save tokens in 1Password (browser + 1Password):**
   Print the Slack App Manifest YAML from **any Mac**:
   ```bash
   fleet slacker manifest
   ```
   The manifest configures Socket Mode, a Bot User (`Fleet Assistant` with `app_mention`, `app_mentions:read`, and `chat:write`), `reaction_added`, and User OAuth scopes (`reactions:read`, `channels:history`, `groups:history`, `im:history`, `mpim:history`, `channels:read`, `groups:read`, `users:read`, `search:read`, `chat:write`). For each workspace/account you want to connect (e.g. `personal` and `work`):
   - Open `https://api.slack.com/apps` -> **Create New App** -> **From a manifest** -> pick the workspace -> paste the manifest -> create.
   - Under **Basic Information -> App-Level Tokens**, generate a token with `connections:write` (`xapp-...`).
   - Under **OAuth & Permissions**, install (or reinstall) the app to the workspace and copy both the **User OAuth Token** (`xoxp-...`) and the **Bot User OAuth Token** (`xoxb-...`) so outbound messages post as the bot and `@bot` mentions identify the bot user (`bot_user_id`).
   - Invite the bot into any channel where you want to `@`-mention it or send replies (`/invite @Fleet Assistant`).
   - Store `app_token`, `user_token`, and `bot_token` in a 1Password item (for example `Local/Fleet Slacker` or `Work/Fleet Slacker`).
4. **Configure accounts, channels, and emojis (any admin Mac, lighthouse, or Web UI `#slacker`):**
   ```bash
   # First / personal account
   fleet slacker setup --account personal --op-item "Local/Fleet Slacker" \
     --channel C0123456789=laptop:~/workspace/fleet \
     --emoji claude=claude --emoji agy=agy --emoji codex=codex

   # Optional additional account(s)
   fleet slacker setup --account work --op-item "Work/Fleet Slacker" \
     --bot-token-op-ref "op://Work/Fleet Slacker/bot_token" \
     --channel C9876543210=office:~/workspace/work-repo

   # Add/update mappings or inspect accounts anytime
   fleet slacker map channel --account work C9876543210 office ~/workspace/work-repo
   fleet slacker map emoji codex codex
   fleet slacker accounts
   ```
   Pass `--allow-unmapped-send` during `setup` (or toggle it in the Web UI at `http://10.213.0.1:7443/#slacker`) on any account where agents should be allowed to post to unmapped channels.
5. **Install & start background services (run as your logged-in user, without `sudo`):**
   - **On the lighthouse:** `fleet slacker install` installs and starts `io.github.bdatdo0601.fleet.slacker` for all enabled accounts. Use `fleet slacker install --role both` if the lighthouse itself is also a target device in a channel mapping.
   - **On each target Mac:** `fleet slacker install` installs and starts the per-user `Aqua` LaunchAgent `io.github.bdatdo0601.fleet.slacker-worker` so sessions launch as your logged-in macOS user.
6. **Verify (from any admin Mac):**
   ```bash
   fleet slacker status
   fleet slacker logs
   fleet slacker read --account personal --channel C0123456789 --limit 5
   ```
   React to a message in a mapped channel with `:claude:`, `:agy:`, or `:codex:`, then inspect `fleet slacker jobs` (or `#slacker` in the Web UI) and `fleet session <claude|agy|codex> list` on that Mac.

### Agent & CLI Slack reading and messaging

- **MCP tools (all Nebula devices):** `fleet_slack_channels` (lists configured accounts/mapped channels or Slack `users.conversations` when `include_all=true`), `fleet_slack_read` (reads channel history, a full thread via `thread_ts`, or `search.messages` queries during investigation), and `fleet_slack_send` (posts messages or thread replies using `bot_token` if configured, else `user_token`; restricted to mapped channels unless `allow_unmapped_send` is enabled on the account).
- **Owner `@bot` delegation to assistant:** When the account's `authorized_user_id` `@`-mentions the bot (`@Fleet Assistant ...`) in a channel, Slacker emits a trusted `slack.delegation` event (`slack_delegation`) that wakes the always-on Fleet assistant directly (honoring `events.channel_routes`, defaulting to `#fleet-ops`). Enable `--allow-unmapped-send` if you want the assistant to reply in unmapped channels via `fleet_slack_send`.
- **CLI / HTTP API:** `fleet slacker read [--account ID] [--channel ID] [--thread TS] [--query Q]` (`GET /v1/slacker/messages`), `GET /v1/slacker/channels`, and `fleet slacker send --channel ID [--account ID] [--thread TS] --text "..."` (`POST /v1/slacker/send`).

### Reliability & security

- Only `reaction_added` events from each account's configured `authorized_user_id` on mapped `(account, channel)` pairs and configured emojis are accepted.
- Jobs are persisted in `~/.fleet/slacker.db` (deduplicated by `event_id`, scoped by `account`) **before** acknowledging the Socket Mode envelope.
- Exact messages (including thread replies via `conversations.replies`) are fetched and passed via `fleet session <harness> start-task` in safe mode (`manual` / `--sandbox --mode plan` / `workspace-write`).
- Sleeping Macs pull their own jobs over Nebula when awake; deterministic session names (`slack-<channel>-<ts>` for `default`, `slack-<account>-<channel>-<ts>` for named accounts) and local worker receipts prevent duplicate launches across restarts.

### Cleanup

```bash
fleet slacker cleanup --uninstall --prune-jobs
```
Cleanup removes slacker services, local receipts/locks, and terminal DB job records while preserving all active tmux/Rex sessions and user repositories.

## Security model

- **Internet exposure:** only UDP 443 on the lighthouse. Nebula drops any packet that isn't from a
  certificate this CA signed, so port scans see nothing. SSH and the API are never port-forwarded.
- **API:** answers only loopback and mesh addresses. Nebula ties a mesh source IP to the sender's
  certificate, which is how the API knows who is calling. A LAN host can't spoof a mesh address,
  because the replies go into the tunnel and never reach it.
- **CA key:** lives only on the lighthouse, encrypted. The passphrase travels inside the tunnel for
  each approval and is used only in memory.
- **Paste channels:** both ends show a **request id** and a **CA id**. Compare them to detect a block
  that was swapped in transit. `fleet join` also refuses a response whose API is not the lighthouse mesh address.
- **Code updates run as root, and only signed code.** CI signs each release with dual Ed25519 and ML-DSA-87 keys (`FLEET_RELEASE_SIGNING_KEY` and `FLEET_RELEASE_SIGNING_KEY_MLDSA`) held only as GitHub Actions secrets. Every Mac (the lighthouse included) installs a `fleet` binary only when both `manifest.json.sig` and `manifest.json.mldsa.sig` verify against the `keys` and `mldsa_keys` compiled into the binary it already runs (`internal/release/trust.json`), and never installs an older release than it runs. The lighthouse is a mirror: a compromised lighthouse user cannot push code to other Macs. Anyone who can push to `main` still gets root on every Mac, so protect the repo with 2FA and branch protection.
- **Root never trusts user-writable paths.** Root `fleet` processes use `PATH=/usr/bin:/bin:/usr/sbin:/sbin`.
  Nebula runs from root-owned `/usr/local/libexec/fleet/nebula` with config in `/etc/fleet/nebula/`, not from the
  Homebrew prefix. Work in the owner's home directory (agent configs, skills, memory harvest, usage) runs in a
  separate `fleet sync-owner` process as the owner, never as root.

### Publishing & operational hardening checklist

Before making a fork or deployment public:
- **Scrub Git history or publish a clean snapshot:** Old commits can still retain hostnames, test IPs, or personal commit emails even after scrubbing `HEAD`.
- **Rotate your home WAN IP after moving off Option A:** Passive DNS archives cache historical `A` records; cycle your router WAN lease once Lightsail owns the hostname and disable any router-built-in DDNS.
- **Set an AWS Budgets alert:** Even though `nftables` caps sustained proxy bandwidth (`MaxMbitPerSec`), add a low monthly billing alert (e.g., \$10/mo) on your AWS account.
- **Harden GitHub access:** Require hardware MFA / passkeys, protect `main` with required status checks, and require approval for first-time contributor fork workflows because `main` releases install as `root` via `fleet sync`.
- **Keep webhook verification strict:** If using `fleet events inbox`, keep `allow_unsigned: false` on webhook sources and rotate `IngestToken` if a `/in/<token>/...` URL leaks.

## FAQ

**Do I have to re-register a device when it changes networks?**
No. A device's identity is its certificate, not its network. It keeps its mesh IP at home, at the office, on hotel
Wi-Fi or on a hotspot. After a switch, it reports its new address to the lighthouse within about a minute.

**Do certificates renew automatically?**
No. Signing needs the CA passphrase, and it is never stored.
- **Phone and tablet certs last 1 year.** Renew with `fleet set phone --group admin`, then paste the new cert into the app.
  The old cert is revoked immediately, so do both steps together.
- **Mac certs** last until the CA expires.
- **The CA lasts 5 years.** After that, re-run setup and re-join every device.

**Can devices in different groups reach each other?**
Admin devices can reach everything on SSH and VNC. Managed machines can only ping and sync. See [Groups and access](#groups-and-access).

**Does my traffic go through the lighthouse?**
Only when two devices can't connect directly, for example a phone on cellular reaching a laptop behind a strict NAT.
Even then it stays end-to-end encrypted, so the lighthouse can't read it. Relayed traffic is limited by your home upload speed.

**What if a network blocks UDP?**
Nebula only uses UDP. Port 443 gets through most networks, because QUIC/HTTP3 uses it, but a network that blocks all UDP
can't join. The device reconnects on its own once it's back on a normal network.

**What happens when the lighthouse or my home internet is down?**
Existing connections keep working. New connections, syncs and approvals wait until the lighthouse is back.
A Mac has to be awake to be reachable.

**How do I manage the lighthouse without exposing SSH to the internet?**
Approve one admin device while you're at home. After that, `fleet` commands run from that device over the mesh. If you
need a shell on the lighthouse, SSH to `10.213.0.1` from an admin device after running `ssh-harden` there.

**I mistyped the CA passphrase.**
`fleet approve` asks again, up to 3 times. To test the passphrase on the lighthouse without changing anything, sign a
throwaway key: `nebula-cert sign -ca-key ~/.fleet/ca.key -ca-crt ~/.fleet/ca.crt -name probe -networks 10.213.255.254/16 -in-pub <a .pub from nebula-cert keygen> -out-crt /tmp/probe.crt`.

**I lost the CA passphrase. How do I start over?**
It can't be recovered. On the lighthouse:
1. Stop the services: `for s in serve sync ddns; do sudo launchctl bootout system/io.github.bdatdo0601.fleet.$s; done`.
2. Move the old state aside: `mv ~/.fleet ~/.fleet.old`.
3. Run `fleet init` again.

Then re-join every device. Macs use `fleet join NAME --force`, which reuses any pending key.

**How many devices can it handle?**
The `/16` network has room for about 65,000. The lighthouse's own load is tiny. The real limit is relayed traffic
using your home upload, which doesn't matter for SSH but can slow screen sharing.

**Linux or Windows?**
Not yet. `fleet join` / `sync` assume macOS (Homebrew and launchd). Phones work through Mobile Nebula.

## Development

```bash
make check                                              # uses nebula-cert from PATH, else /usr/local/libexec/fleet
go vet ./...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./cmd/fleet
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build ./cmd/fleet
shellcheck bin/ssh-harden
```
