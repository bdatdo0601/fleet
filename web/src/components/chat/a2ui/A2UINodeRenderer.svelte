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
    rowBaseClassFor,
    tabButtonClassFor,
    textVariantClassFor,
    tonePanel,
    toneText,
  } from "../../../lib/chat/a2uiStyle";
  import { isWidgetActionChoiceSelected } from "../../../lib/chat/widgetActionState";
  import {
    getStringProp,
    isObjectLike,
    readJsonObject,
    toJsonValue,
  } from "../../../lib/decode";
  import Badge from "../../Badge.svelte";
  import SvgIcon from "../../SvgIcon.svelte";
  import ChatMarkdown from "../ChatMarkdown.svelte";
  import A2UIDisplayNode from "./A2UIDisplayNode.svelte";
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

  const tone = $derived(normalizeTone(ctx.readValue(comp?.tone, itemScope, modelRevision)));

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

{#snippet child(childID: string, scope: JsonValue | undefined = itemScope)}
  <A2UINodeRenderer
    compID={childID}
    itemScope={scope}
    visiting={nextVisiting}
    isSurfaceRoot={false}
    {modelRevision}
    {activeTabs}
    {submittedButtons}
    {ctx}
  />
{/snippet}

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
    {#each children as cid, idx (idx)}
      {#if !(ctx.duplicateTitleID && String(cid) === ctx.duplicateTitleID)}
        {@render child(String(cid))}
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
    {#each children as cid, idx (idx)}
      {@render child(String(cid))}
    {/each}
  </div>
{:else if kind === "Grid"}
  {@const children = Array.isArray(comp.children) ? comp.children : []}
  <div class={gridClassFor(comp)}>
    {#each children as cid, idx (idx)}
      {#if !(ctx.duplicateTitleID && String(cid) === ctx.duplicateTitleID)}
        {@render child(String(cid))}
      {/if}
    {/each}
  </div>
{:else if kind === "Card"}
  <div
    class={[
      "flex flex-col gap-3 min-w-0 max-w-full",
      cardToneClassFor(tone, isSurfaceRoot),
    ]
      .filter(Boolean)
      .join(" ")}
  >
    {#if comp.child}
      {#if !(ctx.duplicateTitleID && String(comp.child) === ctx.duplicateTitleID)}
        {@render child(String(comp.child))}
      {/if}
    {:else if Array.isArray(comp.children)}
      {#each comp.children as cid, idx (idx)}
        {#if !(ctx.duplicateTitleID && String(cid) === ctx.duplicateTitleID)}
          {@render child(String(cid))}
        {/if}
      {/each}
    {/if}
  </div>
{:else if kind === "List"}
  <div class="min-w-0 max-w-full divide-y divide-border-subtle rounded-[12px] border border-border-subtle bg-surface/60">
    {#if Array.isArray(comp.children)}
      {#if comp.children.length === 0}
        <div class={A2UI_EMPTY_CLS}>No items</div>
      {:else}
        {#each comp.children as cid, idx (idx)}
          <div class="min-w-0 p-2.5">{@render child(String(cid))}</div>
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
        {#each items as item, idx (idx)}
          <div class="min-w-0 p-2.5">{@render child(tmplID, item)}</div>
        {/each}
      {/if}
    {/if}
  </div>
{:else if kind === "Accordion"}
  <div class="min-w-0 divide-y divide-border-subtle rounded-[12px] border border-border bg-surface">
    {#each comp.sections ?? [] as section, idx (idx)}
      <details class="group/section">
        <summary class="flex min-h-[42px] cursor-pointer list-none items-center justify-between gap-3 rounded-[8px] px-3 py-2 text-[13px] font-semibold hover:bg-surface-alt/60 group-open/section:text-accent-text [&::-webkit-details-marker]:hidden">
          {scalarText(ctx.readValue(section.title, itemScope, modelRevision))}
          <SvgIcon paths="m6 9 6 6 6-6" className="size-4 shrink-0 group-open/section:rotate-180" />
        </summary>
        {#if section.child}
          <div class="min-w-0 px-3 pb-3">{@render child(section.child)}</div>
        {/if}
      </details>
    {/each}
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
        class="flex flex-nowrap overflow-x-auto max-w-full [-webkit-overflow-scrolling:touch] [scrollbar-width:thin] gap-1 p-1 rounded-[12px] border border-border-subtle bg-bg/75"
        role="tablist"
      >
        {#each tabs as tab, idx (idx)}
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
          {@render child(String(curTab.child))}
        {/if}
      </div>
    </div>
  {/if}
{:else if kind === "Divider"}
  <hr class="my-1.5 h-px border-0 bg-linear-to-r from-transparent via-border-strong to-transparent" />
{:else if kind === "Modal"}
  {@const modalTitle =
    scalarText(ctx.readValue(comp.title || "Details", itemScope, modelRevision)) || "Details"}
  <div>
    {#if comp.entryPointChild}
      <button
        type="button"
        aria-haspopup="dialog"
        class="flex min-h-[42px] w-full cursor-pointer items-center justify-between gap-2 rounded-[8px] border border-border bg-surface px-3 py-2 text-left hover:border-accent"
        onclick={(ev) => {
          ev.stopPropagation();
          ctx.onOpenModal(comp, itemScope);
        }}
      >
        {@render child(String(comp.entryPointChild))}
        <SvgIcon paths="M7 17 17 7 M7 7h10v10" className="size-4 shrink-0 text-accent-text" />
      </button>
    {:else}
      <button type="button" aria-haspopup="dialog" class="btn max-md:min-h-[42px]" onclick={() => ctx.onOpenModal(comp, itemScope)}>
        {modalTitle}
        <SvgIcon paths="M7 17 17 7 M7 7h10v10" className="size-4 text-accent-text" />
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
  <span class="min-w-0 max-w-full self-start">
    <Badge text={txt} title={txt} variant={tone} className="whitespace-normal wrap-anywhere px-2.5 py-1 align-middle" />
  </span>
{:else if kind === "Chart" || kind === "Progress" || kind === "Callout" || kind === "CodeBlock"}
  <A2UIDisplayNode {kind} {comp} {tone} {itemScope} {modelRevision} readValue={ctx.readValue} />
{:else if kind === "Metric"}
  {@const label = scalarText(ctx.readValue(comp.label, itemScope, modelRevision))}
  {@const value = scalarText(ctx.readValue(comp.value, itemScope, modelRevision))}
  {@const delta = scalarText(ctx.readValue(comp.delta, itemScope, modelRevision))}
  <div
    class={`flex flex-col gap-1.5 p-3 rounded-[12px] border bg-linear-to-br from-surface/65 to-transparent min-w-0 flex-[1_1_130px] ${tonePanel[tone]}`}
  >
    {#if label}
      <div class="text-[11px] font-semibold uppercase tracking-[0.06em] text-text-muted">
        {label}
      </div>
    {/if}
    <div class="font-mono text-[22px] max-sm:text-[19px] font-semibold leading-[1.2] tracking-[-0.02em] text-text tabular-nums">
      {value}
    </div>
    {#if delta}
      <div class={["text-xs font-medium tabular-nums", toneText[tone]]}>{delta}</div>
    {/if}
  </div>
{:else if kind === "KeyValue"}
  {@const kvRows = ctx.readKV(toJsonValue(comp.items), itemScope, modelRevision)}
  {#if kvRows.length === 0}
    <div class={A2UI_EMPTY_CLS}>No details</div>
  {:else}
    <dl class="min-w-0 divide-y divide-border-subtle text-[13px]">
      {#each kvRows as row, idx (idx)}
        <div class="grid grid-cols-[minmax(0,35%)_1fr] gap-x-4 gap-y-1 py-2 first:pt-0 last:pb-0 max-sm:grid-cols-1">
          <dt class={row.key ? "font-medium text-text-muted max-sm:text-xs" : "sr-only"}>{row.key || "Detail"}</dt>
          <dd class="min-w-0 wrap-anywhere text-text tabular-nums" class:col-span-full={!row.key}>{row.value}</dd>
        </div>
      {/each}
    </dl>
  {/if}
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
    class={[cls, "min-h-9 max-md:min-h-[42px] max-w-full whitespace-normal wrap-anywhere px-3 font-semibold"]}
    onclick={() => ctx.onTriggerButton(id, comp, itemScope)}
  >
    {#if comp.child}
      {@render child(String(comp.child))}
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
