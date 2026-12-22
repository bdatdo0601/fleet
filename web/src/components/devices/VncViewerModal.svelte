<script lang="ts">
  import { onDestroy } from 'svelte';
  import { api, createAbortScope } from '../../lib/api';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { DeviceRecord, RexLeaseRecord, RexTrustResult } from '../../lib/types';
  import { createVncRfbClient, type VncRfbClient } from '../../lib/vncClient';
  import Badge from '../Badge.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import EmptyState from '../ui/EmptyState.svelte';

  interface Props {
    dev: DeviceRecord;
    initialLease?: RexLeaseRecord | null;
    vncOnline?: boolean;
    onChanged?: () => void;
  }

  let { dev, initialLease = null, vncOnline = true, onChanged }: Props = $props();

  let trust = $state<RexTrustResult | null>(null);
  let trustLoading = $state(true);
  let trustError = $state('');
  let ttlMinutes = $state('30');
  let unlocking = $state(false);
  let locking = $state(false);
  let activeLease = $state<RexLeaseRecord | null>(null);
  let wsPath = $state('');
  let screenEl = $state<HTMLDivElement | null>(null);
  let connState = $state<'idle' | 'connecting' | 'connected' | 'disconnected' | 'error'>('idle');
  let statusMsg = $state('');
  let scaleViewport = $state(true);
  let needsPassword = $state(false);
  let vncPassword = $state('');
  let rfb: VncRfbClient | null = null;
  let connectedLeaseId = '';

  const maxAllowedTTL = $derived(Math.min(Math.max(trust?.max_ttl_minutes ?? 60, 15), 60));

  const passkeyLoginHref = $derived(
    `/_fleet/auth/login?prompt=login&return_to=${encodeURIComponent(window.location.pathname + window.location.hash)}`
  );

  $effect(() => {
    if (initialLease && !activeLease) {
      activeLease = initialLease;
      wsPath = `/v1/vnc/ws?lease_id=${encodeURIComponent(initialLease.id)}`;
    }
  });

  $effect(() => {
    const scope = createAbortScope();

    trustLoading = true;
    trustError = '';

    void api<RexTrustResult>('GET', `/v1/rex/trust?target=${encodeURIComponent(dev.name)}`, undefined, {
      signal: scope.signal,
    })
      .then((res) => {
        if (!scope.signal.aborted) {
          trust = res;
          trustLoading = false;
        }
      })
      .catch((err) => {
        if (scope.signal.aborted) {
          return;
        }

        trustError = err instanceof Error ? err.message : String(err);
        trustLoading = false;
      });

    return scope.dispose;
  });

  $effect(() => {
    if (rfb) {
      rfb.scaleViewport = scaleViewport;
    }
  });

  function teardownRfb() {
    const cur = rfb;

    rfb = null;
    connectedLeaseId = '';

    if (cur) {
      try {
        cur.disconnect();
      } catch {
        connState = 'disconnected';
      }
    }
  }

  $effect(() => {
    const lease = activeLease;
    const host = screenEl;
    const path = wsPath || (lease ? `/v1/vnc/ws?lease_id=${encodeURIComponent(lease.id)}` : '');

    if (!(lease && host && path) || connectedLeaseId === lease.id) {
      return;
    }

    connectedLeaseId = lease.id;
    connState = 'connecting';
    statusMsg = '';
    needsPassword = false;

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsUrl = `${proto}//${window.location.host}${path}`;

    try {
      const client = createVncRfbClient(host, wsUrl);

      rfb = client;
      client.scaleViewport = scaleViewport;
      client.resizeSession = false;
      client.addEventListener('connect', () => {
        connState = 'connected';
        needsPassword = false;
        statusMsg = '';
      });
      client.addEventListener('disconnect', () => {
        if (connState !== 'error') {
          connState = 'disconnected';
        }
      });
      client.addEventListener('credentialsrequired', () => {
        needsPassword = true;
        connState = 'connecting';
      });
      client.addEventListener('securityfailure', () => {
        connState = 'error';
        statusMsg =
          'Screen Sharing rejected browser authentication. Enable "VNC viewers may control screen with password" in macOS Screen Sharing, or use "fleet vnc connect" for native macOS Screen Sharing.';
      });
    } catch (err) {
      connState = 'error';
      statusMsg = err instanceof Error ? err.message : String(err);
    }

    return teardownRfb;
  });

  onDestroy(teardownRfb);

  async function handleUnlock() {
    if (unlocking) {
      return;
    }

    unlocking = true;
    statusMsg = '';

    try {
      const requested = Math.min(Math.max(Number(ttlMinutes) || 30, 5), maxAllowedTTL);

      const res = await api<{ lease: RexLeaseRecord; ws_path: string }>('POST', '/v1/vnc/leases', {
        target_device: dev.name,
        ttl_minutes: requested,
        auth_mode: 'oidc_session',
      });

      activeLease = res.lease;
      wsPath = res.ws_path;
      onChanged?.();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : String(err);
      appStore.toast(statusMsg, 'error');
    } finally {
      unlocking = false;
    }
  }

  function handleSubmitPassword(ev: SubmitEvent) {
    ev.preventDefault();

    if (!(rfb && vncPassword)) {
      return;
    }

    rfb.sendCredentials({ password: vncPassword });
    vncPassword = '';
    needsPassword = false;
  }

  async function handleLockAndClose() {
    const lease = activeLease;

    if (!lease || locking) {
      return;
    }

    locking = true;
    teardownRfb();

    try {
      await api('DELETE', `/v1/vnc/leases/${encodeURIComponent(lease.id)}`);
      appStore.toast(`Locked VNC on ${dev.name}`, 'ok');
      activeLease = null;
      onChanged?.();
      appStore.closeModal();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      locking = false;
    }
  }
