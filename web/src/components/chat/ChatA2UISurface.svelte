<script lang="ts">
  import { onDestroy } from "svelte";
  import {
    type A2UIComponent,
    type A2UISurface,
    clonePlain,
    findDuplicateTitleID,
    formatA2UIActionPrompt,
    getComponentKind,
    indexA2UIComponents,
    normalizeKeyValueItems,
    resolveA2UIPointer,
    resolveA2UIValue,
    resolveBindingPath,
    scalarText,
    setA2UIPointer,
  } from "../../lib/chat/a2ui";
  import { A2UI_EMPTY_CLS, A2UI_SURFACE_CARD_CLS } from "../../lib/chat/a2uiStyle";
  import { resolveEffectiveWidgetActionState, type WidgetActionState } from "../../lib/chat/widgetActionState";
  import {
    getObjectProp,
    isObjectLike,
    isString,
    type JsonObject,
    type JsonValue,
    readJsonObject,
    toJsonValue,
  } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import A2UINodeRenderer, {
    type A2UIReadableValue,
    type A2UISurfaceContext,
  } from "./a2ui/A2UINodeRenderer.svelte";
  import ChatA2UISurface from "./ChatA2UISurface.svelte";

  interface Props {
    surfaceData?: A2UISurface | JsonObject | null;
    title?: string;
    actionState?: WidgetActionState;
    nowMs?: number;
    onAction?: (prompt: string, meta?: { label?: string; button_id?: string }) => void;
    onSubmitData?: (
      eventName: string,
      data: JsonObject,
      meta?: { label?: string; button_id?: string }
    ) => void;
    rootOverride?: string;
    sharedDataModel?: JsonObject;
    scopeItem?: JsonValue;
    embedded?: boolean;
  }

  let {
    surfaceData = null,
    title = "",
    actionState = undefined,
    nowMs = Date.now(),
    onAction = undefined,
    onSubmitData = undefined,
    rootOverride = undefined,
    sharedDataModel = undefined,
    scopeItem = undefined,
    embedded = false,
  }: Props = $props();

  const actionView = $derived(resolveEffectiveWidgetActionState(actionState, nowMs));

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
    rootOverride || String(surfaceData?.root || byID.keys().next().value || ""),
  );

  const duplicateTitleID = $derived(
    rootOverride ? "" : findDuplicateTitleID(byID, rootID, title),
  );

  function resolveEventSubmissionData(
    compAction: A2UIComponent["action"],
    model: JsonObject,
    itemScope: JsonValue | undefined
  ) {
    const baseData = clonePlain(model);
    const actObj = isObjectLike(compAction) ? readJsonObject(toJsonValue(compAction)) : null;
    const evObj = actObj ? (getObjectProp(actObj, "event") ?? actObj) : null;
    const rawName = evObj ? evObj.name : compAction;
    const eventName = isString(rawName) ? rawName.trim() : "";
    const ctxObj = evObj ? getObjectProp(evObj, "context") : null;

    if (ctxObj) {
      for (const [k, rawVal] of Object.entries(ctxObj)) {
        const resolved = resolveA2UIValue(rawVal, model, itemScope);

        if (resolved !== undefined) {
          baseData[k] = resolved;
        }
      }
    }

    return { actObj, eventName, data: baseData };
  }

  function emitButtonAction(
    id: string,
    comp: A2UIComponent,
    model: JsonObject,
    itemScope: JsonValue | undefined
  ) {
    const labelText = scalarText(resolveA2UIValue(comp.label ?? comp.text, model, itemScope)).trim();
    const { actObj, eventName, data } = resolveEventSubmissionData(comp.action, model, itemScope);

    if (onSubmitData) {
      onSubmitData(eventName || id, data, {
        label: labelText || eventName || id,
        button_id: id,
      });

      return actObj;
    }

    const prompt = formatA2UIActionPrompt(comp.action, model, itemScope) || labelText;

    if (onAction && prompt) {
      onAction(prompt, {
        label: labelText || prompt,
        button_id: id,
      });
    }

    return actObj;
  }

  function scheduleSubmittedFlash(id: string) {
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

  function triggerButton(id: string, comp: A2UIComponent, itemScope: JsonValue | undefined) {
    if (!((onAction || onSubmitData) && actionView.interactive)) {
      return;
    }

    const actObj = emitButtonAction(id, comp, getDataModel(), itemScope);

    const hasEventAction = Boolean(
      actObj && (getObjectProp(actObj, "event") || getObjectProp(actObj, "context") || actObj.event || actObj.context),
    );

    if (hasEventAction && !comp.child) {
      scheduleSubmittedFlash(id);
    }
  }

  function actionReferencesField(action: A2UIComponent["action"], fieldPath: string) {
    const actObj = isObjectLike(action) ? readJsonObject(toJsonValue(action)) : null;

    if (!actObj) {
      return false;
    }

    const evtObj = getObjectProp(actObj, "event");
    const ctxObj = getObjectProp(evtObj, "context") ?? getObjectProp(actObj, "context");

    if (!ctxObj) {
      return false;
    }

    return Object.values(ctxObj).some((val) => resolveBindingPath(val) === fieldPath);
  }

  function findSubmitButtonForField(fieldPath: string | null) {
    const buttons: { id: string; comp: A2UIComponent }[] = [];

    for (const [id, comp] of byID.entries()) {
      if (getComponentKind(comp) === "Button") {
        buttons.push({ id, comp });
      }
    }

    if (buttons.length === 0) {
      return null;
    }

    if (fieldPath) {
      const bound = buttons.filter((b) => actionReferencesField(b.comp.action, fieldPath));

      if (bound.length > 0) {
        return bound.find((b) => String(b.comp.variant || "").toLowerCase() === "primary") || bound[0];
      }
    }

    const primaries = buttons.filter((b) => String(b.comp.variant || "").toLowerCase() === "primary");

    if (primaries.length === 1) {
      return primaries[0];
    }

    return buttons.length === 1 ? buttons[0] : null;
  }

  function submitField(fieldPath: string | null, itemScope: JsonValue | undefined) {
    const target = findSubmitButtonForField(fieldPath);

    if (target) {
      triggerButton(target.id, target.comp, itemScope);
    }
  }

  function openA2UIModal(comp: A2UIComponent, itemScope: JsonValue | undefined) {
    const model = getDataModel();

    const modalTitle =
      scalarText(resolveA2UIValue(comp.title || "Details", model, itemScope)) || "Details";

    if (!(comp.contentChild && surfaceData)) {
      return;
    }

    appStore.openModal(modalTitle, ChatA2UISurface, {
      surfaceData,
      title: "",
      actionState,
      nowMs,
      onAction,
      onSubmitData,
      rootOverride: String(comp.contentChild),
      sharedDataModel: model,
      scopeItem: itemScope,
      embedded: true,
    });
  }

  const nodeCtx = $derived<A2UISurfaceContext>({
    byID,
    duplicateTitleID,
    hasActionHandler: Boolean(onAction || onSubmitData),
    disabled: !actionView.interactive,
    actionView,
    getDataModel,
    readValue,
    readPointer,
    readKV,
    updatePointer,
    onSetActiveTab: (id, idx) => {
      activeTabs = { ...activeTabs, [id]: idx };
    },
    onTriggerButton: triggerButton,
    onOpenModal: openA2UIModal,
    onSubmitField: submitField,
    onAction,
  });
</script>

{#if embedded}
  {#if !isObjectLike(surfaceData)}
    <div class={A2UI_EMPTY_CLS}>Invalid A2UI surface</div>
  {:else if !(rootID && byID.has(rootID))}
    <div class={A2UI_EMPTY_CLS}>Empty A2UI surface</div>
  {:else}
    <A2UINodeRenderer
      compID={rootID}
      itemScope={scopeItem}
      visiting={[]}
      isSurfaceRoot={true}
      {modelRevision}
      {activeTabs}
      {submittedButtons}
      ctx={nodeCtx}
    />
  {/if}
{:else}
  <div class={A2UI_SURFACE_CARD_CLS}>
    {#if title}
      <div
        class="flex items-center gap-2 before:h-4 before:w-1 before:shrink-0 before:rounded-full before:bg-accent font-semibold text-[15px] leading-snug tracking-tight pb-3 border-b border-border-subtle text-text wrap-anywhere break-words"
      >
        {title}
      </div>
    {/if}
    {#if !isObjectLike(surfaceData)}
      <div class={A2UI_EMPTY_CLS}>Invalid A2UI surface</div>
    {:else if !(rootID && byID.has(rootID))}
      <div class={A2UI_EMPTY_CLS}>Empty A2UI surface</div>
    {:else}
      <A2UINodeRenderer
        compID={rootID}
        itemScope={scopeItem}
        visiting={[]}
        isSurfaceRoot={true}
        {modelRevision}
        {activeTabs}
        {submittedButtons}
        ctx={nodeCtx}
      />
    {/if}
    {#if !actionView.interactive && actionView.badgeText}
      <div class="flex items-center gap-1.5 pt-2 border-t border-border-subtle text-[11px] text-text-muted">
        <Badge text={actionView.badgeText} variant={actionView.badgeVariant} />
        {#if actionView.detailText}
          <span>{actionView.detailText}</span>
        {/if}
      </div>
    {/if}
  </div>
{/if}
