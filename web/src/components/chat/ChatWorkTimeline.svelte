<script lang="ts">
  import {
    buildToolStepModel,
    buildWorkTimelineModel,
    type DetailVisibility,
    formatElapsedSince,
    type SandboxRunEntry,
    type ToolStep,
    type ToolStepModel,
  } from "../../lib/chat/work";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import SvgIcon from "../SvgIcon.svelte";
  import ChatMarkdown from "./ChatMarkdown.svelte";
  import ChatSandboxRunCard from "./ChatSandboxRunCard.svelte";

  interface Props {
    steps?: Array<ToolStep | null | undefined>;
    activeTools?: Array<ToolStep | null | undefined>;
    sandboxRuns?: Array<SandboxRunEntry | null | undefined>;
    toolCalls?: number | null;
    innerToolCalls?: number | null;
    reasoning?: string | null;
    notes?: Array<string | null | undefined>;
    isLive?: boolean;
    headline?: string;
    title?: string;
    visibility?: DetailVisibility | string;
    open?: boolean;
    openToolIDs?: ReadonlySet<string> | null;
    nowMs?: number;
    onToggle?: (open: boolean) => void;
    onToolToggle?: (stepKey: string, open: boolean) => void;
  }

  let {
    steps = [],
    activeTools = [],
    sandboxRuns = [],
    toolCalls = null,
    innerToolCalls = null,
    reasoning = "",
    notes = [],
    isLive = false,
    headline = "",
    title = "",
    visibility = "all",
    open = false,
    openToolIDs = null,
    nowMs = undefined,
    onToggle = undefined,
    onToolToggle = undefined,
  }: Props = $props();

  let liveNowMs = $state(Date.now());

  const model = $derived(
    buildWorkTimelineModel({
      steps,
      activeTools,
      sandboxRuns,
      toolCalls,
      innerToolCalls,
      reasoning,
      notes,
      isLive,
      headline,
      title,
      visibility,
      open,
    }),
  );

  $effect(() => {
    if (!model || model.activeTools.length === 0 || nowMs !== undefined) {
      return;
    }

    liveNowMs = Date.now();

    const timer = setInterval(() => {
      liveNowMs = Date.now();
    }, 1000);

    return () => clearInterval(timer);
  });

  const effectiveNowMs = $derived(nowMs !== undefined ? nowMs : liveNowMs);

  const completedStepModels = $derived(
    model
      ? model.steps
          .map((s, index) => buildToolStepModel(s, { index, running: false }))
          .filter((m): m is ToolStepModel => Boolean(m))
      : [],
  );

  const activeStepModels = $derived(
    model
      ? model.activeTools
          .map((at, index) =>
            buildToolStepModel(at, {
              index,
              running: true,
              elapsedText: formatElapsedSince(at.started_at, effectiveNowMs),
            }),
          )
          .filter((m): m is ToolStepModel => Boolean(m))
      : [],
  );

  const allStepModels = $derived([...completedStepModels, ...activeStepModels]);

  let lastTimelineOpen: boolean | null = null;
  const lastToolOpenMap = new Map<string, boolean>();

  function handleTimelineToggle(ev: Event) {
    if (!(ev.currentTarget instanceof HTMLDetailsElement)) {
      return;
    }

    const curOpen = Boolean(ev.currentTarget.open);
    const prev = lastTimelineOpen ?? Boolean(open);

    if (curOpen === prev) {
      return;
    }

    lastTimelineOpen = curOpen;
    onToggle?.(curOpen);
  }

  function handleStepToggle(stepKey: string, ev: Event) {
    if (!(ev.currentTarget instanceof HTMLDetailsElement)) {
      return;
    }

    const curOpen = Boolean(ev.currentTarget.open);
    const prev = lastToolOpenMap.get(stepKey) ?? Boolean(openToolIDs?.has(stepKey));

    if (curOpen === prev) {
      return;
    }

    lastToolOpenMap.set(stepKey, curOpen);
    onToolToggle?.(stepKey, curOpen);
  }
</script>

