import ChatSchedulesDrawer from '../../components/chat/ChatSchedulesDrawer.svelte';
import { appStore } from '../stores/app.svelte';
import type { NormalizedScheduleItem, SchedulesPayload } from './schedules';
import type { TopicRecord } from './topics';

export interface OpenSchedulesModalOptions {
  channel?: string;
  topics?: readonly TopicRecord[];
  onNavigate?: (hash: string) => void;
  onPrefillChat?: (promptText: string) => void;
  onOpenSettings?: (tab: string) => void;
  onBadgeChange?: (info: { count: number; data: SchedulesPayload }) => void;
  onRunNow?: (item: NormalizedScheduleItem) => Promise<void> | void;
}

export function openSchedulesModal(opts: OpenSchedulesModalOptions = {}) {
  appStore.openModal(
    'Scheduled Jobs',
    ChatSchedulesDrawer,
    {
      active: true,
      standalone: true,
      activeChannel: opts.channel || 'general',
      topics: opts.topics || [],
      onNavigate: (hash: string) => {
        appStore.closeModal();
        opts.onNavigate?.(hash);
      },
      onPrefillChat: (promptText: string) => {
        appStore.closeModal();
        opts.onPrefillChat?.(promptText);
      },
      onOpenSettings: (tab: string) => {
        appStore.closeModal();
        opts.onOpenSettings?.(tab);
      },
      onBadgeChange: opts.onBadgeChange,
      onRunNow: opts.onRunNow,
    },
    { wide: true }
  );
}
