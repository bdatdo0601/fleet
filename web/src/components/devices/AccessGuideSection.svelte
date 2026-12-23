<script lang="ts">
  import type { DeviceRecord } from '../../lib/types';
  import { SELECT_CLS } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import CopyButton from '../CopyButton.svelte';
  import Section from '../Section.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';
  import SubTabs from '../ui/SubTabs.svelte';

  type GuideTab = 'rex' | 'vnc' | 'ssh' | 'setup';

  interface Props {
    devices: readonly DeviceRecord[];
    onlineVncAgents?: readonly string[];
  }

  let { devices, onlineVncAgents = [] }: Props = $props();

  let activeTab = $state<GuideTab>('rex');
  let selectedName = $state('');

  const guideTabs: readonly { id: GuideTab; label: string }[] = [
    { id: 'rex', label: 'Rex (Shell)' },
    { id: 'vnc', label: 'VNC (Screen)' },
    { id: 'ssh', label: 'SSH' },
    { id: 'setup', label: 'Setup & Checks' },
  ];

  const targetDevices = $derived(devices.filter((d) => !(d.revoked_at || d.kind === 'mobile')));

  const selectedDevice = $derived(
    targetDevices.find((d) => d.name === selectedName) ?? targetDevices[0] ?? null
  );

  const targetName = $derived(selectedDevice?.name || '<mac>');
  const targetIp = $derived(selectedDevice?.ip || '<nebula-ip>');

  const vncOnline = $derived(
    Boolean(
      selectedDevice &&
        onlineVncAgents.some((n) => n.toLowerCase() === selectedDevice.name.toLowerCase())
    )
  );

  const kickstartCmd =
    'sudo /System/Library/CoreServices/RemoteManagement/ARDAgent.app/Contents/Resources/kickstart -activate -configure -access -on -users "$(whoami)" -privs -all -restart -agent';
</script>

