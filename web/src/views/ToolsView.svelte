<script lang="ts">
  import SkillEditorModal from "../components/skills/SkillEditorModal.svelte";
  import AccountsGrantsPanel from "../components/tools/AccountsGrantsPanel.svelte";
  import ApprovalsAuditPanel from "../components/tools/ApprovalsAuditPanel.svelte";
  import PackDetailPanel from "../components/tools/PackDetailPanel.svelte";
  import PolicySimulatorPanel from "../components/tools/PolicySimulatorPanel.svelte";
  import ToolPlayground from "../components/tools/ToolPlayground.svelte";
  import ToolRuntimeSettingsPanel from "../components/tools/ToolRuntimeSettingsPanel.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import type { SkillRecord } from "../lib/adminViews";
  import { api } from "../lib/api";
  import { appStore } from "../lib/stores/app.svelte";
  import { listAdminPacks, migrateLegacyTools, type ToolPack } from "../lib/toolplaneApi";
  import type { NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
    embedded?: boolean;
    hashPrefix?: string;
  }

  let { ctx, subRoute = "", embedded = false, hashPrefix = "#agent/tools" }: Props = $props();

  type Tab =
    | "packs"
    | "integrations"
    | "sandbox"
    | "playground"
    | "policy"
    | "accounts"
    | "approvals";

  const TOOL_TABS: readonly { id: Tab; label: string }[] = [
    { id: "packs", label: "Tool Packs" },
    { id: "integrations", label: "Integrations" },
    { id: "sandbox", label: "Sandbox & Host" },
    { id: "playground", label: "Playground & Code" },
    { id: "policy", label: "Policy & Simulator" },
    { id: "accounts", label: "Accounts & Grants" },
    { id: "approvals", label: "Approvals & Audit" },
  ];

  function parseSubRoute(raw: string) {
    const clean = raw.trim().replace(/^tools(?:\/|$)/, "");

    if (clean.startsWith("packs/")) {
      const nextTab: Tab = "packs";

      return {
        tab: nextTab,
        slug: decodeURIComponent(clean.slice("packs/".length)),
        approvalId: "",
      };
    }

    if (clean.startsWith("approvals/")) {
      const nextTab: Tab = "approvals";

      return { tab: nextTab, slug: "", approvalId: clean.slice("approvals/".length) };
    }

    switch (clean) {
      case "integrations":
      case "sandbox":
      case "playground":
      case "policy":
      case "accounts":
      case "approvals": {
        const nextTab: Tab = clean;

        return { tab: nextTab, slug: "", approvalId: "" };
      }

      default: {
        const nextTab: Tab = "packs";

        return { tab: nextTab, slug: "", approvalId: "" };
      }
    }
  }

  let tab = $state<Tab>("packs");
  let packs = $state<ToolPack[]>([]);
  let skills = $state<SkillRecord[]>([]);
  let selectedSlug = $state("");
  let highlightApprovalId = $state("");
  let playgroundTool = $state("");
  let errorMsg = $state("");
  let notice = $state("");

  $effect(() => {
    const parsed = parseSubRoute(subRoute);
    tab = parsed.tab;
    highlightApprovalId = parsed.approvalId;

    if (parsed.slug) {
      selectedSlug = parsed.slug;
    }
  });

  const selectedPack = $derived(packs.find((p) => p.slug === selectedSlug) ?? packs[0] ?? null);

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function switchTab(next: Tab) {
    tab = next;
    doNavigate(`${hashPrefix}/${next}`);
  }

  async function refresh() {
    errorMsg = "";

    const emptySkills: SkillRecord[] = [];

    try {
      const [loadedPacks, loadedSkills] = await Promise.all([
        listAdminPacks(),
        api<{ skills?: SkillRecord[] }>("GET", "/v1/assistant/skills").then(
          (res) => res.skills ?? [],
          () => emptySkills,
        ),
      ]);

      packs = loadedPacks;
      skills = loadedSkills;

      if (!selectedSlug && packs.length > 0) {
        selectedSlug = packs[0].slug;
      }
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : "Failed to load Tool Plane packs";
    }
  }

  $effect(() => {
    void refresh();
  });

  async function onMigrate() {
    errorMsg = "";

    try {
      const res = await migrateLegacyTools();
      notice = `Migration complete: ${JSON.stringify(res)}`;
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : "Migration failed";
    }
  }

  function openCreateLinkedSkill(packSlug: string) {
    appStore.openModal(`New Skill for ${packSlug}`, SkillEditorModal, {
      existing: null,
      initialPackSlug: packSlug,
      onSaved: refresh,
      onNavigate: doNavigate,
    });
  }
