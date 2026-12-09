<script lang="ts">
  import {
    type A2UIBoundValue,
    type A2UIComponent,
    formatA2UIActionPrompt,
    scalarText,
  } from "../../../lib/chat/a2ui";
  import { A2UI_TABLE_CLS } from "../../../lib/chat/a2uiStyle";
  import { isString, type JsonObject, type JsonValue, readJsonObject, toJsonValue } from "../../../lib/decode";

  type A2UIReadableValue = JsonValue | A2UIBoundValue | A2UIBoundValue<string> | undefined;

  interface Props {
    comp: A2UIComponent;
    itemScope: JsonValue | undefined;
    modelRevision: number;
    hasActionHandler: boolean;
    getDataModel: () => JsonObject;
    readValue: (val: A2UIReadableValue, itemScope: JsonValue | undefined, rev: number) => JsonValue;
    onAction?: (prompt: string) => void;
  }

  let { comp, itemScope, modelRevision, hasActionHandler, getDataModel, readValue, onAction }: Props =
    $props();

  const rawCols = $derived(Array.isArray(comp.columns) ? comp.columns : []);

  const cols = $derived(
    rawCols.map((c) =>
      isString(c)
        ? { key: c, label: c }
        : { key: c.key || c.label || "", label: c.label || c.key || "" },
    ),
  );

  const rowsVal = $derived(readValue(toJsonValue(comp.rows), itemScope, modelRevision));
  const rows = $derived(Array.isArray(rowsVal) ? rowsVal : []);
</script>

<div
  class="w-full max-w-full overflow-x-auto [-webkit-overflow-scrolling:touch] border border-border-subtle rounded-[11px] bg-surface shadow-card"
>
  <table class={A2UI_TABLE_CLS}>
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
          {@const clickable = Boolean(comp.rowAction && hasActionHandler)}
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
                if (ev.key === "Enter" || ev.key === " ") {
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
