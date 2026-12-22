<script lang="ts">
  import { api, createAbortScope, formatDuration, relTime } from '../../lib/api';
  import { isString } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type {
    BadgeVariant,
    DeviceRecord,
    RexLeaseGrantResponse,
    RexLeaseRecord,
    RexTrustFactor,
    RexTrustResult,
    RexTrustTier,
  } from '../../lib/types';
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import CopyButton from '../CopyButton.svelte';
  import Field from '../Field.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import KeyValueList, { type KeyValueItem } from '../ui/KeyValueList.svelte';

  interface Props {
    dev: DeviceRecord;
    activeLease?: RexLeaseRecord | null;
    onDone?: () => void;
  }

  let { dev, activeLease = null, onDone }: Props = $props();

  let trust = $state<(Omit<RexTrustResult, 'factors'> & { factors: RexTrustFactor[] }) | null>(null);
  let loading = $state(true);
  let loadError = $state('');
  let reloadEpoch = $state(0);
  let ttlInput = $state<number | string | null>('');
  let submitting = $state(false);
  let locking = $state(false);
  let grant = $state<RexLeaseGrantResponse | null>(null);
  let leaseCleared = $state(false);

  const currentLease = $derived(grant?.lease ?? (leaseCleared ? null : activeLease));

  const tierMeta = $derived.by(() => {
    const tier: RexTrustTier = trust?.tier ?? 'denied';

    if (tier === 'trusted_workday') {
      return { label: 'Trusted Workday', variant: 'ok' } satisfies {
        label: string;
        variant: BadgeVariant;
      };
    }

    if (tier === 'standard') {
      return { label: 'Standard / Roaming', variant: 'info' } satisfies {
        label: string;
        variant: BadgeVariant;
      };
    }

    if (tier === 'break_glass') {
      return { label: 'Break-Glass', variant: 'warn' } satisfies {
        label: string;
        variant: BadgeVariant;
      };
    }

    return { label: 'Denied', variant: 'danger' } satisfies {
      label: string;
      variant: BadgeVariant;
    };
  });

  const maxTtlMinutes = $derived(
    trust?.max_ttl_minutes ?? Math.floor((trust?.max_ttl_sec ?? 0) / 60)
  );

  const idleTimeoutMinutes = $derived(
    trust?.idle_timeout_minutes ?? Math.floor((trust?.idle_timeout_sec ?? 0) / 60)
  );

  function parseTrustFactor(factor: RexTrustFactor | string) {
    if (!isString(factor)) {
      return factor;
    }

    const match = /^([+-]\d+):(.+)$/.exec(factor);

    if (match) {
      return {
        label: match[2].replaceAll('_', ' '),
        points: Number(match[1]),
        source: 'hub',
      } satisfies RexTrustFactor;
    }

    const capIdx = factor.indexOf(':');

    if (capIdx > 0) {
      return {
        label: factor.slice(capIdx + 1).replaceAll('_', ' '),
        points: 0,
        source: factor.slice(0, capIdx),
      } satisfies RexTrustFactor;
    }

    return { label: factor, points: 0, source: 'hub' } satisfies RexTrustFactor;
  }

  const normalizedFactors = $derived(trust?.factors ?? []);

  const loginUrl = $derived.by(() => {
    const returnTo =
      typeof window !== 'undefined'
        ? `${window.location.pathname}${window.location.search}${window.location.hash || '#devices'}`
        : '/#devices';

    return `/_fleet/auth/login?prompt=login&return_to=${encodeURIComponent(returnTo)}`;
  });

  const summaryItems = $derived.by(() => {
    if (!trust) {
      return [] satisfies KeyValueItem[];
    }

    const items: KeyValueItem[] = [
      { label: 'Target', value: `${dev.name}${dev.ip ? ` (${dev.ip})` : ''}`, mono: true },
      { label: 'Trust Score', value: `${trust.score} / 100`, mono: true },
      { label: 'Max TTL', value: `${maxTtlMinutes}m`, mono: true },
      { label: 'Idle Timeout', value: `${idleTimeoutMinutes}m`, mono: true },
    ];

    if (trust.require_fresh_auth_sec && trust.require_fresh_auth_sec > 0) {
      items.push({
        label: 'Fresh Auth Max Age',
        value: formatDuration(trust.require_fresh_auth_sec),
        mono: true,
      });
    }

    return items;
  });

  const activeLeaseItems = $derived.by(() => {
    if (!currentLease) {
      return [] satisfies KeyValueItem[];
    }

    return [
      { label: 'Lease ID', value: currentLease.id, mono: true },
      { label: 'Caller', value: `${currentLease.caller_device} (${currentLease.caller_ip})`, mono: true },
      { label: 'Auth Mode', value: currentLease.auth_mode, mono: true },
      { label: 'Trust Score', value: `${currentLease.trust_score} / 100 (${currentLease.trust_tier})`, mono: true },
      { label: 'Expires', value: currentLease.expires_at, mono: true },
      { label: 'Idle Timeout', value: formatDuration(currentLease.idle_timeout_sec), mono: true },
      { label: 'Last Activity', value: relTime(currentLease.last_activity_at) },
    ] satisfies KeyValueItem[];
  });

  async function fetchTrust(target: string, signal: AbortSignal) {
    loading = true;
    loadError = '';

    try {
      const res = await api<RexTrustResult>(
        'GET',
        `/v1/rex/trust?target=${encodeURIComponent(target)}`,
        undefined,
        { signal }
      );

      if (signal.aborted) {
        return;
      }

      trust = { ...res, factors: res.factors.map(parseTrustFactor) };
      const ttlMins = res.max_ttl_minutes ?? Math.floor((res.max_ttl_sec ?? 0) / 60);
      ttlInput = ttlMins > 0 ? ttlMins : '';
      loading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === 'AbortError') || signal.aborted) {
        return;
      }

      loadError = err instanceof Error ? err.message : String(err);
      loading = false;
    }
  }

  $effect(() => {
    const target = dev.name;
    const _epoch = reloadEpoch;
    void _epoch;
    const scope = createAbortScope();
    void fetchTrust(target, scope.signal);

    return scope.dispose;
  });

  function formatPoints(points: number) {
    return points > 0 ? `+${points}` : String(points);
  }

  async function handleUnlock() {
    if (!trust?.allowed || submitting) {
      return;
    }

    const trimmed = ttlInput === null || ttlInput === undefined ? '' : String(ttlInput).trim();
    const parsedTtl = trimmed ? Number(trimmed) : maxTtlMinutes;

    if (!Number.isInteger(parsedTtl) || parsedTtl <= 0) {
      appStore.toast('TTL must be a positive whole number of minutes', 'warn');

      return;
    }

    if (maxTtlMinutes > 0 && parsedTtl > maxTtlMinutes) {
      appStore.toast(`TTL cannot exceed ${maxTtlMinutes} minutes for this trust tier`, 'warn');

      return;
    }

    submitting = true;

    try {
      const res = await api<RexLeaseGrantResponse>('POST', '/v1/rex/leases', {
        target_device: dev.name,
        ttl_minutes: parsedTtl,
      });

      grant = res;
      leaseCleared = false;
      appStore.toast(`Unlocked Rex for ${dev.name}`, 'ok');
      onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      submitting = false;
    }
  }

  async function handleLock() {
    const lease = currentLease;

    if (!lease || locking) {
      return;
    }

    locking = true;

    try {
      await api('DELETE', `/v1/rex/leases/${encodeURIComponent(lease.id)}`);
      grant = null;
      leaseCleared = true;
      appStore.toast(`Locked Rex on ${dev.name}`, 'ok');
      appStore.closeModal();
      onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      locking = false;
    }
  }