{#snippet commandRow(label: string, cmd: string, hint?: string)}
  <div class="flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-code-bg px-3 py-2">
    <div class="grid min-w-0 flex-1 gap-0.5">
      <div class="text-[12px] font-semibold text-text-muted">{label}</div>
      <code class="font-mono text-[12px] break-all text-text">{cmd}</code>
      {#if hint}
        <div class="text-[11.5px] text-text-soft">{hint}</div>
      {/if}
    </div>
    <CopyButton text={cmd} label="Copy" />
  </div>
{/snippet}

<Section title="Remote Access Guide">
  <Card className="grid gap-3">
    <div class="flex flex-wrap items-center justify-between gap-2">
      {#if targetDevices.length > 0}
        <label class="flex flex-wrap items-center gap-2 text-[12px] font-semibold text-text-muted">
          Target Device
          <select
            class={SELECT_CLS}
            aria-label="Target device for commands"
            value={selectedDevice?.name ?? ''}
            onchange={(ev) => {
              selectedName = ev.currentTarget.value;
            }}
          >
            {#each targetDevices as d (d.name)}
              <option value={d.name}>{d.name} ({d.ip || '-'})</option>
            {/each}
          </select>
        </label>
      {:else}
        <span class="text-[12px] text-text-soft">No active Mac devices registered yet.</span>
      {/if}

      {#if selectedDevice}
        <div class="flex flex-wrap items-center gap-1.5">
          <Badge
            text={vncOnline ? 'vnc-agent online' : 'vnc-agent offline'}
            variant={vncOnline ? 'ok' : 'warn'}
          />
        </div>
      {/if}
    </div>

    <SubTabs
      tabs={guideTabs}
      active={activeTab}
      ariaLabel="Remote access guide sections"
      onSelect={(tab) => {
        activeTab = tab;
      }}
      className="mb-0"
    />

    {#if activeTab === 'rex'}
      <div class="grid gap-2">
        {@render commandRow(
          'CLI terminal session',
          `fleet rex connect ${targetName}`,
          'Opens a Passkey-gated Rex session (auto-runs fleet auth cli-login if expired; Ctrl+C revokes lease).'
        )}
        {@render commandRow(
          'Rex Desktop app (/Applications/Rex.app)',
          `fleet rex connect ${targetName} --allow-app`,
          'Hosts a stable socket via fleet node and opens Rex.app.'
        )}
        {@render commandRow(
          'Rex.app Server URL (paste once)',
          `unix://~/.local/state/fleet-rex/${targetName}.sock`,
          'Configure once per Mac in Rex.app; socket stays valid while leased.'
        )}
        {@render commandRow('List active Rex leases', 'fleet rex ls')}
        {@render commandRow('Lock target Rex lease', `fleet rex lock ${targetName}`)}
        {@render commandRow(
          'Emergency lockdown (all Rex & VNC)',
          'fleet rex lockdown',
          'Immediately revokes every active Rex and VNC lease fleet-wide.'
        )}
        <p class="m-0 text-[12px] text-text-soft">
          Mobile Rex / RexPocket: click <strong>Unlock Rex</strong> on the Mac row above, tap <strong>Confirm with Passkey</strong> if prompted, copy the leased URL, and paste it into the Rex mobile app.
        </p>
      </div>
    {:else if activeTab === 'vnc'}
      <div class="grid gap-2">
        {@render commandRow(
          'Mac-to-Mac Screen Sharing (CLI)',
          `fleet vnc connect ${targetName}`,
          'Starts a loopback yamux tunnel and opens macOS Screen Sharing (works after reboot before login; Ctrl+C revokes lease).'
        )}
        {@render commandRow(
          'Tablet / VNC App link (unlocked via Web UI)',
          `vnc://vnc-${targetName}.<domain>:<port>`,
          'Click VNC on the Mac row above → Unlock for VNC App to open a caller-IP-bound temporary port (default 30 min).'
        )}
        {@render commandRow('List VNC agents & active leases', 'fleet vnc ls')}
        {@render commandRow('Lock target VNC lease', `fleet vnc lock ${targetName}`)}
        {@render commandRow(
          'Emergency lockdown (all Rex & VNC)',
          'fleet vnc lockdown',
          'Immediately revokes every active Rex and VNC lease fleet-wide.'
        )}
        {@render commandRow(
          'Block non-loopback TCP 5900 (optional pf firewall)',
          'sudo fleet vnc harden-firewall',
          'Restricts port 5900 to lo0 so VNC is only reachable through leased tunnels.'
        )}
        <p class="m-0 text-[12px] text-text-soft">
          Browser / mobile noVNC: click <strong>VNC</strong> on any Mac row above, choose <strong>Unlock &amp; Open VNC</strong>, and sign in with your macOS short username (<code>whoami</code>) and account password (ARD) or a VNC password.
        </p>
      </div>
    {:else if activeTab === 'ssh'}
      <div class="grid gap-2">
        <AlertBanner variant="info">
          Direct SSH stops working once <code>ssh_vnc_disabled</code> is enabled. Use <strong>Rex</strong> (<code>fleet rex connect</code>) and <strong>VNC</strong> (<code>fleet vnc connect</code> or in-browser noVNC) for zero-trust access.
        </AlertBanner>
        {@render commandRow(
          'Request ephemeral SSH certificate',
          'fleet ssh-login',
          'Fetches a short-lived Fleet CA SSH certificate (no static keys needed).'
        )}
        {@render commandRow(
          'Connect over Nebula',
          `ssh ${targetIp}`,
          'Connect directly to the device Nebula IP while standing SSH is enabled.'
        )}
        {@render commandRow(
          'Disable standing SSH/VNC',
          'fleet lockdown --ssh-vnc=off',
          'Blocks direct Nebula port 22/5900 once Rex and leased VNC are verified.'
        )}
        {@render commandRow(
          'Re-enable standing SSH/VNC',
          'fleet lockdown --ssh-vnc=on',
          'Restores standing Nebula SSH/VNC access if needed.'
        )}
      </div>
    {:else}
      <div class="grid gap-3 text-[13px] text-text">
        <div class="grid gap-1.5">
          <h3 class="m-0 text-[13px] font-semibold">macOS Screen Sharing / VNC (each target Mac)</h3>
          <ol class="m-0 grid gap-1 pl-5 text-[12.5px] text-text-muted">
            <li>Open <strong>System Settings → General → Sharing</strong>.</li>
            <li>Turn off <strong>Remote Management</strong> and turn on <strong>Screen Sharing</strong>. Remote Management overrides Screen Sharing and rejects login with <code>not valid admin</code> unless ARD privileges are granted.</li>
            <li>Click <strong>i</strong> next to <strong>Screen Sharing</strong> and allow your user (or <strong>All users</strong>).</li>
            <li>If you keep <strong>Remote Management</strong> on, run the ARD grant command below over Rex or locally.</li>
            <li>Run <code>fleet vnc ls</code> to confirm the boot-level agent is online. If offline, run <code>fleet sync</code> and check <code>/Library/Logs/fleet-vnc.log</code> or <code>~/Library/Caches/fleet/vnc-agent.log</code>.</li>
            <li>For tablet VNC apps over Mobile Nebula, ensure outbound TCP <code>5901-5999</code> to <code>group: lighthouse</code> is allowed in your Mobile Nebula firewall rules.</li>
          </ol>
          {@render commandRow(
            'Optional: grant ARD Observe/Control access',
            kickstartCmd,
            'Only needed if Remote Management stays enabled instead of Screen Sharing.'
          )}
        </div>

        <div class="grid gap-1.5">
          <h3 class="m-0 text-[13px] font-semibold">Rex &amp; CLI Auth (client and target Macs)</h3>
          <ol class="m-0 grid gap-1 pl-5 text-[12.5px] text-text-muted">
            <li>Check <code>fleet status</code> and <code>fleet node status</code> to confirm <code>fleet sync</code> is current and <code>fleet node</code> is running.</li>
            <li>Confirm the Rex server is running on the target Mac (<code>rex status</code> or <code>/Applications/Rex.app</code>).</li>
            <li>Refresh your Passkey CLI session anytime with <code>fleet auth cli-login</code>.</li>
          </ol>
        </div>

        <div class="grid gap-1.5">
          <h3 class="m-0 text-[13px] font-semibold">SSH (while standing SSH is enabled)</h3>
          <ol class="m-0 grid gap-1 pl-5 text-[12.5px] text-text-muted">
            <li>Turn on <strong>System Settings → General → Sharing → Remote Login</strong> on the target Mac.</li>
            <li>Check mesh reachability with <code>fleet ls</code> and refresh your ephemeral cert with <code>fleet ssh-login</code>.</li>
            <li>Check <code>fleet status</code> if port 22 is refused (<code>ssh_vnc_disabled</code> blocks direct SSH when enabled).</li>
          </ol>
        </div>
      </div>
    {/if}
  </Card>
</Section>
