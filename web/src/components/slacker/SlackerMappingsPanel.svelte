<script lang="ts">
  import {
    buildSlackerChannelsPayload,
    buildSlackerEmojisPayload,
    type SlackerChannelRow,
    type SlackerEmojiRow,
  } from "../../lib/adminViews";
  import { api, buildRepoSuggestions } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { PathsCatalog } from "../../lib/types";
  import { ALERT_INFO_CLS, CARD_GRID_CLS } from "../../lib/uiClasses";
  import DevicePoolPicker from "../DevicePoolPicker.svelte";
  import Field from "../Field.svelte";
  import Section from "../Section.svelte";

  interface Props {
    channels: SlackerChannelRow[];
    emojis: SlackerEmojiRow[];
    accountIDs: string[];
    devices: string[];
    defaultDevices: string[];
    globalStrategyLabel: string;
    pathsCatalog: PathsCatalog;
    workspaceMap: Record<string, { workspace_dir?: string }>;
    onSaved: () => void;
  }

  let {
    channels = $bindable(),
    emojis = $bindable(),
    accountIDs,
    devices,
    defaultDevices,
    globalStrategyLabel,
    pathsCatalog,
    workspaceMap,
    onSaved,
  }: Props = $props();

  let savingMappings = $state(false);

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
      onSaved();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      savingMappings = false;
    }
  }

  const formRow2Cls =
    "grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0";
</script>

<div class={`${ALERT_INFO_CLS} mb-3`}>
  <span>
    Machine workspaces, default pool, and node capabilities live under Agents → Nodes &amp; Providers / Routing.
  </span>
  <a href="#agents/routing" class="btn btn-sm">Agents → Routing</a>
  <a href="#agents/paths" class="btn btn-sm">Agents → Directories</a>
</div>

<Section title="Channel & Emoji Mappings">
  <form class={CARD_GRID_CLS} onsubmit={saveMappings}>
    <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
      <h3 class="m-0 text-[14px] font-semibold text-text">Channel → Account / Machines / Repo</h3>
      <button type="button" class="btn btn-sm" onclick={addChannel}>+ Add Channel</button>
    </div>

    <div class="grid gap-3 min-w-0">
      {#if channels.length === 0}
        <div class="text-text-soft text-[12px]">No channel mappings configured yet.</div>
      {:else}
        {#each channels as ch, i (i)}
          {@const accountChoices = Array.from(new Set([...accountIDs, ch.account].filter(Boolean)))}
          {@const chipPool = Array.from(new Set([...devices, ...(ch.devices || [])].filter(Boolean)))}
          {@const effDevs = (ch.devices || []).length > 0 ? ch.devices : defaultDevices}
          {@const suggestions = buildRepoSuggestions(pathsCatalog, effDevs, workspaceMap)}
          {@const repoListID = `slacker-ch-repo-${i}`}
          <div class="px-3.5 py-3 border border-border-subtle rounded-[10px] bg-surface-alt min-w-0 grid gap-3">
            <div class="flex flex-wrap items-center justify-between gap-1.5">
              <strong class="text-[12px] font-mono">
                {ch.channel_id ? `#${ch.channel_name || ch.channel_id}` : `Channel #${i + 1}`}
              </strong>
              <div class="flex flex-wrap items-center gap-1.5">
                <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                  <input
                    type="checkbox"
                    class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
                    bind:checked={ch.use_tmux}
                  />
                  Use tmux
                </label>
                <button type="button" class="btn btn-sm btn-danger" onclick={() => removeChannel(i)}>
                  Remove
                </button>
              </div>
            </div>

            <div class={formRow2Cls}>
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
                  <input {id} type="text" placeholder="C0123456789" bind:value={ch.channel_id} />
                {/snippet}
              </Field>
            </div>

            <div class="flex flex-col gap-[5px] min-w-0">
              <span class="text-[12px] font-semibold text-text-muted">Target Machine(s)</span>
              <DevicePoolPicker
                pool={chipPool}
                selected={ch.devices || []}
                {defaultDevices}
                onChange={(next) => {
                  ch.devices = next;
                }}
              />
            </div>

            <div class={formRow2Cls}>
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

            <div class={formRow2Cls}>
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

    <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5 mt-2">
      <h3 class="m-0 text-[14px] font-semibold text-text">Emoji → Harness</h3>
      <button type="button" class="btn btn-sm" onclick={addEmoji}>+ Add Emoji</button>
    </div>

    <div class="grid gap-3 min-w-0">
      {#each emojis as row, i (i)}
        <div class="flex flex-wrap items-center gap-2 m-0">
          <input
            type="text"
            class="flex-[1_1_200px] max-md:flex-[1_1_100%]"
            aria-label="Emoji name"
            placeholder="emoji_name"
            bind:value={row.emoji}
          />
          <select
            aria-label="Harness"
            class="max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0"
            bind:value={row.harness}
          >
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

    <div class="flex flex-wrap items-center justify-end gap-1.5">
      <button type="submit" class="btn btn-primary" disabled={savingMappings}>
        Save Mappings
      </button>
    </div>
  </form>
</Section>
