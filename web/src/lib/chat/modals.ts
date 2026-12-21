import ChatLocationModal from '../../components/chat/ChatLocationModal.svelte';
import ChatPermissionsModal from '../../components/chat/ChatPermissionsModal.svelte';
import ChatSchedulesDrawer from '../../components/chat/ChatSchedulesDrawer.svelte';
import ChatSettingsModal from '../../components/chat/ChatSettingsModal.svelte';
import ChatWorkspaceModal from '../../components/chat/ChatWorkspaceModal.svelte';
import { appStore } from '../stores/app.svelte';
import {
  type ChatLocationController,
  loadLocationOptIn,
  type ServerLocationResolved,
} from './location';
import type { NormalizedScheduleItem, SchedulesPayload } from './schedules';
import type { SettingsTabId } from './settings';
import type { TopicRecord } from './topics';

export function openAssistantPermissionsModal(onChanged?: () => void) {
  appStore.openModal(
    'Permissions & Event Trust',
    ChatPermissionsModal,
    {
      onChanged,
      onClose: () => appStore.closeModal(),
    },
    { wide: true }
  );
}

export function openAssistantSettingsModal(
  onSaved?: () => Promise<void> | void,
  onNavigate?: (hash: string) => void,
  opts: { initialTab?: SettingsTabId } = {}
) {
  appStore.openModal(
    'Assistant Settings',
    ChatSettingsModal,
    {
      initialTab: opts.initialTab || 'general',
      onSaved,
      onNavigate,
    },
    { wide: true }
  );
}

export function openSandboxWorkspaceModal(opts: {
  activeChannel: string;
  focusedTopicID?: string;
  channelTopics?: TopicRecord[];
  fileInput?: HTMLInputElement | null;
  signal?: AbortSignal | null;
  onMutated?: () => void;
  onFocusTopic?: (topicID: string) => void;
}) {
  appStore.openModal(
    `Sandbox Workspace (#${opts.activeChannel})`,
    ChatWorkspaceModal,
    {
      activeChannel: opts.activeChannel,
      focusedTopicID: opts.focusedTopicID || '',
      channelTopics: opts.channelTopics || [],
      fileInput: opts.fileInput ?? null,
      signal: opts.signal ?? null,
      onMutated: opts.onMutated,
      onFocusTopic: opts.onFocusTopic,
    },
    { wide: true }
  );
}

export function openLocationSettingsModal(
  opts: {
    controller?: ChatLocationController;
    initialPrecision?: string;
    serverResolved?: ServerLocationResolved | null;
    followUpPrompt?: string;
    sendMessage?: (prompt: string) => Promise<void> | void;
    onUpdated?: (resolved: ServerLocationResolved | null) => void;
  } = {}
) {
  const optIn = opts.controller ? opts.controller.getState().optIn : loadLocationOptIn();
  const title = optIn ? 'Location Sharing Active' : 'Share Approximate Location?';
  appStore.openModal(title, ChatLocationModal, {
    controller: opts.controller,
    initialPrecision: opts.initialPrecision || 'coarse',
    serverResolved: opts.serverResolved ?? null,
    followUpPrompt: opts.followUpPrompt || '',
    sendMessage: opts.sendMessage,
    onUpdated: opts.onUpdated,
  });
}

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
