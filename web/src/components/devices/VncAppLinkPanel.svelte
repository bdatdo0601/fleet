<script lang="ts">
  import CopyButton from '../CopyButton.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';

  interface Props {
    devName: string;
    vncUrl: string;
    vncAddr: string;
    expiresAt: string;
    locking: boolean;
    onOpenBrowser: () => void;
    onLockAndClose: () => void;
  }

  let {
    devName,
    vncUrl,
    vncAddr,
    expiresAt,
    locking,
    onOpenBrowser,
    onLockAndClose,
  }: Props = $props();

  const safeHref = $derived(vncUrl.startsWith('vnc://') ? vncUrl : '');
</script>

<div class="flex flex-col gap-3 overflow-y-auto p-4 max-sm:p-3.5 max-sm:pb-[calc(18px+env(safe-area-inset-bottom))]">
  <Card className="grid gap-3">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h3 class="m-0 text-[16px] font-bold text-text">VNC App Link ({devName})</h3>
      <span class="text-[12px] text-text-soft">Expires {expiresAt}</span>
    </div>

    {#if vncAddr}
      <div class="grid gap-2 rounded-[8px] border border-border-subtle bg-code-bg px-3 py-2.5">
        <div class="text-[12px] font-semibold text-text-muted">Server Address</div>
        <code class="font-mono text-[13px] break-all text-text">{vncAddr}</code>
        <div class="flex flex-wrap items-center gap-2 pt-0.5">
          {#if safeHref}
            <a href={safeHref} class="btn btn-primary max-md:min-h-[42px]">Open VNC App</a>
          {/if}
          <CopyButton text={vncAddr} label="Copy Address" className="btn btn-sm max-md:min-h-[42px]" />
          {#if safeHref}
            <CopyButton text={safeHref} label="Copy vnc:// Link" className="btn btn-sm max-md:min-h-[42px]" />
          {/if}
        </div>
      </div>

      <AlertBanner variant="info">
        This temporary port is bound strictly to your caller Nebula IP and closes immediately on Lock or expiry.
        On Mobile Nebula, allow outbound TCP <code>5901-5999</code> to <code>group: lighthouse</code>.
      </AlertBanner>
    {:else}
      <AlertBanner variant="warn">
        No native TCP VNC listener is active for this lease. Use in-browser noVNC below, or create a new lease.
      </AlertBanner>
    {/if}

    <p class="m-0 text-[12px] text-text-soft">
      Sign in inside your VNC app (RealVNC, Jump Desktop, Screens, or macOS Screen Sharing) with your macOS short username and password.
    </p>

    <div class="flex flex-wrap items-center justify-end gap-2">
      <button type="button" class="btn max-md:min-h-[42px]" onclick={onOpenBrowser}>
        Open in Browser (noVNC)
      </button>
      <button
        type="button"
        class="btn btn-danger max-md:min-h-[42px]"
        disabled={locking}
        onclick={onLockAndClose}
      >
        {locking ? 'Locking…' : 'Lock & Close'}
      </button>
    </div>
  </Card>
</div>
