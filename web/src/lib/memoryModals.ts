import MemoryDetailModal from '../components/memory/MemoryDetailModal.svelte';
import NewMemoryModal from '../components/memory/NewMemoryModal.svelte';
import { api } from './api';
import type { MemoryEntry, MemoryRevision } from './memory';
import { appStore } from './stores/app.svelte';

export interface MemoryDetailResponse {
  memory: MemoryEntry;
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
      scope,
      key,
      initialDetail: detail,
      onDone,
    });
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed to load memory', 'error');
  }
}
