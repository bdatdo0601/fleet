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
  <details class="sandbox-run-card">
    <summary class="sandbox-run-summary">
      <span class="sandbox-lang-pill mono">{langLabel}</span>
      <Badge
        text={exitCode === 0 ? "ok" : `exit ${exitCode}`}
        variant={exitCode === 0 ? "ok" : "danger"}
      />
      {#if durLabel}
        <span class="muted mono small">{durLabel}</span>
      {/if}
      {#if toolCalls > 0}
        <span class="muted small">· {toolCalls} tool call{toolCalls === 1 ? "" : "s"}</span>
      {/if}
      {#if newFiles.length > 0}
        <span class="muted small">· {newFiles.length} file{newFiles.length === 1 ? "" : "s"}</span>
      {/if}
      {#if data.internet}
        <span class="muted small">· net</span>
      {/if}
      {#if title}
        <span class="sr-only">{title}</span>
      {/if}
    </summary>
    <div class="sandbox-run-body">
      {#if code}
        <div class="sandbox-run-section">
          <div class="sandbox-run-label small muted">Code</div>
          <pre class="sandbox-run-pre mono"><code>{code}</code></pre>
        </div>
      {/if}
      {#if stdout}
        <div class="sandbox-run-section">
          <div class="sandbox-run-label small muted">Output</div>
          <pre class="sandbox-run-pre mono">{stdout}</pre>
        </div>
      {/if}
      {#if stderr}
        <div class="sandbox-run-section">
          <div class="sandbox-run-label small muted">Stderr</div>
          <pre class="sandbox-run-pre sandbox-run-stderr mono">{stderr}</pre>
        </div>
      {/if}
      {#if toolsUsed.length > 0 || newFiles.length > 0 || hosts.length > 0}
        <div class="sandbox-run-chips">
          {#each toolsUsed as toolName}
            <span class="sandbox-file-chip mono small">{String(toolName)}</span>
          {/each}
          {#each newFiles as f}
            <span class="sandbox-file-chip mono small">{String(f)}</span>
          {/each}
          {#each hosts as h}
            <span class="sandbox-host-chip mono small">↗ {h}</span>
          {/each}
        </div>
      {/if}
    </div>
  </details>
{/if}
