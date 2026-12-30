<script module lang="ts">
  import type { Component } from "svelte";
  import type { NavContext } from "./lib/types";

  type AdminRoute = "overview" | "agent" | "fleet" | "plugins" | "system";

  type AdminViewComponent = Component<{ ctx: NavContext; subRoute: string }>;

  type ChatViewComponent = Component<{ ctx?: Partial<NavContext>; sub?: string }>;

  const adminViewCache: Partial<{ [K in AdminRoute]: AdminViewComponent }> = {};
  let chatViewCache: ChatViewComponent | null = null;
</script>

<script lang="ts">
  import { onMount } from "svelte";
  import LayerSetupCard from "./components/LayerSetupCard.svelte";
  import MobileHeader from "./components/MobileHeader.svelte";
  import ModalHost from "./components/ModalHost.svelte";
  import NavDrawer from "./components/NavDrawer.svelte";
  import SideNav from "./components/SideNav.svelte";
  import ToastContainer from "./components/ToastContainer.svelte";
  import AlertBanner from "./components/ui/AlertBanner.svelte";
  import EmptyState from "./components/ui/EmptyState.svelte";
  import { AUTH_REQUIRED_EVENT } from "./lib/api";
  import { getStringProp, readErrorMessage, readJsonObject } from "./lib/decode";
  import { isAssistantAvailable, isAssistantInstalled } from "./lib/layers";
  import { appStore } from "./lib/stores/app.svelte";
  import { isChunkLoadError } from "./lib/stores/appUpdates";

  const ADMIN_VIEW_LOADERS = {
    overview: () => import("./views/OverviewView.svelte"),
    agent: () => import("./views/AgentView.svelte"),
    fleet: () => import("./views/AgentsView.svelte"),
    plugins: () => import("./views/PluginsView.svelte"),
    system: () => import("./views/SystemView.svelte"),
  } satisfies { [K in AdminRoute]: () => Promise<{ default: AdminViewComponent }> };

  let loadedAdminViews = $state<Partial<{ [K in AdminRoute]: AdminViewComponent }>>({
    ...adminViewCache,
  });

  let loadedChatView = $state<ChatViewComponent | null>(chatViewCache);
  let viewLoadError = $state("");
  let viewLoadRetryEpoch = $state(0);
  let viewLoadSeq = 0;

  const activeAdminRoute = $derived<AdminRoute | null>(
    appStore.route === "chat"
      ? null
      : appStore.route === "agent" ||
          appStore.route === "fleet" ||
          appStore.route === "plugins" ||
          appStore.route === "system"
        ? appStore.route
        : "overview",
  );

  const assistantReady = $derived(!appStore.overview || isAssistantAvailable(appStore.overview));
  const assistantInstalled = $derived(isAssistantInstalled(appStore.overview));

  const ActiveAdminView = $derived(
    activeAdminRoute ? (loadedAdminViews[activeAdminRoute] ?? null) : null,
  );

  function handleViewLoadFailure(seq: number, message: string) {
    if (seq !== viewLoadSeq) {
      return;
    }

    if (!isChunkLoadError(message)) {
      viewLoadError = message;

      return;
    }

    void appStore.recoverChunkLoad().then((reloading) => {
      if (!reloading && seq === viewLoadSeq) {
        viewLoadError = message;
      }
    });
  }

  $effect(() => {
    const _retry = viewLoadRetryEpoch;
    void _retry;
    const isChat = appStore.route === "chat";
    const route = activeAdminRoute;
    const seq = ++viewLoadSeq;
    viewLoadError = "";

    if (isChat) {
      if (!assistantReady || loadedChatView) {
        return;
      }

      void import("./views/ChatView.svelte").then(
        (mod) => {
          chatViewCache = mod.default;
          loadedChatView = mod.default;
        },
        (err) => {
          handleViewLoadFailure(seq, readErrorMessage(err, "Failed to load Chat view"));
        },
      );

      return;
    }

    if (!route || loadedAdminViews[route]) {
      return;
    }

    void ADMIN_VIEW_LOADERS[route]().then(
      (mod) => {
        adminViewCache[route] = mod.default;
        loadedAdminViews = { ...loadedAdminViews, [route]: mod.default };
      },
      (err) => {
        handleViewLoadFailure(seq, readErrorMessage(err, "Failed to load view"));
      },
    );
  });

  function badgeFor(id: string) {
    const ov = appStore.overview;

    if (!ov) {
      return 0;
    }

    if (id === "fleet") {
      return ov.agents?.waiting || 0;
    }

    if (id === "agent") {
      return ov.memory?.contradiction_count || 0;
    }

    return id === "chat" ? appStore.chatBadgeCount(ov) : 0;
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
        const raw = getStringProp(readJsonObject(ev.detail), "loginUrl");

        if (raw.startsWith("/")) {
          authLoginUrl = raw;
        }
      }
    };

    const onPreloadError = (ev: Event) => {
      ev.preventDefault();
      void appStore.recoverChunkLoad();
    };

    document.addEventListener("keydown", onKeyDown);
    window.addEventListener(AUTH_REQUIRED_EVENT, onAuthRequired);
    window.addEventListener("vite:preloadError", onPreloadError);

    return () => {
      document.removeEventListener("keydown", onKeyDown);
      window.removeEventListener(AUTH_REQUIRED_EVENT, onAuthRequired);
      window.removeEventListener("vite:preloadError", onPreloadError);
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
      <AlertBanner variant="danger" role="alert">
        Unable to load fleet overview: {appStore.loadError}
      </AlertBanner>
    {:else if !appStore.overview}
      <EmptyState description="Loading fleet console…" />
    {:else if viewLoadError}
      <AlertBanner variant="danger" role="alert">
        {viewLoadError}
        {#snippet actions()}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => {
              viewLoadRetryEpoch += 1;
            }}
          >
            Retry
          </button>
          <button
            type="button"
            class="btn btn-sm btn-primary"
            onclick={() => appStore.refreshApp()}
          >
            Reload app
          </button>
        {/snippet}
      </AlertBanner>
    {:else if appStore.route === "chat"}
      {#if appStore.overview && !assistantReady}
        {#if assistantInstalled}
          <LayerSetupCard
            badge="Layer 2 · Assistant"
            title="Fleet Assistant is stopped"
            description="Layer 2 Assistant is installed on the lighthouse, but the assistant daemon is not running or its socket is unreachable."
            command="sudo fleet sync"
            steps={[
              "Recreates ephemeral runtime directories (/var/run/fleet-assistant) after a reboot.",
              "Restarts fleet serve and fleet assistant so sockets reconnect.",
              "Run 'fleet assistant status' to verify the daemon is healthy.",
            ]}
            onNavigateOverview={() => appStore.navigate("#overview")}
          />
        {:else}
          <LayerSetupCard
            badge="Layer 2 · Assistant"
            title="Fleet Assistant is not configured"
            description="Layer 1 Core is active. Run the assistant setup command on your lighthouse to enable Chat, Digest, Briefing, Triage, and Actions."
            command="fleet setup assistant"
            steps={[
              "Provisions the isolated fleet-assistant OS user and sockets.",
              "Configures your vault path and LLM provider API key.",
              "Reloads the control plane automatically once ready.",
            ]}
            onNavigateOverview={() => appStore.navigate("#overview")}
          />
        {/if}
      {:else if loadedChatView}
        {@const ChatView = loadedChatView}
        <ChatView ctx={navCtx} sub={appStore.subRoute} />
      {:else}
        <EmptyState description="Loading chat…" />
      {/if}
    {:else if ActiveAdminView}
      <ActiveAdminView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else}
      <EmptyState description="Loading view…" />
    {/if}
    </main>
  </div>
</div>

<NavDrawer {badgeFor} />
<ModalHost />
<ToastContainer />
