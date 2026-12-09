<script module lang="ts">
  import {
    type ChatLocationController,
    type ChatLocationControllerOptions,
    type LocationPrecision,
    loadLocationOptIn,
    type ServerLocationResolved,
  } from '../../lib/chat/location';
  import { appStore } from '../../lib/stores/app.svelte';
  import ChatLocationModalSelf from './ChatLocationModal.svelte';

  export interface OpenLocationSettingsModalOptions {
    controller?: ChatLocationController;
    initialPrecision?: LocationPrecision | string;
    serverResolved?: ServerLocationResolved | null;
    followUpPrompt?: string;
    sendMessage?: ChatLocationControllerOptions['sendMessage'];
    onUpdated?: (resolved: ServerLocationResolved | null) => void;
  }

  export function openLocationSettingsModal(opts: OpenLocationSettingsModalOptions = {}) {
    const optIn = opts.controller ? opts.controller.getState().optIn : loadLocationOptIn();
    const title = optIn ? "Location Sharing Active" : "Share Approximate Location?";
    appStore.openModal(title, ChatLocationModalSelf, {
      controller: opts.controller,
      initialPrecision: opts.initialPrecision || "coarse",
      serverResolved: opts.serverResolved ?? null,
      followUpPrompt: opts.followUpPrompt || "",
      sendMessage: opts.sendMessage,
      onUpdated: opts.onUpdated,
    });
  }
</script>

<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../../lib/api";
  import {
    type ChatLocationState,
    createChatLocationController,
    type GeolocationWindowLike,
    type LocationApiFn,
    loadCachedLocation,
    quantizeClientLocation,
    type StorageLike,
  } from "../../lib/chat/location";
  import { toJsonValue } from '../../lib/decode';
  import Badge from '../Badge.svelte';
  import Field from '../Field.svelte';

  interface Props {
    controller?: ChatLocationController;
    initialPrecision?: LocationPrecision | string;
    serverResolved?: ServerLocationResolved | null;
    followUpPrompt?: string;
    sendMessage?: ChatLocationControllerOptions['sendMessage'];
    onUpdated?: (resolved: ServerLocationResolved | null) => void;
    storage?: StorageLike | null;
    win?: GeolocationWindowLike | null;
    apiFn?: LocationApiFn;
  }

  let {
    controller: controllerProp = undefined,
    initialPrecision = "coarse",
    serverResolved = null,
    followUpPrompt = "",
    sendMessage = undefined,
    onUpdated = undefined,
    storage = undefined,
    win = undefined,
    apiFn = undefined,
  }: Props = $props();

  let busy = $state(false);
  let ready = false;
  let stateSnapshot = $state<ChatLocationState | null>(null);
  let manualLabel = $state("");
  let fallbackController: ChatLocationController | null = null;

  function getController() {
    if (controllerProp) {
      return controllerProp;
    }

    if (!fallbackController) {
      fallbackController = createChatLocationController({
        initialPrecision,
        sendMessage,
        storage,
        win,
        apiFn:
          apiFn ||
          ((m, p, b, o) =>
            api(
              m,
              p,
              b === undefined ? undefined : toJsonValue(b),
              o ? { signal: o.signal ?? undefined } : {}
            )),
        onStateChange: (next) => {
          if (ready) {
            stateSnapshot = next;
          }
        },
        onToast: (msg, kind) => appStore.toast(msg, kind),
      });

      if (serverResolved) {
        fallbackController.handleLocationUpdated(serverResolved);
      }
    }

    return fallbackController;
  }

  function syncSnapshot() {
    stateSnapshot = getController().getState();
    const srv = stateSnapshot.serverResolved;

    if (!manualLabel && srv?.location?.label) {
      manualLabel = srv.location.label;
    }
  }

  onMount(() => {
    ready = true;
    syncSnapshot();
  });

  const locState = $derived(stateSnapshot || getController().getState());
  const optIn = $derived(locState.optIn);
  const precision = $derived(locState.precision);
  const supported = $derived(locState.supported);
  const cached = $derived(locState.cached);
  const activeServer = $derived(locState.serverResolved);
  const activeLoc = $derived(activeServer?.location || cached || {});
  const precDesc = $derived(precision === "exact" ? "exact (~11 m)" : "coarse (~1 km, 2 decimals)");

  const quantizationPreview = $derived.by(() => {
    const sampleRaw =
      cached && cached.lat !== undefined && cached.lng !== undefined
        ? cached
        : { lat: 42.3601, lng: -71.0589, accuracy_m: 15, source: "web_gps" };

    return quantizeClientLocation(sampleRaw, precision);
  });

  const coordText = $derived(
    activeLoc.lat !== undefined && activeLoc.lng !== undefined
      ? `${activeLoc.lat}, ${activeLoc.lng} (${activeLoc.precision || precision})`
      : "city label only",
  );

  async function handleEnableGPS() {
    busy = true;

    try {
      const ctrl = getController();
      const q = await ctrl.enableGPSLocation(followUpPrompt);
      syncSnapshot();

      if (q) {
        onUpdated?.(ctrl.getServerResolved());
        appStore.closeModal();
      }
    } finally {
      busy = false;
    }
  }

  async function handleSetManual() {
    busy = true;

    try {
      const res = await getController().setManualLocation(manualLabel, followUpPrompt);
      syncSnapshot();

      if (res) {
        onUpdated?.(res);
        appStore.closeModal();
      }
    } finally {
      busy = false;
    }
  }

  async function handleRefreshNow() {
    busy = true;

    try {
      const ctrl = getController();
      const q = await ctrl.refreshLocation();
      syncSnapshot();

      if (q) {
        onUpdated?.(ctrl.getServerResolved());
        appStore.closeModal();

        if (followUpPrompt && sendMessage) {
          await sendMessage(followUpPrompt);
        }
      }
    } finally {
      busy = false;
    }
  }

  async function handleDisableAndClear() {
    busy = true;

    try {
      const ctrl = getController();
      await ctrl.disableAndClearLocation();
      syncSnapshot();
      onUpdated?.(ctrl.getServerResolved());
      appStore.closeModal();
    } finally {
      busy = false;
    }
  }

  async function handleRetryFollowUp() {
    if (!(followUpPrompt && sendMessage)) {
      return;
    }

    busy = true;

    try {
      appStore.closeModal();
      await sendMessage(followUpPrompt);
    } finally {
      busy = false;
    }
  }

  const cachedExists = $derived(Boolean(cached || loadCachedLocation(storage, Date.now(), 0)));
