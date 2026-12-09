<script lang="ts">
  import { tick } from "svelte";
  import Badge from "../components/Badge.svelte";
  import CopyButton from "../components/CopyButton.svelte";
  import DevicePoolPicker from "../components/DevicePoolPicker.svelte";
  import Field from "../components/Field.svelte";
  import Section from "../components/Section.svelte";
  import {
    buildSlackerChannelsPayload,
    buildSlackerEmojisPayload,
    type DeviceRecord,
    formatSlackerAccountTokens,
    type SlackerAccount,
    type SlackerChannelRow,
    type SlackerEmojiRow,
  } from "../lib/adminViews";
  import { api, buildRepoSuggestions, fetchPathsCatalog } from "../lib/api";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext, PathsCatalog } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  interface SlackerRuntime {
    role: string;
    connected?: boolean;
    last_error?: string;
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

  type SaveSlackerAccountBody = {
    account: string;
    enabled: boolean;
    allow_unmapped_send: boolean;
    allow_self_events: boolean;
    authorized_user_id: string;
    verify: boolean;
    app_token?: string;
    user_token?: string;
    bot_token?: string;
  };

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
  let savingMappings = $state(false);

  let acctId = $state("default");
  let acctEnabled = $state(true);
  let acctAllowUnmapped = $state(false);
  let acctAllowSelfEvents = $state(false);
  let acctAuthUser = $state("");
  let acctAppToken = $state("");
  let acctUserToken = $state("");
  let acctBotToken = $state("");
  let acctVerify = $state(false);
  let appTokenPlaceholder = $state("xapp-...");
  let userTokenPlaceholder = $state("xoxp-...");
  let botTokenPlaceholder = $state("optional xoxb-... for agent sends");
  let editingAccountId = $state("");
  let accountFormOpen = $state(false);
  let savingAccount = $state(false);
  let acctIdInputEl = $state<HTMLInputElement | null>(null);

  const accountIDs = $derived.by(() => {
    const ids = Object.keys(cfg.accounts || {}).sort();

    return ids.length > 0 ? ids : ["default"];
  });

  const accountsList = $derived(
    Object.values(cfg.accounts || {}).sort((a, b) => a.id.localeCompare(b.id)),
  );

  const runtimes = $derived(statusRes.runtimes || []);

  const defaultDevices = $derived(
    Array.isArray(agentCfg.default_devices) ? agentCfg.default_devices : [],
  );

  const globalStrategyLabel = $derived(
    (agentCfg.default_strategy || "least_agents") === "round_robin" ? "round-robin" : "least agents",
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

  function resetAccountForm(accts: SlackerAccount[]) {
    acctId = accts.length === 0 ? "default" : "";
    acctEnabled = true;
    acctAllowUnmapped = false;
    acctAllowSelfEvents = false;
    acctAuthUser = "";
    acctAppToken = "";
    acctUserToken = "";
    acctBotToken = "";
    acctVerify = false;
    appTokenPlaceholder = "xapp-...";
    userTokenPlaceholder = "xoxp-...";
    botTokenPlaceholder = "optional xoxb-... for agent sends";
    editingAccountId = "";
    accountFormOpen = accts.length === 0;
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
        { emoji: "codex", harness: "codex" },
      );
    }

    return ems;
  }

  async function loadSlackerData(signal: AbortSignal) {
    loading = true;
    loadError = "";

    try {
      const [st, cfgRes, agentCfgRes, devicesRes, cat] = await Promise.all([
        api<SlackerStatusResponse>("GET", "/v1/slacker/status", undefined, { signal }),
        api<{ config?: SlackerConfig; manifest_yaml?: string }>("GET", "/v1/slacker/config", undefined, {
          signal,
        }),
        api<{ config?: AgentRoutingConfig }>("GET", "/v1/agents/config", undefined, { signal }),
        api<{ devices?: DeviceRecord[] }>("GET", "/v1/devices", undefined, { signal }),
        fetchPathsCatalog("", { signal }),
      ]);

      if (signal.aborted) {
        return;
      }

      statusRes = st || {};
      const nextCfg = cfgRes.config || {};
      cfg = nextCfg;
      manifestYaml = cfgRes.manifest_yaml || "";
      agentCfg = agentCfgRes.config || {};
      devices = (devicesRes.devices || [])
        .filter((d) => !d.revoked_at && d.kind !== "mobile")
        .map((d) => d.name);
      pathsCatalog = cat;
      channels = mapChannelsFromConfig(nextCfg);
      emojis = mapEmojisFromConfig(nextCfg);

      const accts = Object.values(nextCfg.accounts || {}).sort((a, b) => a.id.localeCompare(b.id));

      resetAccountForm(accts);
      loading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      loadError = err instanceof Error ? err.message : String(err);
      loading = false;
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const _epoch = appStore.routeEpoch;
    void _epoch;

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

  function addChannel() {
    channels = [
      ...channels,
      {
        account: accountIDs[0] || "default",
        channel_id: "",
        devices: defaultDevices.length > 0 ? [] : devices.length > 0 ? [devices[0]] : [],
        strategy: "",
        policy: "",
        repo_path: "",
      },
    ];
  }

  function removeChannel(idx: number) {
    channels = channels.filter((_, i) => i !== idx);
  }

  function addEmoji() {
    emojis = [...emojis, { emoji: "", harness: "claude" }];
  }

  function removeEmoji(idx: number) {
    emojis = emojis.filter((_, i) => i !== idx);
  }

  async function saveMappings(ev: SubmitEvent) {
    ev.preventDefault();
    savingMappings = true;

    try {
      await api("POST", "/v1/slacker/config", {
        channels: buildSlackerChannelsPayload(channels),
        emojis: buildSlackerEmojisPayload(emojis),
      });
      appStore.toast("Mappings saved", "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      savingMappings = false;
    }
  }

  async function startEditAccount(a: SlackerAccount) {
    acctId = a.id;
    acctEnabled = Boolean(a.enabled);
    acctAllowUnmapped = Boolean(a.allow_unmapped_send);
    acctAllowSelfEvents = Boolean(a.allow_self_events);
    acctAuthUser = a.authorized_user_id || "";
    acctAppToken = "";
    appTokenPlaceholder = a.has_app_token ? `Keep (${a.app_token_hint})` : "xapp-...";
    acctUserToken = "";
    userTokenPlaceholder = a.has_user_token ? `Keep (${a.user_token_hint})` : "xoxp-...";
    acctBotToken = "";
    botTokenPlaceholder = a.has_bot_token ? `Keep (${a.bot_token_hint})` : "optional xoxb-...";
    editingAccountId = a.id;
    accountFormOpen = true;
    await tick();
    acctIdInputEl?.focus();
  }

  async function deleteAccount(a: SlackerAccount) {
    const ok = await appStore.confirmDialog(
      "Delete Slack account",
      `Remove account '${a.id}' and its channel mappings?`,
      "Delete",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/slacker/config", { delete_account: a.id });
      appStore.toast(`Removed account ${a.id}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function saveAccount(ev: SubmitEvent) {
    ev.preventDefault();
    const id = acctId.trim() || "default";
    savingAccount = true;

    try {
      const body: SaveSlackerAccountBody = {
        account: id,
        enabled: acctEnabled,
        allow_unmapped_send: acctAllowUnmapped,
        allow_self_events: acctAllowSelfEvents,
        authorized_user_id: acctAuthUser.trim(),
        verify: acctVerify,
      };

      if (acctAppToken.trim()) {
        body.app_token = acctAppToken.trim();
      }

      if (acctUserToken.trim()) {
        body.user_token = acctUserToken.trim();
      }

      if (acctBotToken.trim()) {
        body.bot_token = acctBotToken.trim();
      }

      await api("POST", "/v1/slacker/config", body);
      appStore.toast(`Saved Slack account ${id}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      savingAccount = false;
    }
  }
</script>

{#if !appStore.isAdmin}
  <div class="empty-state">Admin privileges required to configure Slacker.</div>
{:else if loadError}
  <div class="alert-banner alert-danger">{loadError}</div>
{:else if loading && !statusRes.config && !cfg.accounts}
  <div class="loading-box">Loading Slack integration…</div>
{:else}
  <header class="page-header">
    <div>
      <h1 class="page-title">Slack Integration</h1>
      <p class="page-subtitle">
        Multi-account Slack Socket Mode reaction listener, channel/emoji mappings, and agent read/send access
      </p>
    </div>
  </header>

  <div class="sub-tabs" role="tablist" aria-label="Slacker views">
    {#each TAB_DEFS as [id, label, hash] (id)}
      <button
        type="button"
        role="tab"
        aria-selected={tab === id ? "true" : "false"}
        class={`sub-tab${tab === id ? " active" : ""}`}
        onclick={() => {
          tab = id;
          doNavigate(hash);
        }}
      >
        {label}
      </button>
    {/each}
  </div>

  {#if tab === "routing"}
    <div class="alert-banner alert-info mb-3">
      <span>
        Machine workspaces, default pool, and node capabilities live under Agents → Nodes &amp; Providers / Routing.
      </span>
      <a href="#agents/routing" class="btn btn-sm">Agents → Routing</a>
      <a href="#agents/paths" class="btn btn-sm">Agents → Directories</a>
    </div>

    <Section title="Channel & Emoji Mappings" className="ui-section">
      <form class="card form-grid" onsubmit={saveMappings}>
        <div class="card-header">
          <h3 class="card-title">Channel → Account / Machines / Repo</h3>
          <button type="button" class="btn btn-sm" onclick={addChannel}>+ Add Channel</button>
        </div>

        <div class="form-grid">
          {#if channels.length === 0}
            <div class="muted small">No channel mappings configured yet.</div>
          {:else}
            {#each channels as ch, i (i)}
              {@const accountChoices = Array.from(new Set([...accountIDs, ch.account].filter(Boolean)))}
              {@const chipPool = Array.from(new Set([...devices, ...(ch.devices || [])].filter(Boolean)))}
              {@const effDevs = (ch.devices || []).length > 0 ? ch.devices : defaultDevices}
              {@const suggestions = buildRepoSuggestions(pathsCatalog, effDevs, workspaceMap)}
              {@const repoListID = `slacker-ch-repo-${i}`}
              <div class="mapping-card form-grid">
                <div class="actions-row flex-between">
                  <strong class="small mono">
                    {ch.channel_id ? `#${ch.channel_name || ch.channel_id}` : `Channel #${i + 1}`}
                  </strong>
                  <div class="actions-row">
                    <label class="checkbox-row">
                      <input type="checkbox" bind:checked={ch.use_tmux} />
                      Use tmux
                    </label>
                    <button
                      type="button"
                      class="btn btn-sm btn-danger"
                      onclick={() => removeChannel(i)}
                    >
                      Remove
                    </button>
                  </div>
                </div>

                <div class="form-row-2">
                  <Field label="Account">
                    {#snippet children(id)}
                      <select {id} bind:value={ch.account}>
                        {#each accountChoices as a (a)}
                          <option value={a}>{a}</option>
                        {/each}
                      </select>
                    {/snippet}
                  </Field>
                  <Field label="Channel ID">
                    {#snippet children(id)}
                      <input
                        {id}
                        type="text"
                        placeholder="C0123456789"
                        bind:value={ch.channel_id}
                      />
                    {/snippet}
                  </Field>
                </div>

                <div class="field">
                  <span class="field-label">Target Machine(s)</span>
                  <DevicePoolPicker
                    pool={chipPool}
                    selected={ch.devices || []}
                    {defaultDevices}
                    onChange={(next) => {
                      ch.devices = next;
                    }}
                  />
                </div>

                <div class="form-row-2">
                  <Field label="Routing Strategy">
                    {#snippet children(id)}
                      <select {id} bind:value={ch.strategy}>
                        <option value="">Default ({globalStrategyLabel})</option>
                        <option value="least_agents">Least agents</option>
                        <option value="round_robin">Round-robin</option>
                      </select>
                    {/snippet}
                  </Field>
                  <Field label="Permission Policy">
                    {#snippet children(id)}
                      <select {id} bind:value={ch.policy}>
                        <option value="">Default (bypass)</option>
                        <option value="auto">Auto</option>
                        <option value="bypass">Bypass</option>
                        <option value="safe">Safe</option>
                      </select>
                    {/snippet}
                  </Field>
                </div>

                <div class="form-row-2">
                  <Field label="Repo / Directory">
                    {#snippet children(id)}
                      <input
                        {id}
                        type="text"
                        list={repoListID}
                        placeholder="subpath (e.g. fleet), blank=workspace, or ~/path"
                        bind:value={ch.repo_path}
                      />
                      <datalist id={repoListID}>
                        {#each suggestions as s (s.value)}
                          <option value={s.value} label={s.detail}></option>
                        {/each}
                      </datalist>
                    {/snippet}
                  </Field>
                  <Field label="Tracked Preset">
                    {#snippet children(id)}
                      <select
                        {id}
                        disabled={suggestions.length === 0}
                        onchange={(ev) => {
                          const target = ev.currentTarget as HTMLSelectElement;
                          if (target.value) {
                            ch.repo_path = target.value;
                            target.value = "";
                          }
                        }}
                      >
                        <option value="">
                          {suggestions.length > 0 ? "Pick tracked dir/repo…" : "No tracked dirs"}
                        </option>
                        {#each suggestions as s (s.value)}
                          <option value={s.value} title={s.detail}>{s.label}</option>
                        {/each}
                      </select>
                    {/snippet}
                  </Field>
                </div>
              </div>
            {/each}
          {/if}
        </div>

        <div class="card-header mt-2">
          <h3 class="card-title">Emoji → Harness</h3>
          <button type="button" class="btn btn-sm" onclick={addEmoji}>+ Add Emoji</button>
        </div>

        <div class="form-grid">
          {#each emojis as row, i (i)}
            <div class="toolbar m-0">
              <input
                type="text"
                class="grow"
                aria-label="Emoji name"
                placeholder="emoji_name"
                bind:value={row.emoji}
              />
              <select aria-label="Harness" bind:value={row.harness}>
                {#each ["claude", "agy", "codex"] as h (h)}
                  <option value={h}>{h}</option>
                {/each}
              </select>
              <button type="button" class="btn btn-sm btn-danger" onclick={() => removeEmoji(i)}>
                Remove
              </button>
            </div>
          {/each}
        </div>

        <div class="actions-row flex-end">
          <button type="submit" class="btn btn-primary" disabled={savingMappings}>
            Save Mappings
          </button>
        </div>
      </form>
    </Section>
  {:else if tab === "accounts"}
    <Section title="Slack Accounts" className="ui-section">
      <article class="card">
        <div class="card-header">
          <h3 class="card-title">Configured Workspaces</h3>
          <Badge text={`${accountsList.length} account(s)`} variant="info" />
        </div>

        {#if accountsList.length > 0}
          <div class="table-wrap mb-3">
            <table class="responsive-table">
              <thead>
                <tr>
                  <th>Account</th>
                  <th>Workspace / User</th>
                  <th>Tokens</th>
                  <th>Status</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {#each accountsList as a (a.id)}
                  {@const rt = runtimes.find((r) => r.role === `listener:${a.id}`)}
                  <tr>
                    <td data-label="Account" class="mono cell-primary">{a.id}</td>
                    <td data-label="Workspace / User" class="small">
                      {a.team_name || a.team_id || "-"} · {a.authorized_user || a.authorized_user_id || "-"}
                    </td>
                    <td data-label="Tokens" class="mono small">
                      {formatSlackerAccountTokens(a)}
                    </td>
                    <td data-label="Status">
                      {#if !a.enabled}
                        <Badge text="disabled" variant="neutral" />
                      {:else if rt?.connected}
                        <Badge text="connected" variant="ok" />
                      {:else}
                        <Badge text="enabled" variant="warn" />
                      {/if}
                      {a.allow_unmapped_send ? " unmapped-send" : ""}
                      {a.allow_self_events ? " self-events" : ""}
                    </td>
                    <td data-label="Actions" class="cell-actions">
                      <div class="actions-row">
                        <button
                          type="button"
                          class="btn btn-sm"
                          onclick={() => void startEditAccount(a)}
                        >
                          Edit
                        </button>
                        <button
                          type="button"
                          class="btn btn-sm btn-danger"
                          onclick={() => void deleteAccount(a)}
                        >
                          Delete
                        </button>
                      </div>
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}

        <details class="details-box m-0" bind:open={accountFormOpen}>
          <summary>
            {editingAccountId
              ? `Edit Account: ${editingAccountId}`
              : accountsList.length === 0
                ? "Add Slack Account"
                : "+ Add Slack Account"}
          </summary>

          <form class="form-grid mt-2" onsubmit={saveAccount}>
            <div class="form-row-2">
              <Field label="Account ID">
                {#snippet children(id)}
                  <input
                    bind:this={acctIdInputEl}
                    {id}
                    type="text"
                    placeholder="account id (e.g. default, work, personal)"
                    bind:value={acctId}
                  />
                {/snippet}
              </Field>
              <Field label="Authorized Slack User ID">
                {#snippet children(id)}
                  <input
                    {id}
                    type="text"
                    placeholder="U0123456789 (or verify)"
                    bind:value={acctAuthUser}
                  />
                {/snippet}
              </Field>
            </div>

            <div class="form-row-2">
              <Field label="App-Level Token (xapp-...)">
                {#snippet children(id)}
                  <input
                    {id}
                    type="password"
                    autocomplete="off"
                    placeholder={appTokenPlaceholder}
                    bind:value={acctAppToken}
                  />
                {/snippet}
              </Field>
              <Field label="User OAuth Token (xoxp-...)">
                {#snippet children(id)}
                  <input
                    {id}
                    type="password"
                    autocomplete="off"
                    placeholder={userTokenPlaceholder}
                    bind:value={acctUserToken}
                  />
                {/snippet}
              </Field>
            </div>

            <div class="form-row-2">
              <Field label="Optional Bot Token (xoxb-...)">
                {#snippet children(id)}
                  <input
                    {id}
                    type="password"
                    autocomplete="off"
                    placeholder={botTokenPlaceholder}
                    bind:value={acctBotToken}
                  />
                {/snippet}
              </Field>
              <div class="field">
                <span class="field-label">Options</span>
                <div class="actions-row">
                  <label class="checkbox-row">
                    <input type="checkbox" bind:checked={acctEnabled} />
                    Enabled
                  </label>
                  <label class="checkbox-row">
                    <input type="checkbox" bind:checked={acctAllowUnmapped} />
                    Allow unmapped send
                  </label>
                  <label class="checkbox-row">
                    <input type="checkbox" bind:checked={acctAllowSelfEvents} />
                    Allow self-messages
                  </label>
                  <label class="checkbox-row">
                    <input type="checkbox" bind:checked={acctVerify} />
                    Verify
                  </label>
                </div>
              </div>
            </div>

            <div class="actions-row flex-end">
              <button type="submit" class="btn btn-primary" disabled={savingAccount}>
                Save Account
              </button>
            </div>
          </form>
        </details>
      </article>
    </Section>

    <Section title="Slack App Manifest" className="ui-section">
      <details class="card details-box m-0">
        <summary>Slack App Manifest (YAML)</summary>
        <div class="actions-row flex-end mt-2 mb-2">
          <CopyButton text={manifestYaml} label="Copy Manifest" />
        </div>
        <pre class="code-block">{manifestYaml}</pre>
      </details>
    </Section>
  {:else}
    {@const stCfg = statusRes.config || {}}
    {@const counts = statusRes.counts || {}}
    {@const stRuntimes = statusRes.runtimes || []}
    {@const listener = stRuntimes.find((r) => r.role === "listener")}
    {@const acctListeners = stRuntimes.filter((r) => r.role.startsWith("listener:"))}
    <Section title="Socket Mode Listener" className="ui-section">
      <div class="card">
        <div class="actions-row flex-between">
          <div class="actions-row">
            <strong class="small">Socket Mode:</strong>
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
          <div class="small muted">
            {counts.queued || 0} queued · {counts.claimed || 0} claimed · {counts.launched || 0} launched · {counts.failed || 0} failed (slack)
          </div>
        </div>
        {#if listener?.last_error}
          <div class="alert-banner alert-warn mt-2">Listener: {listener.last_error}</div>
        {/if}
      </div>
    </Section>
  {/if}
{/if}
