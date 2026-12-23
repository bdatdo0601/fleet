<script lang="ts">
  import { onDestroy, untrack } from 'svelte';
  import { api, createAbortScope } from '../../lib/api';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { DeviceRecord, RexLeaseRecord, RexTrustResult } from '../../lib/types';
  import {
    createVncRfbClient,
    type VncCredentials,
    type VncCredentialType,
    type VncRfbClient,
  } from '../../lib/vncClient';
  import Badge from '../Badge.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import VncToolbar from './VncToolbar.svelte';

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
  let containerEl = $state<HTMLDivElement | null>(null);
  let screenEl = $state<HTMLDivElement | null>(null);
  let connState = $state<'idle' | 'connecting' | 'connected' | 'disconnected' | 'error'>('idle');
  let statusMsg = $state('');
  let desktopName = $state('');
  let remoteClipboard = $state('');
  let viewMode = $state<'fit' | 'pan' | 'mouse'>('fit');
  let viewOnly = $state(false);
  let requiredCreds = $state<VncCredentialType[]>([]);
  let vncUsername = $state('');
  let vncPassword = $state('');
  let vncTarget = $state('');
  let credError = $state('');
  let connectNonce = $state(0);
  let fullscreenActive = $state(false);
  let rfb = $state.raw<VncRfbClient | null>(null);
  let connectedKey = '';

  const canFullscreen = $derived(
    typeof document !== 'undefined' && Boolean(document.fullscreenEnabled)
  );

  const needsUsername = $derived(requiredCreds.includes('username'));
  const needsPassword = $derived(requiredCreds.includes('password'));
  const needsTarget = $derived(requiredCreds.includes('target'));

  const maxAllowedTTL = $derived(Math.min(Math.max(trust?.max_ttl_minutes ?? 60, 15), 60));

  const passkeyLoginHref = $derived(
    `/_fleet/auth/login?prompt=login&return_to=${encodeURIComponent(window.location.pathname + window.location.hash)}`
  );

  $effect(() => {
    if (initialLease && !activeLease && initialLease.auth_mode === 'oidc_session') {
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

  $effect(() => {
    const lease = activeLease;
    const host = screenEl;
    const nonce = connectNonce;
    const path = wsPath || (lease ? `/v1/vnc/ws?lease_id=${encodeURIComponent(lease.id)}` : '');
    const key = lease ? `${lease.id}:${nonce}` : '';

    if (!(lease && host && path) || connectedKey === key) {
      return;
    }

    connectedKey = key;
    connState = 'connecting';
    statusMsg = '';
    credError = '';
    requiredCreds = [];

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsUrl = `${proto}//${window.location.host}${path}`;

    try {
      const client = createVncRfbClient(host, wsUrl);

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
        credError = '';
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
        credError = '';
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

  function handleSubmitCredentials(ev: SubmitEvent) {
    ev.preventDefault();

    if (!rfb) {
      return;
    }

    const creds: VncCredentials = {};

    if (needsUsername) {
      const user = vncUsername.trim();

      if (!user) {
        credError = 'Enter your macOS username.';

        return;
      }

      creds.username = user;
    }

    if (needsPassword) {
      if (!vncPassword) {
        credError = 'Enter your password.';

        return;
      }

      creds.password = vncPassword;
    }

    if (needsTarget) {
      const target = vncTarget.trim();

      if (!target) {
        credError = 'Enter the target session.';

        return;
      }

      creds.target = target;
    }

    credError = '';
    rfb.sendCredentials(creds);
    vncPassword = '';
    requiredCreds = [];
    rfb.focus();
  }

  function handleReconnect() {
    teardownRfb();
    statusMsg = '';
    credError = '';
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
            onclick={() => void handleUnlock()}
          >
            {unlocking ? 'Unlocking…' : 'Unlock & Open VNC'}
          </button>
        </div>
        <p class="m-0 text-[12px] text-text-soft">
          Browser login supports macOS username and password (ARD) or a VNC password. Native macOS Screen Sharing is also available via <code>fleet vnc connect {dev.name}</code>.
        </p>
      {/if}
    </div>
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
      onSetViewMode={(mode) => {
        viewMode = mode;
      }}
      onToggleViewOnly={() => {
        viewOnly = !viewOnly;
      }}
      onToggleFullscreen={() => void handleToggleFullscreen()}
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
        <div class="absolute inset-0 z-10 flex items-center justify-center overflow-y-auto bg-[rgba(8,14,19,0.78)] p-4">
          <Card className="w-full max-w-[380px] shadow-overlay">
            <form class="flex flex-col gap-3" onsubmit={handleSubmitCredentials}>
              <h3 class="m-0 text-[16px] font-bold text-text">
                {needsUsername ? `Sign in to ${dev.name}` : `VNC Password for ${dev.name}`}
              </h3>
              <p class="m-0 text-[12px] text-text-soft">
                {needsUsername
                  ? 'Enter your macOS account username and password.'
                  : 'Enter the Screen Sharing VNC password.'}
              </p>

              {#if credError}
                <AlertBanner variant="danger" role="alert">{credError}</AlertBanner>
              {/if}

              {#if needsUsername}
                <label class="flex flex-col gap-1 text-[12px] font-semibold text-text-muted" for="vnc-username-input">
                  Username
                  <input
                    id="vnc-username-input"
                    type="text"
                    autocomplete="username"
                    autocapitalize="none"
                    autocorrect="off"
                    spellcheck={false}
                    bind:value={vncUsername}
                    placeholder="macOS short username"
                    class="min-h-[42px] text-[16px]"
                  />
                </label>
              {/if}

              {#if needsPassword}
                <label class="flex flex-col gap-1 text-[12px] font-semibold text-text-muted" for="vnc-password-input">
                  Password
                  <input
                    id="vnc-password-input"
                    type="password"
                    autocomplete="current-password"
                    bind:value={vncPassword}
                    placeholder={needsUsername ? 'macOS password' : 'Screen Sharing VNC password'}
                    class="min-h-[42px] text-[16px]"
                  />
                </label>
              {/if}

              {#if needsTarget}
                <label class="flex flex-col gap-1 text-[12px] font-semibold text-text-muted" for="vnc-target-input">
                  Target
                  <input
                    id="vnc-target-input"
                    type="text"
                    bind:value={vncTarget}
                    placeholder="Target session"
                    class="min-h-[42px] text-[16px]"
                  />
                </label>
              {/if}

              <div class="flex flex-wrap items-center justify-end gap-2 pt-1">
                <button type="button" class="btn max-md:min-h-[42px]" onclick={() => void handleLockAndClose()}>
                  Cancel
                </button>
                <button type="submit" class="btn btn-primary max-md:min-h-[42px]">
                  {needsUsername ? 'Sign In' : 'Send Password'}
                </button>
              </div>
            </form>
          </Card>
        </div>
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
