<script lang="ts">
  import {
    buildPluginCapabilityBadges,
    type InstalledPlugin,
    type PluginDoctorEntry,
    pluginEdgeUrl,
  } from "../../lib/plugins";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BadgeVariant } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    plugin: InstalledPlugin;
    doctor: PluginDoctorEntry | undefined;
    docBadge: { text: string; variant: BadgeVariant };
    tlsDomain: string;
    updating: boolean;
    restarting: boolean;
    onNavigate: (hash: string) => void;
    onSetupSecrets: (plugin: InstalledPlugin) => void;
    onRestart: (name: string) => void;
    onUpdate: (name: string) => void;
    onRemove: (name: string) => void;
  }

  let {
    plugin,
    doctor,
    docBadge,
    tlsDomain,
    updating,
    restarting,
    onNavigate,
    onSetupSecrets,
    onRestart,
    onUpdate,
    onRemove,
  }: Props = $props();

  const manifest = $derived(plugin.manifest);
  const edgeUrl = $derived(pluginEdgeUrl(plugin, tlsDomain));
  const capBadges = $derived(buildPluginCapabilityBadges(plugin));
  const hasService = $derived(Boolean(manifest.service?.command?.length));
</script>

<Card as="article" className="flex flex-col justify-between gap-3">
  <div class="flex flex-col gap-2">
    <div class="flex flex-wrap items-start justify-between gap-2">
      <div class="min-w-0">
        <h3 class="m-0 text-[15px] font-semibold text-text">
          <a
            href={`#plugins/${encodeURIComponent(manifest.name)}`}
            class="text-inherit hover:text-accent"
            onclick={(ev) => {
              ev.preventDefault();
              onNavigate(`#plugins/${encodeURIComponent(manifest.name)}`);
            }}
          >
            {manifest.name}
          </a>
        </h3>
        <div class="mt-0.5 flex flex-wrap items-center gap-1.5 font-mono text-[11.5px] text-text-soft">
          <span>v{manifest.version}</span>
          {#if doctor?.release_tag && doctor.release_tag !== manifest.version}
            <span>· {doctor.release_tag}</span>
          {/if}
        </div>
      </div>
      <Badge text={docBadge.text} variant={docBadge.variant} />
    </div>

    {#if manifest.description}
      <p class="m-0 text-[12.5px] leading-[1.45] text-text-muted">{manifest.description}</p>
    {/if}

    {#if edgeUrl}
      <div class="text-xs">
        <a
          href={edgeUrl}
          target="_blank"
          rel="noopener noreferrer"
          class="font-mono break-all"
        >
          {edgeUrl}
        </a>
      </div>
    {/if}

    {#if doctor?.error}
      <div class="text-xs text-danger-text font-mono break-words">{doctor.error}</div>
    {/if}

    {#if capBadges.length > 0}
      <div class="flex flex-wrap gap-1">
        {#each capBadges as b (b.text)}
          <Badge text={b.text} variant={b.variant} />
        {/each}
      </div>
    {/if}
  </div>

  <div class="flex flex-wrap items-center gap-1.5 border-t border-border-subtle pt-2.5">
    <button
      type="button"
      class="btn btn-sm"
      onclick={() => onNavigate(`#plugins/${encodeURIComponent(manifest.name)}`)}
    >
      Inspect
    </button>
    {#if appStore.isAdmin}
      {#if manifest.secrets}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => onSetupSecrets(plugin)}
        >
          Setup Secrets
        </button>
      {/if}
      {#if hasService}
        <button
          type="button"
          class="btn btn-sm"
          disabled={restarting}
          onclick={() => onRestart(manifest.name)}
        >
          {restarting ? "Restarting…" : "Restart"}
        </button>
      {/if}
      {#if manifest.source}
        <button
          type="button"
          class="btn btn-sm"
          disabled={updating}
          onclick={() => onUpdate(manifest.name)}
        >
          {updating ? "Updating…" : "Update"}
        </button>
      {/if}
      <button
        type="button"
        class="btn btn-sm btn-danger"
        onclick={() => onRemove(manifest.name)}
      >
        Remove
      </button>
    {/if}
  </div>
</Card>
