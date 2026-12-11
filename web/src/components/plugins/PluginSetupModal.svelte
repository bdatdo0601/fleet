<script lang="ts">
  import { tick } from "svelte";
  import { ApiError, api } from "../../lib/api";
  import {
    type InstalledPlugin,
    type PluginOnboardSummary,
    type PluginSecretFieldSpec,
    parseMissingSecretFields,
  } from "../../lib/plugins";
  import { appStore } from "../../lib/stores/app.svelte";
  import { INPUT_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    plugin: InstalledPlugin;
    onCompleted?: () => void | Promise<void>;
  }

  let { plugin, onCompleted }: Props = $props();

  let vault = $state("");
  let item = $state("");
  let profile = $state("");
  let setupAws = $state(false);
  let forceRotate = $state(false);
  let startService = $state(true);
  let overrides = $state<{ [field: string]: string }>({});
  let missingFields = $state<PluginSecretFieldSpec[]>([]);
  let summary = $state<PluginOnboardSummary | null>(null);
  let errorMsg = $state("");
  let submitting = $state(false);
  let initializedFor = $state("");

  $effect(() => {
    const name = plugin.manifest.name;

    if (initializedFor === name) {
      return;
    }

    initializedFor = name;
    vault = plugin.manifest.secrets?.vault || "FleetAgent";
    item = plugin.manifest.secrets?.item || `plugin-${name}`;
    profile = "";
    startService = Boolean(plugin.manifest.service?.command?.length);
    setupAws = false;
    forceRotate = false;
    overrides = {};
    missingFields = [];
    summary = null;
    errorMsg = "";
  });

  const allFields = $derived.by(() => {
    const declared = plugin.manifest.secrets?.fields || [];
    const seen = new Set(declared.map((f) => f.field));
    const combined = [...declared];

    for (const mf of missingFields) {
      if (!seen.has(mf.field)) {
        seen.add(mf.field);
        combined.push(mf);
      }
    }

    return combined;
  });

  const missingFieldSet = $derived(new Set(missingFields.map((f) => f.field)));

  function buildNonEmptyOverrides() {
    const clean: { [key: string]: string } = {};

    for (const [k, v] of Object.entries(overrides)) {
      const trimmed = v.trim();

      if (trimmed) {
        clean[k] = trimmed;
      }
    }

    return clean;
  }

  async function focusFirstMissing() {
    await tick();
    const first = missingFields[0];

    if (!first) {
      return;
    }

    const el = document.getElementById(`plugin-secret-${first.field}`);

    if (el instanceof HTMLElement) {
      el.focus();
    }
  }

  async function submitSetup(ev: SubmitEvent) {
    ev.preventDefault();
    submitting = true;
    errorMsg = "";
    summary = null;

    try {
      const res = await api<{ summary: PluginOnboardSummary }>("POST", "/v1/plugins/setup", {
        target: plugin.manifest.name,
        vault: vault.trim(),
        item: item.trim(),
        profile: profile.trim(),
        setup_aws: setupAws,
        force_rotate: forceRotate,
        overrides: buildNonEmptyOverrides(),
        start_service: startService,
      });

      missingFields = [];
      summary = res.summary;
      appStore.toast(`Configured secrets for ${plugin.manifest.name}`, "ok");

      if (onCompleted) {
        await onCompleted();
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        missingFields = parseMissingSecretFields(err);
        errorMsg = err.message;
        void focusFirstMissing();
      } else {
        errorMsg = err instanceof Error ? err.message : String(err);
        appStore.toast(errorMsg, "error");
      }
    } finally {
      submitting = false;
    }
  }
</script>

