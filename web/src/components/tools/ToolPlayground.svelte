<script lang="ts">
  import { parseJsonObject } from '../../lib/decode';
  import { callTool, execCode, type ToolPack } from '../../lib/toolplaneApi';
  import { INPUT_CLS } from '../../lib/uiClasses';
  import AlertBanner from '../ui/AlertBanner.svelte';

  interface Props {
    packs: ToolPack[];
    initialTool?: string;
  }

  let { packs, initialTool = '' }: Props = $props();
  let mode = $state<'tool' | 'code'>('tool');
  let selectedTool = $state('');
  let argsJson = $state('{}');
  let lang = $state<'python' | 'ts'>('python');
  let code = $state("tools.search(query='vault')");
  let running = $state(false);
  let output = $state('');
  let runError = $state('');

  $effect(() => {
    if (initialTool) {
      selectedTool = initialTool;
      mode = 'tool';
    }
  });

  const allTools = $derived(packs.flatMap((p) => p.tools ?? []));

  async function runTool() {
    runError = '';
    output = '';
    running = true;

    try {
      const parsed = parseJsonObject(argsJson || '{}');

      if (!parsed) {
        throw new Error('Arguments must be a JSON object');
      }

      const res = await callTool(selectedTool, parsed);
      output = JSON.stringify(res, null, 2);
    } catch (err) {
      runError = err instanceof Error ? err.message : 'Tool invocation failed';
    } finally {
      running = false;
    }
  }

  async function runCode() {
    runError = '';
    output = '';
    running = true;

    try {
      const res = await execCode(lang, code);
      output = JSON.stringify(res, null, 2);
    } catch (err) {
      runError = err instanceof Error ? err.message : 'Code execution failed';
    } finally {
      running = false;
    }
  }
</script>

<div class="flex flex-col gap-3 rounded-[10px] border border-border bg-surface p-4">
  <div class="flex items-center gap-2">
    <button type="button" class={`btn btn-sm ${mode === 'tool' ? 'btn-primary' : ''}`} onclick={() => (mode = 'tool')}>
      Tool Runner
    </button>
    <button type="button" class={`btn btn-sm ${mode === 'code' ? 'btn-primary' : ''}`} onclick={() => (mode = 'code')}>
      Code Mode
    </button>
  </div>

  {#if mode === 'tool'}
    <div class="flex flex-col gap-2">
      <label class="text-xs font-medium text-text-muted" for="tp-tool-select">Tool ID</label>
      <select id="tp-tool-select" class={INPUT_CLS} bind:value={selectedTool}>
        <option value="">Select a tool…</option>
        {#each allTools as t (t.id)}
          <option value={t.id}>{t.id} ({t.effect})</option>
        {/each}
      </select>
      <label class="text-xs font-medium text-text-muted" for="tp-args-json">Arguments (JSON)</label>
      <textarea id="tp-args-json" rows="5" class={`${INPUT_CLS} font-mono text-xs`} bind:value={argsJson}></textarea>
      <div>
        <button type="button" class="btn btn-primary btn-sm" disabled={!selectedTool || running} onclick={() => void runTool()}>
          {running ? 'Running…' : 'Invoke Tool'}
        </button>
      </div>
    </div>
  {:else}
    <div class="flex flex-col gap-2">
      <div class="flex items-center gap-2">
        <button type="button" class={`btn btn-sm ${lang === 'python' ? 'btn-primary' : ''}`} onclick={() => (lang = 'python')}>Python 3</button>
        <button type="button" class={`btn btn-sm ${lang === 'ts' ? 'btn-primary' : ''}`} onclick={() => (lang = 'ts')}>TypeScript (Bun)</button>
      </div>
      <textarea rows="7" class={`${INPUT_CLS} font-mono text-xs`} bind:value={code}></textarea>
      <div>
        <button type="button" class="btn btn-primary btn-sm" disabled={running} onclick={() => void runCode()}>
          {running ? 'Executing…' : 'Run in Seatbelt'}
        </button>
      </div>
    </div>
  {/if}

  {#if runError}
    <AlertBanner variant="danger">{runError}</AlertBanner>
  {/if}
  {#if output}
    <pre class="max-h-80 overflow-auto rounded-[6px] border border-border-subtle bg-surface-alt p-3 text-xs text-text">{output}</pre>
  {/if}
</div>
