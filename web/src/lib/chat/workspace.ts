import { parseApiResponse } from '../api';
import { resolveTopicTone, type TopicRecord } from './topics';

const extSet = (s: string) => new Set(s.split(' '));

const TEXT_EXTS = extSet(
  '.txt .md .markdown .csv .tsv .json .jsonl .yaml .yml .toml .xml .html .htm .css .js .mjs .ts .py .sh .sql .log .ini .env .cfg'
);

const SHEET_EXTS = extSet('.csv .tsv .xlsx .xls .parquet');
const DOC_EXTS = extSet('.docx .doc .pptx .ppt .md .markdown .txt .rtf .html .htm');
const CODE_EXTS = extSet('.py .ts .js .mjs .json .jsonl .yaml .yml .sql .sh .xml .toml');
const AUDIO_EXTS = extSet('.mp3 .wav .m4a .ogg .opus .flac .aac');
const VIDEO_EXTS = extSet('.mp4 .webm .mov');
const ARCHIVE_EXTS = extSet('.zip .tar .gz .tgz');

const UPPER_EXTS = extSet(
  '.pdf .png .gif .svg .csv .tsv .rtf .html .json .jsonl .yaml .sql .xml .zip .tar'
);

const kvMap = (spec: string) =>
  new Map(
    spec.split('|').map((entry) => {
      const [k, v] = entry.split(':');
      const pair: [string, string] = [k, v || ''];

      return pair;
    })
  );

const SPECIAL_EXT_LABELS = kvMap(
  '.jpg:JPEG|.jpeg:JPEG|.webp:WebP|.xlsx:Excel|.xls:Excel|.parquet:Parquet|.docx:Word|.doc:Word|.pptx:PowerPoint|.ppt:PowerPoint|.md:Markdown|.markdown:Markdown|.txt:Text|.htm:HTML|.yml:YAML|.py:Python|.ts:TypeScript|.js:JavaScript|.mjs:JS Module|.sh:Shell|.gz:GZIP'
);

const SOURCE_LABELS = kvMap(
  'upload:Uploaded|vault:Vault|tool_output:Tool spill|mcp:MCP|sandbox:Generated|code_exec:Code run|published:Published|http:HTTP fetch'
);

const KIND_META: Record<WorkspaceFileKind, { tile: string; cls: string }> = {
  pdf: { tile: 'PDF', cls: 'bg-danger-bg text-danger-text' },
  sheet: { tile: 'DATA', cls: 'bg-ok-bg text-ok-text' },
  doc: { tile: 'DOC', cls: 'bg-[rgba(59,130,246,0.16)] text-text' },
  code: { tile: 'CODE', cls: 'bg-code-bg text-text' },
  media: { tile: 'AV', cls: 'bg-warn-bg text-warn-text' },
  image: { tile: 'IMG', cls: 'bg-accent-soft text-accent-text' },
  spill: { tile: 'LOG', cls: 'bg-surface-alt text-text-soft' },
  archive: { tile: 'ZIP', cls: 'bg-neutral-bg text-neutral-text' },
  file: { tile: 'FILE', cls: 'bg-neutral-bg text-neutral-text' },
};

export type WorkspaceDirection = 'out' | 'in' | 'root';

export type WorkspaceFileKind =
  | 'file'
  | 'spill'
  | 'pdf'
  | 'image'
  | 'sheet'
  | 'doc'
  | 'code'
  | 'media'
  | 'archive';

export interface WorkspaceFileItem {
  path: string;
  is_dir?: boolean;
  size_bytes?: number;
  mime_type?: string;
  source?: string;
  label?: string;
  modified_at?: string;
  topic_id?: string;
  topic_slug?: string;
  topic_title?: string;
  topic_status?: string;
}

export interface WorkspaceListing {
  in?: WorkspaceFileItem[];
  out?: WorkspaceFileItem[];
  root?: WorkspaceFileItem[];
  retention_days?: number;
  total_bytes?: number;
}

export interface ClassifiedWorkspaceFile {
  direction: WorkspaceDirection;
  filename: string;
  folder: string;
  kind: WorkspaceFileKind;
  tileText: string;
  kindLabel: string;
  sourceLabel: string;
  isSpill: boolean;
  isImage: boolean;
  isPDF: boolean;
  isTextPreviewable: boolean;
}

