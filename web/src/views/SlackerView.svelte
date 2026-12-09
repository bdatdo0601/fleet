<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import Section from "../components/Section.svelte";
  import SlackerAccountForm, {
    type SlackerRuntime,
  } from "../components/slacker/SlackerAccountForm.svelte";
  import SlackerMappingsPanel from "../components/slacker/SlackerMappingsPanel.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import type {
    DeviceRecord,
    SlackerAccount,
    SlackerChannelRow,
    SlackerEmojiRow,
  } from "../lib/adminViews";
  import { api, fetchPathsCatalog } from "../lib/api";
  import { reconcileValue } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext, PathsCatalog } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  interface SlackerConfig {
    enabled?: boolean;
    accounts?: Record<string, SlackerAccount>;
    channels?: Record<string, Partial<SlackerChannelRow>>;
    emojis?: Record<string, string>;
  }

  interface SlackerStatusResponse {
    config?: SlackerConfig;
    counts?: {
      queued?: number;
      claimed?: number;
      launched?: number;
      failed?: number;
    };
    runtimes?: SlackerRuntime[];
  }

  interface AgentRoutingConfig {
    default_devices?: string[];
    default_strategy?: string;
    devices?: Record<string, { workspace_dir?: string }>;
  }

  let { ctx, subRoute }: Props = $props();

  const TAB_DEFS: ["status" | "routing" | "accounts", string, string][] = [
    ["status", "Listener Status", "#slacker"],
    ["routing", "Channel & Emoji Mappings", "#slacker/routing"],
    ["accounts", "Accounts & Manifest", "#slacker/accounts"],
  ];

  const activeSubRoute = $derived(subRoute ?? appStore.subRoute);
  let tab = $state<"status" | "routing" | "accounts">("status");

  $effect(() => {
    if (activeSubRoute === "routing") {
      tab = "routing";
    } else if (activeSubRoute === "accounts") {
      tab = "accounts";
    } else if (activeSubRoute === "status" || activeSubRoute === "" || activeSubRoute === "jobs") {
      tab = "status";
    }
  });

  let loadedOnce = $state(false);
  let loading = $state(true);
  let loadError = $state("");
  let statusRes = $state<SlackerStatusResponse>({});
  let cfg = $state<SlackerConfig>({});
  let manifestYaml = $state("");
  let agentCfg = $state<AgentRoutingConfig>({});
  let devices = $state<string[]>([]);
  let pathsCatalog = $state<PathsCatalog>({ paths: [], repos: [], workspaces: {} });

  let channels = $state<SlackerChannelRow[]>([]);
  let emojis = $state<SlackerEmojiRow[]>([]);

  const accountIDs = $derived.by(() => {
    const ids = Object.keys(cfg.accounts || {}).sort();

    return ids.length > 0 ? ids : ["default"];
  });

  const accountsList = $derived(
    Object.values(cfg.accounts || {}).sort((a, b) => a.id.localeCompare(b.id))
  );

  const runtimes = $derived(statusRes.runtimes || []);

  const defaultDevices = $derived(
    Array.isArray(agentCfg.default_devices) ? agentCfg.default_devices : []
  );

  const globalStrategyLabel = $derived(
    (agentCfg.default_strategy || "least_agents") === "round_robin" ? "round-robin" : "least agents"
  );

  const workspaceMap = $derived(agentCfg.devices || {});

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

  function mapChannelsFromConfig(nextCfg: SlackerConfig) {
    return Object.values(nextCfg.channels || {}).map((c) => {
      const chDevs =
        Array.isArray(c.devices) && c.devices.length > 0
          ? [...c.devices]
          : c.device
            ? [c.device]
            : [];

      return {
        account: c.account || "default",
        channel_id: c.channel_id || "",
        channel_name: c.channel_name || "",
        devices: chDevs,
        strategy: c.strategy || "",
        policy: c.policy || "",
        repo_path: c.repo_path || "",
        use_tmux: Boolean(c.use_tmux),
      };
    });
  }

  function mapEmojisFromConfig(nextCfg: SlackerConfig) {
    const ems = Object.entries(nextCfg.emojis || {}).map(([emoji, harness]) => ({
      emoji,
      harness,
    }));

    if (ems.length === 0) {
      ems.push(
        { emoji: "claude", harness: "claude" },
        { emoji: "agy", harness: "agy" },
        { emoji: "codex", harness: "codex" }
      );
    }

    return ems;
  }

  function applySlackerSnapshot(
    st: SlackerStatusResponse | undefined,
    cfgRes: { config?: SlackerConfig; manifest_yaml?: string },
    agentCfgRes: { config?: AgentRoutingConfig },
    devicesRes: { devices?: DeviceRecord[] },
    cat: PathsCatalog
  ) {
    statusRes = reconcileValue(statusRes, st || {});
    const nextCfg = cfgRes.config || {};
    cfg = reconcileValue(cfg, nextCfg);
    manifestYaml = cfgRes.manifest_yaml || "";
    agentCfg = reconcileValue(agentCfg, agentCfgRes.config || {});

    const nextDevices = (devicesRes.devices || [])
      .filter((d) => !d.revoked_at && d.kind !== "mobile")
      .map((d) => d.name);

    devices = reconcileValue(devices, nextDevices);
    pathsCatalog = reconcileValue(pathsCatalog, cat);
    channels = reconcileValue(channels, mapChannelsFromConfig(nextCfg));
    emojis = reconcileValue(emojis, mapEmojisFromConfig(nextCfg));
    loadError = "";
    loadedOnce = true;
    loading = false;
  }

  async function loadSlackerData(signal: AbortSignal) {
    loading = !loadedOnce;

    if (!loadedOnce) {
      loadError = "";
    }

    try {
      const [st, cfgRes, agentCfgRes, devicesRes, cat] = await Promise.all([
        api<SlackerStatusResponse>("GET", "/v1/slacker/status", undefined, { signal }),
        api<{ config?: SlackerConfig; manifest_yaml?: string }>(
          "GET",
          "/v1/slacker/config",
          undefined,
          { signal }
        ),
        api<{ config?: AgentRoutingConfig }>("GET", "/v1/agents/config", undefined, { signal }),
        api<{ devices?: DeviceRecord[] }>("GET", "/v1/devices", undefined, { signal }),
        fetchPathsCatalog("", { signal }),
      ]);

      if (!signal.aborted) {
        applySlackerSnapshot(st, cfgRes, agentCfgRes, devicesRes, cat);
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      if (!loadedOnce) {
        loadError = err instanceof Error ? err.message : String(err);
      }

      loading = false;
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    if (!admin) {
      loading = false;

      return;
    }

    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    void loadSlackerData(ac.signal);

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });
</script>

{#if !appStore.isAdmin}
  <EmptyState description="Admin privileges required to configure Slacker." />
{:else if loadError}
  <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
{:else if loading && !statusRes.config && !cfg.accounts}
  <EmptyState description="Loading Slack integration…" />
{:else}
  <header class="flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 mb-4 max-md:items-start">
    <div>
      <h1 class="m-0 text-[20px] font-bold tracking-[-0.02em]">Slack Integration</h1>
      <p class="mt-0.5 mb-0 text-text-soft text-[13px]">
        Multi-account Slack Socket Mode reaction listener, channel/emoji mappings, and agent read/send access
      </p>
    </div>
  </header>

  <SubTabs
    tabs={TAB_DEFS.map(([id, label]) => ({ id, label }))}
    active={tab}
    ariaLabel="Slacker views"
    className="mb-4"
    onSelect={(id) => {
      tab = id;
      const found = TAB_DEFS.find(([tid]) => tid === id);
      doNavigate(found ? found[2] : "#slacker");
    }}
  />

  {#if tab === "routing"}
    <SlackerMappingsPanel
      bind:channels
      bind:emojis
      {accountIDs}
      {devices}
      {defaultDevices}
      {globalStrategyLabel}
      {pathsCatalog}
      {workspaceMap}
      onSaved={doRefresh}
    />
  {:else if tab === "accounts"}
    <SlackerAccountForm {accountsList} {runtimes} {manifestYaml} onSaved={doRefresh} />
  {:else}
    {@const stCfg = statusRes.config || {}}
    {@const counts = statusRes.counts || {}}
    {@const stRuntimes = statusRes.runtimes || []}
    {@const listener = stRuntimes.find((r) => r.role === "listener")}
    {@const acctListeners = stRuntimes.filter((r) => r.role.startsWith("listener:"))}
    <Section title="Socket Mode Listener">
      <Card>
        <div class="flex flex-wrap items-center justify-between gap-1.5">
          <div class="flex flex-wrap items-center gap-1.5">
            <strong class="text-[12px]">Socket Mode:</strong>
            <Badge
              text={stCfg.enabled
                ? listener?.connected
                  ? "connected"
                  : "enabled (offline)"
                : "disabled"}
              variant={stCfg.enabled && listener?.connected
                ? "ok"
                : stCfg.enabled
                  ? "warn"
                  : "neutral"}
            />
            {#if acctListeners.length > 0}
              {#each acctListeners as r (r.role)}
                <Badge
                  text={`${r.role.slice(9)}: ${r.connected ? "online" : "offline"}`}
                  variant={r.connected ? "ok" : "warn"}
                />
              {/each}
            {:else}
              <Badge
                text={`${Object.keys(stCfg.accounts || {}).length} accounts`}
                variant="neutral"
              />
            {/if}
          </div>
          <div class="text-[12px] text-text-soft">
            {counts.queued || 0} queued · {counts.claimed || 0} claimed · {counts.launched || 0} launched · {counts.failed || 0} failed (slack)
          </div>
        </div>
        {#if listener?.last_error}
          <AlertBanner variant="warn" className="mt-2">Listener: {listener.last_error}</AlertBanner>
        {/if}
      </Card>
    </Section>
  {/if}
{/if}
