<script lang="ts">
  import type { VncCredentials, VncCredentialType } from '../../lib/vncClient';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';

  interface Props {
    devName: string;
    requiredCreds: readonly VncCredentialType[];
    onSubmit: (creds: VncCredentials) => void;
    onCancel: () => void;
  }

  let { devName, requiredCreds, onSubmit, onCancel }: Props = $props();

  let vncUsername = $state('');
  let vncPassword = $state('');
  let vncTarget = $state('');
  let credError = $state('');

  const needsUsername = $derived(requiredCreds.includes('username'));
  const needsPassword = $derived(requiredCreds.includes('password'));
  const needsTarget = $derived(requiredCreds.includes('target'));

  function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();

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
    onSubmit(creds);
    vncPassword = '';
  }
</script>

<div class="absolute inset-0 z-10 flex items-center justify-center overflow-y-auto bg-[rgba(8,14,19,0.78)] p-4">
  <Card className="w-full max-w-[380px] shadow-overlay">
    <form class="flex flex-col gap-3" onsubmit={handleSubmit}>
      <h3 class="m-0 text-[16px] font-bold text-text">
        {needsUsername ? `Sign in to ${devName}` : `VNC Password for ${devName}`}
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
        <button type="button" class="btn max-md:min-h-[42px]" onclick={onCancel}>
          Cancel
        </button>
        <button type="submit" class="btn btn-primary max-md:min-h-[42px]">
          {needsUsername ? 'Sign In' : 'Send Password'}
        </button>
      </div>
    </form>
  </Card>
</div>