<form class="flex min-w-0 flex-col gap-3" onsubmit={submitSetup}>
  <div class="grid grid-cols-3 gap-2.5 max-md:grid-cols-1">
    <Field label="1Password Vault">
      {#snippet children(id)}
        <input {id} type="text" class={INPUT_CLS} bind:value={vault} />
      {/snippet}
    </Field>

    <Field label="1Password Item">
      {#snippet children(id)}
        <input {id} type="text" class={INPUT_CLS} bind:value={item} />
      {/snippet}
    </Field>

    <Field label="Profile (Optional)">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          class={INPUT_CLS}
          placeholder="e.g. work, personal"
          bind:value={profile}
        />
      {/snippet}
    </Field>
  </div>

  <div class="flex flex-wrap items-center gap-x-4 gap-y-2 text-[12.5px] text-text-muted">
    {#if plugin.manifest.aws}
      <label class="flex items-center gap-1.5">
        <input type="checkbox" bind:checked={setupAws} />
        <span>Provision AWS IAM/SSM</span>
      </label>
    {/if}
    <label class="flex items-center gap-1.5">
      <input type="checkbox" bind:checked={forceRotate} />
      <span>Force rotate generated secrets</span>
    </label>
    {#if plugin.manifest.service?.command?.length}
      <label class="flex items-center gap-1.5">
        <input type="checkbox" bind:checked={startService} />
        <span>Start / restart LaunchAgent</span>
      </label>
    {/if}
  </div>

  {#if allFields.length > 0}
    <div class="flex flex-col gap-2.5 border-t border-border-subtle pt-2.5">
      <div class="text-xs font-semibold uppercase tracking-[0.04em] text-text-soft">
        Secret Fields
      </div>
      {#each allFields as field (field.field)}
        {@const isMissing = missingFieldSet.has(field.field)}
        <div
          class={`rounded-[8px] border p-2.5 ${isMissing ? "border-warn-text bg-warn-bg/40" : "border-border-subtle bg-surface-alt"}`}
        >
          <div class="mb-1.5 flex flex-wrap items-center justify-between gap-1.5">
            <label
              for={`plugin-secret-${field.field}`}
              class="font-mono text-xs font-semibold text-text"
            >
              {field.field}
            </label>
            <div class="flex flex-wrap items-center gap-1">
              <Badge text={field.env} variant="neutral" />
              {#if field.required}
                <Badge text="required" variant={isMissing ? "warn" : "info"} />
              {/if}
              {#if field.generate}
                <Badge text={`auto:${field.generate}`} variant="ok" />
              {/if}
              {#if field.provider}
                <Badge text={field.provider} variant="neutral" />
              {/if}
            </div>
          </div>
          <input
            id={`plugin-secret-${field.field}`}
            type={field.concealed === false ? "text" : "password"}
            class={`${INPUT_CLS} w-full`}
            placeholder={field.generate ? "Leave blank to auto-generate or preserve" : "Enter override value"}
            value={overrides[field.field] || ""}
            oninput={(ev) => {
              overrides = { ...overrides, [field.field]: ev.currentTarget.value };
            }}
          />
          {#if field.description}
            <div class="mt-1 text-[11.5px] text-text-soft">{field.description}</div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}

  {#if missingFields.length > 0}
    <AlertBanner variant="warn" role="alert">
      <div class="font-semibold">Required secrets missing:</div>
      <div class="mt-1 text-xs">
        Provide values for {missingFields.map((f) => `${f.field} (${f.env})`).join(", ")} and submit again.
      </div>
    </AlertBanner>
  {:else if errorMsg}
    <AlertBanner variant="danger" role="alert">
      {errorMsg}
    </AlertBanner>
  {/if}

  {#if summary}
    <AlertBanner variant="ok" role="status">
      <div class="font-semibold">
        {summary.created ? "Created" : "Updated"} 1Password item {summary.vault}/{summary.item}
      </div>
      <div class="mt-1 flex flex-wrap gap-2 text-xs font-mono">
        {#if summary.written_fields?.length}
          <span>written: {summary.written_fields.join(", ")}</span>
        {/if}
        {#if summary.generated_fields?.length}
          <span>generated: {summary.generated_fields.join(", ")}</span>
        {/if}
        {#if summary.preserved_fields?.length}
          <span>preserved: {summary.preserved_fields.join(", ")}</span>
        {/if}
        {#if summary.aws_fields?.length}
          <span>aws: {summary.aws_fields.join(", ")}</span>
        {/if}
      </div>
    </AlertBanner>
  {/if}

  <div class="flex flex-wrap items-center justify-end gap-2 pt-1">
    <button type="button" class="btn btn-sm" onclick={() => appStore.closeModal()}>
      {summary ? "Done" : "Cancel"}
    </button>
    <button type="submit" class="btn btn-sm btn-primary" disabled={submitting}>
      {submitting ? "Configuring…" : "Run Setup"}
    </button>
  </div>
</form>