</script>

<div class="stack">
  {#if !optIn}
    <p class="small m-0">
      Share your {precDesc} location with Fleet Assistant so maps, local search, and flight tools know where you are.
      Coordinates are quantized in the browser before upload, cached on the lighthouse for reverse geocoding to
      city/region, and never saved in chat history or Obsidian memory.
    </p>

    {#if quantizationPreview}
      <div class="gen-native-card stack-sm">
        <div class="gen-mini-row">
          <strong class="small">Quantization Preview</strong>
          <Badge text={precision} variant={precision === "coarse" ? "ok" : "info"} />
        </div>
        <div class="small muted mono">
          {quantizationPreview.lat}, {quantizationPreview.lng}
          {quantizationPreview.accuracy_m ? ` (±${quantizationPreview.accuracy_m}m)` : ""}
        </div>
      </div>
    {/if}

    {#if !supported}
      <div class="small muted">
        Browser GPS requires an HTTPS origin (your Fleet tlsdns URL). You can still set a city or neighborhood manually
        below.
      </div>
    {:else}
      <div class="actions-row">
        <button
          type="button"
          class="btn btn-primary"
          disabled={busy}
          onclick={() => void handleEnableGPS()}
        >
          {precision === "exact" ? "Enable Exact Location" : "Enable Approximate Location (~1 km)"}
        </button>
        <button type="button" class="btn" disabled={busy} onclick={() => appStore.closeModal()}>
          Not Now
        </button>
      </div>
    {/if}

    <div class="stack-sm">
      <Field label="Or set city / neighborhood manually">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. Boston, MA" bind:value={manualLabel} />
        {/snippet}
      </Field>
      <div class="actions-row">
        <button
          type="button"
          class="btn btn-sm"
          disabled={busy}
          onclick={() => void handleSetManual()}
        >
          Set City Manually
        </button>
        {#if cachedExists || activeServer?.available}
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => void handleDisableAndClear()}
          >
            Clear Cached Location
          </button>
        {/if}
      </div>
    </div>

    {#if followUpPrompt}
      <div class="small muted">
        Pending prompt will retry automatically after location is set: <span class="mono">{followUpPrompt}</span>
      </div>
    {/if}
  {:else}
    <div class="kv-list small">
      <div class="kv-label">Label</div>
      <div class="kv-value">{activeLoc.label || "(resolving…)"}</div>
      <div class="kv-label">Coordinates</div>
      <div class="kv-value mono">
        {coordText}
        {#if activeLoc.accuracy_m}
          <span class="muted"> · ±{activeLoc.accuracy_m}m</span>
        {/if}
      </div>
      <div class="kv-label">Timezone</div>
      <div class="kv-value mono">{locState.timezone}</div>
    </div>

    <div class="actions-row">
      {#if supported}
        <button
          type="button"
          class="btn btn-primary"
          disabled={busy}
          onclick={() => void handleRefreshNow()}
        >
          Refresh Now
        </button>
      {/if}
      {#if followUpPrompt && sendMessage}
        <button
          type="button"
          class="btn"
          disabled={busy}
          onclick={() => void handleRetryFollowUp()}
        >
          Retry Follow-Up
        </button>
      {/if}
      <button
        type="button"
        class="btn btn-danger"
        disabled={busy}
        onclick={() => void handleDisableAndClear()}
      >
        Disable &amp; Clear
      </button>
      <button type="button" class="btn" disabled={busy} onclick={() => appStore.closeModal()}>
        Close
      </button>
    </div>
  {/if}
</div>
