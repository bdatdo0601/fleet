import MemoryDetailModal from '../components/memory/MemoryDetailModal.svelte';
import NewMemoryModal from '../components/memory/NewMemoryModal.svelte';
import { api } from './api';
import type { MemoryEdgeView, MemoryEntry, MemoryRevision, MemoryUsageRecord } from './memory';
import type { MemoryEvidence } from './memoryV2';
import { appStore } from './stores/app.svelte';

export interface MemoryDetailResponse {
  memory: MemoryEntry;
  edges?: MemoryEdgeView[];
  evidence?: MemoryEvidence[];
  recent_usage?: MemoryUsageRecord[];
  history?: MemoryRevision[];
}

export function openNewMemoryModal(
  scopes: string[],
  onDone?: () => void | Promise<void>,
  defaultScope = 'global'
) {
  appStore.openModal('New Memory Entry', NewMemoryModal, {
    scopes,
    defaultScope: defaultScope || 'global',
    onDone,
  });
}

export async function openMemoryDetailModal(
  scope: string,
  key: string,
  onDone?: () => void | Promise<void>
) {
  try {
    const detail = await api<MemoryDetailResponse>(
      'GET',
      `/v1/memory/item?scope=${encodeURIComponent(scope)}&key=${encodeURIComponent(key)}&history=true`
    );

    const it = detail.memory;
    appStore.openModal(`${it.scope}/${it.key}`, MemoryDetailModal, {
      item: it,
      edges: detail.edges || [],
      evidence: detail.evidence || [],
      recentUsage: detail.recent_usage || [],
      history: detail.history || [],
      onDone,
    });
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed to load memory', 'error');
  }
}
