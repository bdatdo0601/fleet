[← Back to README](../README.md)

# Security & FAQ

## Groups and access

Each certificate carries one group. The CA signs it into the certificate, so a device can't claim a different one.

| From ↓ / To → | lighthouse | admin Mac | managed Mac | phone |
|---|---|---|---|---|
| **admin** (laptop, phone) | SSH, VNC, ping, API | SSH, VNC, ping | SSH, VNC, ping | ping¹ |
| **managed** | ping, API (sync only) | ping | ping | ping¹ |
| **lighthouse** | — | ping | ping | ping¹ |

¹ Phones use the Mobile Nebula app's own firewall settings.

- Through the API, **admin** devices (and the lighthouse itself) can approve, revoke, list and regroup devices. **managed** devices can only pull their own config.
- Every other port is dropped. Traffic relayed through the lighthouse is checked by the same rules at the destination.
- To change the rules, edit [`templates/`](../templates/) and push. Every Mac applies the new rules on its next sync.
- To move a device to another group, run `fleet set NAME --group admin|managed`.

## Security model

- **Internet exposure:** only UDP 443 on the lighthouse. Nebula drops any packet that isn't from a certificate this CA signed, so port scans see nothing. SSH and the API are never port-forwarded.
- **API:** answers only loopback and mesh addresses. Nebula ties a mesh source IP to the sender's certificate, which is how the API knows who is calling. A LAN host can't spoof a mesh address, because the replies go into the tunnel and never reach it.
- **CA key:** lives only on the lighthouse, encrypted. The passphrase travels inside the tunnel for each approval and is used only in memory.
- **Paste channels:** both ends show a **request id** and a **CA id**. Compare them to detect a block that was swapped in transit. `fleet join` also refuses a response whose API is not the lighthouse mesh address.
- **Code updates run as root, and only signed code.** Source builds embed an empty `internal/release/trust.json` (OTA disabled). When `FLEET_RELEASE_TRUST_JSON` is configured in GitHub Actions, CI injects it at build time and signs each release with dual Ed25519 and ML-DSA-87 keys (`FLEET_RELEASE_SIGNING_KEY` and `FLEET_RELEASE_SIGNING_KEY_MLDSA`) held only as GitHub Actions secrets. Every Mac (the lighthouse included) installs a `fleet` binary only when both `manifest.json.sig` and `manifest.json.mldsa.sig` verify against the `keys` and `mldsa_keys` compiled into the binary it already runs, and never installs an older release than it runs. When releases live in a private repo, only the lighthouse holds a read-only token (`/etc/fleet/release.token`, mode `0600`); the lighthouse acts as a mirror, so a compromised lighthouse user cannot push code to other Macs. Anyone who can push to `main` still gets root on every Mac, so protect the repo with 2FA and branch protection.
- **Root never trusts user-writable paths.** Root `fleet` processes use `PATH=/usr/bin:/bin:/usr/sbin:/sbin`. Nebula runs from root-owned `/usr/local/libexec/fleet/nebula` with config in `/etc/fleet/nebula/`, not from the Homebrew prefix. Work in the owner's home directory (agent configs, skills, memory harvest, usage) runs in a separate `fleet sync-owner` process as the owner, never as root.

### Publishing & operational hardening checklist

Before making a fork or deployment public:
- **Scrub Git history or publish a clean snapshot:** Old commits can still retain hostnames, test IPs, or personal commit emails even after scrubbing `HEAD`.
- **Rotate your home WAN IP after moving off Option A:** Passive DNS archives cache historical `A` records; cycle your router WAN lease once Lightsail owns the hostname and disable any router-built-in DDNS.
- **Set an AWS Budgets alert:** Even though `nftables` caps sustained proxy bandwidth (`MaxMbitPerSec`), add a low monthly billing alert (e.g., $10/mo) on your AWS account.
- **Harden GitHub access:** Require hardware MFA / passkeys, protect `main` with required status checks, and require approval for first-time contributor fork workflows because `main` releases install as `root` via `fleet sync`.
- **Keep webhook verification strict:** If using `fleet events inbox`, keep `allow_unsigned: false` on webhook sources and rotate `IngestToken` if a `/in/<token>/...` URL leaks.

## FAQ

**Do I have to re-register a device when it changes networks?**
No. A device's identity is its certificate, not its network. It keeps its mesh IP at home, at the office, on hotel Wi-Fi or on a hotspot. After a switch, it reports its new address to the lighthouse within about a minute.

**Do certificates renew automatically?**
No. Signing needs the CA passphrase, and it is never stored.
- **Phone and tablet certs last 1 year.** Renew with `fleet set phone --group admin`, then paste the new cert into the app. The old cert is revoked immediately, so do both steps together.
- **Mac certs** last until the CA expires.
- **The CA lasts 5 years.** After that, re-run setup and re-join every device.

**Can devices in different groups reach each other?**
Admin devices can reach everything on SSH and VNC. Managed machines can only ping and sync. See [Groups and access](#groups-and-access).

**Does my traffic go through the lighthouse?**
Only when two devices can't connect directly, for example a phone on cellular reaching a laptop behind a strict NAT. Even then it stays end-to-end encrypted, so the lighthouse can't read it. Relayed traffic is limited by your home upload speed.

**What if a network blocks UDP?**
Nebula only uses UDP. Port 443 gets through most networks, because QUIC/HTTP3 uses it, but a network that blocks all UDP can't join. The device reconnects on its own once it's back on a normal network.

**What happens when the lighthouse or my home internet is down?**
Existing connections keep working. New connections, syncs and approvals wait until the lighthouse is back. A Mac has to be awake to be reachable.

**How do I manage the lighthouse without exposing SSH to the internet?**
Approve one admin device while you're at home. After that, `fleet` commands run from that device over the mesh. If you need a shell on the lighthouse, SSH to `10.213.0.1` from an admin device after running `ssh-harden` there.

**I mistyped the CA passphrase.**
`fleet approve` asks again, up to 3 times. To test the passphrase on the lighthouse without changing anything, sign a throwaway key: `nebula-cert sign -ca-key ~/.fleet/ca.key -ca-crt ~/.fleet/ca.crt -name probe -networks 10.213.255.254/16 -in-pub <a .pub from nebula-cert keygen> -out-crt /tmp/probe.crt`.

**I lost the CA passphrase. How do I start over?**
It can't be recovered. On the lighthouse:
1. Stop the services: `for s in serve sync ddns; do sudo launchctl bootout system/io.github.bdatdo0601.fleet.$s; done`.
2. Move the old state aside: `mv ~/.fleet ~/.fleet.old`.
3. Run `fleet init` again.

Then re-join every device. Macs use `fleet join NAME --force`, which reuses any pending key.

**How many devices can it handle?**
The `/16` network has room for about 65,000. The lighthouse's own load is tiny. The real limit is relayed traffic using your home upload, which doesn't matter for SSH but can slow screen sharing.

**Linux or Windows?**
Not yet. `fleet join` / `sync` assume macOS (Homebrew and launchd). Phones work through Mobile Nebula.