export interface ClassifiedWorkspaceItem extends WorkspaceFileItem {
  cls: ClassifiedWorkspaceFile;
}

export interface ClassifiedWorkspaceListing {
  outCount: number;
  inCount: number;
  spillCount: number;
  nonSpillInCount: number;
  retentionDays: number;
  totalBytes: number;
  allCombined: ClassifiedWorkspaceItem[];
}

export interface WorkspaceTopicSummary {
  id: string;
  slug: string;
  title: string;
  status: string;
  attention_state: string;
  count: number;
  outCount: number;
  inCount: number;
  totalBytes: number;
  latestAt: string;
}

export interface WorkspaceTopicGroup {
  id: string;
  key: string;
  slug: string;
  title: string;
  status: string;
  attention_state: string;
  outputs: ClassifiedWorkspaceItem[];
  inputs: ClassifiedWorkspaceItem[];
  other: ClassifiedWorkspaceItem[];
  totalBytes: number;
  latestAt: string;
}

export const workspaceFileUrl = (channel: string, path: string) =>
  `/v1/assistant/sandbox/file?channel=${encodeURIComponent(channel)}&path=${encodeURIComponent(path)}`;

export const topicToneAttr = (topicID?: string) => {
  const idx = resolveTopicTone(topicID);

  return idx >= 0 ? String(idx) : undefined;
};

export const kindTileClassFor = (kind: WorkspaceFileKind) => KIND_META[kind].cls;

function formatSourceLabel(source?: string | null) {
  const key = (source || '').trim().toLowerCase();

  return key ? SOURCE_LABELS.get(key) || key : '';
}

function parsePath(rawPath: string) {
  let direction: WorkspaceDirection = 'root';
  let rel = rawPath;

  if (rawPath.startsWith('out/')) {
    direction = 'out';
    rel = rawPath.slice(4);
  } else if (rawPath.startsWith('in/')) {
    direction = 'in';
    rel = rawPath.slice(3);
  }

  const slash = rel.lastIndexOf('/');
  const filename = slash >= 0 ? rel.slice(slash + 1) : rel;
  const dot = filename.lastIndexOf('.');

  return {
    direction,
    filename,
    folder: slash >= 0 ? rel.slice(0, slash + 1) : '',
    ext: dot > 0 ? filename.slice(dot).toLowerCase() : '',
  };
}

function resolveKind(
  ext: string,
  mime: string,
  isSpill: boolean,
  isImage: boolean,
  isPDF: boolean
) {
  let kind: WorkspaceFileKind = 'file';

  if (isSpill) {
    kind = 'spill';
  } else if (isPDF) {
    kind = 'pdf';
  } else if (isImage) {
    kind = 'image';
  } else if (SHEET_EXTS.has(ext) || mime.includes('spreadsheet') || mime.includes('csv')) {
    kind = 'sheet';
  } else if (
    DOC_EXTS.has(ext) ||
    mime.includes('wordprocessing') ||
    mime.includes('presentation')
  ) {
    kind = 'doc';
  } else if (CODE_EXTS.has(ext) || mime.includes('json')) {
    kind = 'code';
  } else if (
    mime.startsWith('audio/') ||
    mime.startsWith('video/') ||
    AUDIO_EXTS.has(ext) ||
    VIDEO_EXTS.has(ext)
  ) {
    kind = 'media';
  } else if (ARCHIVE_EXTS.has(ext) || mime.includes('zip')) {
    kind = 'archive';
  }

  return kind;
}

function resolveKindLabel(ext: string, mime: string, isSpill: boolean, isImage: boolean) {
  if (isSpill) {
    return 'Tool Spill';
  }

  const special = SPECIAL_EXT_LABELS.get(ext);

  if (special) {
    return special;
  }

  if (UPPER_EXTS.has(ext)) {
    return ext.slice(1).toUpperCase();
  }

  if (AUDIO_EXTS.has(ext) || mime.startsWith('audio/')) {
    return 'Audio';
  }

  if (VIDEO_EXTS.has(ext) || mime.startsWith('video/')) {
    return 'Video';
  }

  if (isImage) {
    return 'Image';
  }

  return mime.startsWith('text/') ? 'Text' : 'File';
}

function isTextPreviewable(item: WorkspaceFileItem, ext: string, mime: string) {
  if (item.is_dir || (item.size_bytes ?? 0) > 256 * 1024) {
    return false;
  }

  return (
    mime.startsWith('text/') ||
    mime.startsWith('application/json') ||
    mime.includes('xml') ||
    mime.includes('javascript') ||
    TEXT_EXTS.has(ext)
  );
}

