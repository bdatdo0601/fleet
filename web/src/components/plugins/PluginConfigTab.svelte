<script lang="ts">
  import { untrack } from "svelte";
  import { api, relTime } from "../../lib/api";
  import {
    getObjectProp,
    isBoolean,
    isJsonObject,
    isString,
    type JsonObject,
    type JsonValue,
    parseJsonObject,
  } from "../../lib/decode";
  import type { PluginConfigResponse, PluginConfigSaveResponse } from "../../lib/plugins";
  import { appStore } from "../../lib/stores/app.svelte";
  import { INPUT_CLS, TEXTAREA_CLS } from "../../lib/uiClasses";
  import Field from "../Field.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    pluginName: string;
  }

  interface SchemaEntry {
    path: string[];
    key: string;
    label: string;
    kind: "boolean" | "string" | "number" | "string_array";
    description: string;
  }

  let { pluginName }: Props = $props();

  let schemaObj = $state<JsonObject | null>(null);
  let configData = $state<JsonObject>({});
  let updatedAt = $state("");
  let reloadUrl = $state("");
  let rawMode = $state(false);
  let rawJson = $state("{}");
  let loading = $state(false);
  let saving = $state(false);
  let errorMsg = $state("");

  function resolveFieldKind(nodeType: string) {
    switch (nodeType) {
      case "boolean":
        return "boolean" as const;
      case "number":
      case "integer":
        return "number" as const;
      case "array":
        return "string_array" as const;
      case "string":
        return "string" as const;
      default:
        return null;
    }
  }

  function flattenSchema(schema: JsonObject | null, prefix: string[] = []): SchemaEntry[] {
    const props = getObjectProp(schema, "properties");

    if (!props) {
      return [];
    }

    const out: SchemaEntry[] = [];

    for (const [key, rawNode] of Object.entries(props)) {
      if (!isJsonObject(rawNode)) {
        continue;
      }

      const nextPath = [...prefix, key];
      const nodeType = isString(rawNode.type) ? rawNode.type : "";
      const description = isString(rawNode.description) ? rawNode.description : "";

      if (nodeType === "object" && getObjectProp(rawNode, "properties")) {
        out.push(...flattenSchema(rawNode, nextPath));
        continue;
      }

      const kind = resolveFieldKind(nodeType);

      if (kind) {
        out.push({ path: nextPath, key, label: nextPath.join("."), kind, description });
      }
    }

    return out;
  }

  const schemaFields = $derived(flattenSchema(schemaObj));

  function readPath(obj: JsonObject, path: string[]) {
    let cur: JsonValue = obj;

    for (const part of path) {
      if (!isJsonObject(cur)) {
        return undefined;
      }

      cur = cur[part];
    }

    return cur;
  }

  function writePath(obj: JsonObject, path: string[], value: JsonValue): JsonObject {
    const [head, ...rest] = path;

    if (!head) {
      return obj;
    }

    if (rest.length === 0) {
      return { ...obj, [head]: value };
    }

    const existing = isJsonObject(obj[head]) ? obj[head] : {};

    return {
      ...obj,
      [head]: writePath(existing, rest, value),
    };
  }

  function updateField(path: string[], value: JsonValue) {
    configData = writePath(configData, path, value);
    rawJson = JSON.stringify(configData, null, 2);
  }

  function toggleRawMode() {
    if (!rawMode) {
      rawJson = JSON.stringify(configData, null, 2);
      rawMode = true;

      return;
    }

    const parsed = parseJsonObject(rawJson);

    if (!parsed) {
      errorMsg = "Invalid JSON object";

      return;
    }

    errorMsg = "";
    configData = parsed;
    rawMode = false;
  }

  async function loadConfig(signal: AbortSignal) {
    loading = true;
    errorMsg = "";

    try {
      const res = await api<PluginConfigResponse>(
        "GET",
        `/v1/plugins/${encodeURIComponent(pluginName)}/config`,
        undefined,
        { signal },
      );

      if (signal.aborted) {
        return;
      }

      schemaObj = res.schema || null;
      configData = res.config || {};
      updatedAt = res.updated_at || "";
      reloadUrl = res.reload_url || "";
      rawJson = JSON.stringify(configData, null, 2);
      rawMode = flattenSchema(schemaObj).length === 0;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      loading = false;
    }
  }

  async function saveConfig(ev: SubmitEvent) {
    ev.preventDefault();
    let payload = configData;

    if (rawMode) {
      const parsed = parseJsonObject(rawJson);

      if (!parsed) {
        errorMsg = "Config must be a valid JSON object";

        return;
      }

      payload = parsed;
    }

    saving = true;
    errorMsg = "";

    try {
      const res = await api<PluginConfigSaveResponse>(
        "PUT",
        `/v1/plugins/${encodeURIComponent(pluginName)}/config`,
        { config: payload },
      );

      configData = res.config || {};
      updatedAt = res.updated_at || "";
      rawJson = JSON.stringify(configData, null, 2);

      if (res.reload_error) {
        appStore.toast(`Saved config (reload note: ${res.reload_error})`, "warn");
      } else if (res.reloaded) {
        appStore.toast(`Saved & reloaded ${pluginName}`, "ok");
      } else {
        appStore.toast(`Saved config for ${pluginName}`, "ok");
      }
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      saving = false;
    }
  }

  $effect(() => {
    const _name = pluginName;
    void _name;
    const ac = new AbortController();

    untrack(() => {
      void loadConfig(ac.signal);
    });

    return () => ac.abort();
  });
