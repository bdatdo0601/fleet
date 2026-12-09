<script module lang="ts">
  export interface SlackerRuntime {
    role: string;
    connected?: boolean;
    last_error?: string;
  }
</script>

<script lang="ts">
  import { tick, untrack } from "svelte";
  import { formatSlackerAccountTokens, type SlackerAccount } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    CARD_CLS,
    CODE_PRE_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Field from "../Field.svelte";
  import Section from "../Section.svelte";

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

  interface Props {
    accountsList: SlackerAccount[];
    runtimes: SlackerRuntime[];
    manifestYaml: string;
    onSaved: () => void;
  }

  let { accountsList, runtimes, manifestYaml, onSaved }: Props = $props();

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
  let lastAcctsRef: SlackerAccount[] | null = null;

  function resetForm(accts: SlackerAccount[]) {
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

  $effect(() => {
    const accts = accountsList;

    if (accts === lastAcctsRef) {
      return;
    }

    lastAcctsRef = accts;
    untrack(() => resetForm(accts));
  });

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
      true
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/slacker/config", { delete_account: a.id });
      appStore.toast(`Removed account ${a.id}`, "ok");
      onSaved();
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
      onSaved();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      savingAccount = false;
    }
  }

  const formRow2Cls =
    "grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0";

  const checkboxCls = "w-[17px] h-[17px] flex-none accent-accent cursor-pointer";
</script>

<Section title="Slack Accounts">
  <article class={CARD_CLS}>
    <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
      <h3 class="m-0 text-[14px] font-semibold text-text">Configured Workspaces</h3>
      <Badge text={`${accountsList.length} account(s)`} variant="info" />
    </div>

    {#if accountsList.length > 0}
      <div class={`${TABLE_WRAP_CLS} mb-3`}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Account</th>
              <th class={TABLE_TH_CLS}>Workspace / User</th>
              <th class={TABLE_TH_CLS}>Tokens</th>
              <th class={TABLE_TH_CLS}>Status</th>
              <th class={TABLE_TH_CLS}>Actions</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each accountsList as a (a.id)}
              {@const rt = runtimes.find((r) => r.role === `listener:${a.id}`)}
              <tr class={TABLE_TR_CLS}>
                <td
                  data-label="Account"
                  class="font-mono text-[12px] px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:text-[12.5px] max-md:break-words"
                >
                  {a.id}
                </td>
                <td data-label="Workspace / User" class={`${TABLE_TD_CLS} text-[12px]`}>
                  {a.team_name || a.team_id || "-"} · {a.authorized_user || a.authorized_user_id || "-"}
                </td>
                <td data-label="Tokens" class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                  {formatSlackerAccountTokens(a)}
                </td>
                <td data-label="Status" class={TABLE_TD_CLS}>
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
                <td
                  data-label="Actions"
                  class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:flex-col max-md:items-stretch max-md:gap-2.5 max-md:px-0 max-md:pt-2 max-md:pb-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-left max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5 max-md:before:mb-0.5"
                >
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-start">
                    <button type="button" class="btn btn-sm" onclick={() => void startEditAccount(a)}>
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

    <details
      class="m-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3"
      bind:open={accountFormOpen}
    >
      <summary class="cursor-pointer font-semibold text-[13px] text-text">
        {editingAccountId
          ? `Edit Account: ${editingAccountId}`
          : accountsList.length === 0
            ? "Add Slack Account"
            : "+ Add Slack Account"}
      </summary>

      <form class="grid gap-3 min-w-0 mt-2" onsubmit={saveAccount}>
        <div class={formRow2Cls}>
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

        <div class={formRow2Cls}>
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

        <div class={formRow2Cls}>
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
          <div class="flex flex-col gap-[5px] min-w-0">
            <span class="text-[12px] font-semibold text-text-muted">Options</span>
            <div class="flex flex-wrap items-center gap-1.5">
              <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                <input type="checkbox" class={checkboxCls} bind:checked={acctEnabled} />
                Enabled
              </label>
              <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                <input type="checkbox" class={checkboxCls} bind:checked={acctAllowUnmapped} />
                Allow unmapped send
              </label>
              <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                <input type="checkbox" class={checkboxCls} bind:checked={acctAllowSelfEvents} />
                Allow self-messages
              </label>
              <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                <input type="checkbox" class={checkboxCls} bind:checked={acctVerify} />
                Verify
              </label>
            </div>
          </div>
        </div>

        <div class="flex flex-wrap items-center justify-end gap-1.5">
          <button type="submit" class="btn btn-primary" disabled={savingAccount}>
            Save Account
          </button>
        </div>
      </form>
    </details>
  </article>
</Section>

<Section title="Slack App Manifest">
  <details class="m-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 min-w-0">
    <summary class="cursor-pointer font-semibold text-[13px] text-text">
      Slack App Manifest (YAML)
    </summary>
    <div class="flex flex-wrap items-center justify-end gap-1.5 mt-2 mb-2">
      <CopyButton text={manifestYaml} label="Copy Manifest" />
    </div>
    <pre class={CODE_PRE_CLS}>{manifestYaml}</pre>
  </details>
</Section>