</script>

{#snippet body()}
  <div class="mb-4 flex flex-wrap items-center justify-between gap-2">
    <SubTabs
      tabs={TOOL_TABS}
      active={tab}
      ariaLabel="Tools sections"
      className="mb-0 flex-1"
      onSelect={switchTab}
    />
    <div class="flex gap-2">
      <button type="button" class="btn btn-sm" onclick={() => void onMigrate()}>Migrate Legacy</button>
      <button type="button" class="btn btn-sm" onclick={() => void refresh()}>Refresh</button>
    </div>
  </div>

  <div class="flex flex-col gap-4">
    {#if errorMsg}<AlertBanner variant="danger">{errorMsg}</AlertBanner>{/if}
    {#if notice}<AlertBanner variant="ok">{notice}</AlertBanner>{/if}

    {#if tab === "packs"}
      {#if packs.length === 0}
        <EmptyState
          title="No Tool Packs registered"
          description="Built-in packs and installed plugins appear here automatically."
        />
      {:else}
        <div class="grid gap-4 md:grid-cols-[280px_minmax(0,1fr)]">
          <div class="flex flex-col gap-1.5">
            {#each packs as pk (pk.slug)}
              <button
                type="button"
                class={`flex flex-col items-start rounded-[8px] border px-3 py-2 text-left transition ${selectedPack?.slug === pk.slug ? "border-accent bg-accent/10" : "border-border bg-surface hover:bg-surface-alt"}`}
                onclick={() => {
                  selectedSlug = pk.slug;
                  doNavigate(`${hashPrefix}/packs/${encodeURIComponent(pk.slug)}`);
                }}
              >
                <span class="text-sm font-medium text-text">{pk.title || pk.slug}</span>
                <span class="text-[11px] text-text-muted">{pk.runtime} · {pk.tool_count} tools</span>
              </button>
            {/each}
          </div>
          {#if selectedPack}
            <PackDetailPanel
              pack={selectedPack}
              {skills}
              onSelectTool={(id) => {
                playgroundTool = id;
                switchTab("playground");
              }}
              onNavigate={doNavigate}
              onCreateLinkedSkill={openCreateLinkedSkill}
            />
          {/if}
        </div>
      {/if}
    {:else if tab === "integrations"}
      <ToolRuntimeSettingsPanel section="integrations" onSaved={refresh} />
    {:else if tab === "sandbox"}
      <ToolRuntimeSettingsPanel section="sandbox" onSaved={refresh} />
    {:else if tab === "playground"}
      <ToolPlayground {packs} initialTool={playgroundTool} />
    {:else if tab === "policy"}
      <PolicySimulatorPanel />
    {:else if tab === "accounts"}
      <AccountsGrantsPanel />
    {:else if tab === "approvals"}
      <ApprovalsAuditPanel highlightId={highlightApprovalId} />
    {/if}
  </div>
{/snippet}

{#if embedded}
  {@render body()}
{:else}
  <div class="mx-auto flex w-full max-w-[1200px] flex-col gap-4 p-4">
    <header>
      <h1 class="text-xl font-semibold text-text">Tools</h1>
      <p class="text-xs text-text-muted">
        Unified Tool Packs, MCP integrations, Sandbox &amp; Host policy, Cedar rules, Accounts, and HITL Approvals.
      </p>
    </header>
    {@render body()}
  </div>
{/if}
