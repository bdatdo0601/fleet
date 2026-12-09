import InboxView from '../views/InboxView.svelte';
import { appStore } from './stores/app.svelte';
import type { AgentSession, NavContext } from './types';

export interface OpenInboxModalOptions {
  tab?: string;
  initialTab?: string;
  onInspectAgent?: (sid: string, onChanged: () => void) => void;
  onFollowUpAgent?: (ag: AgentSession, onChanged: () => void) => void;
}

export function openInboxModal(ctx: Partial<NavContext> = {}, opts: OpenInboxModalOptions = {}) {
  const ac = new AbortController();
  const initialTab = opts.tab || opts.initialTab || '';

  const modalCtx: Partial<NavContext> = {
    ...ctx,
    signal: ac.signal,
    navigate: (hash: string) => {
      appStore.closeModal();

      if (ctx.navigate) {
        ctx.navigate(hash);
      } else {
        appStore.navigate(hash);
      }
    },
  };

  appStore.openModal(
    'Attention Inbox & Digest',
    InboxView,
    {
      ctx: modalCtx,
      isModal: true,
      initialTab,
      onInspectAgent: opts.onInspectAgent,
      onFollowUpAgent: opts.onFollowUpAgent,
    },
    {
      fullscreen: true,
      onClose: () => ac.abort(),
    }
  );
}
