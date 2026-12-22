<script lang="ts">
  import type { Snippet } from 'svelte';
  import { appStore } from '../../lib/stores/app.svelte';
  import Field from '../Field.svelte';

  interface Props {
    name: string;
    group: string;
    replace: boolean;
    passphrase: string;
    namePlaceholder?: string;
    groupOptions?: readonly string[];
    submitLabel: string;
    submitting: boolean;
    onsubmit: (ev: SubmitEvent) => void | Promise<void>;
    beforeIdentity?: Snippet;
    afterIdentity?: Snippet;
  }

  let {
    name = $bindable(),
    group = $bindable(),
    replace = $bindable(),
    passphrase = $bindable(),
    namePlaceholder = 'e.g. office',
    groupOptions = ['workstation', 'mobile-admin', 'mobile-watch', 'managed', 'admin'],
    submitLabel,
    submitting,
    onsubmit,
    beforeIdentity,
    afterIdentity,
  }: Props = $props();

  function formatGroupLabel(opt: string) {
    if (opt === 'admin' || opt === 'managed') {
      return `${opt} (legacy)`;
    }

    return opt;
  }
</script>

<form class="grid gap-3 min-w-0" {onsubmit}>
  {#if beforeIdentity}
    {@render beforeIdentity()}
  {/if}

  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
    <Field label="Device Name">
      {#snippet children(id)}
        <input {id} type="text" placeholder={namePlaceholder} bind:value={name} />
      {/snippet}
    </Field>
    <Field label="Group">
      {#snippet children(id)}
        <select {id} bind:value={group}>
          {#each groupOptions as opt (opt)}
            <option value={opt}>{formatGroupLabel(opt)}</option>
          {/each}
        </select>
      {/snippet}
    </Field>
  </div>

  {#if afterIdentity}
    {@render afterIdentity()}
  {/if}

  <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
    <input
      type="checkbox"
      class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
      bind:checked={replace}
    />
    Replace existing device certificate (keep IP)
  </label>

  <Field label="CA Passphrase">
    {#snippet children(id)}
      <input
        {id}
        type="password"
        autocomplete="off"
        placeholder="CA passphrase"
        bind:value={passphrase}
      />
    {/snippet}
  </Field>

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={submitting}>{submitLabel}</button>
  </div>
</form>
