<script lang="ts">
  import { untrack } from "svelte";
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
  let isExpanded = $state(untrack(() => Boolean(open)));
  let localOpenSteps = $state<Record<string, boolean>>({});

  $effect(() => {
    isExpanded = Boolean(open);
  });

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
    model && isExpanded
      ? model.steps
          .map((s, index) => buildToolStepModel(s, { index, running: false }))
          .filter((m): m is ToolStepModel => Boolean(m))
      : [],
  );

  const activeStepModels = $derived(
    model && isExpanded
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

  const allStepModels = $derived(isExpanded ? [...completedStepModels, ...activeStepModels] : []);

  let lastTimelineOpen: boolean | null = null;
  const lastToolOpenMap = new Map<string, boolean>();

  function handleTimelineToggle(ev: Event) {
    if (!(ev.currentTarget instanceof HTMLDetailsElement)) {
      return;
    }

    const curOpen = Boolean(ev.currentTarget.open);
    isExpanded = curOpen;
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
    localOpenSteps = { ...localOpenSteps, [stepKey]: curOpen };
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
    <SvgIcon
      paths="M12 3a9 9 0 1 0 9 9"
      className="w-3.5 h-3.5 flex-none text-accent animate-fleet-spin motion-reduce:animate-none"
    />
  {:else if stepModel.statusKind === "error"}
    <SvgIcon
      paths={[
        "M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z",
        "M15 9l-6 6",
        "M9 9l6 6",
      ]}
      className="w-3.5 h-3.5 flex-none text-danger-text"
    />
  {:else if stepModel.statusKind === "approval"}
    <SvgIcon
      paths={[
        "M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z",
        "M10 15V9",
        "M14 15V9",
      ]}
      className="w-3.5 h-3.5 flex-none text-warn-text"
    />
  {:else}
    <SvgIcon paths="M20 6L9 17l-5-5" className="w-3.5 h-3.5 flex-none text-ok-text" />
  {/if}
{/snippet}

{#if model}
  <details
    class="group/timeline mb-2.5 border border-border-subtle rounded-[12px] bg-surface-alt shadow-card px-3 py-[7px]"
    open={isExpanded}
    ontoggle={handleTimelineToggle}
  >
    <summary
      class="flex items-center gap-[7px] max-md:flex-wrap max-md:gap-y-[3px] cursor-pointer list-none [&::-webkit-details-marker]:hidden text-xs font-medium text-text-muted select-none"
    >
      {#if model.leadingIcon === "live"}
        <span
          class="w-2 h-2 rounded-full flex-none bg-accent animate-activity-pulse motion-reduce:animate-none"
          aria-hidden="true"
        ></span>
      {:else if model.leadingIcon === "thought"}
        <SvgIcon
          paths={[
            "M9.5 4.5a3 3 0 0 0-3 3v.5a2.5 2.5 0 0 0-2 2.45 2.5 2.5 0 0 0 1 2v.05a3 3 0 0 0 3 3h1v4",
            "M14.5 4.5a3 3 0 0 1 3 3v.5a2.5 2.5 0 0 1 2 2.45 2.5 2.5 0 0 1-1 2v.05a3 3 0 0 1-3 3h-1v4",
          ]}
          className="w-3.5 h-3.5 flex-none text-text-soft"
        />
      {:else}
        <SvgIcon
          paths="M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z"
          className="w-3.5 h-3.5 flex-none text-text-soft"
        />
      {/if}
      <span class="min-w-0 truncate max-md:whitespace-normal">{model.summaryText}</span>
      {#if model.durLabel}
        <span class="text-text-soft font-mono text-xs">· {model.durLabel}</span>
      {/if}
      {#if model.errCount > 0}
        <Badge text={`${model.errCount} failed`} variant="danger" />
      {/if}
      <SvgIcon
        paths="M9 18l6-6-6-6"
        className="w-3.5 h-3.5 flex-none text-text-soft ml-auto transition-transform duration-150 group-open/timeline:rotate-90"
      />
    </summary>

    {#if isExpanded}
      <div class="mt-2 pt-2 border-t border-dashed border-border flex flex-col gap-1.5">
      {#if model.reasoning}
        <div class="px-2.5 py-2 rounded-[8px] bg-surface border border-border">
          <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft mb-1">
            Thinking
          </div>
          <div class="text-[12.5px] text-text-muted max-h-[220px] overflow-y-auto">
            <ChatMarkdown content={model.reasoning} />
          </div>
        </div>
      {/if}

      {#if model.notes.length > 0}
        <div class="flex flex-col gap-1">
          {#each model.notes as note}
            <div class="px-2 py-[5px] border-l-2 border-l-border-strong text-text-muted text-xs">
              <ChatMarkdown content={note} />
            </div>
          {/each}
        </div>
      {/if}

      {#each allStepModels as stepModel (stepModel.key)}
        {#if !stepModel.hasDrawer}
          <div class={`flex flex-col gap-[3px]${stepModel.isInner ? " pl-2.5" : ""}`}>
            <div class="flex items-center gap-[7px] min-w-0 text-xs leading-[1.35]">
              {@render stepStatusIcon(stepModel)}
              <code
                class="flex-none font-mono text-[11px] px-[5px] py-[1px] rounded-[4px] bg-code-bg text-text"
              >
                {stepModel.name}
              </code>
              <span
                class={`flex-1 min-w-0 truncate text-[11.5px]${stepModel.summary ? " text-text-soft" : ""}`}
                title={stepModel.summary || undefined}
              >
                {stepModel.summary}
              </span>
              {#if stepModel.isInner}
                <span
                  class="flex-none font-mono text-[10px] leading-[1.2] px-[5px] py-[1px] rounded-full border border-border text-text-soft"
                >
                  inner
                </span>
              {/if}
              {#if stepModel.running || stepModel.durLabel}
                <span class="flex-none font-mono text-[11px] text-text-soft">
                  {stepModel.durLabel}
                </span>
              {/if}
            </div>
            {#if stepModel.error}
              <div class="ml-[21px] text-danger-text break-words text-xs">{stepModel.error}</div>
            {/if}
          </div>
        {:else}
          {@const stepOpen = localOpenSteps[stepModel.key] ?? Boolean(openToolIDs?.has(stepModel.key))}
          <div class={`flex flex-col gap-[3px]${stepModel.isInner ? " pl-2.5" : ""}`}>
            <details
              class={`group/step border rounded-[10px] bg-surface overflow-hidden ${stepModel.running ? "border-accent" : "border-border-subtle"}`}
              open={stepOpen}
              ontoggle={(ev) => handleStepToggle(stepModel.key, ev)}
            >
              <summary
                class="flex items-center gap-[7px] px-2 py-[5px] cursor-pointer list-none [&::-webkit-details-marker]:hidden text-xs leading-[1.35] select-none hover:bg-surface-alt"
              >
                {@render stepStatusIcon(stepModel)}
                <code
                  class="flex-none font-mono text-[11px] px-[5px] py-[1px] rounded-[4px] bg-code-bg text-text"
                >
                  {stepModel.name}
                </code>
                <span
                  class={`flex-1 min-w-0 truncate text-[11.5px]${stepModel.summary ? " text-text-soft" : ""}`}
                  title={stepModel.summary || undefined}
                >
                  {stepModel.summary}
                </span>
                {#if stepModel.isInner}
                  <span
                    class="flex-none font-mono text-[10px] leading-[1.2] px-[5px] py-[1px] rounded-full border border-border text-text-soft"
                  >
                    inner
                  </span>
                {/if}
                {#if stepModel.running || stepModel.durLabel}
                  <span class="flex-none font-mono text-[11px] text-text-soft">
                    {stepModel.durLabel}
                  </span>
                {/if}
                <SvgIcon
                  paths="M9 18l6-6-6-6"
                  className="w-[13px] h-[13px] flex-none text-text-soft transition-transform duration-150 group-open/step:rotate-90"
                />
              </summary>
              {#if stepOpen}
                <div class="border-t border-dashed border-border px-2.5 py-2 bg-bg flex flex-col gap-2">
                  {#if stepModel.argsPreview}
                    <div class="flex flex-col gap-1">
                      <div class="flex items-center justify-between gap-2">
                        <span
                          class="text-[10.5px] font-semibold uppercase tracking-[0.04em] text-text-soft"
                        >
                          Input
                        </span>
                        <CopyButton
                          text={stepModel.argsPreview}
                          className="border border-border rounded-[4px] bg-surface text-text-muted font-sans text-[10.5px] px-1.5 py-[1px] cursor-pointer hover:text-text hover:bg-surface-alt"
                        />
                      </div>
                      <pre
                        class="m-0 px-[9px] py-[7px] rounded-[6px] border border-border bg-code-bg text-text font-mono text-[11.5px] leading-[1.4] max-h-[220px] overflow-auto whitespace-pre-wrap break-words"
                      ><code>{stepModel.argsPreview}</code></pre>
                    </div>
                  {/if}
                  {#if stepModel.outputPreview}
                    <div class="flex flex-col gap-1">
                      <div class="flex items-center justify-between gap-2">
                        <span
                          class="text-[10.5px] font-semibold uppercase tracking-[0.04em] text-text-soft"
                        >
                          Output
                        </span>
                        <CopyButton
                          text={stepModel.outputPreview}
                          className="border border-border rounded-[4px] bg-surface text-text-muted font-sans text-[10.5px] px-1.5 py-[1px] cursor-pointer hover:text-text hover:bg-surface-alt"
                        />
                      </div>
                      <pre
                        class="m-0 px-[9px] py-[7px] rounded-[6px] border border-border bg-code-bg text-text font-mono text-[11.5px] leading-[1.4] max-h-[220px] overflow-auto whitespace-pre-wrap break-words"
                      ><code>{stepModel.outputPreview}</code></pre>
                    </div>
                  {/if}
                  {#if stepModel.error}
                    <div class="px-2 py-1.5 rounded-[6px] bg-danger-bg text-danger-text break-words text-xs">
                      {stepModel.error}
                    </div>
                  {/if}
                </div>
              {/if}
            </details>
            {#if stepModel.error}
              <div class="ml-[21px] text-danger-text break-words text-xs">{stepModel.error}</div>
            {/if}
          </div>
        {/if}
      {/each}

      {#if model.sandboxRuns.length > 0}
        <div class="[&>details]:mt-1.5">
          {#each model.sandboxRuns as run}
            <ChatSandboxRunCard data={run.data} title={run.title || ""} />
          {/each}
        </div>
      {/if}
      </div>
    {/if}
  </details>
{/if}
