<script lang="ts">
  import { onMount } from "svelte";
  import MobileNav from "./components/MobileNav.svelte";
  import ModalHost from "./components/ModalHost.svelte";
  import NavDrawer from "./components/NavDrawer.svelte";
  import ToastContainer from "./components/ToastContainer.svelte";
  import Topbar from "./components/Topbar.svelte";
  import { appStore } from "./lib/stores/app.svelte";
  import type { NavContext } from "./lib/types";
  import AgentsView from "./views/AgentsView.svelte";
  import ChatView from "./views/ChatView.svelte";
  import DevicesView from "./views/DevicesView.svelte";
  import InboxView from "./views/InboxView.svelte";
  import MemoryView from "./views/MemoryView.svelte";
  import OverviewView from "./views/OverviewView.svelte";
  import SkillsView from "./views/SkillsView.svelte";
  import SlackerView from "./views/SlackerView.svelte";
  import SystemView from "./views/SystemView.svelte";

  function badgeFor(id: string) {
    const ov = appStore.overview;

    if (!ov) {
      return 0;
    }

    if (id === "agents") {
      return ov.agents?.waiting || 0;
    }

    if (id === "memory") {
      return ov.memory?.pending_proposals || 0;
    }

    if (id === "chat") {
      return appStore.chatBadgeCount(ov);
    }

    if (id === "inbox") {
      return ov.assistant?.attention_count || 0;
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

  onMount(() => {
    const destroyStore = appStore.init();

    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        if (appStore.modalOpen) {
          appStore.closeModal();
        } else if (appStore.drawerOpen) {
          appStore.drawerOpen = false;
        } else {
          appStore.controlsOpen = false;
        }
      }
    };

    document.addEventListener("keydown", onKeyDown);

    return () => {
      document.removeEventListener("keydown", onKeyDown);
      destroyStore();
    };
  });
</script>

<a href="#app-main" class="skip-link">Skip to content</a>

<div class="app-shell">
  <Topbar {badgeFor} />

  <div id="offline-banner" class={`offline-banner${appStore.offline ? "" : " hidden"}`} role="status">
    Offline — unable to reach lighthouse. Reconnect to load live fleet state.
  </div>

  <main id="app-main" class="main-content" tabindex="-1">
    {#if appStore.loadError && !appStore.overview}
      <div class="alert-banner alert-danger">Unable to load fleet overview: {appStore.loadError}</div>
    {:else if !appStore.overview}
      <div class="loading-box">Loading fleet console…</div>
    {:else if appStore.route === "chat"}
      <ChatView ctx={navCtx} sub={appStore.subRoute} />
    {:else if appStore.route === "inbox"}
      <InboxView ctx={navCtx} sub={appStore.subRoute} />
    {:else if appStore.route === "skills"}
      <SkillsView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else if appStore.route === "devices"}
      <DevicesView ctx={navCtx} />
    {:else if appStore.route === "agents"}
      <AgentsView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else if appStore.route === "memory"}
      <MemoryView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else if appStore.route === "slacker"}
      <SlackerView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else if appStore.route === "system"}
      <SystemView ctx={navCtx} subRoute={appStore.subRoute} />
    {:else}
      <OverviewView ctx={navCtx} />
    {/if}
  </main>

  <MobileNav {badgeFor} />
</div>

<NavDrawer {badgeFor} />
<ModalHost />
<ToastContainer />
