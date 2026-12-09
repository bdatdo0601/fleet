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
      return `a2ui-text a2ui-text-h${rawLevel}`;
    }

    const v = String(comp.variant || comp.usageHint || 'h2').toLowerCase();

    return `a2ui-text a2ui-text-${v}`;
  }

  function gridStyleFor(comp: A2UIComponent) {
    const cols = Number(comp.columns);

    if (Number.isFinite(cols) && cols > 0) {
      return `display: grid; grid-template-columns: repeat(${Math.floor(cols)}, minmax(0, 1fr)); gap: 10px;`;
    }

    return 'display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); gap: 10px;';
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
    <span class="small muted">{id ? `[missing ${id}]` : ""}</span>
  {:else if visiting.includes(id)}
    <span class="small muted">[cycle {id}]</span>
  {:else}
    {@const nextVisiting = [...visiting, id]}
    {@const kind = getComponentKind(comp)}

    {#if kind === "Column"}
      {@const children = Array.isArray(comp.children) ? comp.children : []}
      <div
        class={[
          "a2ui-col",
          comp.align ? `a2ui-align-${String(comp.align).toLowerCase()}` : "",
          comp.justify ? `a2ui-justify-${String(comp.justify).toLowerCase()}` : "",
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
          "a2ui-row",
          rowKind === "metrics"
            ? "a2ui-metrics-row"
            : rowKind === "actions"
              ? "a2ui-actions-row"
              : "",
          comp.align ? `a2ui-align-${String(comp.align).toLowerCase()}` : "",
          comp.justify ? `a2ui-justify-${String(comp.justify).toLowerCase()}` : "",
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
      <div class="a2ui-grid" style={gridStyleFor(comp)}>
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
          "a2ui-card",
          tone ? `a2ui-card-${tone}` : isSurfaceRoot ? "a2ui-card-flat" : "",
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
      <div class="a2ui-list">
        {#if Array.isArray(comp.children)}
          {#if comp.children.length === 0}
            <div class="a2ui-empty">No items</div>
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
            <div class="a2ui-empty">No items</div>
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
        <div class="a2ui-empty">No tabs</div>
      {:else}
        {@const activeIdx = Math.min(Math.max(activeTabs[id] ?? 0, 0), tabs.length - 1)}
        {@const curTab = tabs[activeIdx]}
        <div class="a2ui-tabs">
          <div class="a2ui-tab-bar" role="tablist">
            {#each tabs as tab, idx}
              {@const tabTitle = scalarText(
                readValue(tab.title || tab.label || `Tab ${idx + 1}`, itemScope, modelRevision),
              )}
              {@const isSel = idx === activeIdx}
              <button
                type="button"
                role="tab"
                aria-selected={isSel ? "true" : "false"}
                class={isSel ? "a2ui-tab-btn active" : "a2ui-tab-btn"}
                onclick={() => {
                  activeTabs = { ...activeTabs, [id]: idx };
                }}
              >
                {tabTitle}
              </button>
            {/each}
          </div>
          <div class="a2ui-tab-panel" role="tabpanel">
            {#if curTab?.child}
              {@render renderComponent(String(curTab.child), itemScope, nextVisiting, false)}
            {/if}
          </div>
        </div>
      {/if}
    {:else if kind === "Divider"}
      <hr class="a2ui-divider" />
    {:else if kind === "Modal"}
      {@const modalTitle =
        scalarText(readValue(comp.title || "Details", itemScope, modelRevision)) || "Details"}
      <div class="a2ui-modal-trigger">
        {#if comp.entryPointChild}
          <button
            type="button"
            style="background: none; border: 0; padding: 0; text-align: inherit; font: inherit; color: inherit; width: 100%; cursor: pointer;"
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
      <div class={`a2ui-text a2ui-text-${variant}`}>
        {#if variant === "code"}
          <pre class="code-block small"><code>{txt}</code></pre>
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
      <span class="a2ui-icon" aria-hidden="true">{ICON_GLYPHS[iconName] || "•"}</span>
    {:else if kind === "Image"}
      {@const rawSrc = scalarText(readValue(comp.url ?? comp.src, itemScope, modelRevision))}
      {@const alt = scalarText(
        readValue(comp.alt || comp.description || "image", itemScope, modelRevision),
      )}
      {#if !isSafeA2UIImageURL(rawSrc)}
        <div class="a2ui-empty">[blocked image URL]</div>
      {:else}
        <img class="a2ui-image" src={rawSrc} {alt} loading="lazy" />
      {/if}
    {:else if kind === "Badge"}
      {@const txt = scalarText(readValue(comp.text ?? comp.label, itemScope, modelRevision))}
      {@const tone = normalizeTone(readValue(comp.tone, itemScope, modelRevision))}
      <span class="a2ui-badge-wrap">
        <Badge text={txt} variant={tone} />
      </span>
    {:else if kind === "Metric"}
      {@const tone = comp.tone
        ? normalizeTone(readValue(comp.tone, itemScope, modelRevision))
        : "neutral"}
      {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
      {@const value = scalarText(readValue(comp.value, itemScope, modelRevision))}
      {@const delta = scalarText(readValue(comp.delta, itemScope, modelRevision))}
      <div class={`a2ui-metric a2ui-metric-${tone}`}>
        {#if label}
          <div class="a2ui-metric-label">{label}</div>
        {/if}
        <div class="a2ui-metric-value">{value}</div>
        {#if delta}
          <div class="a2ui-metric-delta">{delta}</div>
        {/if}
      </div>
    {:else if kind === "KeyValue"}
      {@const kvRows = readKV(toJsonValue(comp.items), itemScope, modelRevision)}
      <div class="kv-list">
        {#if kvRows.length === 0}
          <div class="a2ui-empty">No details</div>
        {:else}
          {#each kvRows as row}
            {#if row.key}
              <div class="kv-label">{row.key}</div>
              <div class="kv-value">{row.value}</div>
            {:else}
              <div class="kv-value kv-span-full">{row.value}</div>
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
      <div class="a2ui-table-wrap">
        <table class="a2ui-table">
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
                <td colspan={Math.max(cols.length, 1)} class="a2ui-table-empty">No rows</td>
              </tr>
            {:else}
              {#each rows as row}
                {@const clickable = Boolean(comp.rowAction && onAction)}
                {#if clickable}
                  <!-- biome-ignore lint/a11y/useSemanticElements: tr cannot be replaced with button inside tbody -->
                  <tr
                    class="a2ui-table-row-clickable"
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
      <label class="a2ui-field">
        {#if label}
          <span class="a2ui-field-label">{label}</span>
        {/if}
        {#if variant === "longtext"}
          <textarea
            class="a2ui-input"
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
            class="a2ui-input"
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
      <label class="a2ui-field">
        {#if label}
          <span class="a2ui-field-label">{label}</span>
        {/if}
        <select
          class="a2ui-input"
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
      <label class="a2ui-checkbox">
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
      <div class="a2ui-field">
        {#if label}
          <div class="a2ui-field-label">{label}</div>
        {/if}
        <div class="a2ui-choices">
          {#if opts.length === 0}
            <div class="a2ui-empty">No options</div>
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
      <div class="a2ui-field">
        <div class="a2ui-row a2ui-justify-between">
          <span class="a2ui-field-label">{label}</span>
          <span class="mono small">{String(curVal)}</span>
        </div>
        <input
          type="range"
          class="a2ui-slider"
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
      <label class="a2ui-field">
        {#if label}
          <span class="a2ui-field-label">{label}</span>
        {/if}
        <input
          type={inputType}
          class="a2ui-input"
          value={val}
          onchange={(ev) => {
            if (path) {
              updatePointer(path, ev.currentTarget.value);
            }
          }}
        />
      </label>
    {:else}
      <div class="small muted">[Unsupported A2UI component: {kind || "unknown"}]</div>
    {/if}
  {/if}
{/snippet}

{#if embedded}
  {#if !isObjectLike(surfaceData)}
    <div class="a2ui-empty">Invalid A2UI surface</div>
  {:else if !(rootID && byID.has(rootID))}
    <div class="a2ui-empty">Empty A2UI surface</div>
  {:else}
    {@render renderComponent(rootID, scopeItem, [], true)}
  {/if}
{:else}
  <div class="gen-native-card a2ui-surface">
    {#if title}
      <div class="gen-widget-title">{title}</div>
    {/if}
    {#if !isObjectLike(surfaceData)}
      <div class="a2ui-empty">Invalid A2UI surface</div>
    {:else if !(rootID && byID.has(rootID))}
      <div class="a2ui-empty">Empty A2UI surface</div>
    {:else}
      {@render renderComponent(rootID, scopeItem, [], true)}
    {/if}
  </div>
{/if}
