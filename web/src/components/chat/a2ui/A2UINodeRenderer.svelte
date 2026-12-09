<script module lang="ts">
  import type {
    A2UIBoundValue,
    A2UIComponent,
    A2UIKeyValueRow,
  } from "../../../lib/chat/a2ui";
  import type { ResolvedWidgetActionView } from "../../../lib/chat/widgetActionState";
  import type { JsonObject, JsonValue } from "../../../lib/decode";

  export type A2UIReadableValue = JsonValue | A2UIBoundValue | A2UIBoundValue<string> | undefined;

  export interface A2UISurfaceContext {
    byID: ReadonlyMap<string, A2UIComponent>;
    duplicateTitleID: string;
    hasActionHandler: boolean;
    disabled: boolean;
    actionView: ResolvedWidgetActionView;
    getDataModel: () => JsonObject;
    readValue: (val: A2UIReadableValue, itemScope: JsonValue | undefined, rev: number) => JsonValue;
    readPointer: (pointer: string | undefined, itemScope: JsonValue | undefined, rev: number) => JsonValue;
    readKV: (rawItems: JsonValue | undefined, itemScope: JsonValue | undefined, rev: number) => A2UIKeyValueRow[];
    updatePointer: (pointer: string, value: JsonValue) => void;
    onSetActiveTab: (id: string, idx: number) => void;
    onTriggerButton: (id: string, comp: A2UIComponent, itemScope: JsonValue | undefined) => void;
    onOpenModal: (comp: A2UIComponent, itemScope: JsonValue | undefined) => void;
    onSubmitField?: (fieldPath: string | null, itemScope: JsonValue | undefined) => void;
    onAction?: (prompt: string) => void;
  }
</script>

<script lang="ts">
  import {
    buttonClassForVariant,
    classifyRowKind,
    getComponentKind,
    ICON_GLYPHS,
    isSafeA2UIImageURL,
    normalizeTone,
    scalarText,
  } from "../../../lib/chat/a2ui";
  import {
    A2UI_EMPTY_CLS,
    alignClassFor,
    cardToneClassFor,
    gridClassFor,
    headingClassFor,
    headingTagFor,
    justifyClassFor,
    metricToneClassFor,
    rowBaseClassFor,
    tabButtonClassFor,
    textVariantClassFor,
  } from "../../../lib/chat/a2uiStyle";
  import { isWidgetActionChoiceSelected } from "../../../lib/chat/widgetActionState";
  import {
    getStringProp,
    isObjectLike,
    readJsonObject,
    toJsonValue,
  } from "../../../lib/decode";
  import Badge from "../../Badge.svelte";
  import ChatMarkdown from "../ChatMarkdown.svelte";
  import A2UIInputNodes from "./A2UIInputNodes.svelte";
  import A2UINodeRenderer from "./A2UINodeRenderer.svelte";
  import A2UITableNode from "./A2UITableNode.svelte";

  interface Props {
    compID: string;
    itemScope: JsonValue | undefined;
    visiting: string[];
    isSurfaceRoot: boolean;
    modelRevision: number;
    activeTabs: Record<string, number>;
    submittedButtons: Record<string, boolean>;
    ctx: A2UISurfaceContext;
  }

  let {
    compID,
    itemScope,
    visiting,
    isSurfaceRoot,
    modelRevision,
    activeTabs,
    submittedButtons,
    ctx,
  }: Props = $props();

  const id = $derived(String(compID || ""));
  const comp = $derived(id ? ctx.byID.get(id) : undefined);
  const nextVisiting = $derived([...visiting, id]);
  const kind = $derived(comp ? getComponentKind(comp) : "");

  const isInputKind = $derived(
    kind === "TextField" ||
      kind === "TextArea" ||
      kind === "Select" ||
      kind === "CheckBox" ||
      kind === "ChoicePicker" ||
      kind === "Slider" ||
      kind === "DateTimeInput",
  );
</script>

