import { resolveTopicTone } from '../../../lib/chat/topics';
import { getStringProp, parseJsonObject } from '../../../lib/decode';

export function fileUrlFor(activeChannel: string, path: string) {
  return `/v1/assistant/sandbox/file?channel=${encodeURIComponent(activeChannel)}&path=${encodeURIComponent(path)}`;
}

export function topicToneAttr(topicID: string | undefined) {
  const idx = resolveTopicTone(topicID);

  return idx >= 0 ? String(idx) : undefined;
}

export function kindTileClassFor(kind: string) {
  switch (kind) {
    case 'pdf':
      return 'bg-danger-bg text-danger-text';
    case 'sheet':
      return 'bg-ok-bg text-ok-text';
    case 'doc':
      return 'bg-[rgba(59,130,246,0.16)] text-text';
    case 'code':
      return 'bg-code-bg text-text';
    case 'media':
      return 'bg-warn-bg text-warn-text';
    case 'image':
      return 'bg-accent-soft text-accent-text';
    case 'spill':
      return 'bg-surface-alt text-text-soft';
    default:
      return 'bg-neutral-bg text-neutral-text';
  }
}

export async function fetchWorkspaceFilePreview(
  activeChannel: string,
  path: string,
  signal: AbortSignal | null
) {
  const resp = await fetch(fileUrlFor(activeChannel, path), {
    credentials: 'same-origin',
    signal: signal ?? undefined,
  });

  if (!resp.ok) {
    throw new Error(`${resp.status} ${resp.statusText}`);
  }

  let text = await resp.text();

  if (text.length > 65_536) {
    text = `${text.slice(0, 65_536)}\n… [preview truncated at 64 KB; download for full file]`;
  }

  return text;
}

export async function uploadSingleWorkspaceFile(
  activeChannel: string,
  focusedTopicID: string,
  file: File,
  signal: AbortSignal | null
) {
  const fd = new FormData();
  fd.append('channel', activeChannel);

  if (focusedTopicID) {
    fd.append('topic_id', focusedTopicID);
  }

  fd.append('file', file);

  const resp = await fetch('/v1/assistant/files', {
    method: 'POST',
    body: fd,
    credentials: 'same-origin',
    signal: signal ?? undefined,
  });

  const rawText = await resp.text().catch(() => '');
  const data = rawText ? parseJsonObject(rawText) : null;

  if (!resp.ok) {
    const errMsg = getStringProp(data, 'error');
    throw new Error(errMsg || `${resp.status} ${resp.statusText}`);
  }
}