{#snippet stepStatusIcon(stepModel: ToolStepModel)}
  {#if stepModel.statusKind === "running"}
    <SvgIcon paths="M12 3a9 9 0 1 0 9 9" className="tool-step-svg tool-step-running tool-step-spinner" />
  {:else if stepModel.statusKind === "error"}
    <SvgIcon
      paths={[
        "M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z",
        "M15 9l-6 6",
        "M9 9l6 6",
      ]}
      className="tool-step-svg tool-step-err"
    />
  {:else if stepModel.statusKind === "approval"}
    <SvgIcon
      paths={[
        "M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z",
        "M10 15V9",
        "M14 15V9",
      ]}
      className="tool-step-svg tool-step-warn"
    />
  {:else}
    <SvgIcon paths="M20 6L9 17l-5-5" className="tool-step-svg tool-step-ok" />
  {/if}
{/snippet}

{#if model}
  <details
    class="tool-steps-disclosure work-timeline"
    open={model.open}
    ontoggle={handleTimelineToggle}
  >
    <summary class="tool-steps-summary work-timeline-summary">
      {#if model.leadingIcon === "live"}
        <span class="work-timeline-live-dot" aria-hidden="true"></span>
      {:else if model.leadingIcon === "thought"}
        <SvgIcon
          paths={[
            "M9.5 4.5a3 3 0 0 0-3 3v.5a2.5 2.5 0 0 0-2 2.45 2.5 2.5 0 0 0 1 2v.05a3 3 0 0 0 3 3h1v4",
            "M14.5 4.5a3 3 0 0 1 3 3v.5a2.5 2.5 0 0 1 2 2.45 2.5 2.5 0 0 1-1 2v.05a3 3 0 0 1-3 3h-1v4",
          ]}
          className="work-timeline-icon"
        />
      {:else}
        <SvgIcon
          paths="M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z"
          className="work-timeline-icon"
        />
      {/if}
      <span class="work-timeline-title">{model.summaryText}</span>
      {#if model.durLabel}
        <span class="muted mono">· {model.durLabel}</span>
      {/if}
      {#if model.errCount > 0}
        <Badge text={`${model.errCount} failed`} variant="danger" />
      {/if}
      <SvgIcon paths="M9 18l6-6-6-6" className="work-timeline-chevron" />
    </summary>

    <div class="tool-steps-list work-timeline-body">
      {#if model.reasoning}
        <div class="work-reasoning-block">
          <div class="work-reasoning-label">Thinking</div>
          <div class="work-reasoning-text">
            <ChatMarkdown content={model.reasoning} />
          </div>
        </div>
      {/if}

      {#if model.notes.length > 0}
        <div class="work-notes-list">
          {#each model.notes as note}
            <div class="work-note-item small">
              <ChatMarkdown content={note} />
            </div>
          {/each}
        </div>
      {/if}

      {#each allStepModels as stepModel (stepModel.key)}
        {#if !stepModel.hasDrawer}
          <div
            class={`tool-step-entry${stepModel.running ? " is-running" : ""}${stepModel.isInner ? " is-inner" : ""}`}
          >
            <div class={`tool-step-row${stepModel.running ? " is-running" : ""}`}>
              {@render stepStatusIcon(stepModel)}
              <code class="tool-step-name mono">{stepModel.name}</code>
              <span
                class={`tool-step-summary${stepModel.summary ? " muted" : ""}`}
                title={stepModel.summary || undefined}
              >
                {stepModel.summary}
              </span>
              {#if stepModel.isInner}
                <span class="tool-step-inner-tag mono">inner</span>
              {/if}
              {#if stepModel.running || stepModel.durLabel}
                <span class="tool-step-dur mono muted">{stepModel.durLabel}</span>
              {/if}
            </div>
            {#if stepModel.error}
              <div class="tool-step-error small">{stepModel.error}</div>
            {/if}
          </div>
        {:else}
          <div class={`tool-step-entry${stepModel.isInner ? " is-inner" : ""}`}>
            <details
              class={`tool-step-card${stepModel.running ? " is-running" : ""}`}
              open={Boolean(openToolIDs?.has(stepModel.key))}
              ontoggle={(ev) => handleStepToggle(stepModel.key, ev)}
            >
              <summary class="tool-step-card-summary">
                {@render stepStatusIcon(stepModel)}
                <code class="tool-step-name mono">{stepModel.name}</code>
                <span
                  class={`tool-step-summary${stepModel.summary ? " muted" : ""}`}
                  title={stepModel.summary || undefined}
                >
                  {stepModel.summary}
                </span>
                {#if stepModel.isInner}
                  <span class="tool-step-inner-tag mono">inner</span>
                {/if}
                {#if stepModel.running || stepModel.durLabel}
                  <span class="tool-step-dur mono muted">{stepModel.durLabel}</span>
                {/if}
                <SvgIcon paths="M9 18l6-6-6-6" className="tool-step-chevron" />
              </summary>
              <div class="tool-step-drawer">
                {#if stepModel.argsPreview}
                  <div class="tool-step-io-section">
                    <div class="tool-step-io-head">
                      <span class="tool-step-io-label">Input</span>
                      <CopyButton text={stepModel.argsPreview} className="tool-step-io-copy" />
                    </div>
                    <pre class="tool-step-pre mono"><code>{stepModel.argsPreview}</code></pre>
                  </div>
                {/if}
                {#if stepModel.outputPreview}
                  <div class="tool-step-io-section">
                    <div class="tool-step-io-head">
                      <span class="tool-step-io-label">Output</span>
                      <CopyButton text={stepModel.outputPreview} className="tool-step-io-copy" />
                    </div>
                    <pre class="tool-step-pre mono"><code>{stepModel.outputPreview}</code></pre>
                  </div>
                {/if}
                {#if stepModel.error}
                  <div class="tool-step-error-box small">{stepModel.error}</div>
                {/if}
              </div>
            </details>
            {#if stepModel.error}
              <div class="tool-step-error small">{stepModel.error}</div>
            {/if}
          </div>
        {/if}
      {/each}

      {#if model.sandboxRuns.length > 0}
        <div class="work-sandbox-runs">
          {#each model.sandboxRuns as run}
            <ChatSandboxRunCard data={run.data} title={run.title || ""} />
          {/each}
        </div>
      {/if}
    </div>
  </details>
{/if}
