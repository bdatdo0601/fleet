<script lang="ts">
  import { untrack } from "svelte";
  import { openSpawnSessionModal } from "../../lib/agentsModals";
  import { type DrawerBadgeTone, summarizeDrawerBadge } from "../../lib/chat/sessions";
  import { appStore } from "../../lib/stores/app.svelte";
  import { sessionsStore } from "../../lib/stores/sessions.svelte";
  import type { AgentSession } from "../../lib/types";
  import AgentSessionsTab from "../agents/AgentSessionsTab.svelte";

  interface Props {
    active?: boolean;
    onAskInChat?: (session: AgentSession) => Promise<void> | void;
    onBadgeChange?: (info: {
      count: number;
      tone: DrawerBadgeTone;
      sessions: AgentSession[] | null;
    }) => void;
  }

  let { active = true, onAskInChat, onBadgeChange }: Props = $props();

  let prevRefreshEpoch = untrack(() => appStore.refreshEpoch);
  let lastBadgeCount = -1;
  let lastBadgeTone: DrawerBadgeTone | "" = "";
  let lastBadgeSessions: AgentSession[] | null = null;

  $effect(() => {
    if (!active) {
      return;
    }

    return sessionsStore.acquire();
  });

  $effect(() => {
    const curEpoch = appStore.refreshEpoch;

    if (curEpoch !== prevRefreshEpoch) {
      prevRefreshEpoch = curEpoch;

      if (active) {
        untrack(() => {
          void sessionsStore.refresh({ silent: true });
        });
      }
    }
  });

  $effect(() => {
    if (!onBadgeChange) {
      return;
    }

    const nextSessions = sessionsStore.loadedOnce ? sessionsStore.sessions : null;
    const summary = summarizeDrawerBadge({ sessions: nextSessions });

    if (
      summary.sessionsCount === lastBadgeCount &&
      summary.sessionsTone === lastBadgeTone &&
      nextSessions === lastBadgeSessions
    ) {
      return;
    }

    lastBadgeCount = summary.sessionsCount;
    lastBadgeTone = summary.sessionsTone;
    lastBadgeSessions = nextSessions;
    onBadgeChange({
      count: summary.sessionsCount,
      tone: summary.sessionsTone,
      sessions: nextSessions,
    });
  });

  function handleSpawn() {
    void openSpawnSessionModal((res) => {
      if (res.session) {
        sessionsStore.applySnapshot(res.session);
      }

      void sessionsStore.refresh({ silent: true });
    });
  }

  async function handleRefresh() {
    await sessionsStore.refresh();
  }
</script>

<div class={active ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
  <AgentSessionsTab
    layout="drawer"
    sessions={sessionsStore.sessions}
    sessionOwners={sessionsStore.owners}
    deviceIPMap={sessionsStore.deviceIPMap}
    loading={sessionsStore.loading}
    loadedOnce={sessionsStore.loadedOnce}
    loadError={sessionsStore.loadError}
    onSpawn={handleSpawn}
    {onAskInChat}
    onOpenFleet={() => appStore.navigate("#fleet")}
    onRefresh={handleRefresh}
  />
</div>
