<script lang="ts">
  import { onMount } from "svelte";
  import MobileHeader from "./components/MobileHeader.svelte";
  import ModalHost from "./components/ModalHost.svelte";
  import NavDrawer from "./components/NavDrawer.svelte";
  import SideNav from "./components/SideNav.svelte";
  import ToastContainer from "./components/ToastContainer.svelte";
  import { AUTH_REQUIRED_EVENT } from "./lib/api";
  import { getStringProp, readJsonObject } from "./lib/decode";
  import { appStore } from "./lib/stores/app.svelte";
  import type { NavContext } from "./lib/types";
  import AgentsView from "./views/AgentsView.svelte";
  import AgentView from "./views/AgentView.svelte";
  import ChatView from "./views/ChatView.svelte";
  import OverviewView from "./views/OverviewView.svelte";
  import PluginsView from "./views/PluginsView.svelte";
  import SystemView from "./views/SystemView.svelte";

  function badgeFor(id: string) {
    const ov = appStore.overview;

    if (!ov) {
      return 0;
    }

    if (id === "fleet") {
      return ov.agents?.waiting || 0;
    }

    if (id === "agent") {
      return ov.memory?.pending_proposals || 0;
    }

    if (id === "chat") {
      return appStore.chatBadgeCount(ov);
    }

    return 0;
  }

  const navCtx: NavContext = {
    refresh: () => appStore.refresh(),
    navigate: (hash: string) => appStore.navigate(hash),
    openMenu: () => {
      appStore.drawerOpen = true;
    },
    get signal() {
      return appStore.currentSignal;
    },
  };

  const backgroundInert = $derived(appStore.modalOpen || appStore.drawerOpen);
  let authLoginUrl = $state("");

  const authSignInHref = $derived(
    authLoginUrl && typeof window !== "undefined" && !authLoginUrl.includes("?")
      ? `${authLoginUrl}?return_to=${encodeURIComponent(window.location.href)}`
      : authLoginUrl,
  );

  onMount(() => {
    const destroyStore = appStore.init();

    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.defaultPrevented || ev.key !== "Escape") {
        return;
      }

      if (appStore.modalOpen) {
        ev.preventDefault();
        ev.stopPropagation();
        appStore.closeModal();
      } else if (appStore.drawerOpen) {
        ev.preventDefault();
        ev.stopPropagation();
        appStore.drawerOpen = false;
      } else if (appStore.controlsOpen) {
        ev.preventDefault();
        ev.stopPropagation();
        appStore.controlsOpen = false;
      }
    };

    const onAuthRequired = (ev: Event) => {
      if (ev instanceof CustomEvent) {
        const obj = readJsonObject(ev.detail);
        const raw = getStringProp(obj, "loginUrl");

        if (raw.startsWith("/")) {
          authLoginUrl = raw;
        }
      }
    };

    document.addEventListener("keydown", onKeyDown);
    window.addEventListener(AUTH_REQUIRED_EVENT, onAuthRequired);

    return () => {
      document.removeEventListener("keydown", onKeyDown);
      window.removeEventListener(AUTH_REQUIRED_EVENT, onAuthRequired);
      destroyStore();
    };
  });
</script>

<a
  href="#app-main"
  inert={backgroundInert}
  aria-hidden={backgroundInert ? "true" : undefined}
  class="fixed -left-[9999px] top-2 z-100 rounded-[6px] bg-accent px-3 py-2 font-semibold text-accent-fg focus:left-2"
>
  Skip to content
</a>

<div
  inert={backgroundInert}
  aria-hidden={backgroundInert ? "true" : undefined}
  class="flex min-h-dvh flex-row max-md:flex-col view-chat:fixed view-chat:inset-x-0 view-chat:top-[var(--vvt,0px)] view-chat:h-[var(--vvh,100dvh)] view-chat:min-h-0 view-chat:overflow-clip"
>
  <SideNav {badgeFor} />

  <div class="flex min-w-0 flex-1 flex-col view-chat:min-h-0 view-chat:overflow-clip">
    {#if appStore.route !== "chat"}
      <MobileHeader {badgeFor} />
    {/if}

    <div
      id="offline-banner"
      class={`${appStore.offline ? "" : "hidden "}border-b border-border bg-warn-bg px-4 py-2 text-center text-[12.5px] font-medium text-warn-text`}
      role="status"
    >
      Offline — unable to reach lighthouse. Reconnect to load live fleet state.
    </div>

    {#if (appStore.updateReady || appStore.refreshingApp) && !appStore.offline}
      <div class="flex shrink-0 items-center justify-center gap-3 border-b border-border bg-accent-soft px-3 py-1 view-chat:pt-[max(4px,env(safe-area-inset-top))] text-xs text-accent-text" role="status">
        <span>{appStore.updateReady ? "Fleet update ready" : "Checking for updates…"}</span>
        <button
          type="button"
          class="btn btn-sm max-md:min-h-[38px]"
          disabled={appStore.refreshingApp}
          onclick={() => appStore.refreshApp()}
        >
          {appStore.refreshingApp ? "Refreshing…" : "Refresh now"}
        </button>
      </div>
    {/if}

    {#if authLoginUrl}
      <div
        id="auth-required-banner"
        class="flex flex-wrap items-center justify-center gap-3 border-b border-border bg-warn-bg px-4 py-2 text-[12.5px] font-medium text-warn-text"
        role="alert"
      >
        <span>Passkey authentication required to access the mesh console.</span>
        <a class="btn btn-sm btn-primary" href={authSignInHref}>Sign In with Passkey</a>
      </div>
    {/if}

    <main
      id="app-main"
      class="mx-auto w-full max-w-[1360px] min-w-0 flex-1 pt-[18px] pr-[max(18px,env(safe-area-inset-right))] pb-6 pl-[18px] max-md:pt-3 max-md:pr-[max(12px,env(safe-area-inset-right))] max-md:pb-[max(20px,env(safe-area-inset-bottom))] max-md:pl-[max(12px,env(safe-area-inset-left))] view-chat:m-0 view-chat:flex view-chat:min-h-0 view-chat:max-w-none view-chat:flex-[1_1_0] view-chat:flex-col view-chat:overflow-clip view-chat:p-0"
      tabindex="-1"
    >
    {#if appStore.loadError && !appStore.overview}
      <div
        class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] bg-danger-bg px-3.5 py-2.5 text-[13px] text-danger-text"
      >
        Unable to load fleet overview: {appStore.loadError}
      </div>
    {:else if !appStore.overview}
      <div
        class="rounded-[12px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] px-[18px] py-7 text-center text-text-soft"
      >
        Loading fleet console…
      </div>
    {:else if appStore.route === "chat"}
      <ChatView ctx={navCtx} sub={appStore.subRoute} />
    {:else if appStore.route === "agent"}
      <AgentView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else if appStore.route === "fleet"}
      <AgentsView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else if appStore.route === "plugins"}
      <PluginsView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else if appStore.route === "system"}
      <SystemView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else}
      <OverviewView ctx={navCtx} subRoute={appStore.subRoute} />
    {/if}
    </main>
  </div>
</div>

<NavDrawer {badgeFor} />
<ModalHost />
<ToastContainer />
