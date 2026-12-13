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
| Admin device | `fleet set-profile NAME --profile personal\|work` | Sets device trust profile (`personal` vs `work`) for MCP/skill exposure |
| Admin device | `fleet set-tags NAME --tags ...` | Sets device node tags for `tagged` MCP/skill routing |
| Any Mac | `fleet node [install\|start\|stop\|status\|logs]` | Runs the per-Mac `fleet node` daemon (persistent WS control plane, provider drivers, and ACP-shaped telemetry collector) |
| Any Mac | `fleet browser [status\|ensure\|stop\|restart\|open\|setup]` | Manages the shared prompt-free agent Chrome supervised by `fleet node` |
| Any Mac | `fleet agents [providers\|ls\|inspect\|events\|artifacts\|note\|follow-up\|handoff\|ask\|spawn\|close\|watch\|...]` | Lists, inspects, follows up on, spawns, or watches AI agent sessions (`claude`, `codex`, `antigravity`) across the fleet |
| Any Mac | `fleet usage [--cached\|--local] [--json] [--harness H]` | Shows quota windows and usage status across `claude`, `codex`, and `antigravity` |
| Any Mac | `fleet session <setup\|claude\|agy\|codex> ...` | Manages persistent Rex/tmux/app agent sessions (`start`, `start-attach`, `start-task`, `resume`, `attach`, `list`, `kill`, `kill-all`, `upgrade`) |
| Any Mac / Admin | `fleet events [ls\|tail\|emit\|inbox-deploy\|inbox-policy\|inbox-configure\|inbox-status]` | Queries, streams, or emits authoritative Fleet Event Bus events and manages the SQS webhook inbox |
| Lighthouse / Any Mac | `fleet assistant <user\|serve\|open\|setup\|doctor\|status\|ask\|approvals\|approve\|deny\|timers\|sandbox-reset\|node-install\|mcp-*>` | Provisions the isolated `fleet-assistant` OS user space, runs the assistant daemon, opens local auth URLs, and manages Obsidian skills, HITL approvals, and MCP OAuth |
| Lighthouse / Admin | `fleet plugin <install\|setup\|update\|config\|restart\|list\|doctor\|remove> ...` | Installs, configures, supervises, and updates Fleet plugins on the lighthouse (including built-in `pocket-id` and `slacker`) |
| Any Mac / Admin | `fleet memory ...` | Manages shared agent memory (`ls`, `search`, `set`, `import`, `promote`, `review`, `curator setup`) |
| Any Mac | `fleet mcp install\|uninstall\|status\|bridge` | Installs or inspects skills and lifecycle hooks for installed agent harnesses, or runs the `stdio` bridge to `fleet node` |
| Any Mac | `fleet status` | Shows the services, whether the lighthouse is reachable, and this device's IP |
| Any Mac | `fleet version` | Prints the compiled binary version, git commit, and platform |

**Design docs:**
- [Always-On Assistant Design](docs/assistant-design.md) — OS user-space isolation (`fleet-assistant`), System 1/2 routing, Obsidian vault skills, native macOS Seatbelt Code Mode, Permissions & Event Trust UI, and proactive ingestion
- [Chat Sessions Drawer Design](docs/chat-sessions-drawer-design.md) — unified `Topics | Sessions` drawer in `#chat` and ACP-shaped session projection/control over `/v1/node/ws`
- [Durable Turns Design](docs/durable-turns-design.md) — crash-recoverable assistant runs (`assistant_runs` / `assistant_run_steps`), replay policies, and Code Mode approval continuity
- [Unified Event Filter Stream & Wakeup Queue Design](docs/event-filter-stream-design.md) — two-lane wakeup queue, 4-state digest ledger, trust-isolated batching, and inbox coalescing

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

