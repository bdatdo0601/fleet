<script lang="ts">
  import { onMount, untrack } from "svelte";
  import {
    type ChatLocationController,
    type ChatLocationControllerOptions,
    type ChatLocationState,
    type ClientLocation,
    createChatLocationController,
    type LocationPrecision,
    type ServerLocationResolved,
  } from "../../lib/chat/location";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";

  interface Props {
    controller?: ChatLocationController;
    mode?: "opt-in" | "active";
    initialPrecision?: LocationPrecision | string;
    serverResolved?: ServerLocationResolved | null;
    followUpPrompt?: string;
    sendMessage?: ChatLocationControllerOptions["sendMessage"];
    onUpdated?: (resolved: ServerLocationResolved | null) => void;
  }

  let {
    controller: controllerProp = undefined,
    initialPrecision = "coarse",
    serverResolved = null,
    followUpPrompt = "",
    sendMessage = undefined,
    onUpdated = undefined,
  }: Props = $props();

  let busy = $state(false);
  let stateSnapshot = $state<ChatLocationState | null>(null);
  let manualLabel = $state("");

  const ctrl = untrack(() => {
    if (controllerProp) {
      return controllerProp;
    }

    const created = createChatLocationController({
      initialPrecision,
      sendMessage,
      onStateChange: (next) => {
        stateSnapshot = next;
      },
      onToast: (msg, kind) => appStore.toast(msg, kind),
    });

    if (serverResolved) {
      created.handleLocationUpdated(serverResolved);
    }

    return created;
  });

  function syncSnapshot() {
    stateSnapshot = ctrl.getState();

    if (!manualLabel && stateSnapshot.serverResolved?.location?.label) {
      manualLabel = stateSnapshot.serverResolved.location.label;
    }
  }

  onMount(syncSnapshot);

  const locState = $derived(stateSnapshot || ctrl.getState());
  const activeLoc = $derived(locState.serverResolved?.location || locState.cached || {});

  const precDesc = $derived(
    locState.precision === "exact" ? "exact (~11 m)" : "coarse (~1 km, 2 decimals)",
  );

  const coordText = $derived(
    activeLoc.lat !== undefined && activeLoc.lng !== undefined
      ? `${activeLoc.lat}, ${activeLoc.lng} (${activeLoc.precision || locState.precision})`
      : "city label only",
  );

  async function runBusy(fn: () => Promise<void>) {
    busy = true;

    try {
      await fn();
    } finally {
      busy = false;
    }
  }

  const runAction = (
    action: () => Promise<ClientLocation | ServerLocationResolved | null>,
    closeOnResult = true,
    retryAfter = false,
  ) =>
    runBusy(async () => {
      const res = await action();
      syncSnapshot();

      if (!closeOnResult || res) {
        onUpdated?.(ctrl.getServerResolved());
        appStore.closeModal();

        if (retryAfter && followUpPrompt && sendMessage) {
          await sendMessage(followUpPrompt);
        }
      }
    });

  const handleClear = () =>
    runAction(async () => {
      await ctrl.disableAndClearLocation();

      return null;
    }, false);
</script>

<div class="flex flex-col gap-3 min-w-0">
  {#if !locState.optIn}
    <p class="text-xs m-0">
      Share your {precDesc} location with Fleet Assistant so maps, local search, and flight tools know where you are.
      Coordinates are quantized in the browser before upload, cached on the lighthouse for reverse geocoding to
      city/region, and never saved in chat history or vault memory.
    </p>

    {#if !locState.supported}
      <div class="text-xs text-text-soft">
        Browser GPS requires an HTTPS origin (your Fleet tlsdns URL). You can still set a city or neighborhood manually
        below.
      </div>
    {:else}
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-primary" disabled={busy} onclick={() => void runAction(() => ctrl.enableGPSLocation(followUpPrompt))}>
          {locState.precision === "exact" ? "Enable Exact Location" : "Enable Approximate Location (~1 km)"}
        </button>
        <button type="button" class="btn" disabled={busy} onclick={() => appStore.closeModal()}>Not Now</button>
      </div>
    {/if}

    <div class="flex flex-col gap-1.5 min-w-0">
      <Field label="Or set city / neighborhood manually">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. Boston, MA" bind:value={manualLabel} />
        {/snippet}
      </Field>
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm" disabled={busy} onclick={() => void runAction(() => ctrl.setManualLocation(manualLabel, followUpPrompt))}>
          Set City Manually
        </button>
        {#if locState.cached || locState.serverResolved?.available}
          <button type="button" class="btn btn-sm" disabled={busy} onclick={() => void handleClear()}>
            Clear Cached Location
          </button>
        {/if}
      </div>
    </div>

    {#if followUpPrompt}
      <div class="text-xs text-text-soft">
        Pending prompt will retry automatically after location is set: <span class="font-mono text-xs">{followUpPrompt}</span>
      </div>
    {/if}
  {:else}
    <div class="grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] max-sm:grid-cols-1 gap-x-3.5 gap-y-1.5 max-sm:gap-y-0.5 text-xs m-0">
      <div class="text-text-soft font-medium whitespace-nowrap max-sm:text-[11px] max-sm:uppercase max-sm:tracking-[0.03em]">Label</div>
      <div class="text-text min-w-0 wrap-anywhere break-words m-0">{activeLoc.label || "(resolving…)"}</div>
      <div class="text-text-soft font-medium whitespace-nowrap max-sm:mt-1.5 max-sm:text-[11px] max-sm:uppercase max-sm:tracking-[0.03em]">Coordinates</div>
      <div class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-xs">
        {coordText}{#if activeLoc.accuracy_m}<span class="text-text-soft"> · ±{activeLoc.accuracy_m}m</span>{/if}
      </div>
      <div class="text-text-soft font-medium whitespace-nowrap max-sm:mt-1.5 max-sm:text-[11px] max-sm:uppercase max-sm:tracking-[0.03em]">Timezone</div>
      <div class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-xs">{locState.timezone}</div>
    </div>

    <div class="flex flex-wrap items-center gap-1.5">
      {#if locState.supported}
        <button type="button" class="btn btn-primary" disabled={busy} onclick={() => void runAction(() => ctrl.refreshLocation(), true, true)}>
          Refresh Now
        </button>
      {/if}
      {#if followUpPrompt && sendMessage}
        <button type="button" class="btn" disabled={busy} onclick={() => void runBusy(async () => { appStore.closeModal(); await sendMessage(followUpPrompt); })}>
          Retry Follow-Up
        </button>
      {/if}
      <button type="button" class="btn btn-danger" disabled={busy} onclick={() => void handleClear()}>Disable &amp; Clear</button>
      <button type="button" class="btn" disabled={busy} onclick={() => appStore.closeModal()}>Close</button>
    </div>
  {/if}
</div>