{#if !(id && comp)}
  <span class="text-xs text-text-soft">{id ? `[missing ${id}]` : ""}</span>
{:else if visiting.includes(id)}
  <span class="text-xs text-text-soft">[cycle {id}]</span>
{:else if kind === "Column"}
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
      {#if !(ctx.duplicateTitleID && String(cid) === ctx.duplicateTitleID)}
        <A2UINodeRenderer
          compID={String(cid)}
          {itemScope}
          visiting={nextVisiting}
          isSurfaceRoot={false}
          {modelRevision}
          {activeTabs}
          {submittedButtons}
          {ctx}
        />
      {/if}
    {/each}
  </div>
{:else if kind === "Row"}
  {@const children = Array.isArray(comp.children) ? comp.children : []}
  {@const rowKind = classifyRowKind(children, ctx.byID)}
  <div
    class={[
      rowBaseClassFor(rowKind),
      alignClassFor(comp.align),
      justifyClassFor(comp.justify),
    ]
      .filter(Boolean)
      .join(" ")}
  >
    {#each children as cid}
      <A2UINodeRenderer
        compID={String(cid)}
        {itemScope}
        visiting={nextVisiting}
        isSurfaceRoot={false}
        {modelRevision}
        {activeTabs}
        {submittedButtons}
        {ctx}
      />
    {/each}
  </div>
{:else if kind === "Grid"}
  {@const children = Array.isArray(comp.children) ? comp.children : []}
  <div class={gridClassFor(comp)}>
    {#each children as cid}
      {#if !(ctx.duplicateTitleID && String(cid) === ctx.duplicateTitleID)}
        <A2UINodeRenderer
          compID={String(cid)}
          {itemScope}
          visiting={nextVisiting}
          isSurfaceRoot={false}
          {modelRevision}
          {activeTabs}
          {submittedButtons}
          {ctx}
        />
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
      {#if !(ctx.duplicateTitleID && String(comp.child) === ctx.duplicateTitleID)}
        <A2UINodeRenderer
          compID={String(comp.child)}
          {itemScope}
          visiting={nextVisiting}
          isSurfaceRoot={false}
          {modelRevision}
          {activeTabs}
          {submittedButtons}
          {ctx}
        />
      {/if}
    {:else if Array.isArray(comp.children)}
      {#each comp.children as cid}
        {#if !(ctx.duplicateTitleID && String(cid) === ctx.duplicateTitleID)}
          <A2UINodeRenderer
            compID={String(cid)}
            {itemScope}
            visiting={nextVisiting}
            isSurfaceRoot={false}
            {modelRevision}
            {activeTabs}
            {submittedButtons}
            {ctx}
          />
        {/if}
      {/each}
    {/if}
  </div>
{:else if kind === "List"}
  <div class="flex flex-col gap-2 min-w-0 max-w-full">
    {#if Array.isArray(comp.children)}
      {#if comp.children.length === 0}
        <div class={A2UI_EMPTY_CLS}>No items</div>
      {:else}
        {#each comp.children as cid}
          <A2UINodeRenderer
            compID={String(cid)}
            {itemScope}
            visiting={nextVisiting}
            isSurfaceRoot={false}
            {modelRevision}
            {activeTabs}
            {submittedButtons}
            {ctx}
          />
        {/each}
      {/if}
    {:else if isObjectLike(comp.children)}
      {@const tmpl = readJsonObject(toJsonValue(comp.children))}
      {@const tmplID = getStringProp(tmpl, "componentId") || getStringProp(tmpl, "component_id")}
      {@const listPath = getStringProp(tmpl, "path") || getStringProp(tmpl, "dataBinding")}
      {@const items = ctx.readPointer(listPath, itemScope, modelRevision)}
      {#if !Array.isArray(items) || items.length === 0}
        <div class={A2UI_EMPTY_CLS}>No items</div>
      {:else}
        {#each items as item}
          <A2UINodeRenderer
            compID={tmplID}
            itemScope={item}
            visiting={nextVisiting}
            isSurfaceRoot={false}
            {modelRevision}
            {activeTabs}
            {submittedButtons}
            {ctx}
          />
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
    <div class={A2UI_EMPTY_CLS}>No tabs</div>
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
            ctx.readValue(tab.title || tab.label || `Tab ${idx + 1}`, itemScope, modelRevision),
          )}
          {@const isSel = idx === activeIdx}
          <button
            type="button"
            role="tab"
            aria-selected={isSel ? "true" : "false"}
            class={tabButtonClassFor(isSel)}
            onclick={() => ctx.onSetActiveTab(id, idx)}
          >
            {tabTitle}
          </button>
        {/each}
      </div>
      <div class="min-w-0 max-w-full" role="tabpanel">
        {#if curTab?.child}
          <A2UINodeRenderer
            compID={String(curTab.child)}
            {itemScope}
            visiting={nextVisiting}
            isSurfaceRoot={false}
            {modelRevision}
            {activeTabs}
            {submittedButtons}
            {ctx}
          />
        {/if}
      </div>
    </div>
  {/if}
{:else if kind === "Divider"}
  <hr class="border-0 border-t border-border-subtle my-1" />
{:else if kind === "Modal"}
  {@const modalTitle =
    scalarText(ctx.readValue(comp.title || "Details", itemScope, modelRevision)) || "Details"}
  <div>
    {#if comp.entryPointChild}
      <button
        type="button"
        class="bg-transparent border-0 p-0 [text-align:inherit] [font:inherit] text-inherit w-full cursor-pointer"
        onclick={(ev) => {
          ev.stopPropagation();
          ctx.onOpenModal(comp, itemScope);
        }}
      >
        <A2UINodeRenderer
          compID={String(comp.entryPointChild)}
          {itemScope}
          visiting={nextVisiting}
          isSurfaceRoot={false}
          {modelRevision}
          {activeTabs}
          {submittedButtons}
          {ctx}
        />
      </button>
    {:else}
      <button type="button" class="btn btn-sm" onclick={() => ctx.onOpenModal(comp, itemScope)}>
        {modalTitle}
      </button>
    {/if}
  </div>
{:else if kind === "Text"}
  {@const variant = String(comp.variant || comp.usageHint || "body").toLowerCase()}
  {@const useMarkdown = Boolean(comp.markdown)}
  {@const txt = scalarText(ctx.readValue(comp.text, itemScope, modelRevision))}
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
  {@const txt = scalarText(ctx.readValue(comp.text ?? comp.label, itemScope, modelRevision))}
  <svelte:element this={headingTagFor(comp)} class={headingClassFor(comp)}>
    {txt}
  </svelte:element>
{:else if kind === "Icon"}
  {@const iconName = scalarText(ctx.readValue(comp.name, itemScope, modelRevision))
    .trim()
    .toLowerCase()}
  <span class="inline-flex items-center justify-center text-[14px]" aria-hidden="true">
    {ICON_GLYPHS[iconName] || "•"}
  </span>
{:else if kind === "Image"}
  {@const rawSrc = scalarText(ctx.readValue(comp.url ?? comp.src, itemScope, modelRevision))}
  {@const alt = scalarText(
    ctx.readValue(comp.alt || comp.description || "image", itemScope, modelRevision),
  )}
  {#if !isSafeA2UIImageURL(rawSrc)}
    <div class={A2UI_EMPTY_CLS}>[blocked image URL]</div>
  {:else}
    <img
      class="block max-w-full max-h-[360px] h-auto rounded-[8px] border border-border"
      src={rawSrc}
      {alt}
      loading="lazy"
    />
  {/if}
{:else if kind === "Badge"}
  {@const txt = scalarText(ctx.readValue(comp.text ?? comp.label, itemScope, modelRevision))}
  {@const tone = normalizeTone(ctx.readValue(comp.tone, itemScope, modelRevision))}
  <span>
    <Badge text={txt} variant={tone} />
  </span>
{:else if kind === "Metric"}
  {@const tone = comp.tone
    ? normalizeTone(ctx.readValue(comp.tone, itemScope, modelRevision))
    : "neutral"}
  {@const label = scalarText(ctx.readValue(comp.label, itemScope, modelRevision))}
  {@const value = scalarText(ctx.readValue(comp.value, itemScope, modelRevision))}
  {@const delta = scalarText(ctx.readValue(comp.delta, itemScope, modelRevision))}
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
  {@const kvRows = ctx.readKV(toJsonValue(comp.items), itemScope, modelRevision)}
  <div
    class="grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] max-sm:grid-cols-1 gap-x-4 gap-y-2 max-sm:gap-y-0.5 py-0.5 text-[13px] m-0"
  >
    {#if kvRows.length === 0}
      <div class={A2UI_EMPTY_CLS}>No details</div>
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
  <A2UITableNode
    {comp}
    {itemScope}
    {modelRevision}
    hasActionHandler={ctx.hasActionHandler && !ctx.disabled}
    getDataModel={ctx.getDataModel}
    readValue={ctx.readValue}
    onAction={ctx.onAction}
  />
{:else if kind === "Button"}
  {@const labelText = scalarText(
    ctx.readValue(comp.label ?? comp.text ?? "Action", itemScope, modelRevision),
  )}
  {@const isSelected = isWidgetActionChoiceSelected(ctx.actionView, -1, labelText, id)}
  {@const cls = `${buttonClassForVariant(comp.variant)}${isSelected ? " btn-primary" : ""}`}
  <button
    type="button"
    disabled={ctx.disabled}
    class={cls}
    onclick={() => ctx.onTriggerButton(id, comp, itemScope)}
  >
    {#if comp.child}
      <A2UINodeRenderer
        compID={String(comp.child)}
        {itemScope}
        visiting={nextVisiting}
        isSurfaceRoot={false}
        {modelRevision}
        {activeTabs}
        {submittedButtons}
        {ctx}
      />
    {:else}
      {submittedButtons[id] ? "Submitted ✓" : isSelected ? `✓ ${labelText}` : labelText}
    {/if}
  </button>
{:else if isInputKind}
  <A2UIInputNodes
    {kind}
    {comp}
    {itemScope}
    {modelRevision}
    disabled={ctx.disabled}
    readValue={ctx.readValue}
    updatePointer={ctx.updatePointer}
    onSubmitField={ctx.onSubmitField}
  />
{:else}
  <div class="text-xs text-text-soft">[Unsupported A2UI component: {kind || "unknown"}]</div>
{/if}