</script>

<div class="flex flex-col gap-3 min-h-0 h-full min-w-0">
  {#if !activeLease}
    {#if !vncOnline}
      <AlertBanner variant="warn">
        The boot-level <code>fleet vnc-agent</code> daemon is currently offline on {dev.name}. Wait for the next <code>fleet sync</code> cycle.
      </AlertBanner>
    {/if}
    {#if trustLoading}
      <EmptyState description="Evaluating Passkey trust score…" />
    {:else if trustError}
      <AlertBanner variant="danger" role="alert">{trustError}</AlertBanner>
    {:else if trust}
      <div class="flex flex-wrap items-center gap-2">
        <Badge text={`Score ${trust.score}`} variant={trust.allowed ? 'ok' : 'danger'} />
        <Badge text={trust.tier} variant={trust.allowed ? 'info' : 'warn'} />
      </div>
      {#if !trust.allowed}
        <AlertBanner variant="warn">
          Fresh Passkey verification required to unlock VNC.
          <a class="underline font-semibold ml-1" href={passkeyLoginHref}>Confirm with Passkey</a>
        </AlertBanner>
      {/if}
      {#if statusMsg}
        <AlertBanner variant="danger" role="alert">{statusMsg}</AlertBanner>
      {/if}
      <div class="flex flex-wrap items-end gap-2">
        <label class="flex flex-col gap-1 text-[12px] font-semibold text-text-muted">
          Lease Duration
          <select bind:value={ttlMinutes} disabled={!trust.allowed}>
            <option value="15">15 minutes</option>
            {#if maxAllowedTTL >= 30}
              <option value="30">30 minutes</option>
            {/if}
            {#if maxAllowedTTL >= 60}
              <option value="60">60 minutes</option>
            {/if}
          </select>
        </label>
        <button
          type="button"
          class="btn btn-primary"
          disabled={!(trust.allowed && vncOnline) || unlocking}
          onclick={() => void handleUnlock()}
        >
          {unlocking ? 'Unlocking…' : 'Unlock & Open VNC'}
        </button>
      </div>
      <p class="m-0 text-[12px] text-text-soft">
        For native macOS login without a VNC password, run <code>fleet vnc connect {dev.name}</code> from a Mac.
      </p>
    {/if}
  {:else}
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex flex-wrap items-center gap-2">
        <Badge
          text={connState === 'connected' ? 'Connected' : connState === 'connecting' ? 'Connecting' : connState === 'error' ? 'Error' : 'Disconnected'}
          variant={connState === 'connected' ? 'ok' : connState === 'error' ? 'danger' : 'warn'}
        />
        <span class="text-[12px] text-text-soft">Expires {activeLease.expires_at}</span>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <label class="inline-flex items-center gap-1.5 text-[12px] text-text-muted">
          <input type="checkbox" bind:checked={scaleViewport} />
          Scale
        </label>
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={locking}
          onclick={() => void handleLockAndClose()}
        >
          {locking ? 'Locking…' : 'Lock & Disconnect'}
        </button>
      </div>
    </div>

    {#if statusMsg}
      <AlertBanner variant="danger" role="alert">{statusMsg}</AlertBanner>
    {/if}

    {#if needsPassword}
      <form class="flex flex-wrap items-center gap-2" onsubmit={handleSubmitPassword}>
        <label class="text-[12px] font-semibold text-text-muted" for="vnc-password-input">VNC Password</label>
        <input id="vnc-password-input" type="password" bind:value={vncPassword} placeholder="Screen Sharing VNC password" />
        <button type="submit" class="btn btn-sm btn-primary">Send Password</button>
      </form>
    {/if}

    <div
      bind:this={screenEl}
      data-testid="vnc-screen"
      class="flex-1 min-h-[360px] w-full overflow-hidden rounded-[10px] border border-border-subtle bg-black"
    ></div>
  {/if}
</div>
