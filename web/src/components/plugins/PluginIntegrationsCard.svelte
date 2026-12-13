<script lang="ts">
  import { untrack } from "svelte";
  import type { SkillRecord } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import type { MCPServerConfig, MCPServerStatus } from "../../lib/chat/settingsTypes";
  import { buildPluginIntegrationsModel } from "../../lib/pluginIntegrations";
  import type { InstalledPlugin } from "../../lib/plugins";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import SkillEditorModal from "../skills/SkillEditorModal.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    plugin: InstalledPlugin;
    edgeUrl: string | null;
    onNavigate?: (hash: string) => void;
  }

  let { plugin, edgeUrl, onNavigate }: Props = $props();

  let liveServers = $state<MCPServerConfig[]>([]);
  let liveStatuses = $state<MCPServerStatus[]>([]);
  let liveSkills = $state<SkillRecord[]>([]);
  let liveAvailable = $state(false);
  let liveNotice = $state("");
  let loading = $state(false);
  let reloadSeq = $state(0);
  let openingSkill = $state("");
  let restarting = $state<{ [key: string]: boolean }>({});

  const model = $derived(
    buildPluginIntegrationsModel(
      plugin.manifest,
      liveServers,
      liveStatuses,
      liveSkills,
      liveAvailable,
    ),
  );

  function computeLiveNotice(mcpOk: boolean, skillsOk: boolean) {
    if (!(mcpOk || skillsOk)) {
      return "Assistant live status unavailable; showing manifest declarations.";
    }

    if (!mcpOk) {
      return "Live MCP status unavailable; showing manifest declarations and skills.";
    }

    if (!skillsOk) {
      return "Live skill bindings unavailable; showing manifest declarations and MCP status.";
    }

    return "";
  }

  async function loadLiveIntegrations(signal: AbortSignal) {
    if (!appStore.isAdmin) {
      liveServers = [];
      liveStatuses = [];
      liveSkills = [];
      liveAvailable = false;
      liveNotice = "Live assistant MCP status is visible to admin devices.";

      return;
    }

    loading = true;

    try {
      const [mcpRes, skillsRes] = await Promise.allSettled([
        api<{ servers?: MCPServerConfig[]; statuses?: MCPServerStatus[] }>(
          "GET",
          "/v1/assistant/mcp",
          undefined,
          { signal },
        ),
        api<{ skills?: SkillRecord[] }>("GET", "/v1/assistant/skills", undefined, { signal }),
      ]);

      if (signal.aborted) {
        return;
      }

      const mcpOk = mcpRes.status === "fulfilled";
      const skillsOk = skillsRes.status === "fulfilled";

      liveServers = mcpOk ? mcpRes.value.servers || [] : [];
      liveStatuses = mcpOk ? mcpRes.value.statuses || [] : [];
      liveAvailable = mcpOk;
      liveSkills = skillsOk ? skillsRes.value.skills || [] : [];
      liveNotice = computeLiveNotice(mcpOk, skillsOk);
    } finally {
      if (!signal.aborted) {
        loading = false;
      }
    }
  }

  $effect(() => {
    const _pluginName = plugin.manifest.name;
    const _isAdmin = appStore.isAdmin;
    const _refresh = appStore.refreshEpoch;
    const _seq = reloadSeq;
    void _pluginName;
    void _isAdmin;
    void _refresh;
    void _seq;

    const ac = new AbortController();

    untrack(() => {
      void loadLiveIntegrations(ac.signal);
    });

    return () => {
      ac.abort();
    };
  });

  async function openSkill(skillName: string) {
    if (openingSkill) {
      return;
    }

    openingSkill = skillName;

    try {
      const detail = await api<{ skill: SkillRecord }>(
        "GET",
        `/v1/assistant/skills/${encodeURIComponent(skillName)}`,
      );

      appStore.openModal(`Edit ${detail.skill.name}`, SkillEditorModal, {
        existing: detail.skill,
        onSaved: () => {
          reloadSeq += 1;
        },
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      openingSkill = "";
    }
  }

  async function restartMcp(serverName: string) {
    if (restarting[serverName]) {
      return;
    }

    restarting = { ...restarting, [serverName]: true };

    try {
      await api("POST", `/v1/assistant/mcp/${encodeURIComponent(serverName)}/restart`);
      appStore.toast(`Restarted MCP ${serverName}`, "ok");
      reloadSeq += 1;
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      restarting = { ...restarting, [serverName]: false };
    }
  }
</script>

<Card className="mt-3.5">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-1.5">
      <h3 class="m-0 text-[14px] font-semibold text-text">Integrations</h3>
      {#if model.mcpRows.length > 0}
        <Badge text={`${model.mcpRows.length} MCP`} variant="info" />
      {/if}
      {#if model.totalSkillCount > 0}
        <Badge
          text={`${model.totalSkillCount} ${model.totalSkillCount === 1 ? "skill" : "skills"}`}
          variant="neutral"
        />
      {/if}
      {#if model.eventSources.length > 0}
        <Badge
          text={`${model.eventSources.length} ${model.eventSources.length === 1 ? "event" : "events"}`}
          variant="neutral"
        />
      {/if}
    </div>

    <div class="flex flex-wrap items-center gap-1.5">
      {#if edgeUrl}
        <a
          href={edgeUrl}
          target="_blank"
          rel="noopener noreferrer"
          class="btn btn-sm"
        >
          Open Plugin UI ↗
        </a>
      {/if}
      {#if onNavigate}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => onNavigate("#agent/skills/library")}
        >
          Skills Library
        </button>
      {/if}
      {#if appStore.isAdmin}
        <button
          type="button"
          class="btn btn-sm"
          disabled={loading}
          onclick={() => {
            reloadSeq += 1;
          }}
        >
          {loading ? "Refreshing…" : "Refresh Status"}
        </button>
      {/if}
    </div>
  </div>

  {#if liveNotice}
    <div class="mb-3 rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-2 text-xs text-text-muted">
      {liveNotice}
    </div>
  {/if}

  {#if !model.hasAnyIntegrations}
    <div class="text-xs text-text-soft">
      No MCP servers, skills, or event sources declared in this plugin manifest.
    </div>
  {/if}

  {#if model.mcpRows.length > 0}
    <div class="mb-3.5">
      <div class="mb-1.5 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
        MCP Servers &amp; Bound Skills
      </div>
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr class={TABLE_TR_CLS}>
              <th class={TABLE_TH_CLS}>MCP Server</th>
              <th class={TABLE_TH_CLS}>Scope &amp; Policy</th>
              <th class={TABLE_TH_CLS}>Live Status</th>
              <th class={TABLE_TH_CLS}>Skills</th>
              <th class={TABLE_TH_CLS}>Events</th>
              <th class={TABLE_TH_CLS}>Actions</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each model.mcpRows as row (row.name)}
              <tr class={TABLE_TR_CLS}>
                <td class={TABLE_TD_CLS} data-label="MCP Server">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <strong class="font-mono text-[12.5px] text-text">{row.name}</strong>
                    {#if row.isPrimary}
                      <Badge text="primary" variant="neutral" />
                    {/if}
                    <Badge text={row.transport} variant="neutral" />
                  </div>
                  <div class="mt-0.5 font-mono text-[11px] text-text-muted break-all">
                    {row.url}
                  </div>
                </td>

                <td class={TABLE_TD_CLS} data-label="Scope & Policy">
                  <div class="flex flex-wrap items-center gap-1">
                    <Badge
                      text={row.exposure}
                      variant={row.exposure === "personal_devices" ? "ok" : "neutral"}
                    />
                    <Badge
                      text={row.loadMode}
                      variant={row.loadMode === "on_demand" ? "info" : "neutral"}
                    />
                    <Badge
                      text={`approval:${row.approvalPolicy}`}
                      variant={row.approvalPolicy === "all" || row.approvalPolicy === "writes_only" ? "warn" : "neutral"}
                    />
                    {#if row.requirePersonal === false}
                      <Badge text="any_profile" variant="neutral" />
                    {/if}
                    {#each row.tags as tag (tag)}
                      <Badge text={`tag:${tag}`} variant="neutral" />
                    {/each}
                    {#each row.repos as repo (repo)}
                      <Badge text={`repo:${repo}`} variant="neutral" />
                    {/each}
                  </div>
                  {#if row.requireApprovalTools.length > 0}
                    <div class="mt-1 font-mono text-[11px] text-text-soft">
                      Approve tools: {row.requireApprovalTools.join(", ")}
                    </div>
                  {/if}
                </td>

                <td class={TABLE_TD_CLS} data-label="Live Status">
                  <div class="flex flex-wrap items-center gap-1">
                    <Badge text={row.statusBadge.text} variant={row.statusBadge.variant} />
                    {#if row.oauthBadge}
                      <Badge text={row.oauthBadge.text} variant={row.oauthBadge.variant} />
                    {/if}
                  </div>
                  {#if row.statusDetail}
                    <div class="mt-1 text-[11px] text-text-muted break-words">
                      {row.statusDetail}
                    </div>
                  {/if}
                </td>

                <td class={TABLE_TD_CLS} data-label="Skills">
                  {#if row.skills.length === 0}
                    <span class="text-xs text-text-soft">-</span>
                  {:else}
                    <div class="flex flex-wrap items-center gap-1">
                      {#each row.skills as sk (sk.name)}
                        <button
                          type="button"
                          class="btn btn-sm font-mono"
                          disabled={openingSkill === sk.name}
                          onclick={() => void openSkill(sk.name)}
                        >
                          {openingSkill === sk.name ? "Opening…" : sk.name}
                        </button>
                      {/each}
                    </div>
                  {/if}
                </td>

                <td class={TABLE_TD_CLS} data-label="Events">
                  {#if row.events.length === 0}
                    <span class="text-xs text-text-soft">-</span>
                  {:else}
                    <div class="flex flex-wrap items-center gap-1">
                      {#each row.events as ev (ev.key)}
                        <Badge
                          text={`${ev.type}:${ev.name}`}
                          variant={ev.enabled ? "info" : "neutral"}
                        />
                      {/each}
                    </div>
                  {/if}
                </td>

                <td class={TABLE_TD_CLS} data-label="Actions">
                  {#if row.canRestart}
                    <button
                      type="button"
                      class="btn btn-sm"
                      disabled={Boolean(restarting[row.name])}
                      onclick={() => void restartMcp(row.name)}
                    >
                      {restarting[row.name] ? "Restarting…" : "Restart"}
                    </button>
                  {:else}
                    <span class="text-xs text-text-soft">-</span>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {/if}

  {#if model.unboundSkills.length > 0}
    <div class="mb-3.5">
      <div class="mb-1.5 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
        {model.mcpRows.length > 0 ? "Unbound Plugin Skills" : "Plugin Skills"}
      </div>
      <div class="flex flex-wrap items-center gap-1.5">
        {#each model.unboundSkills as sk (sk.name)}
          <button
            type="button"
            class="btn btn-sm font-mono"
            disabled={openingSkill === sk.name}
            onclick={() => void openSkill(sk.name)}
          >
            {openingSkill === sk.name ? "Opening…" : sk.name}
          </button>
          {#if sk.exposure}
            <Badge text={`scope:${sk.exposure}`} variant="neutral" />
          {/if}
        {/each}
      </div>
    </div>
  {:else if model.mcpRows.length === 0 && model.manifestSkillPaths.length > 0}
    <div class="mb-3.5">
      <div class="mb-1.5 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
        Declared Skills
      </div>
      <div class="flex flex-wrap items-center gap-1.5">
        {#each model.manifestSkillPaths as skillPath (skillPath)}
          <Badge text={skillPath} variant="neutral" />
        {/each}
      </div>
    </div>
  {/if}

  {#if model.eventSources.length > 0}
    <div>
      <div class="mb-1.5 flex flex-wrap items-center justify-between gap-2">
        <span class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
          Event Sources
        </span>
        {#if onNavigate}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => onNavigate("#overview/events")}
          >
            View Events
          </button>
        {/if}
      </div>
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr class={TABLE_TR_CLS}>
              <th class={TABLE_TH_CLS}>Source</th>
              <th class={TABLE_TH_CLS}>Type</th>
              <th class={TABLE_TH_CLS}>Mode / Schedule</th>
              <th class={TABLE_TH_CLS}>Endpoint</th>
              <th class={TABLE_TH_CLS}>Channel</th>
              <th class={TABLE_TH_CLS}>State</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each model.eventSources as src (src.key)}
              <tr class={TABLE_TR_CLS}>
                <td class={`${TABLE_TD_CLS} font-mono text-[12px] font-medium`} data-label="Source">
                  {src.name}
                </td>
                <td class={TABLE_TD_CLS} data-label="Type">
                  <Badge text={src.type} variant={src.type === "push" ? "info" : "neutral"} />
                </td>
                <td class={TABLE_TD_CLS} data-label="Mode / Schedule">
                  <Badge text={src.mode} variant={src.forwardOnly ? "warn" : "neutral"} />
                </td>
                <td class={`${TABLE_TD_CLS} font-mono text-[11px] break-all`} data-label="Endpoint">
                  {src.endpoint}
                </td>
                <td class={`${TABLE_TD_CLS} font-mono text-[11px]`} data-label="Channel">
                  {src.defaultChannel}
                </td>
                <td class={TABLE_TD_CLS} data-label="State">
                  <Badge
                    text={src.enabled ? "enabled" : "disabled"}
                    variant={src.enabled ? "ok" : "neutral"}
                  />
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {/if}
</Card>
