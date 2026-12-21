<script lang="ts">
  import { describeCronExpr, formatNextRun } from "../../../lib/chat/schedules";
  import type { DoctorCheckResult, TimerRecord } from "../../../lib/chat/settings";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Badge from "../../Badge.svelte";
  import { openTimerModal } from "../ScheduleEditorModal.svelte";
  import {
    addMorningBriefingTimerAction,
    deleteTimerAction,
    runDoctorAction,
    testOpenRouterAction,
  } from "./settingsActions";

  interface Props {
    active: boolean;
    timers: TimerRecord[];
    onReloadTimers: () => Promise<void>;
    onOpenTimerModal?: (opts: {
      timer?: TimerRecord | null;
      defaultChannel: string;
      onSaved: () => Promise<void>;
    }) => void;
  }

  let { active, timers, onReloadTimers, onOpenTimerModal }: Props = $props();
  let doctorChecks = $state<DoctorCheckResult[]>([]);

  function openTimerEditor(timer: TimerRecord | null) {
    const opts = { timer, defaultChannel: timer?.channel_id || "briefing", onSaved: onReloadTimers };

    if (onOpenTimerModal) {
      onOpenTimerModal(opts);
    } else {
      openTimerModal(opts);
    }
  }

  async function addMorningBriefingTimer() {
    if (await addMorningBriefingTimerAction()) {
      await onReloadTimers();
    }
  }

  async function deleteTimer(t: TimerRecord) {
    if (await deleteTimerAction(t)) {
      await onReloadTimers();
    }
  }

  async function runDoctor() {
    const checks = await runDoctorAction();

    if (checks !== null) {
      doctorChecks = checks;
    }
  }
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <div class="flex flex-wrap items-center justify-between gap-2 m-0">
      <h4 class="m-0 text-[14px] font-semibold text-text">Scheduled Timers ({timers.length})</h4>
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm btn-primary" onclick={() => openTimerEditor(null)}>
          + New Timer
        </button>
        <button type="button" class="btn btn-sm" onclick={() => void addMorningBriefingTimer()}>
          + Weekday Morning Briefing (8am)
        </button>
      </div>
    </div>

    <div class="flex flex-col gap-1.5 min-w-0">
      {#if timers.length === 0}
        <div class="text-xs text-text-soft">No timers scheduled yet.</div>
      {:else}
        {#each timers as t (t.id)}
          {@const nextInfo = t.enabled !== false && t.next_run_at ? formatNextRun(t.next_run_at) : null}
          <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0">
            <div class="flex flex-wrap items-center gap-1.5">
              <strong class="text-xs">{t.name}</strong>
              <Badge text={`#${t.channel_id || "general"}`} variant="neutral" />
              {#if t.topic_id}<Badge text="topic" variant="neutral" />{/if}
              {#if Number(t.max_runs) > 0}<Badge text={`${t.run_count || 0}/${t.max_runs}`} variant="neutral" />{/if}
              {#if t.enabled === false}<Badge text="done" variant="neutral" />{/if}
              {#if t.schedule_kind === "cron" && t.cron_expr}
                <span class="text-xs text-text-soft">{describeCronExpr(t.cron_expr)}</span>
              {/if}
              <span class="text-xs text-text-soft">
                {nextInfo ? `next ${nextInfo.primary}` : `next ${t.next_run_at || "-"}`}
              </span>
            </div>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => openTimerEditor(t)}>Edit</button>
              <button type="button" class="btn btn-sm btn-danger" onclick={() => void deleteTimer(t)}>
                Delete
              </button>
            </div>
          </div>
        {/each}
      {/if}
    </div>
  </section>

  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Diagnostics &amp; Doctor</h4>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm btn-primary" onclick={() => void runDoctor()}>
        Run Doctor
      </button>
      <button type="button" class="btn btn-sm" onclick={() => void testOpenRouterAction()}>
        Test OpenRouter
      </button>
    </div>
    {#if doctorChecks.length > 0}
      <div class="flex flex-col gap-1.5 min-w-0 mt-2">
        {#each doctorChecks as c}
          {@const variant = c.status === "ok" ? "ok" : c.status === "fail" ? "danger" : c.status === "warn" ? "warn" : "neutral"}
          <div class={`${CARD_CLS} mt-2.5 max-w-full wrap-anywhere break-words`}>
            <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0">
              <strong>{c.name}</strong>
              <Badge text={c.status} {variant} />
            </div>
            <div class="text-xs">{c.detail || ""}</div>
            {#if c.hint}
              <div class="text-xs text-text-soft font-mono mt-1">{c.hint}</div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>
