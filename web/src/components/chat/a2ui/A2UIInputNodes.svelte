<script lang="ts">
  import {
    type A2UIBoundValue,
    type A2UIComponent,
    resolveBindingPath,
    scalarText,
  } from "../../../lib/chat/a2ui";
  import {
    A2UI_CHECKBOX_LABEL_CLS,
    A2UI_EMPTY_CLS,
    A2UI_INPUT_CLS,
    A2UI_SLIDER_CLS,
  } from "../../../lib/chat/a2uiStyle";
  import { isString, type JsonValue } from "../../../lib/decode";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";

  type A2UIReadableValue = JsonValue | A2UIBoundValue | A2UIBoundValue<string> | undefined;

  interface Props {
    kind: string;
    comp: A2UIComponent;
    itemScope: JsonValue | undefined;
    modelRevision: number;
    disabled?: boolean;
    readValue: (val: A2UIReadableValue, itemScope: JsonValue | undefined, rev: number) => JsonValue;
    updatePointer: (pointer: string, value: JsonValue) => void;
    onSubmitField?: (fieldPath: string | null, itemScope: JsonValue | undefined) => void;
  }

  let {
    kind,
    comp,
    itemScope,
    modelRevision,
    disabled = false,
    readValue,
    updatePointer,
    onSubmitField,
  }: Props = $props();
</script>

{#if kind === "TextField" || kind === "TextArea"}
  {@const path = resolveBindingPath(comp.value)}
  {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
  {@const variant =
    kind === "TextArea" ? "longtext" : String(comp.variant || "shortText").toLowerCase()}
  {@const val = scalarText(readValue(comp.value, itemScope, modelRevision))}
  {@const placeholder = scalarText(readValue(comp.placeholder || "", itemScope, modelRevision))}
  <label class="flex flex-col gap-1.5 min-w-0 max-w-full">
    {#if label}
      <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
    {/if}
    {#if variant === "longtext"}
      <textarea
        class={A2UI_INPUT_CLS}
        rows={Number(comp.rows) || 3}
        value={val}
        {placeholder}
        {disabled}
        oninput={(ev) => {
          if (path) {
            updatePointer(path, ev.currentTarget.value);
          }
        }}
        onkeydown={(ev) => {
          if (onSubmitField) {
            handleTextareaSubmitKeydown(ev, () => onSubmitField(path, itemScope));
          }
        }}
      ></textarea>
    {:else}
      <input
        class={A2UI_INPUT_CLS}
        type={variant === "number" ? "number" : variant === "obscured" ? "password" : "text"}
        value={val}
        {placeholder}
        {disabled}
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
  <label class="flex flex-col gap-1.5 min-w-0 max-w-full">
    {#if label}
      <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
    {/if}
    <select
      class={A2UI_INPUT_CLS}
      value={curVal}
      {disabled}
      onchange={(ev) => {
        if (path) {
          updatePointer(path, ev.currentTarget.value);
        }
      }}
    >
      {#each opts as opt, idx (idx)}
        {@const optVal = isString(opt) ? opt : String(opt.value ?? opt.label ?? "")}
        {@const optLbl = isString(opt)
          ? opt
          : scalarText(readValue(opt.label ?? opt.value ?? "", itemScope, modelRevision))}
        <option value={optVal}>{optLbl}</option>
      {/each}
    </select>
  </label>
{:else if kind === "CheckBox"}
  {@const path = resolveBindingPath(comp.value)}
  {@const label = scalarText(readValue(comp.label, itemScope, modelRevision))}
  {@const checked = Boolean(readValue(comp.value, itemScope, modelRevision))}
  <label class={A2UI_CHECKBOX_LABEL_CLS}>
    <input
      type="checkbox"
      {checked}
      {disabled}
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
  <div class="flex flex-col gap-1.5 min-w-0 max-w-full">
    {#if label}
      <div class="text-[12.5px] font-semibold text-text-muted">{label}</div>
    {/if}
    <div class="flex flex-wrap gap-2">
      {#if opts.length === 0}
        <div class={A2UI_EMPTY_CLS}>No options</div>
      {:else}
        {#each opts as opt, idx (idx)}
          {@const optVal = isString(opt) ? opt : String(opt.value ?? opt.label ?? "")}
          {@const optLbl = isString(opt)
            ? opt
            : scalarText(readValue(opt.label ?? opt.value ?? "", itemScope, modelRevision))}
          {@const selected = curArr.includes(optVal)}
          <button
            type="button"
            class="btn btn-sm max-md:min-h-[42px] aria-pressed:border-accent aria-pressed:bg-accent-soft aria-pressed:text-accent-text aria-pressed:font-semibold"
            aria-pressed={selected ? "true" : "false"}
            {disabled}
            onclick={() => {
              if (!path) {
                return;
              }

              if (multi) {
                const next = selected ? curArr.filter((v) => v !== optVal) : [...curArr, optVal];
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
  <div class="flex flex-col gap-1.5 min-w-0 max-w-full">
    <div class="flex flex-wrap items-center gap-2.5 min-w-0 max-w-full justify-between">
      <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
      <span class="rounded-md bg-accent-soft px-2 py-0.5 font-mono text-xs text-accent-text">{String(curVal)}</span>
    </div>
    <input
      type="range"
      aria-label={label}
      class={A2UI_SLIDER_CLS}
      min={String(min)}
      max={String(max)}
      step={String(step)}
      value={String(curVal)}
      {disabled}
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
  {@const inputType = enableDate && enableTime ? "datetime-local" : enableTime ? "time" : "date"}
  {@const val = scalarText(readValue(comp.value, itemScope, modelRevision))}
  <label class="flex flex-col gap-1.5 min-w-0 max-w-full">
    {#if label}
      <span class="text-[12.5px] font-semibold text-text-muted">{label}</span>
    {/if}
    <input
      type={inputType}
      class={A2UI_INPUT_CLS}
      value={val}
      {disabled}
      onchange={(ev) => {
        if (path) {
          updatePointer(path, ev.currentTarget.value);
        }
      }}
    />
  </label>
{/if}