export function classifyWorkspaceFile(item: WorkspaceFileItem) {
  const { direction, filename, folder, ext } = parsePath(item.path || '');
  const mime = (item.mime_type || '').toLowerCase();

  const isSpill =
    (item.source || '').toLowerCase() === 'tool_output' ||
    (direction === 'in' && /^out-[0-9a-f]{8,}\.txt$/i.test(filename));

  const isImage = mime.startsWith('image/') && !mime.includes('svg');
  const isPDF = ext === '.pdf' || mime === 'application/pdf';
  const kind = resolveKind(ext, mime, isSpill, isImage, isPDF);

  return {
    direction,
    filename,
    folder,
    kind,
    tileText: KIND_META[kind].tile,
    kindLabel: resolveKindLabel(ext, mime, isSpill, isImage),
    sourceLabel: formatSourceLabel(item.source),
    isSpill,
    isImage,
    isPDF,
    isTextPreviewable: isTextPreviewable(item, ext, mime),
  } satisfies ClassifiedWorkspaceFile;
}

export function classifyWorkspaceListing(listing: WorkspaceListing) {
  const wrap = (list?: WorkspaceFileItem[]) =>
    (Array.isArray(list) ? list : []).map((it) => ({ ...it, cls: classifyWorkspaceFile(it) }));

  const outItems = wrap(listing.out);
  const inItems = wrap(listing.in);
  const rootItems = wrap(listing.root);
  const allCombined: ClassifiedWorkspaceItem[] = [...outItems, ...inItems, ...rootItems];

  let spillCount = 0;
  let nonSpillInCount = 0;

  for (const item of allCombined) {
    if (item.cls.isSpill) {
      spillCount += 1;
    } else if (item.cls.direction === 'in') {
      nonSpillInCount += 1;
    }
  }

  return {
    outCount: outItems.length,
    inCount: inItems.length,
    spillCount,
    nonSpillInCount,
    retentionDays: listing.retention_days ?? 7,
    totalBytes: listing.total_bytes ?? 0,
    allCombined,
  } satisfies ClassifiedWorkspaceListing;
}

function buildTopicMetaMap(channelTopics: readonly TopicRecord[]) {
  const map = new Map<string, TopicRecord>();

  for (const t of channelTopics) {
    if (t.id) {
      map.set(t.id, t);
    }
  }

  return map;
}

function updateTopicSummary(
  byID: Map<string, WorkspaceTopicSummary>,
  item: ClassifiedWorkspaceItem,
  known?: TopicRecord
) {
  const topicID = item.topic_id || '';

  const entry: WorkspaceTopicSummary = byID.get(topicID) || {
    id: topicID,
    slug: item.topic_slug || known?.slug || '',
    title: item.topic_title || known?.title || '',
    status: item.topic_status || known?.status || '',
    attention_state: known?.attention_state || '',
    count: 0,
    outCount: 0,
    inCount: 0,
    totalBytes: 0,
    latestAt: '',
  };

  entry.count += 1;
  entry.totalBytes += item.size_bytes ?? 0;

  if (item.cls.direction === 'out') {
    entry.outCount += 1;
  } else if (item.cls.direction === 'in') {
    entry.inCount += 1;
  }

  if (item.modified_at && (!entry.latestAt || item.modified_at > entry.latestAt)) {
    entry.latestAt = item.modified_at;
  }

  byID.set(topicID, entry);
}

export function collectWorkspaceTopics(
  items: readonly ClassifiedWorkspaceItem[],
  channelTopics: readonly TopicRecord[] = []
) {
  const topicMetaMap = buildTopicMetaMap(channelTopics);
  const byID = new Map<string, WorkspaceTopicSummary>();
  let unassignedCount = 0;

  for (const item of items) {
    if (!item.topic_id) {
      unassignedCount += 1;
      continue;
    }

    updateTopicSummary(byID, item, topicMetaMap.get(item.topic_id));
  }

  const topics = Array.from(byID.values()).sort((a, b) =>
    a.latestAt !== b.latestAt
      ? b.latestAt.localeCompare(a.latestAt)
      : (a.title || a.slug || a.id).localeCompare(b.title || b.slug || b.id)
  );

  return { topics, unassignedCount };
}

