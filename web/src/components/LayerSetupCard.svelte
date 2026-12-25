<script lang="ts">
  import { appStore } from "../lib/stores/app.svelte";
  import Badge from "./Badge.svelte";
  import Card from "./ui/Card.svelte";

  interface Props {
    badge?: string;
    title: string;
    description: string;
    command: string;
    steps?: readonly string[];
    onNavigateOverview?: () => void;
  }

  let {
    badge = "Optional Layer",
    title,
    description,
    command,
    steps = [],
    onNavigateOverview,
  }: Props = $props();
</script>

<div class="mx-auto w-full max-w-[680px] p-4 max-md:p-3">
  <Card className="flex flex-col gap-3 p-5 max-md:p-4">
    <div class="flex flex-wrap items-center gap-2">
      <Badge text={badge} variant="info" />
      <h2 class="fn-heading m-0 text-[18px] font-bold text-text">{title}</h2>
    </div>

    <p class="m-0 text-[13.5px] leading-[1.5] text-text-soft">{description}</p>

    <div class="flex items-center justify-between gap-2 rounded-[10px] border border-border-subtle bg-surface-alt px-3 py-2">
      <code class="min-w-0 flex-1 overflow-x-auto font-mono text-[12.5px] text-text">{command}</code>
      <button type="button" class="btn btn-sm shrink-0" onclick={() => void appStore.copyText(command)}>
        Copy
      </button>
    </div>

    {#if steps.length > 0}
      <ol class="m-0 flex flex-col gap-1.5 pl-5 text-[13px] text-text-soft">
        {#each steps as step (step)}
          <li>{step}</li>
        {/each}
      </ol>
    {/if}

    {#if onNavigateOverview}
      <div class="flex justify-end pt-1">
        <button type="button" class="btn btn-sm" onclick={onNavigateOverview}>
          Back to Overview
        </button>
      </div>
    {/if}
  </Card>
</div>