</script>

<div class="rounded-[12px] border border-border-subtle bg-surface p-4 shadow-card">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div>
      <h3 class="m-0 text-[14px] font-semibold text-text">Plugin Configuration</h3>
      <p class="m-0 mt-0.5 text-[12px] text-text-muted">
        {#if updatedAt}
          Last updated {relTime(updatedAt)}
        {:else}
          No configuration saved yet
        {/if}
        {#if reloadUrl}
          · Reload hook: <code>{reloadUrl}</code>
        {/if}
      </p>
    </div>

    {#if schemaFields.length > 0}
      <button type="button" class="btn btn-sm" onclick={toggleRawMode}>
        {rawMode ? "Form Editor" : "Raw JSON"}
      </button>
    {/if}
  </div>

  {#if errorMsg}
    <AlertBanner variant="danger" role="alert" className="mb-3">
      <strong>Configuration Error:</strong> {errorMsg}
    </AlertBanner>
  {/if}

  {#if loading}
    <p class="m-0 text-[13px] text-text-muted">Loading plugin configuration…</p>
  {:else}
    <form class="flex flex-col gap-3" onsubmit={saveConfig}>
      {#if rawMode}
        <Field label="Configuration JSON" forId="plugin-config-raw">
          <textarea
            id="plugin-config-raw"
            rows={12}
            class={TEXTAREA_CLS}
            bind:value={rawJson}
          ></textarea>
        </Field>
      {:else}
        {#each schemaFields as field (field.label)}
          {@const currentVal = readPath(configData, field.path)}
          {#if field.kind === "boolean"}
            <label class="flex items-start gap-2 rounded-md border border-border-subtle px-3 py-2 text-[13px] text-text">
              <input
                type="checkbox"
                checked={isBoolean(currentVal) ? currentVal : false}
                onchange={(ev) => updateField(field.path, ev.currentTarget.checked)}
              />
              <span>
                <span class="font-medium">{field.label}</span>
                {#if field.description}
                  <span class="block text-[12px] text-text-muted">{field.description}</span>
                {/if}
              </span>
            </label>
          {:else if field.kind === "string_array"}
            <Field label={field.label} forId={`cfg-${field.label}`} hint={field.description}>
              <textarea
                id={`cfg-${field.label}`}
                rows={3}
                class={TEXTAREA_CLS}
                placeholder="One entry per line"
                value={Array.isArray(currentVal)
                  ? currentVal.filter((item): item is string => isString(item)).join("\n")
                  : ""}
                onchange={(ev) => {
                  const lines = ev.currentTarget.value
                    .split(/\r?\n/)
                    .map((s) => s.trim())
                    .filter(Boolean);
                  updateField(field.path, lines);
                }}
              ></textarea>
            </Field>
          {:else if field.kind === "number"}
            <Field label={field.label} forId={`cfg-${field.label}`} hint={field.description}>
              <input
                id={`cfg-${field.label}`}
                type="number"
                class={INPUT_CLS}
                value={typeof currentVal === "number" ? String(currentVal) : ""}
                onchange={(ev) => {
                  const raw = ev.currentTarget.value.trim();

                  if (raw !== "") {
                    updateField(field.path, Number(raw));
                  }
                }}
              />
            </Field>
          {:else}
            <Field label={field.label} forId={`cfg-${field.label}`} hint={field.description}>
              <input
                id={`cfg-${field.label}`}
                type="text"
                class={INPUT_CLS}
                value={isString(currentVal) ? currentVal : ""}
                onchange={(ev) => updateField(field.path, ev.currentTarget.value)}
              />
            </Field>
          {/if}
        {/each}
      {/if}

      <div class="flex items-center justify-end gap-2">
        <button type="submit" class="btn btn-primary" disabled={saving}>
          {saving ? "Saving…" : "Save Config"}
        </button>
      </div>
    </form>
  {/if}
</div>
