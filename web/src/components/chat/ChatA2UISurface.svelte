<script lang="ts">
  import { onDestroy } from 'svelte';
  import {
    type A2UIBoundValue,
    type A2UIComponent,
    type A2UISurface,
    buttonClassForVariant,
    classifyRowKind,
    clonePlain,
    findDuplicateTitleID,
    formatA2UIActionPrompt,
    getComponentKind,
    ICON_GLYPHS,
    indexA2UIComponents,
    isSafeA2UIImageURL,
    normalizeKeyValueItems,
    normalizeTone,
    resolveA2UIPointer,
    resolveA2UIValue,
    resolveBindingPath,
    scalarText,
    setA2UIPointer,
  } from '../../lib/chat/a2ui';
  import {
    getObjectProp,
    getStringProp,
    isObjectLike,
    isString,
    type JsonObject,
    type JsonValue,
    readJsonObject,
    toJsonValue,
  } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import Badge from '../Badge.svelte';
  import ChatA2UISurface from './ChatA2UISurface.svelte';
  import ChatMarkdown from './ChatMarkdown.svelte';

  interface Props {
    surfaceData?: A2UISurface | JsonObject | null;
    title?: string;
    onAction?: (prompt: string) => void;
    rootOverride?: string;
    sharedDataModel?: JsonObject;
    scopeItem?: JsonValue;
    embedded?: boolean;
  }

  let {
    surfaceData = null,
    title = '',
    onAction = undefined,
    rootOverride = undefined,
    sharedDataModel = undefined,
    scopeItem = undefined,
    embedded = false,
  }: Props = $props();

  let modelRevision = $state(0);
  const clonedModels = new WeakMap<object, JsonObject>();
  const fallbackModel: JsonObject = {};

  function getDataModel() {
    if (sharedDataModel) {
      return sharedDataModel;
    }

    if (!isObjectLike(surfaceData)) {
      return fallbackModel;
    }

    let cached = clonedModels.get(surfaceData);

    if (!cached) {
      const cloned = clonePlain(surfaceData.dataModel || surfaceData.data_model || {});
      cached = readJsonObject(cloned) ?? {};
      clonedModels.set(surfaceData, cached);
    }

    return cached;
  }

  type A2UIReadableValue = JsonValue | A2UIBoundValue | A2UIBoundValue<string> | undefined;

  function readValue(val: A2UIReadableValue, itemScope: JsonValue | undefined, _rev: number) {
    return toJsonValue(resolveA2UIValue(val, getDataModel(), itemScope));
  }

  function readPointer(pointer: string | undefined, itemScope: JsonValue | undefined, _rev: number) {
    return toJsonValue(resolveA2UIPointer(getDataModel(), pointer, itemScope));
  }

  function readKV(rawItems: JsonValue | undefined, itemScope: JsonValue | undefined, _rev: number) {
    return normalizeKeyValueItems(rawItems, getDataModel(), itemScope);
  }

  function updatePointer(pointer: string, value: JsonValue) {
    if (!pointer) {
      return;
    }

    const model = getDataModel();

    if (setA2UIPointer(model, pointer, value)) {
      modelRevision += 1;
    }
  }

  let activeTabs = $state<Record<string, number>>({});
  let submittedButtons = $state<Record<string, boolean>>({});
  const resetTimers = new Map<string, ReturnType<typeof setTimeout>>();

  onDestroy(() => {
    for (const timer of resetTimers.values()) {
      clearTimeout(timer);
    }

    resetTimers.clear();
  });

  const rawComps = $derived(
    surfaceData && Array.isArray(surfaceData.components) ? surfaceData.components : [],
  );

  const byID = $derived(indexA2UIComponents(rawComps));

  const rootID = $derived(
    rootOverride || String(surfaceData?.root || byID.keys().next().value || '')
  );

  const duplicateTitleID = $derived(
    rootOverride ? '' : findDuplicateTitleID(byID, rootID, title)
  );

  function triggerButton(id: string, comp: A2UIComponent, itemScope: JsonValue | undefined) {
    if (!onAction) {
      return;
    }

    const model = getDataModel();

    const prompt =
      formatA2UIActionPrompt(comp.action, model, itemScope) ||
      scalarText(resolveA2UIValue(comp.label ?? comp.text, model, itemScope)).trim();

    if (!prompt) {
      return;
    }

    onAction(prompt);
    const actObj = isObjectLike(comp.action) ? readJsonObject(toJsonValue(comp.action)) : null;
    const hasEventAction = Boolean(actObj && (getObjectProp(actObj, 'event') || getObjectProp(actObj, 'context') || actObj.event || actObj.context));

    if (hasEventAction && !comp.child) {
      submittedButtons = { ...submittedButtons, [id]: true };
      const existing = resetTimers.get(id);

      if (existing) {
        clearTimeout(existing);
      }

      const timer = setTimeout(() => {
        resetTimers.delete(id);
        const next = { ...submittedButtons };
        delete next[id];
        submittedButtons = next;
      }, 1400);

      resetTimers.set(id, timer);
    }
  }

  function openA2UIModal(comp: A2UIComponent, itemScope: JsonValue | undefined) {
    const model = getDataModel();

    const modalTitle =
      scalarText(resolveA2UIValue(comp.title || 'Details', model, itemScope)) || 'Details';

    if (!(comp.contentChild && surfaceData)) {
      return;
    }

    appStore.openModal(modalTitle, ChatA2UISurface, {
      surfaceData,
      title: '',
      onAction,
      rootOverride: String(comp.contentChild),
      sharedDataModel: model,
      scopeItem: itemScope,
      embedded: true,
    });
  }

  const HEADING_TAGS = ['h1', 'h2', 'h3', 'h4', 'h5', 'h6'] as const;

  function headingTagFor(comp: A2UIComponent) {
    const rawLevel = Number(comp.level || 0);

    if (rawLevel >= 1 && rawLevel <= 6) {
      return HEADING_TAGS[Math.floor(rawLevel) - 1] ?? 'h2';
    }

    const v = String(comp.variant || comp.usageHint || 'h2').toLowerCase();

    return HEADING_TAGS.find((tag) => tag === v) ?? 'h2';
  }

  function headingClassFor(comp: A2UIComponent) {
    const rawLevel = Number(comp.level || 0);

    if (rawLevel >= 1 && rawLevel <= 5) {
      return textVariantClassFor(`h${Math.floor(rawLevel)}`);
    }

    const v = String(comp.variant || comp.usageHint || 'h2').toLowerCase();

    return textVariantClassFor(v);
  }

  function textVariantClassFor(variant: string) {
    const base = 'leading-normal min-w-0 max-w-full wrap-anywhere';

    switch (variant) {
      case 'h1':
        return `${base} font-semibold text-text text-[17px] leading-[1.3] tracking-[-0.015em]`;
      case 'h2':
        return `${base} font-semibold text-text text-[15.5px] leading-[1.35] tracking-[-0.01em]`;
      case 'h3':
        return `${base} font-semibold text-text text-[14.5px] leading-[1.35]`;
      case 'h4':
      case 'h5':
        return `${base} font-semibold text-text text-[13.5px] leading-[1.4]`;
      case 'caption':
        return `${base} text-[12.5px] leading-[1.45] text-text-soft`;
      case 'body':
        return `${base} max-md:text-[14px] max-md:leading-[1.55]`;
      default:
        return base;
    }
  }

  function alignClassFor(align: string | undefined) {
    switch (String(align || '').toLowerCase()) {
      case 'start':
        return 'items-start';
      case 'end':
        return 'items-end';
      case 'stretch':
        return 'items-stretch';
      default:
        return '';
    }
  }

  function justifyClassFor(justify: string | undefined) {
    switch (String(justify || '').toLowerCase()) {
      case 'between':
        return 'justify-between';
      case 'end':
        return 'justify-end';
      case 'center':
        return 'justify-center';
      default:
        return '';
    }
  }

  function cardToneClassFor(tone: string, isSurfaceRoot: boolean) {
    switch (tone) {
      case 'ok':
        return 'border-l-[3.5px] border-l-ok bg-[color-mix(in_srgb,var(--ok-bg)_32%,var(--surface-alt))]';
      case 'warn':
        return 'border-l-[3.5px] border-l-warn bg-[color-mix(in_srgb,var(--warn-bg)_32%,var(--surface-alt))]';
      case 'danger':
        return 'border-l-[3.5px] border-l-danger bg-[color-mix(in_srgb,var(--danger-bg)_32%,var(--surface-alt))]';
      case 'info':
        return 'border-l-[3.5px] border-l-accent bg-[color-mix(in_srgb,var(--accent-soft)_32%,var(--surface-alt))]';
      default:
        return isSurfaceRoot ? '!p-0 !border-0 !rounded-none !bg-transparent' : '';
    }
  }

  function metricToneClassFor(tone: string) {
    switch (tone) {
      case 'ok':
        return 'border-l-[3.5px] border-l-ok bg-[color-mix(in_srgb,var(--ok-bg)_34%,var(--surface-alt))]';
      case 'warn':
        return 'border-l-[3.5px] border-l-warn bg-[color-mix(in_srgb,var(--warn-bg)_34%,var(--surface-alt))]';
      case 'danger':
        return 'border-l-[3.5px] border-l-danger bg-[color-mix(in_srgb,var(--danger-bg)_34%,var(--surface-alt))]';
      case 'info':
        return 'border-l-[3.5px] border-l-accent bg-[color-mix(in_srgb,var(--accent-soft)_34%,var(--surface-alt))]';
      default:
        return '';
    }
  }

  function gridClassFor(comp: A2UIComponent) {
    const cols = Number(comp.columns);

    if (Number.isFinite(cols) && cols > 0) {
      switch (Math.min(Math.max(Math.floor(cols), 1), 6)) {
        case 1:
          return 'grid grid-cols-1 gap-2.5';
        case 2:
          return 'grid grid-cols-2 gap-2.5';
        case 3:
          return 'grid grid-cols-3 gap-2.5';
        case 4:
          return 'grid grid-cols-4 gap-2.5';
        case 5:
          return 'grid grid-cols-5 gap-2.5';
        case 6:
          return 'grid grid-cols-6 gap-2.5';
      }
    }

    return 'grid grid-cols-[repeat(auto-fit,minmax(160px,1fr))] gap-2.5';
  }
