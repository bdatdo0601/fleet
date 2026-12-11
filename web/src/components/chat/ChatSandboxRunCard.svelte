<script lang="ts">
  import { formatToolDuration, type SandboxRunData } from '../../lib/chat/work';
  import { isObjectLike } from '../../lib/decode';
  import Badge from '../Badge.svelte';

  export interface SandboxRunPayload extends SandboxRunData {
    new_files?: string[];
    tools_used?: string[];
    contacted_hosts?: string[];
    internet?: boolean;
  }

  interface Props {
    data?: SandboxRunPayload | null;
    title?: string;
  }

  let { data = null, title = "" }: Props = $props();

  let isExpanded = $state(false);

  const langLabel = $derived.by(() => {
    const lang = String(data?.lang || "python").toLowerCase();

    if (lang === 'sh' || lang === 'bash') {
      return 'Shell';
    }

    if (lang === 'ts' || lang === 'typescript' || lang === 'js' || lang === 'javascript') {
      return 'TypeScript';
    }

    return "Python";
  });

  const exitCode = $derived(Number(data?.exit_code || 0));

  const durLabel = $derived.by(() => {
    const durMs = Number(data?.duration_ms || 0);

    return durMs > 0 ? formatToolDuration(durMs) : "";
  });

  const newFiles = $derived(Array.isArray(data?.new_files) ? data.new_files : []);
  const toolsUsed = $derived(Array.isArray(data?.tools_used) ? data.tools_used : []);
  const toolCalls = $derived(Number(data?.tool_calls || toolsUsed.length || 0));
  const hosts = $derived(Array.isArray(data?.contacted_hosts) ? data.contacted_hosts : []);
  const code = $derived(String(data?.code || "").trim());
  const stdout = $derived(String(data?.stdout || "").trim());
  const stderr = $derived(String(data?.stderr || "").trim());
</script>

{#if isObjectLike(data)}
  <details
    class="group mt-2 border border-border-subtle rounded-[10px] bg-surface-alt px-[11px] py-2"
    open={isExpanded}
    ontoggle={(ev) => {
      if (ev.currentTarget instanceof HTMLDetailsElement) {
        isExpanded = ev.currentTarget.open;
      }
    }}
  >
    <summary
      class="flex items-center flex-wrap gap-1.5 cursor-pointer list-none [&::-webkit-details-marker]:hidden text-xs select-none after:content-['▸'] group-open:after:content-['▾'] after:ml-auto after:text-[11px] after:text-text-soft"
    >
      <span
        class="px-1.5 py-[1px] rounded-[4px] bg-bg border border-border text-[11px] text-text font-mono"
      >
        {langLabel}
      </span>
      <Badge
        text={exitCode === 0 ? "ok" : `exit ${exitCode}`}
        variant={exitCode === 0 ? "ok" : "danger"}
      />
      {#if durLabel}
        <span class="text-text-soft font-mono text-xs">{durLabel}</span>
      {/if}
      {#if toolCalls > 0}
        <span class="text-text-soft text-xs">· {toolCalls} tool call{toolCalls === 1 ? "" : "s"}</span>
      {/if}
      {#if newFiles.length > 0}
        <span class="text-text-soft text-xs">· {newFiles.length} file{newFiles.length === 1 ? "" : "s"}</span>
      {/if}
      {#if data.internet}
        <span class="text-text-soft text-xs">· net</span>
      {/if}
      {#if title}
        <span class="sr-only">{title}</span>
      {/if}
    </summary>
    {#if isExpanded}
      <div class="mt-2 pt-2 border-t border-dashed border-border flex flex-col gap-2">
        {#if code}
          <div class="flex flex-col gap-[3px]">
            <div class="text-xs text-text-soft">Code</div>
            <pre
              class="m-0 px-[9px] py-[7px] rounded-[6px] border border-border bg-bg font-mono text-xs leading-[1.4] max-h-[220px] overflow-auto whitespace-pre-wrap break-words"
            ><code>{code}</code></pre>
          </div>
        {/if}
        {#if stdout}
          <div class="flex flex-col gap-[3px]">
            <div class="text-xs text-text-soft">Output</div>
            <pre
              class="m-0 px-[9px] py-[7px] rounded-[6px] border border-border bg-bg font-mono text-xs leading-[1.4] max-h-[220px] overflow-auto whitespace-pre-wrap break-words"
            >{stdout}</pre>
          </div>
        {/if}
        {#if stderr}
          <div class="flex flex-col gap-[3px]">
            <div class="text-xs text-text-soft">Stderr</div>
            <pre
              class="m-0 px-[9px] py-[7px] rounded-[6px] border border-danger-text bg-bg font-mono text-xs leading-[1.4] max-h-[220px] overflow-auto whitespace-pre-wrap break-words text-danger-text"
            >{stderr}</pre>
          </div>
        {/if}
        {#if toolsUsed.length > 0 || newFiles.length > 0 || hosts.length > 0}
          <div class="flex flex-wrap gap-1.5">
            {#each toolsUsed as toolName}
              <span
                class="px-[7px] py-0.5 rounded-full border border-border bg-bg text-text-muted font-mono text-xs"
              >
                {String(toolName)}
              </span>
            {/each}
            {#each newFiles as f}
              <span
                class="px-[7px] py-0.5 rounded-full border border-border bg-bg text-text-muted font-mono text-xs"
              >
                {String(f)}
              </span>
            {/each}
            {#each hosts as h}
              <span
                class="px-[7px] py-0.5 rounded-full border border-border bg-bg text-text-muted font-mono text-xs"
              >
                ↗ {h}
              </span>
            {/each}
          </div>
        {/if}
      </div>
    {/if}
  </details>
{/if}
