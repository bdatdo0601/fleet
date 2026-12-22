<script lang="ts">
  import type { DeviceRecord, MobileApprovalResponse } from '../../lib/adminViews';
  import { api } from '../../lib/api';
  import { appStore } from '../../lib/stores/app.svelte';
  import Field from '../Field.svelte';
  import FilterChips from '../ui/FilterChips.svelte';
  import MobileResultPanel from './MobileResultPanel.svelte';

  type ModalMode = 'renew' | 'group';

  interface Props {
    dev: DeviceRecord;
    initialMode?: ModalMode;
    onDone?: () => void;
  }

  const BASE_GROUP_OPTIONS = ['workstation', 'mobile-admin', 'mobile-watch', 'admin', 'managed'] as const;

  const MODE_CHIPS: readonly { id: ModalMode; label: string }[] = [
    { id: 'renew', label: 'Renew Cert' },
    { id: 'group', label: 'Set Group' },
  ];

  let { dev, initialMode = 'group', onDone }: Props = $props();

  let mode = $state<ModalMode>('group');
  let group = $state('workstation');
  let hoursInput = $state<number | string | null>('');
  let passphrase = $state('');
  let submitting = $state(false);
  let mobileResult = $state<MobileApprovalResponse | null>(null);

  const groupOptions = $derived.by(() => {
    const cur = dev.group?.trim();

    if (cur && !BASE_GROUP_OPTIONS.some((opt) => opt === cur)) {
      return [cur, ...BASE_GROUP_OPTIONS];
    }

    return [...BASE_GROUP_OPTIONS];
  });

  $effect(() => {
    mode = initialMode;
    const cur = dev.group?.trim();

    if (cur) {
      group = cur;
    } else if (dev.kind === 'mobile') {
      group = 'mobile-watch';
    } else {
      group = 'workstation';
    }
  });

  function formatGroupLabel(opt: string) {
    if (opt === 'admin' || opt === 'managed') {
      return `${opt} (legacy)`;
    }

    return opt;
  }

  function parseOptionalHours(raw: number | string | null | undefined) {
    if (raw === null || raw === undefined) {
      return { ok: true as const, value: undefined };
    }

    const trimmed = String(raw).trim();

    if (!trimmed) {
      return { ok: true as const, value: undefined };
    }

    const parsed = Number(trimmed);

    if (!Number.isInteger(parsed) || parsed <= 0) {
      return { ok: false as const, value: undefined };
    }

    return { ok: true as const, value: parsed };
  }

  async function submitCertRequest(pass: string, hours: number | undefined) {
    const isRenew = mode === 'renew';

    const payload = isRenew
      ? hours !== undefined
        ? { name: dev.name, group, passphrase: pass, hours }
        : { name: dev.name, group, passphrase: pass }
      : { name: dev.name, group, passphrase: pass };

    const endpoint = isRenew ? '/v1/cert/renew' : '/v1/set-group';
    const resp = await api<MobileApprovalResponse>('POST', endpoint, payload);

    if (resp.kind === 'mobile') {
      mobileResult = resp;

      return;
    }

    const message = isRenew
      ? `Renewed certificate for ${dev.name} without revoking the previous cert`
      : `${dev.name} is now ${resp.group}; picks up cert on next sync (<= 5 min)`;

    appStore.toast(message, 'ok');
    appStore.closeModal();
    onDone?.();
  }

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    if (submitting) {
      return;
    }

    const pass = passphrase;
    passphrase = '';

    if (!pass) {
      appStore.toast('CA passphrase is required', 'warn');

      return;
    }

    const hoursResult = parseOptionalHours(hoursInput);

    if (mode === 'renew' && !hoursResult.ok) {
      appStore.toast('Lifetime hours must be a positive whole number', 'warn');

      return;
    }

    submitting = true;

    try {
      await submitCertRequest(pass, hoursResult.value);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      submitting = false;
    }
  }
</script>

<div class="grid gap-3 min-w-0">
  {#if mobileResult}
    <MobileResultPanel resp={mobileResult} {onDone} />
  {:else}
    <form class="grid gap-3 min-w-0" onsubmit={handleSubmit}>
      <FilterChips
        items={MODE_CHIPS}
        active={mode}
        ariaLabel="Certificate operation"
        onSelect={(next) => {
          mode = next;
        }}
      />

      {#if mode === 'renew'}
        <p class="m-0 text-text-soft text-[12px]">
          Deadlock-free renewal for {dev.name} ({dev.ip}, {dev.kind}). Signs a new certificate without blocklisting the previous one.
        </p>
      {:else}
        <p class="m-0 text-text-soft text-[12px]">
          Re-signs {dev.name} ({dev.ip}, {dev.kind}) and immediately blocklists its previous certificate.
        </p>
      {/if}

      <Field label={mode === 'renew' ? 'Group' : 'Target Group'}>
        {#snippet children(id)}
          <select {id} bind:value={group}>
            {#each groupOptions as opt (opt)}
              <option value={opt}>{formatGroupLabel(opt)}</option>
            {/each}
          </select>
        {/snippet}
      </Field>

      {#if mode === 'renew'}
        <Field label="Lifetime (hours, optional)" hint="Leave blank to use the server default.">
          {#snippet children(id)}
            <input
              {id}
              type="number"
              min="1"
              step="1"
              placeholder="Server default"
              bind:value={hoursInput}
            />
          {/snippet}
        </Field>
      {/if}

      <Field label="CA Passphrase">
        {#snippet children(id)}
          <input {id} type="password" autocomplete="off" placeholder="CA passphrase" bind:value={passphrase} />
        {/snippet}
      </Field>

      <div class="flex flex-wrap items-center justify-end gap-1.5">
        <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
        <button type="submit" class="btn btn-primary" disabled={submitting}>
          {mode === 'renew' ? 'Renew Certificate' : 'Re-sign Certificate'}
        </button>
      </div>
    </form>
  {/if}
</div>
