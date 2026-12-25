[← Back to README](../README.md)

# Setup & Operations

`fleet` runs a self-hosted [Nebula](https://github.com/slackhq/nebula) network for your Macs and phones from an always-on Mac at home. You register each device once by pasting two short blocks of text. After that, every device keeps the same mesh IP on any network, and your admin devices can SSH or screen-share into it from anywhere with no third-party servers involved.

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

- **No IPs to choose and no device files.** The registry assigns the next free IP in `10.213.0.0/16`, signs the certificate, and keeps the revocation list.
- **Private keys never leave their device.** Join requests and responses contain only public keys, certificates and config. That makes it safe to pass them by clipboard, AirDrop or Messages.
- **Admin from anywhere.** Admin devices approve, revoke and list devices through the mesh. Signing needs the CA passphrase, which you type each time; it is never stored.
- **Central policy.** Firewall rules and revocations live on the lighthouse, and every Mac picks up changes within about 5 minutes. See [Security & FAQ](security-and-faq.md) for the access matrix and security model.
- **Single Go binary.** Compiled with `CGO_ENABLED=0` (pure-Go SQLite, embedded templates). `fleet` installs a pinned, SHA-256-verified upstream `nebula` / `nebula-cert` into `/usr/local/libexec/fleet/`. No Mac builds code; every Mac installs only CI-signed releases.

See also: [Command Reference](commands.md) · [Security & FAQ](security-and-faq.md)

## Setup (3 Modular Layers)

Fleet separates setup into three independent layers so you can stop at Core or add Assistant and Plugins later. Check readiness anytime with `fleet setup status`.

- **Layer 1 — Fleet Core:** Nebula mesh, ingress (`direct` or `lightsail`), `fleet serve`, `fleet node`, Event Stream, Tool Plane, and Memory — plus opt-in HTTPS/split-DNS (`--tls-domain`), Passkey SSO (`--with-auth`), and Observability (`--with-observability`).
- **Layer 2 — Fleet Assistant (optional):** `fleet setup assistant` provisions the isolated `fleet-assistant` OS user, vault ACLs, LLM provider, and runs `doctor`.
- **Layer 3 — Fleet Plugins (optional):** `fleet setup plugin <ref>` installs, configures secrets, and doctors optional Manifest v2 plugins (such as `slacker` or custom repos).

### 1. Prerequisites (lighthouse)

- **An always-on Mac** (or Linux host). On macOS, turn on "Prevent automatic sleeping" and "Start up automatically after a power failure" in Energy settings. Homebrew and the GitHub CLI (`brew install gh`) are optional unless you use `awscli` or host a private OTA release repo.
- **Ingress path (choose one):**
  - **Option A — Direct router port-forward (free):** Reserve the Mac's LAN IP and forward **UDP 443** to it. Check for CGNAT: the router's WAN IP must equal `curl ifconfig.me`. Your home IP appears in DNS and absorbs any direct traffic.
  - **Option B — AWS Lightsail UDP proxy (~$5/mo, zero router port-forwarding, DDoS-hardened):** An embedded CloudFormation stack (`infra/lightsail-proxy.yaml`) provisions a `nano_3_0` Lightsail instance with AWS Shield Standard + `nftables` per-IP/global rate limits, and your Mac connects outbound over WireGuard (`fleet proxy`). Requires an AWS account and `aws` CLI credentials during deploy/destroy ([step 3b](#3b-aws-credentials-for-lightsail-proxy-option-b)). Works behind CGNAT and keeps your home IP off public DNS.
- **A DNS name** that points at your lighthouse entry, e.g. `lighthouse.example.com`. If your DNS is on Route 53, `fleet` can keep it updated itself ([step 3](#3-dns-updates-route-53-optional)) or point it automatically at your Lightsail proxy static IP.

### 2. Install

Install the SHA-256-verified prebuilt binary on the lighthouse and on any new Mac before `fleet join`:
```bash
curl -fsSL https://raw.githubusercontent.com/bdatdo0601/fleet/main/install.sh | sh
```
Public GitHub Releases compile with an empty `internal/release/trust.json`, so OTA self-updates are **disabled** by default (`install.sh` verifies `SHA256SUMS` and installs into `/usr/local/libexec/fleet/fleet`, symlinked into `/opt/homebrew/bin/fleet` or `/usr/local/bin/fleet`).

To enable signed OTA updates for your own fleet, configure [Release signing & OTA setup](#release-signing--ota-setup) first, then install from your private or forked release repository (verified against `manifest.json`):
```bash
curl -fsSL https://raw.githubusercontent.com/bdatdo0601/fleet/main/install.sh | sh -s -- --repo <owner>/fleet-releases
```
Or build directly from source if you prefer manual updates without OTA:
```bash
curl -fsSL https://raw.githubusercontent.com/bdatdo0601/fleet/main/install.sh | sh -s -- --from-source
# or inside a clone: make build
```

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

### 4. Create the fleet (Layer 1 — Fleet Core)

Recommended modular entrypoint (idempotent; also accepts `--tls-domain`, `--with-auth`, and `--with-observability`):
```bash
fleet setup core --host lighthouse.example.com --ingress lightsail --aws-region us-east-1
```

Or run the lower-level `fleet init` directly:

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

**Option A — One-file import (fastest):**
1. On an admin Mac, generate a single self-contained Mobile Nebula config (`0600` locally):
   ```bash
   fleet approve-mobile phone --generate-key
   ```
   This writes `phone.nebula.yml` with the signed certificate, CA, private key, lighthouse hosts (home LAN + public), relay, firewall, and mesh split-DNS (when `fleet tls` is enabled).
2. AirDrop or send `phone.nebula.yml` to your phone, open **Mobile Nebula** → **Add a new site** → **From file**, select `phone.nebula.yml`, enter a site name, and tap **Save**.
3. Delete `phone.nebula.yml` from both your Mac and phone once imported.

**Option B — Keep the private key on your phone (template YAML + QR scan):**
1. On an admin Mac, fetch a keyless template YAML (no CA passphrase needed):
   ```bash
   fleet approve-mobile --template
   ```
   AirDrop `fleet-mobile-template.yml` to your phone and import it via **Mobile Nebula** → **Add a new site** → **From file**. This pre-fills the CA, lighthouse hosts, relay, firewall, and mesh DNS.
2. In the imported site, tap **Certificate**, copy/send the phone's public key to your admin Mac, and run:
   ```bash
   fleet approve-mobile phone --qr
   ```
3. Scan the printed **Certificate QR** in Mobile Nebula (**Certificate** → **QR Code**) and tap **Save**. (If you added the site from scratch instead of importing the template, scan the **CA QR** too and add `10.213.0.1` under **Hosts** as a lighthouse and under **Relays**.)

Then, in an SSH client (Blink, Termius), create a key and authorize it on the Macs you want to reach.

### Making a Mac reachable

- **SSH:** turn on System Settings → General → Sharing → **Remote Login**, then run `~/fleet/bin/ssh-harden`.
  It allows key-only logins, accepted only from mesh addresses. Add your admin devices' public keys to
  `~/.ssh/authorized_keys`.
- **Screen sharing:** turn on **Screen Sharing**, limited to your user, and connect a VNC client to `<mesh IP>:5900`.
  Leave "VNC viewers may control screen with password" off.

## HTTPS, Private Mesh DNS & PWA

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

## Day to day

- `ssh you@10.213.0.2`, or connect a VNC client to `10.213.0.2:5900`. Run `fleet ls` to see every device's IP.
- **gcloud login from a phone:** add `source ~/fleet/shell/gauth.zsh` to the target Mac's `~/.zshrc`. Then, over SSH,
  run `gauth`: open the URL on the phone, sign in, and paste the code back. Running `gauth` again reattaches if the connection drops.
- **Lost a device:** run `fleet revoke NAME`, and remove its SSH key from `authorized_keys` wherever you added it.
- **Reinstalled a Mac:** run `fleet join NAME --force` on it, then `fleet approve --replace`. It keeps its IP.
- **Logs:** `/var/log/fleet-sync.log` (every Mac), `~/.fleet/serve.log` and `~/.fleet/ddns.log` (lighthouse),
  `/var/log/fleet-nebula.log`. `fleet sync` rotates system and owner logs in place at 10 MiB, keeping up to 3 gzipped backups.