Source builds (`make build`) compile with an empty `internal/release/trust.json`, so OTA self-updates are **disabled** by default and a local build or unconfigured fork never pulls binaries from upstream. To enable signed OTA updates for your own fleet, configure [Release signing & OTA setup](#release-signing--ota-setup) first, then install your signed release binary on the lighthouse (and on any new Mac before `fleet join`):
```bash
arch=$(uname -m | sed 's/x86_64/amd64/')
# Use your own release repo (private or fork):
gh release download --repo <owner>/fleet-releases --pattern "fleet-darwin-$arch" --dir /tmp
sudo install -d -m 755 /usr/local/libexec/fleet
sudo install -m 755 "/tmp/fleet-darwin-$arch" /usr/local/libexec/fleet/fleet
rm "/tmp/fleet-darwin-$arch"
ln -s /usr/local/libexec/fleet/fleet /opt/homebrew/bin/fleet
```
(Or build directly from source with `make build` if you prefer manual updates without OTA.)

`fleet init` / `fleet join` download the pinned Nebula release and install it root-owned. When OTA is enabled in `FLEET_RELEASE_TRUST_JSON`, `fleet sync` on the lighthouse fetches the latest GitHub release, verifies both `manifest.json.sig` (Ed25519) and `manifest.json.mldsa.sig` (ML-DSA-87) against the public keys compiled into the running binary, installs it, checks `fleet serve` health (rolling back on failure), and mirrors the release to the other Macs (`GET /v1/sync`, `GET /v1/binary`). Each Mac verifies both signatures again before it installs anything. `sudo fleet sync --force-update` re-downloads and republishes the latest release.

#### Release signing & OTA setup

Dual signing with both **Ed25519** and **ML-DSA-87** is mandatory (`internal/release/sign.go`); `fleet sync` rejects any release unless both signatures verify against the trust anchor compiled into the running binary. `internal/release/trust.json` stays empty in git and is injected at CI build time from the `FLEET_RELEASE_TRUST_JSON` repository variable so forks and upstream never conflict.

##### Option 1: Private release repository (recommended)

Publish signed releases to a separate private GitHub repository (for example `<owner>/fleet-releases`) so nobody outside your account can download your prebuilt OTA binaries even when your code repo is public:

1. Create a private release repository (with at least an initial commit so GitHub Releases work):
   ```bash
   gh repo create <owner>/fleet-releases --private --add-readme
   ```
2. Generate both signing keys and format `FLEET_RELEASE_TRUST_JSON`:
   ```bash
   fleet release init-trust --repo <owner>/fleet-releases --out-dir ~/fleet-release-keys
   ```
   (Or pass `--ed25519-pub ... --mldsa-pub ...` to reuse existing public keys without rotating.)
3. In your code repository, save the trust anchor as a **repository variable** and the private signing keys as GitHub Actions **secrets** (in the `release` environment or repository secrets), then back up and delete the local key files:
   ```bash
   gh variable set FLEET_RELEASE_TRUST_JSON --body '{"repo":"<owner>/fleet-releases","keys":["..."],"mldsa_keys":["..."]}'
   gh secret set FLEET_RELEASE_SIGNING_KEY < ~/fleet-release-keys/fleet-release.key
   gh secret set FLEET_RELEASE_SIGNING_KEY_MLDSA < ~/fleet-release-keys/fleet-release-mldsa.key
   rm -rf ~/fleet-release-keys
   ```
4. Create two fine-grained PATs scoped **only** to `<owner>/fleet-releases`:
   - **CI publish token** (`Contents: Read and write`): save as the `FLEET_RELEASE_PUBLISH_TOKEN` secret in your code repository's `release` environment so `release-sign-publish` can publish and prune releases on `<owner>/fleet-releases`.
   - **Lighthouse read token** (`Contents: Read-only`): install on the lighthouse root-owned (`/etc/fleet/release.token`, mode `0600`):
     ```bash
     printf '%s\n' "$READ_PAT" | sudo fleet release set-token
     ```
     Joined Macs never need a GitHub token; they download verified binaries from the lighthouse mirror (`/v1/binary`).

##### Option 2: Same-repo releases (public fork)

If your fork is public and you want releases hosted on the fork itself:

1. Generate keys and trust JSON targeting `<owner>/fleet`:
   ```bash
   fleet release init-trust --repo <owner>/fleet --out-dir ~/fleet-release-keys
   ```
2. Set `FLEET_RELEASE_TRUST_JSON`, `FLEET_RELEASE_SIGNING_KEY`, and `FLEET_RELEASE_SIGNING_KEY_MLDSA` in your fork's GitHub Actions settings, then back up and delete `~/fleet-release-keys`. No `FLEET_RELEASE_PUBLISH_TOKEN` or lighthouse token is needed.

CI signs every push to `main` with both keys (`.github/workflows/ci.yml`, job `release-sign-publish`) whenever `FLEET_RELEASE_TRUST_JSON` is non-empty. To rotate either algorithm, add the new public key next to the old one in `FLEET_RELEASE_TRUST_JSON`, let one signed release roll out, then switch the GitHub secret and remove the old key.

#### Migrating from public releases to a private release repo & pruning old releases

1. Set up the private release repo (`<owner>/fleet-releases`), `FLEET_RELEASE_TRUST_JSON`, and `FLEET_RELEASE_PUBLISH_TOKEN` (keep your existing `FLEET_RELEASE_SIGNING_KEY` and `FLEET_RELEASE_SIGNING_KEY_MLDSA` if you do not want to rotate keys).
2. Install the read-only token on the lighthouse (`printf '%s\n' "$READ_PAT" | sudo fleet release set-token`).
3. Push to `main` so CI publishes the first signed release to `<owner>/fleet-releases`.
4. Bootstrap the lighthouse onto the first private-repo binary once:
   ```bash
   arch=$(uname -m | sed 's/x86_64/amd64/')
   gh release download --repo <owner>/fleet-releases --pattern "fleet-darwin-$arch" --dir /tmp
   sudo install -m 755 "/tmp/fleet-darwin-$arch" /usr/local/libexec/fleet/fleet
   rm "/tmp/fleet-darwin-$arch"
   sudo fleet sync --force-update
   ```
   Your other Macs will automatically update from the lighthouse mirror on their next `fleet sync` (within 5 minutes).
5. Prune all existing releases and tags from the public code repository:
   ```bash
   gh release list --repo <owner>/fleet --limit 200 --json tagName --jq '.[].tagName' |
     while read -r tag; do
       gh release delete "$tag" --repo <owner>/fleet --yes --cleanup-tag
     done
   ```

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
- **Role-scoped UI:** `admin` devices (`laptop`, `phone`, `tablet`, `lighthouse`) see the full console — **Chat** (`#chat`), **Inbox** (`#inbox`), **Events** (`#events`), **Overview** (`#overview`), **Skills** (`#skills`), **Plugins** (`#plugins`), **Agents** (`#agents`, including **Harness Usage & Quotas** and spawn/kill/follow-up controls), **Memory** (`#memory`), **Devices** (`#devices`), **Telemetry** (`#telemetry`), and **System** (`#system`). `managed` devices see **Overview**, **Plugins**, **Agents**, and **Memory**.
- **Single binary:** The Svelte 5 + TypeScript + Tailwind CSS v4 frontend (`web/`) builds to `internal/server/web/dist/` and is embedded directly via `go:embed` with zero external CDN or runtime Node dependencies, so `fleet sync` updates the UI automatically with `fleet serve`.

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
- **Cross-harness memory tools:** All three harnesses can discover `fleet_memory_search`, `fleet_memory_get`, `fleet_memory_set`, and `fleet_memory_delete` on demand via `fleet_tools_search` / `fleet_tool_call` alongside the `fleet-memory` skill (`fleet memory` CLI).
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

## Slack reaction dispatcher (`slacker` built-in plugin)

Slack Socket Mode listening, reaction-triggered session dispatch, `@bot` delegation, and Slack MCP tools run through the built-in `slacker` plugin (`internal/slackerplugin/`, installed via `fleet plugin install slacker`), supervised on the lighthouse and exposed over the mesh at `https://slacker.<mesh-domain>` and in Web UI `#plugins`.

### Setup

1. **Install the built-in plugin and print the Slack App Manifest:**
   ```bash
   fleet plugin install slacker
   ```
   Use the `fleet-slack` skill (`mcp__slacker__get_manifest`) or the `#plugins` / `https://slacker.<mesh-domain>` UI to copy the Slack App Manifest. The manifest configures Socket Mode, a Bot User (`Fleet Assistant` with `app_mention`, `app_mentions:read`, `chat:write`, and `reactions:write`), `reaction_added`, and User OAuth scopes (`reactions:read`, `reactions:write`, `channels:history`, `groups:history`, `im:history`, `mpim:history`, `channels:read`, `groups:read`, `users:read`, `chat:write`, `search:read`).
2. **Create the Slack app and store credentials in 1Password:**
   - Open `https://api.slack.com/apps` -> **Create New App** -> **From a manifest** -> pick the workspace -> paste the manifest -> create.
   - Generate an App-Level Token (`xapp-...`) with `connections:write`, install the app to obtain the User OAuth Token (`xoxp-...`) and Bot User OAuth Token (`xoxb-...`), and invite the bot into target channels (`/invite @Fleet Assistant`).
   - Store `app_token`, `user_token`, and optional `bot_token` / `signing_secret` in the 1Password `FleetAgent` vault under `plugin-slacker` (or pass `--vault` / `--item` / `--profile`).
3. **Configure accounts, channel mappings, and emoji rules:**
   ```bash
   fleet plugin setup slacker --profile personal
   fleet plugin config get slacker
   fleet plugin doctor slacker
   ```
   Configure workspace accounts, channel-to-device/repo mappings, emoji-to-harness mappings, and `allow_unmapped_send` via `fleet plugin config set slacker ...`, the Web UI (`https://slacker.<mesh-domain>` / `#plugins`), or the `mcp__slacker__*` admin tools.
4. **React in Slack:**
   React to a message in a mapped channel with `:claude:`, `:agy:`, or `:codex:`. The `slacker` plugin validates `authorized_user_id`, persists the job in its plugin data directory before acknowledging Socket Mode, emits `slack.*` events into the Fleet Event Bus (`plugin_streams`), and dispatches `fleet session` via Fleet's plugin `spawn` capability.

### Agent Slack tools & delegation

- **MCP tools (`mcp__slacker__*`, `fleet-slack` skill):** `list_accounts`, `list_channels`, `read_messages`, `send_message`, and `add_reaction` (scoped by device ACLs on managed nodes), plus admin mapping tools (`get_status`, `list_mappings`, `set_channel_mapping`, `delete_channel_mapping`, `set_emoji_mapping`, `delete_emoji_mapping`, `get_manifest`).
- **Owner `@bot` delegation to assistant:** When an account's `authorized_user_id` `@`-mentions the bot (`@Fleet Assistant ...`) in a channel, `slacker` emits a trusted `slack.delegation` event into the Event Bus to wake the always-on Fleet assistant directly.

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
- **Code updates run as root, and only signed code.** Source builds embed an empty `internal/release/trust.json` (OTA disabled). When `FLEET_RELEASE_TRUST_JSON` is configured in GitHub Actions, CI injects it at build time and signs each release with dual Ed25519 and ML-DSA-87 keys (`FLEET_RELEASE_SIGNING_KEY` and `FLEET_RELEASE_SIGNING_KEY_MLDSA`) held only as GitHub Actions secrets. Every Mac (the lighthouse included) installs a `fleet` binary only when both `manifest.json.sig` and `manifest.json.mldsa.sig` verify against the `keys` and `mldsa_keys` compiled into the binary it already runs, and never installs an older release than it runs. When releases live in a private repo, only the lighthouse holds a read-only token (`/etc/fleet/release.token`, mode `0600`); the lighthouse acts as a mirror, so a compromised lighthouse user cannot push code to other Macs. Anyone who can push to `main` still gets root on every Mac, so protect the repo with 2FA and branch protection.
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
make check                                              # web build/lint/test + Go lint/test/cross-compile
make tla                                                # run all *_current*.cfg TLA+ model checks
go vet ./...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./cmd/fleet
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build ./cmd/fleet
shellcheck bin/ssh-harden specs/tla/run.sh specs/tla/run-per-property.sh
```
