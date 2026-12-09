<script lang="ts">
  import { api } from "../../lib/api";
  import { reconcileKeyedArray } from "../../lib/reconcile";
  import { appStore } from "../../lib/stores/app.svelte";
  import { ALERT_DANGER_CLS, CARD_CLS, EMPTY_BOX_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import VaultTextModal from "./VaultTextModal.svelte";

  interface ExtraVault {
    name: string;
    read_only?: boolean;
  }

  interface VaultSearchHit {
    vault?: string;
    title?: string;
    path: string;
    snippet?: string;
  }

  interface VaultCommit {
    sha: string;
    short_sha: string;
    message: string;
    date: string;
  }

  interface Props {
    tab: "vault" | "history";
    signal?: AbortSignal;
    onRefresh: () => void;
  }

  let { tab, signal, onRefresh }: Props = $props();

  let extraVaults = $state<ExtraVault[]>([]);
  let selectedVault = $state("all");
  let vaultQuery = $state("");
  let vaultHits = $state<VaultSearchHit[]>([]);
  let vaultSearched = $state(false);
  let vaultError = $state("");

  let commits = $state<VaultCommit[]>([]);
  let historyLoadedOnce = $state(false);
  let historyLoading = $state(false);
  let historyError = $state("");

  async function runVaultSearch(reqSignal?: AbortSignal) {
    vaultError = "";

    try {
      const res = await api<{ hits?: VaultSearchHit[] }>(
        "GET",
        `/v1/assistant/vault/search?vault=${encodeURIComponent(selectedVault)}&q=${encodeURIComponent(vaultQuery.trim())}&limit=25`,
        undefined,
        reqSignal ? { signal: reqSignal } : {}
      );

      if (reqSignal?.aborted) {
        return;
      }

      vaultHits = reconcileKeyedArray(
        vaultHits,
        res.hits || [],
        (h) => `${h.vault || "agent"}:${h.path}`
      );
      vaultSearched = true;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || reqSignal?.aborted) {
        return;
      }

      const msg = err instanceof Error ? err.message : String(err);
      vaultError = msg;
      appStore.toast(msg, "error");
    }
  }

  async function loadVaultTab(reqSignal: AbortSignal) {
    try {
      const cfgRes = await api<{ config?: { extra_vaults?: ExtraVault[] } }>(
        "GET",
        "/v1/assistant/config",
        undefined,
        { signal: reqSignal }
      );

      if (!reqSignal.aborted) {
        extraVaults = reconcileKeyedArray(
          extraVaults,
          cfgRes.config?.extra_vaults || [],
          (v) => v.name
        );
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || reqSignal.aborted) {
        return;
      }
    }

    if (!reqSignal.aborted) {
      await runVaultSearch(reqSignal);
    }
  }

  async function loadHistoryTab(reqSignal: AbortSignal) {
    historyLoading = !historyLoadedOnce;

    if (!historyLoadedOnce) {
      historyError = "";
    }

    try {
      const res = await api<{ commits?: VaultCommit[] }>(
        "GET",
        "/v1/assistant/vault/history?vault=agent&limit=25",
        undefined,
        { signal: reqSignal }
      );

      if (reqSignal.aborted) {
        return;
      }

      commits = reconcileKeyedArray(commits, res.commits || [], (c) => c.sha);
      historyError = "";
      historyLoadedOnce = true;
      historyLoading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || reqSignal.aborted) {
        return;
      }

      if (!historyLoadedOnce) {
        historyError = err instanceof Error ? err.message : String(err);
      }

      historyLoading = false;
    }
  }

  $effect(() => {
    const currentTab = tab;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    const ac = new AbortController();
    const externalSig = signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    if (currentTab === "vault") {
      void loadVaultTab(ac.signal);
    } else {
      void loadHistoryTab(ac.signal);
    }

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  async function openNote(hitVault: string, path: string) {
    try {
      const file = await api<{ content?: string }>(
        "GET",
        `/v1/assistant/vault/file?vault=${encodeURIComponent(hitVault)}&path=${encodeURIComponent(path)}`
      );

      appStore.openModal(`${hitVault}:${path}`, VaultTextModal, {
        content: file.content || "",
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function viewCommitDiff(c: VaultCommit) {
    try {
      const res = await api<{ diff?: string }>(
        "GET",
        `/v1/assistant/vault/diff?vault=agent&sha=${encodeURIComponent(c.sha)}`
      );

      appStore.openModal(`Commit ${c.short_sha}`, VaultTextModal, {
        content: res.diff || "(empty diff)",
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function rollbackCommit(c: VaultCommit) {
    const ok = await appStore.confirmDialog(
      "Rollback Vault",
      `Restore agent vault files to commit ${c.short_sha} (${c.message})?`,
      "Rollback",
      true
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/assistant/vault/rollback", { vault: "agent", sha: c.sha });
      appStore.toast(`Rolled back vault to ${c.short_sha}`, "ok");
      onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }
</script>

{#if tab === "vault"}
  <div class="flex flex-wrap items-center gap-1.5">
    <select
      aria-label="Target vault"
      bind:value={selectedVault}
      onchange={() => void runVaultSearch()}
    >
      <option value="all">All vaults</option>
      <option value="agent">agent (primary)</option>
      {#each extraVaults as m (m.name)}
        <option value={m.name}>{m.name}{m.read_only ? " (read-only)" : ""}</option>
      {/each}
    </select>
    <input
      type="search"
      placeholder="Search Obsidian Markdown notes…"
      bind:value={vaultQuery}
      onkeydown={(ev) => {
        if (ev.key === "Enter") {
          void runVaultSearch();
        }
      }}
    />
    <button type="button" class="btn btn-sm btn-primary" onclick={() => void runVaultSearch()}>
      Search
    </button>
  </div>

  <div class="flex flex-col gap-3 min-w-0">
    {#if vaultError}
      <div class={ALERT_DANGER_CLS}>{vaultError}</div>
    {:else if vaultSearched && vaultHits.length === 0}
      <div class="text-[12px] text-text-soft">No matching notes found.</div>
    {:else}
      {#each vaultHits as h (`${h.vault || "agent"}:${h.path}`)}
        {@const hitVault = h.vault || "agent"}
        <article class={CARD_CLS}>
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <div class="flex flex-wrap items-center gap-1.5">
              <Badge text={hitVault} variant={hitVault === "agent" ? "neutral" : "info"} />
              <strong>{h.title || h.path}</strong>
            </div>
            <span class="font-mono text-[12px] text-text-soft">{h.path}</span>
          </div>
          <div class="text-[12px] text-text-soft mb-2">{h.snippet || ""}</div>
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => void openNote(hitVault, h.path)}
          >
            Open Note
          </button>
        </article>
      {/each}
    {/if}
  </div>
{:else if historyError}
  <div class={ALERT_DANGER_CLS}>{historyError}</div>
{:else if historyLoading && commits.length === 0}
  <div class={EMPTY_BOX_CLS}>Loading history…</div>
{:else if commits.length === 0}
  <div class={CARD_CLS}>
    <div class="text-[12px] text-text-soft">No git commit history found in the primary agent vault.</div>
  </div>
{:else}
  {#each commits as c (c.sha)}
    <article class={CARD_CLS}>
      <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
        <div class="flex flex-wrap items-center gap-1.5">
          <Badge text={c.short_sha} variant="info" />
          <strong>{c.message}</strong>
        </div>
        <span class="font-mono text-[12px] text-text-soft">{c.date}</span>
      </div>
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm" onclick={() => void viewCommitDiff(c)}>
          View Diff
        </button>
        <button type="button" class="btn btn-sm btn-danger" onclick={() => void rollbackCommit(c)}>
          Rollback
        </button>
      </div>
    </article>
  {/each}
{/if}
