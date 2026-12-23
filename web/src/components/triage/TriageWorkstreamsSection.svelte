<script lang="ts">
  import { onMount } from 'svelte';
  import {
    archiveWorkstream,
    fetchWorkstreams,
    mergeWorkstreams,
    updateWorkstream,
    upsertWorkstream,
  } from '../../lib/chat/briefingWorkstreamsApi';
  import { readErrorMessage } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { BriefingWorkstream } from '../../lib/triageTypes';
  import { INPUT_CLS, SELECT_CLS } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';

  interface Props {
    refreshNonce?: number;
    onChanged?: () => void;
  }

  let { refreshNonce = 0, onChanged }: Props = $props();

  let workstreams = $state<BriefingWorkstream[]>([]);
  let loading = $state(false);
  let errorMsg = $state('');
  let label = $state('');
  let description = $state('');
  let reposInput = $state('');
  let keywordsInput = $state('');
  let bias = $state<'boost' | 'normal' | 'quiet'>('normal');
  let saving = $state(false);

  async function load() {
    loading = true;
    errorMsg = '';

    try {
      const res = await fetchWorkstreams(false);
      workstreams = Array.isArray(res?.workstreams) ? res.workstreams : [];
    } catch (err) {
      errorMsg = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  function splitCSV(raw: string) {
    return raw
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);
  }

  async function createWS(ev: Event) {
    ev.preventDefault();

    if (!label.trim() || saving) {
      return;
    }

    saving = true;
    errorMsg = '';

    try {
      await upsertWorkstream({
        label: label.trim(),
        description: description.trim(),
        priority_bias: bias,
        match_rules: {
          repos: splitCSV(reposInput),
          keywords: splitCSV(keywordsInput),
        },
      });
      label = '';
      description = '';
      reposInput = '';
      keywordsInput = '';
      bias = 'normal';
      appStore.toast('Workstream saved', 'ok');
      await load();
      onChanged?.();
    } catch (err) {
      errorMsg = readErrorMessage(err);
    } finally {
      saving = false;
    }
  }

  async function togglePin(ws: BriefingWorkstream) {
    try {
      await updateWorkstream(ws.key, { label: ws.label, pinned: !ws.pinned });
      await load();
      onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    }
  }

  async function mergeInto(sourceKey: string, targetKey: string) {
    if (!targetKey || sourceKey === targetKey) {
      return;
    }

    try {
      await mergeWorkstreams(sourceKey, targetKey);
      appStore.toast(`Merged ${sourceKey} → ${targetKey}`, 'ok');
      await load();
      onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    }
  }

  async function doArchive(key: string) {
    try {
      await archiveWorkstream(key, false);
      appStore.toast(`Archived ${key}`, 'ok');
      await load();
      onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    }
  }

  $effect(() => {
    void refreshNonce;
    void load();
  });

  onMount(() => {
    void load();
  });
</script>

<div class="flex flex-col gap-3 min-w-0">
  {#if errorMsg}
    <AlertBanner variant="danger">{errorMsg}</AlertBanner>
  {/if}

  <Card padding="compact">
    <form class="flex flex-col gap-2.5 text-xs" onsubmit={(ev) => void createWS(ev)}>
      <div class="font-semibold text-text">Add or Update Workstream</div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-2">
        <input class={INPUT_CLS} type="text" placeholder="Label (e.g. Recruiting)" bind:value={label} />
        <input class={INPUT_CLS} type="text" placeholder="Scope hint for triage LLM" bind:value={description} />
        <input class={INPUT_CLS} type="text" placeholder="Repos (comma-separated, e.g. org/repo)" bind:value={reposInput} />
        <input class={INPUT_CLS} type="text" placeholder="Keywords (comma-separated)" bind:value={keywordsInput} />
      </div>
      <div class="flex flex-wrap items-center justify-between gap-2">
        <select class={`${SELECT_CLS} w-auto`} bind:value={bias} aria-label="Priority bias">
          <option value="boost">Priority bias: Boost</option>
          <option value="normal">Priority bias: Normal</option>
          <option value="quiet">Priority bias: Quiet</option>
        </select>
        <button type="submit" class="btn btn-sm btn-primary" disabled={saving || !label.trim()}>
          {saving ? 'Saving…' : 'Save workstream'}
        </button>
      </div>
    </form>
  </Card>

  <Card padding="compact" className="flex flex-col gap-2">
    <div class="font-semibold text-xs text-text">Active Workstreams ({workstreams.length})</div>
    {#if loading && workstreams.length === 0}
      <div class="text-xs text-text-soft py-2">Loading workstreams…</div>
    {:else if workstreams.length === 0}
      <div class="text-xs text-text-soft py-2">No custom workstreams yet. Repo workstreams are created automatically on arrival.</div>
    {:else}
      <div class="flex flex-col divide-y divide-border-subtle">
        {#each workstreams as ws (ws.key)}
          <div class="py-2 flex flex-wrap items-center justify-between gap-2 text-xs min-w-0">
            <div class="min-w-0 flex-1 flex flex-col gap-0.5">
              <div class="flex flex-wrap items-center gap-1.5">
                <span class="font-semibold text-text">{ws.label}</span>
                <span class="font-mono text-[10.5px] text-text-soft">{ws.key}</span>
                <Badge text={ws.origin} variant="neutral" />
                {#if ws.priority_bias !== 'normal'}
                  <Badge text={ws.priority_bias} variant={ws.priority_bias === 'boost' ? 'info' : 'neutral'} />
                {/if}
                {#if ws.pinned}
                  <Badge text="Pinned" variant="info" />
                {/if}
              </div>
              {#if ws.description}
                <div class="text-[11px] text-text-muted truncate">{ws.description}</div>
              {/if}
            </div>
            <div class="flex flex-wrap items-center gap-1 shrink-0">
              <button type="button" class="btn btn-sm" onclick={() => void togglePin(ws)}>
                {ws.pinned ? 'Unpin' : 'Pin'}
              </button>
              {#if workstreams.length > 1}
                <select
                  class={`${SELECT_CLS} text-[11px] py-0.5 w-auto`}
                  aria-label={`Merge ${ws.label} into`}
                  value=""
                  onchange={(ev) => {
                    const el = ev.currentTarget as HTMLSelectElement;
                    const dst = el.value;
                    el.value = '';
                    void mergeInto(ws.key, dst);
                  }}
                >
                  <option value="">Merge into…</option>
                  {#each workstreams.filter((o) => o.key !== ws.key) as other (other.key)}
                    <option value={other.key}>{other.label}</option>
                  {/each}
                </select>
              {/if}
              <button type="button" class="btn btn-sm" onclick={() => void doArchive(ws.key)}>Archive</button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </Card>
</div>
