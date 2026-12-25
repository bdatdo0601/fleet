<script lang="ts">
  import {
    filterDirectorySuggestions,
    formatDirectorySuggestion,
    type SpawnDirectoryItem,
  } from "../../lib/agentsSpawn";
  import Field from "../Field.svelte";
  import SvgIcon from "../SvgIcon.svelte";

  interface Props {
    datalistId: string;
    repoPath: string;
    suggestions: readonly SpawnDirectoryItem[];
    wsHints?: readonly string[];
    defaultExpanded?: boolean;
    onSelectRepo: (val: string) => void;
    onFieldInput?: () => void;
  }

  let {
    datalistId,
    repoPath = $bindable(),
    suggestions,
    wsHints = [],
    defaultExpanded = true,
    onSelectRepo,
    onFieldInput,
  }: Props = $props();

  let expanded = $state<boolean | null>(null);
  let filterQuery = $state("");

  const hasBrowser = $derived(suggestions.length > 0 || wsHints.length > 0);
  const isOpen = $derived(expanded ?? (defaultExpanded && suggestions.length > 0));
  const showFilter = $derived(suggestions.length > 4);
  const filteredSuggestions = $derived(filterDirectorySuggestions(suggestions, filterQuery));
  const selectedTrimmed = $derived(repoPath.trim());

  const activeSuggestion = $derived(
    selectedTrimmed ? suggestions.find((s) => s.value === selectedTrimmed) ?? null : null,
  );

  const countBadge = $derived(
    filterQuery.trim()
      ? `${filteredSuggestions.length}/${suggestions.length}`
      : String(suggestions.length),
  );

  function toggleBrowser() {
    expanded = !isOpen;
  }

  function handleSelect(val: string) {
    onSelectRepo(val);
    filterQuery = "";
  }

  function clearRepo() {
    repoPath = "";
    onFieldInput?.();
  }

  function useFilterAsPath() {
    const next = filterQuery.trim();

    if (!next) {
      return;
    }

    onSelectRepo(next);
    filterQuery = "";
  }

  const FOLDER_ICON =
    "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7Z";

  const SEARCH_ICON = ["M21 21l-4.3-4.3", "M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16Z"];
  const CLOSE_ICON = ["M18 6 6 18", "m6 6 12 12"];
  const CHEVRON_ICON = "m6 9 6 6 6-6";
  const CHECK_ICON = "M20 6 9 17l-5-5";
</script>

<Field
  label="Directory / Repo"
  hint={hasBrowser ? "" : "Leave blank to create ~/workspace/<session>"}
