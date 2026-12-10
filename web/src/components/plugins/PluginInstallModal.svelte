<script lang="ts">
  import { api } from "../../lib/api";
  import { type InstalledPlugin, type PluginDetailResponse, uploadPluginBundle } from "../../lib/plugins";
  import { appStore } from "../../lib/stores/app.svelte";
  import { INPUT_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import SubTabs from "../ui/SubTabs.svelte";

  type InstallMode = "github" | "builtin" | "bundle";

  interface Props {
    defaultDomain?: string;
    onInstalled?: (plugin: InstalledPlugin) => void | Promise<void>;
  }

  let { defaultDomain = "", onInstalled }: Props = $props();

  const MODE_TABS: readonly { id: InstallMode; label: string }[] = [
    { id: "github", label: "GitHub Release" },
    { id: "builtin", label: "Built-in Catalog" },
    { id: "bundle", label: "Upload Bundle" },
  ];

  let mode = $state<InstallMode>("github");
  let githubTarget = $state("");
  let builtinTag = $state("");
  let domain = $state("");
  let appUrl = $state("");
  let bundleFile = $state<File | null>(null);
  let noService = $state(false);
  let submitting = $state(false);
  let errorMsg = $state("");

  $effect(() => {
    if (!domain && defaultDomain) {
      domain = defaultDomain;
    }
  });

  function buildBuiltinTarget() {
    const tag = builtinTag.trim();

    return tag ? `pocket-id@${tag}` : "pocket-id";
  }

  function executeInstall() {
    if (mode === "bundle") {
      if (!bundleFile) {
        return Promise.reject(new Error("Select a .tar.gz plugin bundle file to upload."));
      }

      return uploadPluginBundle(bundleFile, noService);
    }

    const target = mode === "github" ? githubTarget.trim() : buildBuiltinTarget();

    return api<PluginDetailResponse>("POST", "/v1/plugins/install", {
      target,
      domain: mode === "builtin" ? domain.trim() : undefined,
      app_url: mode === "builtin" ? appUrl.trim() : undefined,
      no_service: noService,
    });
  }

  function validateInstallInput() {
    if (mode === "github" && !githubTarget.trim()) {
      return "Enter a GitHub target such as github:owner/repo or github:owner/repo@v1.0.0.";
    }

    if (mode === "bundle" && !bundleFile) {
      return "Select a .tar.gz plugin bundle file to upload.";
    }

    return "";
  }

  async function submitInstall(ev: SubmitEvent) {
    ev.preventDefault();
    const validationErr = validateInstallInput();

    if (validationErr) {
      errorMsg = validationErr;

      return;
    }

    errorMsg = "";
    submitting = true;

    try {
      const res = await executeInstall();
      const name = res.plugin?.manifest?.name || "plugin";

      appStore.toast(`Installed plugin ${name}`, "ok");
      appStore.closeModal();

      if (onInstalled && res.plugin) {
        await onInstalled(res.plugin);
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      errorMsg = msg;
      appStore.toast(msg, "error");
    } finally {
      submitting = false;
    }
  }
</script>

<form class="flex min-w-0 flex-col gap-3" onsubmit={submitInstall}>
  <SubTabs
    tabs={MODE_TABS}
    active={mode}
    ariaLabel="Install source"
    onSelect={(next) => {
      mode = next;
      errorMsg = "";
    }}
  />

  {#if mode === "github"}
    <Field
      label="GitHub Release Target"
      hint="Format: github:owner/repo or github:owner/repo@v1.2.3"
    >
      {#snippet children(id)}
        <input
          {id}
          type="text"
          class={INPUT_CLS}
          placeholder="github:owner/repo@v1.0.0"
          bind:value={githubTarget}
        />
      {/snippet}
    </Field>
  {:else if mode === "builtin"}
    <Card padding="compact" className="bg-surface-alt">
      <div class="flex flex-wrap items-center justify-between gap-2 mb-1">
        <strong class="text-[13.5px]">Pocket ID</strong>
        <div class="flex items-center gap-1.5">
          <Badge text="builtin:pocket-id" variant="info" />
          <Badge text="mesh_only" variant="neutral" />
        </div>
      </div>
      <p class="m-0 text-xs text-text-muted">
        Passkey-first OIDC identity provider served at <span class="font-mono">auth.&lt;mesh-domain&gt;</span>.
      </p>
    </Card>

    <div class="grid grid-cols-2 gap-2.5 max-md:grid-cols-1">
      <Field label="Mesh Domain" hint="Used for WebAuthn APP_URL (https://auth.<domain>)">
        {#snippet children(id)}
          <input
            {id}
            type="text"
            class={INPUT_CLS}
            placeholder="fleet.example.com"
            bind:value={domain}
          />
        {/snippet}
      </Field>

      <Field label="Version Tag (optional)" hint="Leave blank for latest release">
        {#snippet children(id)}
          <input
            {id}
            type="text"
            class={INPUT_CLS}
            placeholder="v1.0.0"
            bind:value={builtinTag}
          />
        {/snippet}
      </Field>
    </div>

    <Field label="App URL Override (optional)" hint="Overrides https://auth.<domain> when specified">
      {#snippet children(id)}
        <input
          {id}
          type="url"
          class={INPUT_CLS}
          placeholder="https://auth.fleet.example.com"
          bind:value={appUrl}
        />
      {/snippet}
    </Field>
  {:else}
    <Field label="Plugin Bundle (.tar.gz)" hint="Archive containing manifest.json, skills/, schemas/, and runtime/">
      {#snippet children(id)}
        <input
          {id}
          type="file"
          accept=".tar.gz,.tgz,application/gzip"
          class={INPUT_CLS}
          onchange={(ev) => {
            bundleFile = ev.currentTarget.files?.[0] ?? null;
          }}
        />
      {/snippet}
    </Field>
    {#if bundleFile}
      <div class="text-xs text-text-muted font-mono">
        Selected: {bundleFile.name} ({bundleFile.size} bytes)
      </div>
    {/if}
  {/if}

  <label class="flex items-center gap-2 text-[12.5px] text-text-muted">
    <input type="checkbox" bind:checked={noService} />
    <span>Defer LaunchAgent service start (<span class="font-mono">no_service</span>)</span>
  </label>

  {#if errorMsg}
    <AlertBanner variant="danger" role="alert">
      {errorMsg}
    </AlertBanner>
  {/if}

  <div class="flex flex-wrap items-center justify-end gap-2 pt-1">
    <button type="button" class="btn btn-sm" onclick={() => appStore.closeModal()}>
      Cancel
    </button>
    <button type="submit" class="btn btn-sm btn-primary" disabled={submitting}>
      {submitting ? "Installing…" : "Install Plugin"}
    </button>
  </div>
</form>
