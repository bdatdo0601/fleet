<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import type { DoctorReport } from "../../lib/chat/settingsTypes";
  import {
    callStatusBadgeVariant,
    formatMs,
    formatUsd,
    healthBadgeVariant,
    type InferenceCallRecord,
    type OperationalHealth,
  } from "../../lib/telemetry";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";

  interface Props {
    health: OperationalHealth;
    failedCalls: InferenceCallRecord[];
  }

  let { health, failedCalls }: Props = $props();

  let doctorLoading = $state(false);
  let doctorError = $state("");
  let doctorReport = $state<DoctorReport | null>(null);

  const capRatio = $derived(
    health.daily_soft_cap_usd > 0
      ? Math.min(1, Math.max(0, health.daily_spend_usd / health.daily_soft_cap_usd))
      : 0,
  );

  async function runDoctor() {
    doctorLoading = true;
    doctorError = "";

    try {
      doctorReport = await api<DoctorReport>("GET", "/v1/assistant/doctor");
    } catch (err) {
      doctorError = err instanceof Error ? err.message : String(err);
    } finally {
      doctorLoading = false;
    }
  }
</script>

<div class="flex flex-col gap-4">
  <AlertBanner
    variant={health.status === "healthy" ? "ok" : health.status === "degraded" ? "warn" : "danger"}
    role="status"
  >
    <div class="flex flex-wrap items-center gap-2">
      <Badge text={health.status.toUpperCase()} variant={healthBadgeVariant(health.status)} />
      <span class="font-medium">{health.summary || "Operational status checked"}</span>
    </div>
    {#if health.daily_soft_cap_usd > 0}
      <div class="flex items-center gap-2 text-[12px]">
        <span class="font-mono">{formatUsd(health.daily_spend_usd)} / {formatUsd(health.daily_soft_cap_usd)} daily cap</span>
        <svg viewBox="0 0 80 8" class="h-2 w-20 rounded-full bg-surface-alt" aria-hidden="true">
          <rect
            x="0"
            y="0"
            width={Math.round(capRatio * 80)}
            height="8"
            rx="4"
            fill={capRatio >= 1 ? "var(--danger-text)" : capRatio >= 0.75 ? "var(--warn-text)" : "var(--ok-text)"}
          />
        </svg>
      </div>
    {/if}
  </AlertBanner>

  <Section title="Subsystem Health" subtitle="Live operational status across inference providers, memory workers, and assistant daemon">
    {#snippet actions()}
      <button type="button" class="btn btn-sm" disabled={doctorLoading} onclick={() => void runDoctor()}>
        {doctorLoading ? "Running Doctor…" : "Run Doctor Checks"}
      </button>
    {/snippet}

    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(240px,100%),1fr))] gap-3">
      {#each health.subsystems as sub (sub.name)}
        <Card>
          <div class="mb-1.5 flex items-center justify-between gap-2">
            <h3 class="m-0 text-[13.5px] font-semibold text-text">{sub.name}</h3>
            <Badge text={sub.status} variant={healthBadgeVariant(sub.status)} />
          </div>
          {#if sub.metric}
            <div class="mb-1 font-mono text-[18px] font-bold text-text">{sub.metric}</div>
          {/if}
          <p class="m-0 text-[12px] text-text-soft">{sub.detail}</p>
        </Card>
      {/each}
    </div>
  </Section>

  {#if doctorError}
    <AlertBanner variant="danger" role="alert">Doctor check failed: {doctorError}</AlertBanner>
  {/if}

  {#if doctorReport && (doctorReport.checks || []).length > 0}
    <Section title="Doctor Probe Results">
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(260px,100%),1fr))] gap-2.5">
        {#each doctorReport.checks || [] as chk (chk.name)}
          <Card>
            <div class="mb-1 flex items-center justify-between gap-2">
              <span class="font-mono text-[12.5px] font-semibold text-text">{chk.name}</span>
              <Badge text={chk.status} variant={healthBadgeVariant(chk.status)} />
            </div>
            {#if chk.detail}
              <p class="m-0 text-[12px] text-text-muted">{chk.detail}</p>
            {/if}
            {#if chk.hint}
              <p class="m-0 mt-1 text-[11.5px] text-text-soft">{chk.hint}</p>
            {/if}
          </Card>
        {/each}
      </div>
    </Section>
  {/if}

  <Section title="Recent Failures & Timeouts" subtitle="Latest non-OK inference calls across assistant and memory">
    {#if failedCalls.length === 0}
      <EmptyState description="No failed or timed-out inference calls in this window." />
    {:else}
      <div class="flex flex-col gap-2">
        {#each failedCalls.slice(0, 12) as c (`${c.source}:${c.id ?? c.created_at}:${c.stream}`)}
          <Card>
            <div class="flex flex-wrap items-center justify-between gap-2 text-[12px]">
              <div class="flex flex-wrap items-center gap-1.5">
                <Badge text={c.http_status ? `${c.status} ${c.http_status}` : c.status} variant={callStatusBadgeVariant(c.status)} />
                <span class="font-mono font-semibold text-text">{c.stream}</span>
                <span class="font-mono text-text-soft">{c.model}</span>
              </div>
              <span class="font-mono text-text-soft">{formatMs(c.duration_ms)} · {relTime(c.created_at)}</span>
            </div>
            {#if c.error_text}
              <div class="mt-1.5 font-mono text-[11.5px] text-danger-text">{c.error_text}</div>
            {/if}
          </Card>
        {/each}
      </div>
    {/if}
  </Section>
</div>