</script>

{#snippet renderComponent(
  compID: string,
  itemScope: JsonValue | undefined,
  visiting: string[],
  isSurfaceRoot: boolean
)}
  {@const id = String(compID || "")}
  {@const comp = id ? byID.get(id) : undefined}
  {#if !(id && comp)}
    <span class="text-xs text-text-soft">{id ? `[missing ${id}]` : ""}</span>
  {:else if visiting.includes(id)}
    <span class="text-xs text-text-soft">[cycle {id}]</span>
  {:else}
    {@const nextVisiting = [...visiting, id]}
    {@const kind = getComponentKind(comp)}

    {#if kind === "Column"}
      {@const children = Array.isArray(comp.children) ? comp.children : []}
      <div
        class={[
          "flex flex-col gap-2.5 min-w-0 max-w-full",
          alignClassFor(comp.align),
          justifyClassFor(comp.justify),
        ]
          .filter(Boolean)
          .join(" ")}
      >
        {#each children as cid}
          {#if !(duplicateTitleID && String(cid) === duplicateTitleID)}
            {@render renderComponent(String(cid), itemScope, nextVisiting, false)}
          {/if}
        {/each}
      </div>
    {:else if kind === "Row"}
      {@const children = Array.isArray(comp.children) ? comp.children : []}
      {@const rowKind = classifyRowKind(children, byID)}
      <div
        class={[
          rowKind === "metrics"
            ? "grid grid-cols-[repeat(auto-fit,minmax(min(140px,100%),1fr))] max-sm:grid-cols-[repeat(auto-fit,minmax(min(130px,100%),1fr))] max-sm:gap-2 gap-2.5 items-stretch min-w-0 max-w-full"
            : rowKind === "actions"
              ? "flex flex-wrap items-center gap-2 pt-0.5 min-w-0 max-w-full max-[480px]:[&>.btn]:flex-auto"
              : "flex flex-wrap items-center gap-2.5 min-w-0 max-w-full",
          alignClassFor(comp.align),
          justifyClassFor(comp.justify),
        ]
          .filter(Boolean)
          .join(" ")}
      >
        {#each children as cid}
          {@render renderComponent(String(cid), itemScope, nextVisiting, false)}
        {/each}
      </div>
    {:else if kind === "Grid"}
      {@const children = Array.isArray(comp.children) ? comp.children : []}
      <div class={gridClassFor(comp)}>
        {#each children as cid}
          {#if !(duplicateTitleID && String(cid) === duplicateTitleID)}
            {@render renderComponent(String(cid), itemScope, nextVisiting, false)}
          {/if}
        {/each}
      </div>
    {:else if kind === "Card"}
      {@const tone = comp.tone ? normalizeTone(comp.tone) : ""}
      <div
        class={[
          "flex flex-col gap-2.5 px-[15px] py-[13px] max-sm:px-3 max-sm:py-[11px] rounded-[12px] border border-border-subtle bg-surface-alt min-w-0 max-w-full",
          cardToneClassFor(tone, isSurfaceRoot),
        ]
          .filter(Boolean)
          .join(" ")}
      >
        {#if comp.child}
          {#if !(duplicateTitleID && String(comp.child) === duplicateTitleID)}
            {@render renderComponent(String(comp.child), itemScope, nextVisiting, false)}
          {/if}
        {:else if Array.isArray(comp.children)}
          {#each comp.children as cid}
            {#if !(duplicateTitleID && String(cid) === duplicateTitleID)}
              {@render renderComponent(String(cid), itemScope, nextVisiting, false)}
            {/if}
          {/each}
        {/if}
      </div>
    {:else if kind === "List"}
      <div class="flex flex-col gap-2 min-w-0 max-w-full">
        {#if Array.isArray(comp.children)}
          {#if comp.children.length === 0}
            <div
              class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
            >
              No items
            </div>
          {:else}
            {#each comp.children as cid}
              {@render renderComponent(String(cid), itemScope, nextVisiting, false)}
            {/each}
          {/if}
        {:else if isObjectLike(comp.children)}
          {@const tmpl = readJsonObject(toJsonValue(comp.children))}
          {@const tmplID = getStringProp(tmpl, 'componentId') || getStringProp(tmpl, 'component_id')}
          {@const listPath = getStringProp(tmpl, 'path') || getStringProp(tmpl, 'dataBinding')}
          {@const items = readPointer(listPath, itemScope, modelRevision)}
          {#if !Array.isArray(items) || items.length === 0}
            <div
              class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
            >
              No items
            </div>
          {:else}
            {#each items as item}
              {@render renderComponent(tmplID, item, nextVisiting, false)}
            {/each}
          {/if}
        {/if}
      </div>
    {:else if kind === "Tabs"}
      {@const tabs = Array.isArray(comp.tabItems)
        ? comp.tabItems
        : Array.isArray(comp.tabs)
          ? comp.tabs
          : []}
      {#if tabs.length === 0}
        <div
          class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
        >
          No tabs
        </div>
      {:else}
        {@const activeIdx = Math.min(Math.max(activeTabs[id] ?? 0, 0), tabs.length - 1)}
        {@const curTab = tabs[activeIdx]}
        <div class="flex flex-col gap-2.5 min-w-0 max-w-full">
          <div
            class="flex flex-nowrap overflow-x-auto max-w-full [-webkit-overflow-scrolling:touch] [scrollbar-width:thin] gap-1 p-1 rounded-[10px] border border-border-subtle bg-surface-alt"
            role="tablist"
          >
            {#each tabs as tab, idx}
              {@const tabTitle = scalarText(
                readValue(tab.title || tab.label || `Tab ${idx + 1}`, itemScope, modelRevision),
              )}
              {@const isSel = idx === activeIdx}
              <button
                type="button"
                role="tab"
                aria-selected={isSel ? "true" : "false"}
                class={`appearance-none flex-none whitespace-nowrap min-h-[34px] max-md:min-h-[40px] border rounded-[7px] px-3 py-1.5 max-md:px-3.5 max-md:py-2 font-[inherit] text-[12.5px] max-md:text-[13px] cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${isSel ? "bg-surface border-[color-mix(in_srgb,var(--accent)_40%,var(--border))] text-accent-text font-semibold shadow-btn" : "border-transparent bg-transparent text-text-muted font-medium hover:text-text hover:bg-[color-mix(in_srgb,var(--surface)_55%,transparent)]"}`}
                onclick={() => {
                  activeTabs = { ...activeTabs, [id]: idx };
                }}
              >
                {tabTitle}
              </button>
            {/each}
          </div>
          <div class="min-w-0 max-w-full" role="tabpanel">
            {#if curTab?.child}
              {@render renderComponent(String(curTab.child), itemScope, nextVisiting, false)}
            {/if}
          </div>
        </div>
      {/if}
    {:else if kind === "Divider"}
      <hr class="border-0 border-t border-border-subtle my-1" />
    {:else if kind === "Modal"}
      {@const modalTitle =
        scalarText(readValue(comp.title || "Details", itemScope, modelRevision)) || "Details"}
      <div>
        {#if comp.entryPointChild}
          <button
            type="button"
            class="bg-transparent border-0 p-0 [text-align:inherit] [font:inherit] text-inherit w-full cursor-pointer"
            onclick={(ev) => {
              ev.stopPropagation();
              openA2UIModal(comp, itemScope);
            }}
          >
            {@render renderComponent(String(comp.entryPointChild), itemScope, nextVisiting, false)}
          </button>
        {:else}
          <button type="button" class="btn btn-sm" onclick={() => openA2UIModal(comp, itemScope)}>
            {modalTitle}
          </button>
        {/if}
      </div>
    {:else if kind === "Text"}
      {@const variant = String(comp.variant || comp.usageHint || "body").toLowerCase()}
      {@const useMarkdown = Boolean(comp.markdown)}
      {@const txt = scalarText(readValue(comp.text, itemScope, modelRevision))}
      <div class={textVariantClassFor(variant)}>
        {#if variant === "code"}
          <pre
            class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-auto min-w-0 max-w-full w-full max-h-[220px] m-0 [&_code]:wrap-anywhere [&_code]:break-words"
          ><code>{txt}</code></pre>
        {:else if useMarkdown}
          <ChatMarkdown content={txt} />
        {:else}
          {txt}
        {/if}
      </div>
    {:else if kind === "Heading"}
      {@const txt = scalarText(readValue(comp.text ?? comp.label, itemScope, modelRevision))}
      <svelte:element this={headingTagFor(comp)} class={headingClassFor(comp)}>
        {txt}
      </svelte:element>
    {:else if kind === "Icon"}
      {@const iconName = scalarText(readValue(comp.name, itemScope, modelRevision))
        .trim()
        .toLowerCase()}
      <span class="inline-flex items-center justify-center text-[14px]" aria-hidden="true">
        {ICON_GLYPHS[iconName] || "•"}
      </span>
    {:else if kind === "Image"}
      {@const rawSrc = scalarText(readValue(comp.url ?? comp.src, itemScope, modelRevision))}
      {@const alt = scalarText(
        readValue(comp.alt || comp.description || "image", itemScope, modelRevision),
      )}
      {#if !isSafeA2UIImageURL(rawSrc)}
        <div
          class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
        >
          [blocked image URL]
        </div>
      {:else}
        <img
          class="block max-w-full max-h-[360px] h-auto rounded-[8px] border border-border"
          src={rawSrc}
          {alt}
          loading="lazy"
        />
      {/if}
    {:else if kind === "Badge"}
      {@const txt = scalarText(readValue(comp.text ?? comp.label, itemScope, modelRevision))}
      {@const tone = normalizeTone(readValue(comp.tone, itemScope, modelRevision))}
      <span>
        <Badge text={txt} variant={tone} />
      </span>
    {:else if kind === "Metric"}
      {@const tone = comp.tone
        ? normalizeTone(readValue(comp.tone, itemScope, modelRevision))
        : "neutral"}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const value = scalarText(readValue(comp.value, itemScope, modelRevision))}
      {@const delta = scalarText(readValue(comp.delta, itemScope, modelRevision))}
      <div
        class={`flex flex-col gap-1 px-[13px] py-[11px] rounded-[11px] border border-border-subtle bg-surface-alt min-w-0 flex-[1_1_130px] ${metricToneClassFor(tone)}`}
      >
        {#if label}
          <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
            {label}
          </div>
        {/if}
        <div class="text-[20px] max-sm:text-[18px] font-bold leading-[1.2] tracking-[-0.02em] text-text tabular-nums">
          {value}
        </div>
        {#if delta}
          <div class="text-[11.5px] text-text-muted">{delta}</div>
        {/if}
      </div>
    {:else if kind === "KeyValue"}
      {@const kvRows = readKV(toJsonValue(comp.items), itemScope, modelRevision)}
      <div
        class="grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] max-sm:grid-cols-1 gap-x-4 gap-y-2 max-sm:gap-y-0.5 py-0.5 text-[13px] m-0"
      >
        {#if kvRows.length === 0}
          <div
            class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
          >
            No details
          </div>
        {:else}
          {#each kvRows as row}
            {#if row.key}
              <div
                class="text-text-soft font-medium whitespace-normal wrap-anywhere max-w-[200px] max-sm:max-w-none text-[12.5px] max-sm:mt-2 max-sm:first:mt-0 max-sm:text-[11px] max-sm:uppercase max-sm:tracking-[0.03em]"
              >
                {row.key}
              </div>
              <div class="text-text min-w-0 wrap-anywhere break-words m-0 leading-[1.45]">
                {row.value}
              </div>
            {:else}
              <div class="text-text min-w-0 wrap-anywhere break-words m-0 leading-[1.45] col-span-full">
                {row.value}
              </div>
            {/if}
          {/each}
        {/if}
      </div>
    {:else if kind === "Table"}
      {@const rawCols = Array.isArray(comp.columns) ? comp.columns : []}
      {@const cols = rawCols.map((c) =>
        isString(c)
          ? { key: c, label: c }
          : { key: c.key || c.label || "", label: c.label || c.key || "" },
      )}
      {@const rowsVal = readValue(toJsonValue(comp.rows), itemScope, modelRevision)}
      {@const rows = Array.isArray(rowsVal) ? rowsVal : []}
      <div
        class="w-full max-w-full overflow-x-auto [-webkit-overflow-scrolling:touch] border border-border-subtle rounded-[11px] bg-surface shadow-card"
      >
        <table
          class="w-full border-collapse text-[13px] [&_th]:text-left [&_th]:px-3 [&_th]:py-[9px] [&_th]:border-b [&_th]:border-border-subtle [&_th]:align-middle [&_th]:min-w-[72px] [&_th]:text-[11.5px] [&_th]:font-semibold [&_th]:uppercase [&_th]:tracking-[0.03em] [&_th]:text-text-muted [&_th]:bg-surface-alt [&_th]:whitespace-nowrap [&_td]:text-left [&_td]:px-3 [&_td]:py-[9px] [&_td]:border-b [&_td]:border-border-subtle [&_td]:align-middle [&_td]:min-w-[72px] [&_td]:text-text [&_td]:wrap-break-word [&_td]:break-normal [&_td]:max-w-[320px] max-[480px]:[&_td]:max-w-[220px] [&_tbody_tr:last-child_td]:border-b-0 [&_tbody_tr:hover_td]:bg-[color-mix(in_srgb,var(--surface-alt)_55%,transparent)]"
        >
          {#if cols.length > 0}
            <thead>
              <tr>
                {#each cols as col}
                  <th>{col.label}</th>
                {/each}
              </tr>
            </thead>
          {/if}
          <tbody>
            {#if rows.length === 0}
              <tr>
                <td
                  colspan={Math.max(cols.length, 1)}
                  class="!text-center !text-text-soft !py-[18px] !px-3 !text-[13px]"
                >
                  No rows
                </td>
              </tr>
            {:else}
              {#each rows as row}
                {@const clickable = Boolean(comp.rowAction && onAction)}
                {#if clickable}
                  <!-- biome-ignore lint/a11y/useSemanticElements: tr cannot be replaced with button inside tbody -->
                  <tr
                    class="cursor-pointer transition-colors duration-100 hover:bg-surface-alt focus-visible:bg-surface-alt focus-visible:outline-none max-md:[&_td]:py-[11px]"
                    tabindex="0"
                    role="button"
                    onclick={() => {
                      const prompt = formatA2UIActionPrompt(comp.rowAction, getDataModel(), row);

                      if (prompt) {
                        onAction?.(prompt);
                      }
                    }}
                    onkeydown={(ev) => {
                      if (ev.key === 'Enter' || ev.key === ' ') {
                        ev.preventDefault();
                        const prompt = formatA2UIActionPrompt(comp.rowAction, getDataModel(), row);

                        if (prompt) {
                          onAction?.(prompt);
                        }
                      }
                    }}
                  >
                    {#if Array.isArray(row)}
                      {#each row as cellVal}
                        <td>{scalarText(readValue(cellVal, itemScope, modelRevision))}</td>
                      {/each}
                    {:else}
                      {@const rowObj = readJsonObject(row)}
                      {#if rowObj}
                        {#each cols as col}
                          <td>{scalarText(readValue(rowObj[col.key], row, modelRevision))}</td>
                        {/each}
                      {/if}
                    {/if}
                  </tr>
                {:else}
                  <tr>
                    {#if Array.isArray(row)}
                      {#each row as cellVal}
                        <td>{scalarText(readValue(cellVal, itemScope, modelRevision))}</td>
                      {/each}
                    {:else}
                      {@const rowObj = readJsonObject(row)}
                      {#if rowObj}
                        {#each cols as col}
                          <td>{scalarText(readValue(rowObj[col.key], row, modelRevision))}</td>
                        {/each}
                      {/if}
                    {/if}
                  </tr>
                {/if}
              {/each}
            {/if}
          </tbody>
        </table>
      </div>
    {:else if kind === "Button"}
      {@const cls = buttonClassForVariant(comp.variant)}
      {@const labelText = scalarText(
        readValue(comp.label ?? comp.text ?? "Action", itemScope, modelRevision),
      )}
      <button
        type="button"
        class={cls}
        onclick={() => triggerButton(id, comp, itemScope)}
      >
        {#if comp.child}
          {@render renderComponent(String(comp.child), itemScope, nextVisiting, false)}
        {:else}
          {submittedButtons[id] ? "Submitted ✓" : labelText}
        {/if}
      </button>
    {:else if kind === "TextField" || kind === "TextArea"}
      {@const path = resolveBindingPath(comp.value)}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const variant =
        kind === "TextArea"
          ? "longtext"
          : String(comp.variant || "shortText").toLowerCase()}
      {@const val = scalarText(readValue(comp.value, itemScope, modelRevision))}
      {@const placeholder = scalarText(
        readValue(comp.placeholder || "", itemScope, modelRevision),
      )}
      <label class="flex flex-col gap-[5px] min-w-0 max-w-full">
        {#if label}
          <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
        {/if}
        {#if variant === "longtext"}
          <textarea
            class="w-full min-w-0 min-h-[38px] max-md:min-h-[42px] px-2.5 py-2 max-md:px-3 max-md:py-[9px] rounded-[8px] border border-[color-mix(in_srgb,var(--border-strong)_78%,transparent)] bg-surface text-text font-[inherit] text-[13.5px] max-md:text-[16px] transition-[border-color,box-shadow] duration-150 hover:border-border-strong focus:border-accent focus:shadow-[var(--focus-ring)] focus:outline-none"
            rows={Number(comp.rows) || 3}
            value={val}
            {placeholder}
            oninput={(ev) => {
              if (path) {
                updatePointer(path, ev.currentTarget.value);
              }
            }}
          ></textarea>
        {:else}
          <input
            class="w-full min-w-0 min-h-[38px] max-md:min-h-[42px] px-2.5 py-2 max-md:px-3 max-md:py-[9px] rounded-[8px] border border-[color-mix(in_srgb,var(--border-strong)_78%,transparent)] bg-surface text-text font-[inherit] text-[13.5px] max-md:text-[16px] transition-[border-color,box-shadow] duration-150 hover:border-border-strong focus:border-accent focus:shadow-[var(--focus-ring)] focus:outline-none"
            type={variant === "number" ? "number" : variant === "obscured" ? "password" : "text"}
            value={val}
            {placeholder}
            oninput={(ev) => {
              if (path) {
                const nextVal =
                  variant === "number" ? Number(ev.currentTarget.value) : ev.currentTarget.value;
                updatePointer(path, nextVal);
              }
            }}
          />
        {/if}
      </label>
    {:else if kind === "Select"}
      {@const path = resolveBindingPath(comp.value)}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const opts = Array.isArray(comp.options) ? comp.options : []}
      {@const curVal = scalarText(readValue(comp.value, itemScope, modelRevision))}
      <label class="flex flex-col gap-[5px] min-w-0 max-w-full">
        {#if label}
          <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
        {/if}
        <select
          class="w-full min-w-0 min-h-[38px] max-md:min-h-[42px] px-2.5 py-2 max-md:px-3 max-md:py-[9px] rounded-[8px] border border-[color-mix(in_srgb,var(--border-strong)_78%,transparent)] bg-surface text-text font-[inherit] text-[13.5px] max-md:text-[16px] transition-[border-color,box-shadow] duration-150 hover:border-border-strong focus:border-accent focus:shadow-[var(--focus-ring)] focus:outline-none"
          value={curVal}
          onchange={(ev) => {
            if (path) {
              updatePointer(path, ev.currentTarget.value);
            }
          }}
        >
          {#each opts as opt}
            {@const optVal =
              isString(opt) ? opt : String(opt.value ?? opt.label ?? '')}
            {@const optLbl =
              isString(opt)
                ? opt
                : scalarText(readValue(opt.label ?? opt.value ?? '', itemScope, modelRevision))}
            <option value={optVal}>{optLbl}</option>
          {/each}
        </select>
      </label>
    {:else if kind === "CheckBox"}
      {@const path = resolveBindingPath(comp.value)}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const checked = Boolean(readValue(comp.value, itemScope, modelRevision))}
      <label
        class="inline-flex items-center gap-2.5 min-h-[36px] max-md:min-h-[40px] py-[3px] pr-1.5 pl-0.5 rounded-[8px] text-[13.5px] max-md:text-[14px] cursor-pointer transition-colors duration-150 hover:bg-[color-mix(in_srgb,var(--surface)_60%,transparent)] [&_input[type='checkbox']]:w-[18px] [&_input[type='checkbox']]:h-[18px] max-md:[&_input[type='checkbox']]:w-5 max-md:[&_input[type='checkbox']]:h-5 [&_input[type='checkbox']]:flex-none [&_input[type='checkbox']]:accent-accent [&_input[type='checkbox']]:cursor-pointer"
      >
        <input
          type="checkbox"
          {checked}
          onchange={(ev) => {
            if (path) {
              updatePointer(path, Boolean(ev.currentTarget.checked));
            }
          }}
        />
        <span>{label}</span>
      </label>
    {:else if kind === "ChoicePicker"}
      {@const path = resolveBindingPath(comp.value)}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const multi =
        String(comp.variant || "").toLowerCase() === "multipleselection" || Boolean(comp.multiple)}
      {@const opts = Array.isArray(comp.options) ? comp.options : []}
      {@const cur = readValue(comp.value, itemScope, modelRevision)}
      {@const curArr = Array.isArray(cur)
        ? cur.map(String)
        : cur !== undefined && cur !== null
          ? [String(cur)]
          : []}
      <div class="flex flex-col gap-[5px] min-w-0 max-w-full">
        {#if label}
          <div class="text-[12.5px] font-semibold text-text-muted">{label}</div>
        {/if}
        <div class="flex flex-wrap gap-2">
          {#if opts.length === 0}
            <div
              class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
            >
              No options
            </div>
          {:else}
            {#each opts as opt}
              {@const optVal =
                isString(opt) ? opt : String(opt.value ?? opt.label ?? '')}
              {@const optLbl =
                isString(opt)
                  ? opt
                  : scalarText(readValue(opt.label ?? opt.value ?? '', itemScope, modelRevision))}
              {@const selected = curArr.includes(optVal)}
              <button
                type="button"
                class={selected ? 'btn btn-sm btn-primary' : 'btn btn-sm'}
                aria-pressed={selected ? 'true' : 'false'}
                onclick={() => {
                  if (!path) {
                    return;
                  }

                  if (multi) {
                    const next = selected
                      ? curArr.filter((v) => v !== optVal)
                      : [...curArr, optVal];
                    updatePointer(path, next);
                  } else {
                    updatePointer(path, optVal);
                  }
                }}
              >
                {optLbl}
              </button>
            {/each}
          {/if}
        </div>
      </div>
    {:else if kind === "Slider"}
      {@const path = resolveBindingPath(comp.value)}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const min = comp.min ?? 0}
      {@const max = comp.max ?? 100}
      {@const step = comp.step ?? 1}
      {@const curVal = readValue(comp.value, itemScope, modelRevision) ?? min}
      <div class="flex flex-col gap-[5px] min-w-0 max-w-full">
        <div class="flex flex-wrap items-center gap-2.5 min-w-0 max-w-full justify-between">
          <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
          <span class="font-mono text-xs">{String(curVal)}</span>
        </div>
        <input
          type="range"
          class="appearance-none w-full min-h-[32px] max-md:min-h-[40px] bg-transparent accent-accent cursor-pointer focus-visible:outline-none [&::-webkit-slider-runnable-track]:h-1.5 [&::-webkit-slider-runnable-track]:rounded-full [&::-webkit-slider-runnable-track]:bg-border-subtle [&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:w-[18px] [&::-webkit-slider-thumb]:h-[18px] [&::-webkit-slider-thumb]:-mt-1.5 [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:bg-accent [&::-webkit-slider-thumb]:border-2 [&::-webkit-slider-thumb]:border-surface [&::-webkit-slider-thumb]:shadow-btn [&::-webkit-slider-thumb]:transition-[transform,box-shadow] [&::-webkit-slider-thumb]:duration-100 focus-visible:[&::-webkit-slider-thumb]:shadow-[var(--focus-ring)] [&::-moz-range-track]:h-1.5 [&::-moz-range-track]:rounded-full [&::-moz-range-track]:bg-border-subtle [&::-moz-range-thumb]:w-[18px] [&::-moz-range-thumb]:h-[18px] [&::-moz-range-thumb]:rounded-full [&::-moz-range-thumb]:bg-accent [&::-moz-range-thumb]:border-2 [&::-moz-range-thumb]:border-surface [&::-moz-range-thumb]:shadow-btn"
          min={String(min)}
          max={String(max)}
          step={String(step)}
          value={String(curVal)}
          oninput={(ev) => {
            const num = Number(ev.currentTarget.value);
            if (path) {
              updatePointer(path, num);
            }
          }}
        />
      </div>
    {:else if kind === "DateTimeInput"}
      {@const path = resolveBindingPath(comp.value)}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const enableDate = comp.enableDate !== false}
      {@const enableTime = Boolean(comp.enableTime)}
      {@const inputType =
        enableDate && enableTime ? "datetime-local" : enableTime ? "time" : "date"}
      {@const val = scalarText(readValue(comp.value, itemScope, modelRevision))}
      <label class="flex flex-col gap-[5px] min-w-0 max-w-full">
        {#if label}
          <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
        {/if}
        <input
          type={inputType}
          class="w-full min-w-0 min-h-[38px] max-md:min-h-[42px] px-2.5 py-2 max-md:px-3 max-md:py-[9px] rounded-[8px] border border-[color-mix(in_srgb,var(--border-strong)_78%,transparent)] bg-surface text-text font-[inherit] text-[13.5px] max-md:text-[16px] transition-[border-color,box-shadow] duration-150 hover:border-border-strong focus:border-accent focus:shadow-[var(--focus-ring)] focus:outline-none"
          value={val}
          onchange={(ev) => {
            if (path) {
              updatePointer(path, ev.currentTarget.value);
            }
          }}
        />
      </label>
    {:else}
      <div class="text-xs text-text-soft">[Unsupported A2UI component: {kind || "unknown"}]</div>
    {/if}
  {/if}
{/snippet}

{#if embedded}
  {#if !isObjectLike(surfaceData)}
    <div
      class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
    >
      Invalid A2UI surface
    </div>
  {:else if !(rootID && byID.has(rootID))}
    <div
      class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
    >
      Empty A2UI surface
    </div>
  {:else}
    {@render renderComponent(rootID, scopeItem, [], true)}
  {/if}
{:else}
  <div
    class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words flex flex-col gap-3 [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px] [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere"
  >
    {#if title}
      <div
        class="font-semibold text-[13.5px] leading-[1.35] tracking-[-0.01em] mb-2.5 pb-2 border-b border-border-subtle text-text wrap-anywhere break-words"
      >
        {title}
      </div>
    {/if}
    {#if !isObjectLike(surfaceData)}
      <div
        class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
      >
        Invalid A2UI surface
      </div>
    {:else if !(rootID && byID.has(rootID))}
      <div
        class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center"
      >
        Empty A2UI surface
      </div>
    {:else}
      {@render renderComponent(rootID, scopeItem, [], true)}
    {/if}
  </div>
{/if}
