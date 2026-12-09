import type { DigestItem } from './types';

export function sortLedgerItems(items: DigestItem[]) {
  return [...items].sort((a, b) => {
    const ta = a.updated_at || a.created_at || '';
    const tb = b.updated_at || b.created_at || '';

    if (ta !== tb) {
      return tb.localeCompare(ta);
    }

    return b.id.localeCompare(a.id);
  });
}

export function mergeReadItems(existing: DigestItem[], incoming: DigestItem[]) {
  const seen = new Set(existing.map((item) => item.id));
  const merged = [...existing];

  for (const item of incoming) {
    if (!seen.has(item.id)) {
      seen.add(item.id);
      merged.push(item);
    }
  }

  return merged;
}
