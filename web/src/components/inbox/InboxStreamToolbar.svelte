<script lang="ts">
  import type { InboxTypeFilter } from "../../lib/inbox";
  import type { InboxScopeFilter, InboxSortKey } from "../../lib/inboxStream";
  import { INPUT_CLS, SELECT_CLS } from "../../lib/uiClasses";

  export interface StreamFilterCounts {
    total: number;
    approvals: number;
    sessions: number;
    topics: number;
    digest: number;
    notified: number;
    investigating: number;
    handled: number;
    noise: number;
  }

  interface Props {
    searchQuery: string;
    onSearchChange: (next: string) => void;
    typeFilter: InboxTypeFilter;
    onTypeFilterChange: (next: InboxTypeFilter) => void;
    statusScope: InboxScopeFilter;
    onStatusScopeChange: (next: InboxScopeFilter) => void;
    sort: InboxSortKey;
    onSortChange: (next: InboxSortKey) => void;
    counts: StreamFilterCounts;
    visibleCount: number;
    anyExpanded: boolean;
    onToggleAllCollapsed: () => void;
    unreadCount: number;
    markingAllRead: boolean;
    onMarkAllRead: () => Promise<void>;
  }

  let {
    searchQuery,
    onSearchChange,
    typeFilter,
    onTypeFilterChange,
    statusScope,
    onStatusScopeChange,
    sort,
    onSortChange,
    counts,
    visibleCount,
    anyExpanded,
    onToggleAllCollapsed,
    unreadCount,
    markingAllRead,
    onMarkAllRead,
  }: Props = $props();

  function parseTypeFilter(raw: string) {
    switch (raw) {
      case "approval":
      case "session":
      case "topic":
      case "digest":
        return raw;
      default:
        return "all" satisfies InboxTypeFilter;
    }
  }

  function parseScopeFilter(raw: string) {
    switch (raw) {
      case "all":
      case "notified":
      case "investigating":
      case "handled":
      case "noise":
        return raw;
      default:
        return "attention" satisfies InboxScopeFilter;
    }
  }

  function parseSortKey(raw: string) {
    switch (raw) {
      case "newest":
      case "oldest":
        return raw;
      default:
        return "priority" satisfies InboxSortKey;
    }
  }
</script>

<div class="flex flex-wrap items-center gap-2 mb-3">
  <input
    type="search"
    aria-label="Search inbox"
    placeholder="Filter stream…"
    class={`${INPUT_CLS} flex-[1_1_170px] py-[5px] text-xs`}
    value={searchQuery}
    oninput={(e) => {
      onSearchChange(e.currentTarget.value);
    }}
  />

  <select
    aria-label="Filter by type"
    class={`${SELECT_CLS} py-[5px] text-xs`}
    value={typeFilter}
    onchange={(e) => {
      onTypeFilterChange(parseTypeFilter(e.currentTarget.value));
    }}
  >
    <option value="all">All types ({counts.total})</option>
    <option value="approval">Approvals ({counts.approvals})</option>
    <option value="session">Sessions ({counts.sessions})</option>
    <option value="topic">Action Items ({counts.topics})</option>
    <option value="digest">Digest ({counts.digest})</option>
  </select>

  <select
    aria-label="Filter by status"
    class={`${SELECT_CLS} py-[5px] text-xs`}
    value={statusScope}
    onchange={(e) => {
      onStatusScopeChange(parseScopeFilter(e.currentTarget.value));
    }}
  >
    <option value="attention">Needs attention</option>
    <option value="all">All (incl. history)</option>
    <option value="notified">Notified ({counts.notified})</option>
    <option value="investigating">Investigating ({counts.investigating})</option>
    <option value="handled">Handled ({counts.handled})</option>
    <option value="noise">Noise ({counts.noise})</option>
  </select>

  <select
    aria-label="Sort inbox"
    class={`${SELECT_CLS} py-[5px] text-xs`}
    value={sort}
    onchange={(e) => {
      onSortChange(parseSortKey(e.currentTarget.value));
    }}
  >
    <option value="priority">Sort: Priority</option>
    <option value="newest">Sort: Newest</option>
    <option value="oldest">Sort: Oldest</option>
  </select>

  <button
    type="button"
    class="btn btn-sm"
    disabled={visibleCount === 0}
    onclick={onToggleAllCollapsed}
  >
    {anyExpanded ? "Collapse all" : "Expand all"}
  </button>

  {#if unreadCount > 0}
    <button
      type="button"
      class="btn btn-sm"
      disabled={markingAllRead}
      onclick={() => void onMarkAllRead()}
    >
      {markingAllRead ? "Marking…" : "Mark all read"}
    </button>
  {/if}
</div>