</script>

<div class="grid gap-3 min-w-0">
  {#if loading}
    <EmptyState description={`Evaluating Rex trust score for ${dev.name}…`} />
  {:else if loadError}
    <AlertBanner variant="danger" role="alert">
      {loadError}
      {#snippet actions()}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            reloadEpoch += 1;
          }}
        >
          Retry
        </button>
      {/snippet}
    </AlertBanner>
  {:else if trust}
    <Card className="grid gap-2.5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex flex-wrap items-center gap-2 min-w-0">
          <span class="font-mono text-[20px] font-bold text-text">{trust.score}</span>
          <span class="text-[12px] text-text-soft">/ 100</span>
          <Badge text={tierMeta.label} variant={tierMeta.variant} />
        </div>
        {#if currentLease}
          <Badge text="Rex unlocked" variant="ok" />
        {/if}
      </div>
      <KeyValueList items={summaryItems} />
    </Card>

    {#if grant}
      <AlertBanner variant="ok" role="status">
        <div class="grid gap-1.5 min-w-0">
          <div>
            Rex access granted for <strong>{dev.name}</strong> until
            <span class="font-mono text-[12px]">{grant.lease.expires_at}</span>.
          </div>
          <div class="flex flex-wrap items-center gap-2 min-w-0">
            <span class="font-mono text-[12px] break-all">{grant.rex_url}</span>
            <CopyButton text={grant.rex_url} label="Copy URL" />
          </div>
          <div class="text-[12px]">
            Copy and open this URL in the Rex app (mode: <span class="font-mono">{grant.lease.auth_mode}</span>).
            Browser requests to Rex endpoints are blocked by design.
          </div>
        </div>
      </AlertBanner>
    {:else if currentLease}
      <Card className="grid gap-2">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3 class="m-0 text-[13px] font-semibold text-text">Active Rex Lease</h3>
          <Badge text="unlocked" variant="ok" />
        </div>
        <KeyValueList items={activeLeaseItems} />
      </Card>
    {/if}

    {#if trust.require_prompt_login}
      <AlertBanner variant="warn" role="alert">
        Fresh Passkey confirmation is required before unlocking Rex on {dev.name}.
        {#snippet actions()}
          <a href={loginUrl} class="btn btn-sm">Confirm with Passkey</a>
        {/snippet}
      </AlertBanner>
    {/if}

    {#if trust.reasons && trust.reasons.length > 0}
      <AlertBanner variant={trust.allowed ? 'warn' : 'danger'} role="alert">
        <ul class="m-0 pl-4 grid gap-0.5 text-[12.5px]">
          {#each trust.reasons as reason (reason)}
            <li>{reason}</li>
          {/each}
        </ul>
      </AlertBanner>
    {/if}

    {#if normalizedFactors.length > 0}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS} aria-label="Trust factor breakdown">
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Factor</th>
              <th class={TABLE_TH_CLS}>Source</th>
              <th class={TABLE_TH_CLS}>Points</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each normalizedFactors as factor, i (`${i}:${factor.label}`)}
              <tr class={TABLE_TR_CLS}>
                <td data-label="Factor" class={TABLE_TD_CLS}>{factor.label}</td>
                <td data-label="Source" class={`font-mono text-[12px] text-text-soft ${TABLE_TD_CLS}`}>
                  {factor.source || '-'}
                </td>
                <td data-label="Points" class={`font-mono text-[12px] ${TABLE_TD_CLS}`}>
                  <Badge
                    text={formatPoints(factor.points)}
                    variant={factor.points > 0 ? 'ok' : factor.points < 0 ? 'danger' : 'neutral'}
                  />
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <EmptyState description="No trust factors reported." />
    {/if}

    {#if trust.allowed && !grant}
      <Field label="Lease TTL (minutes)" hint={`Maximum ${maxTtlMinutes} minutes for ${tierMeta.label}.`}>
        {#snippet children(id)}
          <input
            {id}
            type="number"
            min="1"
            max={maxTtlMinutes > 0 ? maxTtlMinutes : undefined}
            step="1"
            bind:value={ttlInput}
          />
        {/snippet}
      </Field>
    {/if}
  {/if}

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    {#if currentLease}
      <button type="button" class="btn btn-danger" disabled={locking} onclick={() => void handleLock()}>
        {locking ? 'Locking…' : 'Lock Rex'}
      </button>
    {/if}
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>
      {grant ? 'Done' : 'Cancel'}
    </button>
    {#if trust && !grant}
      <button
        type="button"
        class="btn btn-primary"
        disabled={submitting || !trust.allowed}
        onclick={() => void handleUnlock()}
      >
        {submitting ? 'Unlocking…' : 'Unlock Rex'}
      </button>
    {/if}
  </div>
</div>
