<script lang="ts">
  import { onDestroy, untrack } from 'svelte';
  import { api, createAbortScope } from '../../lib/api';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { DeviceRecord, RexLeaseRecord, RexTrustResult } from '../../lib/types';
  import {
    createVncRfbClient,
    type VncCredentials,
    type VncCredentialType,
    type VncEndpointInfo,
    type VncRfbClient,
  } from '../../lib/vncClient';
  import Badge from '../Badge.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import VncAppLinkPanel from './VncAppLinkPanel.svelte';
  import VncCredentialsOverlay from './VncCredentialsOverlay.svelte';
  import VncToolbar from './VncToolbar.svelte';

  interface Props {
    dev: DeviceRecord;
    initialLease?: RexLeaseRecord | null;
    initialVncEndpoint?: VncEndpointInfo | null;
    vncOnline?: boolean;
    onChanged?: () => void;
  }

  let {
    dev,
    initialLease = null,
    initialVncEndpoint = null,
    vncOnline = true,
    onChanged,
  }: Props = $props();

  let trust = $state<RexTrustResult | null>(null);
  let trustLoading = $state(true);
  let trustError = $state('');
  let ttlMinutes = $state('30');
  let unlocking = $state(false);
  let locking = $state(false);
  let activeLease = $state<RexLeaseRecord | null>(null);
  let vncEndpoint = $state<VncEndpointInfo | null>(null);
  let launchMode = $state<'browser' | 'app'>('browser');
  let wsPath = $state('');
  let containerEl = $state<HTMLDivElement | null>(null);
  let screenEl = $state<HTMLDivElement | null>(null);
  let connState = $state<'idle' | 'connecting' | 'connected' | 'disconnected' | 'error'>('idle');
  let statusMsg = $state('');
  let desktopName = $state('');
  let remoteClipboard = $state('');
  let viewMode = $state<'fit' | 'pan' | 'mouse'>('fit');
  let viewOnly = $state(false);
  let requiredCreds = $state<VncCredentialType[]>([]);
  let connectNonce = $state(0);
  let fullscreenActive = $state(false);
  let rfb = $state.raw<VncRfbClient | null>(null);
  let connectedKey = '';

  const canFullscreen = $derived(
    typeof document !== 'undefined' && Boolean(document.fullscreenEnabled)
  );

  const maxAllowedTTL = $derived(Math.min(Math.max(trust?.max_ttl_minutes ?? 60, 30), 60));

  const passkeyLoginHref = $derived(
    `/_fleet/auth/login?prompt=login&return_to=${encodeURIComponent(window.location.pathname + window.location.hash)}`
  );

  $effect(() => {
    if (initialLease && !activeLease && initialLease.auth_mode === 'oidc_session') {
      activeLease = initialLease;
      vncEndpoint = initialVncEndpoint;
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
    if (typeof document === 'undefined') {
      return;
    }

    const onFullscreenChange = () => {
      fullscreenActive = Boolean(containerEl && document.fullscreenElement === containerEl);
    };

    document.addEventListener('fullscreenchange', onFullscreenChange);

    return () => {
      document.removeEventListener('fullscreenchange', onFullscreenChange);
    };
  });

  $effect(() => {
    if (!rfb) {
      return;
    }

    rfb.scaleViewport = viewMode === 'fit';
    rfb.clipViewport = viewMode !== 'fit';
    rfb.dragViewport = viewMode === 'pan';
    rfb.showDotCursor = true;
    rfb.viewOnly = viewOnly;
    rfb.resizeSession = false;
  });

  function teardownRfb() {
    const cur = rfb;

    rfb = null;
    connectedKey = '';

    if (cur) {
      try {
        cur.disconnect();
      } catch {
        connState = 'disconnected';
      }
    }
  }

  function attachRfbClient(client: VncRfbClient) {
    rfb = client;
    untrack(() => {
      client.scaleViewport = viewMode === 'fit';
      client.clipViewport = viewMode !== 'fit';
      client.dragViewport = viewMode === 'pan';
      client.showDotCursor = true;
      client.viewOnly = viewOnly;
      client.resizeSession = false;
    });

    client.addEventListener('connect', () => {
      if (rfb !== client) {
        return;
      }

      connState = 'connected';
      requiredCreds = [];
      statusMsg = '';
    });

    client.addEventListener('disconnect', (ev) => {
      if (rfb !== client) {
        return;
      }

      requiredCreds = [];

      if (connState !== 'error') {
        connState = 'disconnected';

        if (!(ev.detail.clean || statusMsg)) {
          statusMsg = 'Connection closed unexpectedly. Tap Reconnect to resume this lease.';
        }
      }
    });

    client.addEventListener('credentialsrequired', (ev) => {
      if (rfb !== client) {
        return;
      }

      requiredCreds = ev.detail.types.length > 0 ? ev.detail.types : ['password'];
      connState = 'connecting';
      statusMsg = '';
    });

    client.addEventListener('securityfailure', (ev) => {
      if (rfb !== client) {
        return;
      }

      const reason = ev.detail.reason ? ` (${ev.detail.reason})` : '';

      requiredCreds = [];
      connState = 'error';
      statusMsg = `Authentication failed${reason}. Check your macOS username/password and ensure Screen Sharing or Remote Management allows this user.`;
    });

    client.addEventListener('clipboard', (ev) => {
      if (rfb === client) {
        remoteClipboard = ev.detail.text;
      }
    });

    client.addEventListener('desktopname', (ev) => {
      if (rfb === client) {
        desktopName = ev.detail.name;
      }
    });
  }

  $effect(() => {
    const lease = activeLease;
    const host = screenEl;
    const nonce = connectNonce;
    const mode = launchMode;
    const path = wsPath || (lease ? `/v1/vnc/ws?lease_id=${encodeURIComponent(lease.id)}` : '');
    const key = lease ? `${lease.id}:${nonce}` : '';

    if (mode !== 'browser' || !(lease && host && path) || connectedKey === key) {
      return;
    }

    connectedKey = key;
    connState = 'connecting';
    statusMsg = '';
    requiredCreds = [];

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsUrl = `${proto}//${window.location.host}${path}`;
    let cancelled = false;

    void createVncRfbClient(host, wsUrl).then(
      (client) => {
        if (cancelled) {
          try {
            client.disconnect();
          } catch {
            return;
          }

          return;
        }

        attachRfbClient(client);
      },
      (err) => {
        if (cancelled) {
          return;
        }

        connState = 'error';
        statusMsg = err instanceof Error ? err.message : String(err);
      }
    );

    return () => {
      cancelled = true;
      teardownRfb();
    };
  });

  onDestroy(teardownRfb);

  async function handleUnlock(mode: 'browser' | 'app' = 'browser') {
    if (unlocking) {
      return;
    }

    unlocking = true;
    statusMsg = '';

    try {
      const requested = Math.min(Math.max(Number(ttlMinutes) || 30, 5), maxAllowedTTL);

      const res = await api<{
        lease: RexLeaseRecord;
        ws_path: string;
        vnc_url?: string;
        vnc_addr?: string;
        vnc_port?: number;
      }>('POST', '/v1/vnc/leases', {
        target_device: dev.name,
        ttl_minutes: requested,
        auth_mode: 'oidc_session',
      });

      launchMode = mode;
      vncEndpoint =
        res.vnc_url && res.vnc_addr && res.vnc_port
          ? { vnc_url: res.vnc_url, vnc_addr: res.vnc_addr, vnc_port: res.vnc_port }
          : null;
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

  function handleSubmitCredentials(creds: VncCredentials) {
    if (!rfb) {
      return;
    }

    rfb.sendCredentials(creds);
    requiredCreds = [];
    rfb.focus();
  }

  function handleReconnect() {
    teardownRfb();
    statusMsg = '';
    requiredCreds = [];
    connectNonce += 1;
  }

  async function handleToggleFullscreen() {
    if (!(containerEl && canFullscreen)) {
      return;
    }

    try {
      if (document.fullscreenElement === containerEl) {
        await document.exitFullscreen();
      } else {
        await containerEl.requestFullscreen();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : 'Fullscreen failed', 'error');
    }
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

<div bind:this={containerEl} class="flex h-full min-h-0 min-w-0 flex-col bg-surface">
  {#if !activeLease}
    <div class="flex flex-col gap-3 overflow-y-auto p-4 max-sm:p-3.5 max-sm:pb-[calc(18px+env(safe-area-inset-bottom))]">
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
            <a class="ml-1 font-semibold underline" href={passkeyLoginHref}>Confirm with Passkey</a>
          </AlertBanner>
        {/if}
        {#if statusMsg}
          <AlertBanner variant="danger" role="alert">{statusMsg}</AlertBanner>
        {/if}
        <div class="flex flex-wrap items-end gap-2">
          <label class="flex flex-col gap-1 text-[12px] font-semibold text-text-muted">
            Lease Duration
            <select bind:value={ttlMinutes} disabled={!trust.allowed} class="max-md:min-h-[42px] max-md:text-[16px]">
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
            class="btn btn-primary max-md:min-h-[42px]"
            disabled={!(trust.allowed && vncOnline) || unlocking}
            onclick={() => void handleUnlock('browser')}
          >
            {unlocking ? 'Unlocking…' : 'Unlock & Open VNC'}
          </button>
          <button
            type="button"
            class="btn max-md:min-h-[42px]"
            disabled={!(trust.allowed && vncOnline) || unlocking}
            onclick={() => void handleUnlock('app')}
          >
            Unlock for VNC App
          </button>
        </div>
        <p class="m-0 text-[12px] text-text-soft">
          Browser login supports macOS username and password (ARD) or a VNC password.
          Use <strong>Unlock for VNC App</strong> for a tablet <code>vnc://</code> link, or run <code>fleet vnc connect {dev.name}</code> on a Mac.
        </p>
      {/if}
    </div>
  {:else if launchMode === 'app'}
    <VncAppLinkPanel
      devName={dev.name}
      vncUrl={vncEndpoint?.vnc_url ?? ''}
      vncAddr={vncEndpoint?.vnc_addr ?? ''}
      expiresAt={activeLease.expires_at}
      {locking}
      onOpenBrowser={() => {
        launchMode = 'browser';
      }}
      onLockAndClose={() => void handleLockAndClose()}
    />
  {:else}
    <VncToolbar
      {connState}
      {desktopName}
      expiresAt={activeLease.expires_at}
      {viewMode}
      {viewOnly}
      {fullscreenActive}
      {canFullscreen}
      {locking}
      {remoteClipboard}
      {rfb}
      vncUrl={vncEndpoint?.vnc_url ?? ''}
      onSetViewMode={(mode) => {
        viewMode = mode;
      }}
      onToggleViewOnly={() => {
        viewOnly = !viewOnly;
      }}
      onToggleFullscreen={() => void handleToggleFullscreen()}
      onShowAppLink={() => {
        teardownRfb();
        launchMode = 'app';
      }}
      onReconnect={handleReconnect}
      onLockAndClose={() => void handleLockAndClose()}
    />

    <div class="relative min-h-0 flex-1 overflow-hidden bg-black">
      <div
        bind:this={screenEl}
        data-testid="vnc-screen"
        class="h-full w-full overflow-hidden bg-black touch-none select-none"
      ></div>

      {#if requiredCreds.length > 0}
        <VncCredentialsOverlay
          devName={dev.name}
          {requiredCreds}
          onSubmit={handleSubmitCredentials}
          onCancel={() => void handleLockAndClose()}
        />
      {:else if connState === 'error' || (connState === 'disconnected' && statusMsg)}
        <div class="absolute inset-0 z-10 flex items-center justify-center overflow-y-auto bg-[rgba(8,14,19,0.78)] p-4">
          <Card className="w-full max-w-[420px] shadow-overlay">
            <div class="flex flex-col gap-3">
              <AlertBanner variant={connState === 'error' ? 'danger' : 'warn'} role="alert">
                {statusMsg || 'Disconnected from remote screen.'}
              </AlertBanner>
              <div class="flex flex-wrap items-center justify-end gap-2">
                <button type="button" class="btn btn-danger max-md:min-h-[42px]" disabled={locking} onclick={() => void handleLockAndClose()}>
                  Lock &amp; Close
                </button>
                <button type="button" class="btn btn-primary max-md:min-h-[42px]" onclick={handleReconnect}>
                  Try Again
                </button>
              </div>
            </div>
          </Card>
        </div>
      {/if}
    </div>
  {/if}
</div>
