<script lang="ts">
  import { appStore } from "../lib/stores/app.svelte";
  import type { OverviewLayersSummary } from "../lib/types";
  import Badge from "./Badge.svelte";
  import Section from "./Section.svelte";
  import Card from "./ui/Card.svelte";

  interface Props {
    layers: OverviewLayersSummary;
  }

  let { layers }: Props = $props();

  const coreFlags = $derived([
    { label: "Mesh", ok: layers.core.ready },
    { label: "TLS", ok: layers.core.tls },
    { label: "Auth", ok: layers.core.auth },
    { label: "Observability", ok: layers.core.observability },
    { label: "Tool Plane", ok: layers.core.toolplane },
    { label: "Events", ok: layers.core.events },
    { label: "Memory", ok: layers.core.memory },
  ]);

  const assistantBadge = $derived(
    layers.assistant.running || layers.assistant.enabled
      ? { text: "Active", variant: "ok" as const }
      : layers.assistant.installed
        ? { text: "Stopped", variant: "warn" as const }
        : { text: "Not installed", variant: "neutral" as const },
  );

  const coreNextCmd = $derived.by(() => {
    const flags: string[] = [];

    if (!layers.core.tls) {
      flags.push("--tls-domain fleet.example.com");
    }

    if (!layers.core.auth) {
      flags.push("--with-auth");
    }

    if (!layers.core.observability) {
      flags.push("--with-observability");
    }

    return flags.length > 0 ? `fleet setup core ${flags.join(" ")}` : "";
  });

  const assistantRecoveryCmd = $derived(
    layers.assistant.installed ? "sudo fleet sync" : "fleet setup assistant",
  );

  const pluginNamesText = $derived(
    layers.plugins.names.length > 0 ? layers.plugins.names.join(", ") : "None installed yet",
  );
</script>

<Section title="Fleet Layers">
  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(260px,100%),1fr))] gap-3 [&>*]:min-w-0">
    <Card className="flex flex-col gap-2.5 p-4 max-md:p-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h3 class="m-0 text-[14px] font-semibold text-text">1. Core</h3>
        <Badge text="Active" variant="ok" />
      </div>
      <div class="flex flex-wrap gap-1.5">
        {#each coreFlags as flag (flag.label)}
          <Badge text={flag.label} variant={flag.ok ? "ok" : "neutral"} />
        {/each}
      </div>
      {#if coreNextCmd}
        <div class="flex items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-2.5 py-1.5">
          <code class="min-w-0 flex-1 overflow-x-auto font-mono text-[11.5px] text-text-soft">{coreNextCmd}</code>
          <button type="button" class="btn btn-sm shrink-0" onclick={() => void appStore.copyText(coreNextCmd)}>
            Copy
          </button>
        </div>
      {/if}
    </Card>

    <Card className="flex flex-col gap-2.5 p-4 max-md:p-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h3 class="m-0 text-[14px] font-semibold text-text">2. Assistant</h3>
        <Badge text={assistantBadge.text} variant={assistantBadge.variant} />
      </div>
      <p class="m-0 text-[12px] text-text-soft">
        {#if layers.assistant.running || layers.assistant.enabled}
          Chat, digest, briefing, triage, and actions are active.
        {:else if layers.assistant.installed}
          Assistant daemon is installed but stopped or unreachable.
        {:else}
          Optional isolated assistant daemon for chat, digest, triage, and briefing.
        {/if}
      </p>
      {#if !(layers.assistant.running || layers.assistant.enabled)}
        <div class="flex items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-2.5 py-1.5">
          <code class="min-w-0 flex-1 overflow-x-auto font-mono text-[11.5px] text-text-soft">{assistantRecoveryCmd}</code>
          <button type="button" class="btn btn-sm shrink-0" onclick={() => void appStore.copyText(assistantRecoveryCmd)}>
            Copy
          </button>
        </div>
      {/if}
    </Card>

    <Card className="flex flex-col gap-2.5 p-4 max-md:p-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h3 class="m-0 text-[14px] font-semibold text-text">3. Plugins</h3>
        <Badge text={`${layers.plugins.installed} installed`} variant={layers.plugins.installed > 0 ? "info" : "neutral"} />
      </div>
      <p class="m-0 text-[12px] text-text-soft">{pluginNamesText}</p>
      <div class="flex items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-2.5 py-1.5">
        <code class="min-w-0 flex-1 overflow-x-auto font-mono text-[11.5px] text-text-soft">fleet setup plugin slacker</code>
        <button type="button" class="btn btn-sm shrink-0" onclick={() => void appStore.copyText("fleet setup plugin slacker")}>
          Copy
        </button>
      </div>
    </Card>
  </div>
</Section>