>
  {#snippet children(controlId)}
    <div class="relative min-w-0">
      <span
        aria-hidden="true"
        class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-text-soft"
      >
        <SvgIcon paths={FOLDER_ICON} className="size-4" />
      </span>
      <input
        id={controlId}
        type="text"
        list={datalistId}
        class={`w-full pl-9 font-mono text-[13px] max-md:min-h-[44px] max-md:text-[16px] ${
          repoPath ? "pr-10" : "pr-3"
        }`}
        placeholder="subpath (e.g. fleet), ~/path, or blank for new"
        bind:value={repoPath}
        oninput={() => onFieldInput?.()}
      />
      {#if repoPath}
        <button
          type="button"
          class="absolute top-1/2 right-1.5 inline-flex size-7 max-md:size-9 -translate-y-1/2 items-center justify-center rounded-[6px] border-0 bg-transparent text-text-soft cursor-pointer hover:bg-surface-alt hover:text-text"
          aria-label="Clear directory"
          onclick={clearRepo}
        >
          <SvgIcon paths={CLOSE_ICON} className="size-3.5" />
        </button>
      {/if}
    </div>

    <datalist id={datalistId}>
      {#each suggestions as s (s.value)}
        <option value={s.value} label={s.label || s.detail || undefined}></option>
      {/each}
    </datalist>

    {#if hasBrowser}
      <div class="mt-2 min-w-0 overflow-hidden rounded-[12px] border border-border-subtle bg-bg/55">
        <button
          type="button"
          aria-expanded={isOpen ? "true" : "false"}
          class="flex min-h-[40px] max-md:min-h-[44px] w-full items-center justify-between gap-2 border-0 bg-surface-alt/55 px-3 py-2 text-left text-xs font-semibold text-text cursor-pointer transition-colors hover:bg-surface-alt/85"
          onclick={toggleBrowser}
        >
          <span class="flex min-w-0 items-center gap-2">
            <span class="truncate">Saved directories</span>
            {#if suggestions.length > 0}
              <span
                class="flex-none rounded-full bg-surface px-2 py-0.25 font-mono text-[11px] font-medium text-text-muted border border-border-subtle"
              >
                {countBadge}
              </span>
            {/if}
          </span>
          <span class="flex flex-none items-center gap-2 text-text-soft">
            {#if !isOpen && activeSuggestion}
              <span class="max-w-[140px] truncate font-mono text-[11px] font-normal text-accent-text">
                {formatDirectorySuggestion(activeSuggestion).title}
              </span>
            {/if}
            <SvgIcon
              paths={CHEVRON_ICON}
              className={`size-4 transition-transform duration-150 ${isOpen ? "rotate-180" : ""}`}
            />
          </span>
        </button>

        {#if isOpen}
          {#if showFilter}
            <div class="border-t border-border-subtle bg-surface/75 px-2.5 py-2">
              <div class="relative min-w-0">
                <span
                  aria-hidden="true"
                  class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-text-soft"
                >
                  <SvgIcon paths={SEARCH_ICON} className="size-3.5" />
                </span>
                <input
                  type="search"
                  aria-label="Filter directories"
                  placeholder="Filter by repo, path, or machine…"
                  class="w-full py-1.5 pl-9 pr-2.5 text-xs max-md:min-h-[40px] max-md:text-[16px]"
                  bind:value={filterQuery}
                />
              </div>
            </div>
          {/if}

          {#if suggestions.length > 0}
            {#if filteredSuggestions.length > 0}
              <div
                role="listbox"
                aria-label="Saved directories"
                class="max-h-[220px] max-sm:max-h-[244px] overflow-y-auto overscroll-contain border-t border-border-subtle divide-y divide-border-subtle/70"
              >
                {#each filteredSuggestions as s (s.value)}
                  {@const active = selectedTrimmed === s.value}
                  {@const formatted = formatDirectorySuggestion(s)}
                  <button
                    type="button"
                    role="option"
                    aria-selected={active ? "true" : "false"}
                    title={s.detail}
                    class={`flex min-h-[44px] max-md:min-h-[48px] w-full min-w-0 items-center justify-between gap-2.5 border-0 px-3 py-2.5 max-md:py-3 text-left cursor-pointer transition-colors duration-150 ${
                      active
                        ? "bg-accent-soft/85 text-text"
                        : "bg-transparent text-text hover:bg-surface-alt/70"
                    }`}
                    onclick={() => handleSelect(s.value)}
                  >
                    <span class="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span class="flex min-w-0 items-center gap-1.5">
                        <span
                          class={`truncate text-[13px] font-semibold ${
                            active ? "text-accent-text" : "text-text"
                          }`}
                        >
                          {formatted.title}
                        </span>
                        {#if formatted.repoTag}
                          <span
                            class="flex-none rounded-full bg-surface-alt px-1.5 py-0.25 text-[10.5px] font-medium text-text-muted"
                          >
                            {formatted.repoTag}
                          </span>
                        {/if}
                        {#if s.matchesTarget === false}
                          <span class="flex-none text-[10.5px] text-text-soft">other host</span>
                        {/if}
                      </span>
                      {#if formatted.subtitle}
                        <span class="truncate font-mono text-[11.5px] text-text-muted">
                          {formatted.subtitle}
                        </span>
                      {/if}
                    </span>

                    <span class="flex flex-none items-center gap-1.5">
                      {#if formatted.deviceLabel}
                        <span
                          title={formatted.deviceTitle}
                          class={`max-w-[100px] truncate rounded-full border px-2 py-0.5 font-mono text-[10.5px] ${
                            active
                              ? "border-accent/35 bg-surface text-accent-text"
                              : "border-border-subtle bg-surface text-text-muted"
                          }`}
                        >
                          {formatted.deviceLabel}
                        </span>
                      {/if}
                      {#if active}
                        <SvgIcon paths={CHECK_ICON} className="size-4 flex-none text-accent-text" />
                      {/if}
                    </span>
                  </button>
                {/each}
              </div>
            {:else}
              <div class="flex flex-col items-start gap-2 border-t border-border-subtle px-3 py-3 text-xs text-text-muted">
                <span>No saved directories match “{filterQuery.trim()}”.</span>
                <button
                  type="button"
                  class="btn btn-sm max-md:min-h-[38px]"
                  onclick={useFilterAsPath}
                >
                  Use “{filterQuery.trim()}” as path
                </button>
              </div>
            {/if}
          {/if}

          {#if wsHints.length > 0}
            <div
              class="flex flex-wrap items-center gap-1.5 border-t border-border-subtle bg-surface-alt/40 px-3 py-2 text-[11px] text-text-soft"
            >
              <span class="font-semibold uppercase tracking-[0.04em] text-[10px]">Workspaces</span>
              {#each wsHints as hint (hint)}
                <span
                  class="max-w-full truncate rounded-[6px] border border-border-subtle bg-surface/85 px-1.5 py-0.5 font-mono text-[11px] text-text-muted"
                >
                  {hint}
                </span>
              {/each}
            </div>
          {/if}
        {/if}
      </div>
    {/if}
  {/snippet}
</Field>
