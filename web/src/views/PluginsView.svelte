<script lang="ts">
  import { untrack } from "svelte";
  import Badge from "../components/Badge.svelte";
  import PluginDetailPanel from "../components/plugins/PluginDetailPanel.svelte";
  import PluginInstallModal from "../components/plugins/PluginInstallModal.svelte";
  import PluginSetupModal from "../components/plugins/PluginSetupModal.svelte";
  import Section from "../components/Section.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import type { ExtendedOverviewData } from "../lib/adminViews";
  import { api } from "../lib/api";
  import {
    buildPluginCapabilityBadges,
    filterPlugins,
    type InstalledPlugin,
    type PluginDetailResponse,
    type PluginDoctorEntry,
    type PluginFilterMode,
    type PluginReleaseState,
    type PluginUpdateEntry,
    parsePluginSubRoute,
    pluginEdgeUrl,
  } from "../lib/plugins";
  import { reconcileKeyedArray } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";
  import { INPUT_CLS } from "../lib/uiClasses";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  let { ctx, subRoute }: Props = $props();

  // WARNING: /v1/overview returns ExtendedOverviewData fields when overview is present.
  const ov = $derived(appStore.overview as ExtendedOverviewData | null);
  const tlsDomain = $derived(ov?.server?.tls_domain || "");

  const activeSubRoute = $derived(subRoute ?? appStore.subRoute);
  const parsedRoute = $derived(parsePluginSubRoute(activeSubRoute));
  const selectedName = $derived(parsedRoute.name);
  const activeTab = $derived(parsedRoute.tab);

  let plugins = $state<InstalledPlugin[]>([]);
  let listLoadedOnce = $state(false);
  let listLoading = $state(false);
  let listError = $state("");

  let doctorEntries = $state<PluginDoctorEntry[]>([]);
  let doctorLoading = $state(false);

  let searchQuery = $state("");
  let filterMode = $state<PluginFilterMode>("all");
  let updatingName = $state("");
  let updatingAll = $state(false);

  let detailPlugin = $state<InstalledPlugin | null>(null);
  let detailRelease = $state<PluginReleaseState | null>(null);
  let detailLoading = $state(false);
  let detailError = $state("");

  const doctorMap = $derived.by(() => {
    const map: { [name: string]: PluginDoctorEntry } = {};

    for (const entry of doctorEntries) {
      map[entry.name] = entry;
    }

    return map;
  });

  const visiblePlugins = $derived(
    filterPlugins(plugins, searchQuery, filterMode, doctorMap),
  );

  const filterChipItems = $derived.by(() => {
    let healthyCount = 0;
    let unhealthyCount = 0;
    let edgeCount = 0;
    let storageCount = 0;

    for (const p of plugins) {
      const doc: PluginDoctorEntry | undefined = doctorMap[p.manifest.name];

      if (doc?.healthy) {
        healthyCount += 1;
      } else if (doc && !doc.healthy) {
        unhealthyCount += 1;
      }

      if (p.manifest.edge?.subdomain) {
        edgeCount += 1;
      }

      if (p.manifest.storage?.collections && Object.keys(p.manifest.storage.collections).length > 0) {
        storageCount += 1;
      }
    }

    const items: { id: PluginFilterMode; label: string; count: number }[] = [
      { id: "all", label: "All", count: plugins.length },
      { id: "healthy", label: "Healthy", count: healthyCount },
      { id: "unhealthy", label: "Unhealthy", count: unhealthyCount },
      { id: "edge", label: "Edge", count: edgeCount },
      { id: "storage", label: "Store", count: storageCount },
    ];

    return items;
  });

  function doRefresh() {
    if (ctx?.refresh) {
      void ctx.refresh();
    } else {
      void appStore.refresh();
    }
  }

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function createScopedController() {
    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();
      } else {
        externalSig.addEventListener("abort", onExternalAbort, { once: true });
      }
    }

    return {
      signal: ac.signal,
      cleanup: () => {
        ac.abort();
        externalSig?.removeEventListener("abort", onExternalAbort);
      },
    };
  }

  async function loadList(signal: AbortSignal) {
    listLoading = !listLoadedOnce;

    if (!listLoadedOnce) {
      listError = "";
    }

    try {
      const res = await api<{ plugins?: InstalledPlugin[] }>("GET", "/v1/plugins", undefined, {
        signal,
      });

      if (signal.aborted) {
        return;
      }

      plugins = reconcileKeyedArray(plugins, res.plugins || [], (p) => p.manifest.name);
      listError = "";
      listLoadedOnce = true;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      if (!listLoadedOnce) {
        listError = err instanceof Error ? err.message : String(err);
      }
    } finally {
      listLoading = false;
    }
  }

  async function loadDoctor(signal?: AbortSignal, targetName = "") {
    doctorLoading = true;

    try {
      const qs = targetName ? `?name=${encodeURIComponent(targetName)}` : "";

      const res = await api<{ plugins?: PluginDoctorEntry[] }>(
        "GET",
        `/v1/plugins/doctor${qs}`,
        undefined,
        signal ? { signal } : {},
      );

      if (signal?.aborted) {
        return;
      }

      const incoming = res.plugins || [];

      if (targetName && incoming.length > 0) {
        const entry = incoming[0];
        const next = doctorEntries.filter((d) => d.name !== entry.name);
        doctorEntries = [...next, entry];
      } else {
        doctorEntries = reconcileKeyedArray(doctorEntries, incoming, (d) => d.name);
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      appStore.toast(`Doctor check failed: ${err instanceof Error ? err.message : String(err)}`, "warn");
    } finally {
      doctorLoading = false;
    }
  }

  async function loadDetail(name: string, signal: AbortSignal) {
    detailLoading = !detailPlugin || detailPlugin.manifest.name !== name;
    detailError = "";

    try {
      const res = await api<PluginDetailResponse>(
        "GET",
        `/v1/plugins/${encodeURIComponent(name)}`,
        undefined,
        { signal },
      );

      if (signal.aborted) {
        return;
      }

      detailPlugin = res.plugin;
      detailRelease = res.release || null;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      detailPlugin = null;
      detailRelease = null;
      detailError = err instanceof Error ? err.message : String(err);
    } finally {
      detailLoading = false;
    }
  }

  $effect(() => {
    const name = selectedName;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    const scoped = createScopedController();

    untrack(() => {
      if (name) {
        void loadDetail(name, scoped.signal);
        void loadDoctor(scoped.signal, name);
      } else {
        detailPlugin = null;
        detailRelease = null;
        detailError = "";
        void loadList(scoped.signal);
        void loadDoctor(scoped.signal);
      }
    });

    return scoped.cleanup;
  });

  function openInstallModal() {
    appStore.openModal("Install Plugin", PluginInstallModal, {
      defaultDomain: tlsDomain,
      onInstalled: (plugin) => {
        doRefresh();

        if (plugin?.manifest?.name) {
          doNavigate(`#plugins/${encodeURIComponent(plugin.manifest.name)}`);
        }
      },
    });
  }

  function openSetupModal(plugin: InstalledPlugin) {
    appStore.openModal(`Setup Secrets: ${plugin.manifest.name}`, PluginSetupModal, {
      plugin,
      onCompleted: doRefresh,
    });
  }

  function notifyPluginUpdateResult(results: PluginUpdateEntry[], name: string) {
    const updated = results.filter((r) => r.updated).length;
    const failed = results.filter((r) => Boolean(r.error));
    const skipped = results.filter((r) => Boolean(r.skipped_reason));

    if (failed.length > 0) {
      appStore.toast(`Update completed with errors: ${failed[0].error}`, "warn");
    } else if (skipped.length > 0 && updated > 0) {
      appStore.toast(
        `Updated ${updated} plugin(s); skipped ${skipped[0].name}: ${skipped[0].skipped_reason}`,
        "warn",
      );
    } else if (skipped.length > 0) {
      appStore.toast(`Skipped ${skipped[0].name}: ${skipped[0].skipped_reason}`, "warn");
    } else if (updated > 0) {
      appStore.toast(`Updated ${updated} plugin(s)`, "ok");
    } else {
      appStore.toast(name ? `${name} is up to date` : "All plugins are up to date", "info");
    }
  }

  async function runUpdate(name = "") {
    if (name) {
      updatingName = name;
    } else {
      updatingAll = true;
    }

    try {
      const res = await api<{ results?: PluginUpdateEntry[] }>(
        "POST",
        "/v1/plugins/update",
        name ? { name } : {},
      );

      notifyPluginUpdateResult(res.results || [], name);

      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      updatingName = "";
      updatingAll = false;
    }
  }

  async function removePlugin(name: string) {
    const ok = await appStore.confirmDialog(
      "Remove Plugin?",
      `Uninstall plugin "${name}" and remove its LaunchAgent and files?`,
      "Remove",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api("DELETE", `/v1/plugins/${encodeURIComponent(name)}`);
      appStore.toast(`Removed plugin ${name}`, "ok");

      if (selectedName === name) {
        doNavigate("#plugins");
      }

      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  function doctorBadgeFor(name: string) {
    const doc: PluginDoctorEntry | undefined = doctorMap[name];

    if (!doc) {
      return { text: doctorLoading ? "checking…" : "unchecked", variant: "neutral" as const };
    }

    return doc.healthy
      ? { text: "healthy", variant: "ok" as const }
      : { text: "unhealthy", variant: "danger" as const };
  }
</script>

{#if selectedName}
  {#if detailError}
    <AlertBanner variant="danger" role="alert">
      {detailError}
      {#snippet actions()}
        <button type="button" class="btn btn-sm" onclick={() => doNavigate("#plugins")}>
          Back to Plugins
        </button>
      {/snippet}
    </AlertBanner>
  {:else if detailLoading && !detailPlugin}
    <EmptyState title={`Loading ${selectedName}…`} />
  {:else if detailPlugin}
    <PluginDetailPanel
      plugin={detailPlugin}
      release={detailRelease}
      doctor={doctorMap[detailPlugin.manifest.name] || null}
      edgeUrl={pluginEdgeUrl(detailPlugin, tlsDomain)}
      {tlsDomain}
      {activeTab}
      {doctorLoading}
      updating={updatingName === detailPlugin.manifest.name}
      onNavigate={doNavigate}
      onRunDoctor={() => void loadDoctor(undefined, selectedName)}
      onSetupSecrets={openSetupModal}
      onUpdate={(name) => void runUpdate(name)}
      onRemove={(name) => void removePlugin(name)}
    />
  {/if}
{:else}
  <Section
    title="Plugins"
    subtitle="Installed Fleet plugins, health checks, secrets onboarding, and schema stores"
  >
    {#snippet actions()}
      <div class="flex flex-wrap items-center gap-1.5">
        <button
          type="button"
          class="btn btn-sm"
          disabled={doctorLoading}
          onclick={() => void loadDoctor()}
        >
          {doctorLoading ? "Checking…" : "Run Doctor"}
        </button>

        {#if appStore.isAdmin}
          <button
            type="button"
            class="btn btn-sm"
            disabled={updatingAll}
            onclick={() => void runUpdate()}
          >
            {updatingAll ? "Updating…" : "Update All"}
          </button>
          <button type="button" class="btn btn-sm btn-primary" onclick={openInstallModal}>
            Install Plugin
          </button>
        {/if}
      </div>
    {/snippet}

    <div class="mb-3.5 flex flex-wrap items-center justify-between gap-2.5">
      <input
        type="search"
        class={`${INPUT_CLS} min-w-[220px] flex-[1_1_240px] max-w-[400px]`}
        placeholder="Search plugins by name, skill, or subdomain…"
        aria-label="Search plugins"
        bind:value={searchQuery}
      />

      <FilterChips
        items={filterChipItems}
        active={filterMode}
        ariaLabel="Filter plugins"
        onSelect={(next) => {
          filterMode = next;
        }}
      />
    </div>

    {#if listError}
      <AlertBanner variant="danger" role="alert">{listError}</AlertBanner>
    {:else if listLoading && plugins.length === 0}
      <EmptyState title="Loading installed plugins…" />
    {:else if plugins.length === 0}
      <EmptyState
        title="No plugins installed"
        description="Install a built-in plugin, a GitHub release, or a .tar.gz plugin bundle."
      >
        {#snippet actions()}
          {#if appStore.isAdmin}
            <button type="button" class="btn btn-sm btn-primary" onclick={openInstallModal}>
              Install Plugin
            </button>
          {/if}
        {/snippet}
      </EmptyState>
    {:else if visiblePlugins.length === 0}
      <EmptyState title="No matching plugins" description="Adjust your search query or filter chip." />
    {:else}
      <div class="grid grid-cols-[repeat(auto-fill,minmax(min(320px,100%),1fr))] gap-3 [&>*]:min-w-0">
        {#each visiblePlugins as plugin (plugin.manifest.name)}
          {@const m = plugin.manifest}
          {@const doc = doctorMap[m.name]}
          {@const docBadge = doctorBadgeFor(m.name)}
          {@const edgeUrl = pluginEdgeUrl(plugin, tlsDomain)}
          {@const capBadges = buildPluginCapabilityBadges(plugin)}
          <Card as="article" className="flex flex-col justify-between gap-3">
            <div class="flex flex-col gap-2">
              <div class="flex flex-wrap items-start justify-between gap-2">
                <div class="min-w-0">
                  <h3 class="m-0 text-[15px] font-semibold text-text">
                    <a
                      href={`#plugins/${encodeURIComponent(m.name)}`}
                      class="text-inherit hover:text-accent"
                      onclick={(ev) => {
                        ev.preventDefault();
                        doNavigate(`#plugins/${encodeURIComponent(m.name)}`);
                      }}
                    >
                      {m.name}
                    </a>
                  </h3>
                  <div class="mt-0.5 flex flex-wrap items-center gap-1.5 font-mono text-[11.5px] text-text-soft">
                    <span>v{m.version}</span>
                    {#if doc?.release_tag && doc.release_tag !== m.version}
                      <span>· {doc.release_tag}</span>
                    {/if}
                  </div>
                </div>
                <Badge text={docBadge.text} variant={docBadge.variant} />
              </div>

              {#if m.description}
                <p class="m-0 text-[12.5px] leading-[1.45] text-text-muted">{m.description}</p>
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

              {#if doc?.error}
                <div class="text-xs text-danger-text font-mono break-words">{doc.error}</div>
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
                onclick={() => doNavigate(`#plugins/${encodeURIComponent(m.name)}`)}
              >
                Inspect
              </button>
              {#if appStore.isAdmin}
                {#if m.secrets}
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={() => openSetupModal(plugin)}
                  >
                    Setup Secrets
                  </button>
                {/if}
                {#if m.source}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={updatingName === m.name}
                    onclick={() => void runUpdate(m.name)}
                  >
                    {updatingName === m.name ? "Updating…" : "Update"}
                  </button>
                {/if}
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  onclick={() => void removePlugin(m.name)}
                >
                  Remove
                </button>
              {/if}
            </div>
          </Card>
        {/each}
      </div>
    {/if}
  </Section>
{/if}
