<script lang="ts">
  import cytoscape, { type Core, type ElementDefinition } from "cytoscape";
  import { onDestroy } from "svelte";
  import {
    activationLabel,
    activationVariant,
    type MemoryEntry,
    type MemorySubgraph,
    resolveMemoryContradiction,
    setMemoryPinned,
  } from "../../lib/memory";
  import { MEMORY_EDGE_RELS, MEMORY_KINDS } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import { openMemoryDetailModal } from "./MemoryDetailModal.svelte";

  interface Props {
    scopes: string[];
    graph: MemorySubgraph | null;
    loading: boolean;
    error: string;
    scopeFilter: string;
    kindFilter: string;
    relFilter: string;
    includeDormant: boolean;
    onFilterChange: () => void;
    onRefresh: () => Promise<void>;
  }

  let {
    scopes,
    graph,
    loading,
    error,
    scopeFilter = $bindable(),
    kindFilter = $bindable(),
    relFilter = $bindable(),
    includeDormant = $bindable(),
    onFilterChange,
    onRefresh,
  }: Props = $props();

  let layoutName = $state<"cose" | "concentric" | "breadthfirst">("cose");
  let selectedId = $state<number | null>(null);
  let busy = $state(false);
  let canvasReady = $state(false);
  let graphEl = $state<HTMLDivElement | null>(null);
  let cy: Core | null = null;

  const nodes = $derived(graph?.nodes || []);
  const edges = $derived(graph?.edges || []);
  const contradictions = $derived(graph?.contradictions || []);

  const selectedNode = $derived<MemoryEntry | null>(
    selectedId !== null ? (nodes.find((n) => n.id === selectedId) ?? null) : (nodes[0] ?? null),
  );

  const selectedEdges = $derived(
    selectedNode?.id
      ? edges.filter((e) => e.src_id === selectedNode.id || e.dst_id === selectedNode.id)
      : [],
  );

  function cssVar(name: string, fallback: string) {
    if (typeof window === "undefined") {
      return fallback;
    }

    const val = getComputedStyle(document.documentElement).getPropertyValue(name).trim();

    return val || fallback;
  }

  function hasCanvas2D() {
    if (typeof document === "undefined") {
      return false;
    }

    if (typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent)) {
      return false;
    }

    try {
      const c = document.createElement("canvas");

      return Boolean(c.getContext?.("2d"));
    } catch {
      return false;
    }
  }

  function buildElements(sub: MemorySubgraph) {
    const els: ElementDefinition[] = [];
    const nodeIds = new Set<number>();

    for (const n of sub.nodes || []) {
      if (!n.id) {
        continue;
      }

      nodeIds.add(n.id);
      const act = n.pinned ? 1 : Math.max(0.25, Math.min(1, n.activation ?? n.strength ?? 0.6));
      els.push({
        data: {
          id: String(n.id),
          label: n.key,
          scope: n.scope,
          kind: n.kind,
          status: n.status,
          pinned: n.pinned ? "yes" : "no",
          size: Math.round(28 + act * 22),
        },
      });
    }

    for (const e of sub.edges || []) {
      if (!(nodeIds.has(e.src_id) && nodeIds.has(e.dst_id))) {
        continue;
      }

      els.push({
        data: {
          id: `e-${e.id}`,
          source: String(e.src_id),
          target: String(e.dst_id),
          rel: e.rel,
        },
      });
    }

    return els;
  }

  function destroyCy() {
    if (cy) {
      cy.destroy();
      cy = null;
    }
  }

  function runLayout() {
    if (!cy) {
      return;
    }

    const layoutOpts =
      layoutName === "cose"
        ? { name: "cose", animate: false, padding: 24, nodeRepulsion: () => 6000 }
        : { name: layoutName, animate: false, padding: 24 };

    cy.layout(layoutOpts).run();
    cy.fit(undefined, 24);
  }

  $effect(() => {
    const container = graphEl;
    const sub = graph;
    const activeLayout = layoutName;
    void activeLayout;

    if (!(container && sub) || sub.nodes.length === 0 || !hasCanvas2D()) {
      destroyCy();
      canvasReady = false;

      return;
    }

    destroyCy();

    const textCol = cssVar("--text", "#e5e7eb");
    const surfaceCol = cssVar("--surface-alt", "#1f2937");
    const borderCol = cssVar("--border-strong", "#4b5563");
    const accentCol = cssVar("--accent", "#3b82f6");
    const dangerCol = cssVar("--danger-fg", "#ef4444");
    const warnCol = cssVar("--warn-fg", "#f59e0b");

    try {
      cy = cytoscape({
        container,
        elements: buildElements(sub),
        style: [
          {
            selector: "node",
            style: {
              label: "data(label)",
              color: textCol,
              "font-size": 10,
              "text-valign": "bottom",
              "text-margin-y": 4,
              "background-color": surfaceCol,
              "border-color": borderCol,
              "border-width": 1.5,
              width: "data(size)",
              height: "data(size)",
            },
          },
          {
            selector: 'node[pinned = "yes"]',
            style: {
              "border-color": accentCol,
              "border-width": 3,
            },
          },
          {
            selector: 'node[kind = "resource"]',
            style: {
              shape: "round-rectangle",
            },
          },
          {
            selector: 'node[status = "dormant"]',
            style: {
              "border-style": "dashed",
              "border-color": warnCol,
              opacity: 0.72,
            },
          },
          {
            selector: "node:selected",
            style: {
              "background-color": accentCol,
              "border-color": textCol,
              "border-width": 3,
            },
          },
          {
            selector: "edge",
            style: {
              label: "data(rel)",
              "font-size": 8,
              color: textCol,
              "text-rotation": "autorotate",
              width: 1.5,
              "line-color": borderCol,
              "target-arrow-color": borderCol,
              "target-arrow-shape": "triangle",
              "curve-style": "bezier",
            },
          },
          {
            selector: 'edge[rel = "contradicts"]',
            style: {
              "line-color": dangerCol,
              "target-arrow-color": dangerCol,
              "line-style": "dashed",
              width: 2.5,
            },
          },
        ],
        minZoom: 0.3,
        maxZoom: 3,
      });

      cy.on("tap", "node", (ev) => {
        const idNum = Number(ev.target.id());

        if (Number.isFinite(idNum) && idNum > 0) {
          selectedId = idNum;
        }
      });

      runLayout();
      canvasReady = true;
    } catch {
      destroyCy();
      canvasReady = false;
    }
  });

  onDestroy(() => {
    destroyCy();
  });

  async function handleResolve(edgeId: number, resolution: "keep_pinned" | "accept_new") {
    if (busy) {
      return;
    }

    busy = true;

    try {
      await resolveMemoryContradiction(edgeId, resolution);
      appStore.toast(
        resolution === "keep_pinned"
          ? "Kept pinned memory and archived challenger"
          : "Accepted new memory and updated pinned node",
        "ok",
      );
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Resolution failed", "error");
    } finally {
      busy = false;
    }
  }

  async function handleTogglePin(node: MemoryEntry) {
    if (busy) {
      return;
    }

    busy = true;

    try {
      await setMemoryPinned(node.scope, node.key, !node.pinned);
      appStore.toast(node.pinned ? "Unpinned memory" : "Pinned memory", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Pin toggle failed", "error");
    } finally {
      busy = false;
    }
  }
</script>

<div class="grid gap-3 min-w-0">
  {#if contradictions.length > 0}
    <AlertBanner variant="danger" role="alert">
      <div class="grid gap-2 w-full">
        <div class="font-semibold text-[13px]">
          {`${contradictions.length} Pinned Contradiction(s) Need Resolution`}
        </div>
        {#each contradictions as c (c.edge_id)}
          <div class="flex flex-wrap items-center justify-between gap-2 text-xs border-t border-border-subtle pt-1.5">
            <div class="min-w-0">
              <span class="font-mono font-semibold">{`${c.pinned_scope}/${c.pinned_key}`}</span>
              <span class="text-text-soft"> vs </span>
              <span class="font-mono">{`${c.challenger_scope}/${c.challenger_key}`}</span>
              {#if c.reason}
                <span class="text-text-soft">{` — ${c.reason}`}</span>
              {/if}
            </div>
            <div class="flex flex-wrap items-center gap-1.5">
              <button
                type="button"
                class="btn btn-sm"
                disabled={busy}
                onclick={() => void handleResolve(c.edge_id, "keep_pinned")}
              >
                Keep Pinned
              </button>
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={busy}
                onclick={() => void handleResolve(c.edge_id, "accept_new")}
              >
                Accept New
              </button>
            </div>
          </div>
        {/each}
      </div>
    </AlertBanner>
  {/if}

  <div class="flex flex-wrap items-center gap-2">
    <select class="w-auto min-w-[140px]" aria-label="Graph scope filter" bind:value={scopeFilter} onchange={onFilterChange}>
      <option value="">All scopes</option>
      {#each scopes as s (s)}
        <option value={s}>{s}</option>
      {/each}
    </select>
    <select class="w-auto min-w-[130px]" aria-label="Graph kind filter" bind:value={kindFilter} onchange={onFilterChange}>
      <option value="">All kinds</option>
      {#each MEMORY_KINDS as k (k)}
        <option value={k}>{k}</option>
      {/each}
    </select>
    <select class="w-auto min-w-[140px]" aria-label="Graph edge relation" bind:value={relFilter} onchange={onFilterChange}>
      <option value="">All relations</option>
      {#each MEMORY_EDGE_RELS as r (r)}
        <option value={r}>{r}</option>
      {/each}
    </select>
    <select class="w-auto min-w-[130px]" aria-label="Graph layout" bind:value={layoutName}>
      <option value="cose">Force (COSE)</option>
      <option value="concentric">Concentric</option>
      <option value="breadthfirst">Hierarchy</option>
    </select>
    <label class="inline-flex items-center gap-1.5 text-xs text-text-soft cursor-pointer">
      <input type="checkbox" bind:checked={includeDormant} onchange={onFilterChange} />
      <span>Include dormant</span>
    </label>
    {#if canvasReady}
      <button type="button" class="btn btn-sm" onclick={() => cy?.fit(undefined, 24)}>Fit</button>
    {/if}
    <span class="text-xs text-text-soft ml-auto">
      {`${nodes.length} nodes · ${edges.length} edges`}
    </span>
  </div>

  {#if error}
    <AlertBanner variant="danger" role="alert">{error}</AlertBanner>
  {:else if loading && !graph}
    <EmptyState description="Loading memory graph…" />
  {:else if nodes.length === 0}
    <EmptyState title="Empty graph" description="No memory nodes match the current filters." />
  {:else}
    <div class="grid grid-cols-[minmax(0,1fr)_320px] gap-3 max-lg:grid-cols-1 min-w-0">
      <Card className="p-0 overflow-hidden min-h-[420px] flex flex-col">
        <div
          bind:this={graphEl}
          role="img"
          class="w-full h-[420px] bg-surface-alt"
          aria-label="Memory knowledge graph canvas"
        ></div>
        {#if !canvasReady}
          <div class="p-3 border-t border-border-subtle grid gap-1.5 max-h-[240px] overflow-y-auto">
            {#each nodes as n (n.id ?? `${n.scope}/${n.key}`)}
              <button
                type="button"
                class={`flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-[8px] border text-left text-xs cursor-pointer ${selectedNode?.id === n.id ? "border-accent bg-surface" : "border-border-subtle bg-surface-alt"}`}
                onclick={() => { selectedId = n.id ?? null; }}
              >
                <span class="font-mono truncate">{`${n.scope}/${n.key}`}</span>
                <Badge text={n.kind} variant="neutral" />
              </button>
            {/each}
          </div>
        {/if}
      </Card>

      <Card className="grid gap-2.5 content-start min-w-0">
        {#if selectedNode}
          <div class="flex flex-wrap items-center justify-between gap-1.5">
            <span class="font-mono text-xs text-text-soft truncate">{selectedNode.scope}</span>
            <Badge text={activationLabel(selectedNode)} variant={activationVariant(selectedNode)} />
          </div>
          <h3 class="m-0 text-[15px] font-semibold font-mono break-all">{selectedNode.key}</h3>
          <div class="flex flex-wrap items-center gap-1.5">
            <Badge text={selectedNode.kind} variant="neutral" />
            <Badge text={selectedNode.status} variant={selectedNode.status === "active" ? "ok" : "warn"} />
          </div>
          <p class="m-0 text-xs text-text">{selectedNode.summary}</p>
          {#if selectedNode.origin_path}
            <div class="text-[11px] font-mono text-text-soft break-all">
              {selectedNode.origin_path}
            </div>
          {/if}
          <div class="flex flex-wrap items-center gap-1.5 pt-1">
            <button
              type="button"
              class="btn btn-sm btn-primary"
              onclick={() => void openMemoryDetailModal(selectedNode.scope, selectedNode.key, onRefresh)}
            >
              Open Detail
            </button>
            <button
              type="button"
              class="btn btn-sm"
              disabled={busy}
              onclick={() => void handleTogglePin(selectedNode)}
            >
              {selectedNode.pinned ? "Unpin" : "Pin"}
            </button>
          </div>
          <div class="border-t border-border-subtle pt-2 grid gap-1.5">
            <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-muted">
              {`Connected Edges (${selectedEdges.length})`}
            </div>
            {#if selectedEdges.length === 0}
              <div class="text-xs text-text-soft">No edges linked to this node.</div>
            {:else}
              {#each selectedEdges as e (e.id)}
                {@const isOut = e.src_id === selectedNode.id}
                <div class="flex items-center justify-between gap-1.5 text-xs">
                  <div class="flex items-center gap-1 min-w-0">
                    <span class="font-mono text-text-soft">{isOut ? "→" : "←"}</span>
                    <Badge text={e.rel} variant={e.rel === "contradicts" ? "danger" : "info"} />
                    <button
                      type="button"
                      class="font-mono truncate text-accent-text hover:underline cursor-pointer bg-transparent border-0 p-0"
                      onclick={() => { selectedId = isOut ? e.dst_id : e.src_id; }}
                    >
                      {isOut ? `${e.dst_scope}/${e.dst_key}` : `${e.src_scope}/${e.src_key}`}
                    </button>
                  </div>
                </div>
              {/each}
            {/if}
          </div>
        {:else}
          <div class="text-xs text-text-soft">Select a node in the graph to inspect it.</div>
        {/if}
      </Card>
    </div>
  {/if}
</div>