export function filterWorkspaceItems(
  items: readonly ClassifiedWorkspaceItem[],
  opts: { topicFilter?: string; query?: string; includeSpills?: boolean } = {}
) {
  const { topicFilter = '', query = '', includeSpills = false } = opts;
  const q = query.trim().toLowerCase();

  return items.filter((item) => {
    if (!includeSpills && item.cls.isSpill) {
      return false;
    }

    const topicMiss =
      topicFilter === '__unassigned__'
        ? Boolean(item.topic_id)
        : Boolean(topicFilter) && item.topic_id !== topicFilter;

    if (topicMiss) {
      return false;
    }

    if (!q) {
      return true;
    }

    return [
      item.path,
      item.label,
      item.source,
      item.cls.sourceLabel,
      item.topic_slug,
      item.topic_title,
      item.mime_type,
      item.cls.kindLabel,
    ]
      .filter(Boolean)
      .join(' ')
      .toLowerCase()
      .includes(q);
  });
}

function compareTopicGroups(
  a: WorkspaceTopicGroup,
  b: WorkspaceTopicGroup,
  focusedTopicID: string
) {
  if ((a.key === '__unassigned__') !== (b.key === '__unassigned__')) {
    return a.key === '__unassigned__' ? 1 : -1;
  }

  if (focusedTopicID && (a.id === focusedTopicID) !== (b.id === focusedTopicID)) {
    return a.id === focusedTopicID ? -1 : 1;
  }

  return a.latestAt !== b.latestAt
    ? b.latestAt.localeCompare(a.latestAt)
    : a.title.localeCompare(b.title);
}

function getOrCreateTopicGroup(
  groups: Map<string, WorkspaceTopicGroup>,
  item: ClassifiedWorkspaceItem,
  topicMetaMap: Map<string, TopicRecord>
) {
  const key = item.topic_id || '__unassigned__';
  const existing = groups.get(key);

  if (existing) {
    return existing;
  }

  const known = item.topic_id ? topicMetaMap.get(item.topic_id) : undefined;

  const group: WorkspaceTopicGroup = {
    id: item.topic_id || '',
    key,
    slug: item.topic_slug || known?.slug || '',
    title: item.topic_title || known?.title || item.topic_id || 'Unassigned / Channel-wide',
    status: item.topic_status || known?.status || '',
    attention_state: known?.attention_state || '',
    outputs: [],
    inputs: [],
    other: [],
    totalBytes: 0,
    latestAt: '',
  };

  groups.set(key, group);

  return group;
}

function pushToTopicGroup(
  groups: Map<string, WorkspaceTopicGroup>,
  item: ClassifiedWorkspaceItem,
  topicMetaMap: Map<string, TopicRecord>
) {
  const g = getOrCreateTopicGroup(groups, item, topicMetaMap);

  if (item.cls.direction === 'out') {
    g.outputs.push(item);
  } else if (item.cls.direction === 'in') {
    g.inputs.push(item);
  } else {
    g.other.push(item);
  }

  g.totalBytes += item.size_bytes ?? 0;

  if (item.modified_at && (!g.latestAt || item.modified_at > g.latestAt)) {
    g.latestAt = item.modified_at;
  }
}

export function groupWorkspaceByTopic(
  items: readonly ClassifiedWorkspaceItem[],
  opts: { focusedTopicID?: string; channelTopics?: readonly TopicRecord[] } = {}
) {
  const topicMetaMap = buildTopicMetaMap(opts.channelTopics || []);
  const groups = new Map<string, WorkspaceTopicGroup>();

  for (const item of items) {
    pushToTopicGroup(groups, item, topicMetaMap);
  }

  return Array.from(groups.values()).sort((a, b) =>
    compareTopicGroups(a, b, opts.focusedTopicID || '')
  );
}

export async function fetchWorkspaceFilePreview(
  activeChannel: string,
  path: string,
  signal: AbortSignal | null
) {
  const resp = await fetch(workspaceFileUrl(activeChannel, path), {
    credentials: 'same-origin',
    signal: signal ?? undefined,
  });

  if (!resp.ok) {
    await parseApiResponse(resp);
  }

  const text = await resp.text();

  return text.length > 65_536
    ? `${text.slice(0, 65_536)}\n… [preview truncated at 64 KB; download for full file]`
    : text;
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

  await parseApiResponse(resp);
}
