import type { TopicRecord } from './topics';

export const TEXT_PREVIEW_EXTS = new Set<string>([
  '.txt',
  '.md',
  '.markdown',
  '.csv',
  '.tsv',
  '.json',
  '.jsonl',
  '.yaml',
  '.yml',
  '.toml',
  '.xml',
  '.html',
  '.htm',
  '.css',
  '.js',
  '.mjs',
  '.ts',
  '.py',
  '.sh',
  '.sql',
  '.log',
  '.ini',
  '.env',
  '.cfg',
]);

export const EXT_LABELS = {
  '.pdf': 'PDF',
  '.png': 'PNG',
  '.jpg': 'JPEG',
  '.jpeg': 'JPEG',
  '.webp': 'WebP',
  '.gif': 'GIF',
  '.svg': 'SVG',
  '.csv': 'CSV',
  '.tsv': 'TSV',
  '.xlsx': 'Excel',
  '.xls': 'Excel',
  '.parquet': 'Parquet',
  '.docx': 'Word',
  '.doc': 'Word',
  '.pptx': 'PowerPoint',
  '.ppt': 'PowerPoint',
  '.md': 'Markdown',
  '.markdown': 'Markdown',
  '.txt': 'Text',
  '.rtf': 'RTF',
  '.html': 'HTML',
  '.htm': 'HTML',
  '.json': 'JSON',
  '.jsonl': 'JSONL',
  '.yaml': 'YAML',
  '.yml': 'YAML',
  '.py': 'Python',
  '.ts': 'TypeScript',
  '.js': 'JavaScript',
  '.mjs': 'JS Module',
  '.sql': 'SQL',
  '.sh': 'Shell',
  '.xml': 'XML',
  '.mp3': 'Audio',
  '.wav': 'Audio',
  '.m4a': 'Audio',
  '.ogg': 'Audio',
  '.opus': 'Audio',
  '.flac': 'Audio',
  '.aac': 'Audio',
  '.mp4': 'Video',
  '.webm': 'Video',
  '.mov': 'Video',
  '.zip': 'ZIP',
  '.tar': 'TAR',
  '.gz': 'GZIP',
} as const;

export const SOURCE_LABELS = {
  upload: 'Uploaded',
  vault: 'Vault',
  tool_output: 'Tool spill',
  mcp: 'MCP',
  sandbox: 'Generated',
  code_exec: 'Code run',
  published: 'Published',
  http: 'HTTP fetch',
} as const;

const EXT_LABEL_MAP = new Map<string, string>(Object.entries(EXT_LABELS));
const SOURCE_LABEL_MAP = new Map<string, string>(Object.entries(SOURCE_LABELS));

const SHEET_EXTS = new Set(['.csv', '.tsv', '.xlsx', '.xls', '.parquet']);

const DOC_EXTS = new Set([
  '.docx',
  '.doc',
  '.pptx',
  '.ppt',
  '.md',
  '.markdown',
  '.txt',
  '.rtf',
  '.html',
  '.htm',
]);

const CODE_EXTS = new Set([
  '.py',
  '.ts',
  '.js',
  '.mjs',
  '.json',
  '.jsonl',
  '.yaml',
  '.yml',
  '.sql',
  '.sh',
  '.xml',
  '.toml',
]);

const MEDIA_EXTS = new Set([
  '.mp3',
  '.wav',
  '.m4a',
  '.ogg',
  '.opus',
  '.flac',
  '.aac',
  '.mp4',
  '.webm',
  '.mov',
]);

const ARCHIVE_EXTS = new Set(['.zip', '.tar', '.gz', '.tgz']);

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
  isSpill: boolean;
  isImage: boolean;
  isPDF: boolean;
  isTextPreviewable: boolean;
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
  outputs: WorkspaceFileItem[];
  inputs: WorkspaceFileItem[];
  other: WorkspaceFileItem[];
  totalBytes: number;
  latestAt: string;
}

export interface CollectWorkspaceTopicsResult {
  topics: WorkspaceTopicSummary[];
  unassignedCount: number;
}

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

/**
 * Format a human-readable source label for a workspace file.
 */
export function formatWorkspaceSourceLabel(source: string | null | undefined) {
  const key = (source || '').trim().toLowerCase();

  if (!key) {
    return '';
  }

  return SOURCE_LABEL_MAP.get(key) || key;
}

function fileExt(name: string | null | undefined) {
  const clean = (name || '').split('/').pop() || '';
  const idx = clean.lastIndexOf('.');

  return idx > 0 ? clean.slice(idx).toLowerCase() : '';
}

/**
 * Return true when a workspace file can be previewed inline as text.
 */
export function isTextPreviewableFile(item: WorkspaceFileItem | null | undefined) {
  if (!item || item.is_dir) {
    return false;
  }

  const size = item.size_bytes ?? 0;

  if (size > 256 * 1024) {
    return false;
  }

  const mime = (item.mime_type || '').toLowerCase();

  if (
    mime.startsWith('text/') ||
    mime.startsWith('application/json') ||
    mime.includes('xml') ||
    mime.includes('javascript')
  ) {
    return true;
  }

  return TEXT_PREVIEW_EXTS.has(fileExt(item.path));
}

function parseWorkspacePath(rawPath: string) {
  let direction: WorkspaceDirection = 'root';
  let rel = rawPath;

  if (rawPath.startsWith('out/')) {
    direction = 'out';
    rel = rawPath.slice(4);
  } else if (rawPath.startsWith('in/')) {
    direction = 'in';
    rel = rawPath.slice(3);
  }

  const slashIdx = rel.lastIndexOf('/');
  const filename = slashIdx >= 0 ? rel.slice(slashIdx + 1) : rel;
  const folder = slashIdx >= 0 ? rel.slice(0, slashIdx + 1) : '';

  return { direction, filename, folder };
}

function resolveWorkspaceKind(
  ext: string,
  mime: string,
  isSpill: boolean,
  isImage: boolean,
  isPDF: boolean
) {
  if (isSpill) {
    return { kind: 'spill', tileText: 'LOG' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  if (isPDF) {
    return { kind: 'pdf', tileText: 'PDF' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  if (isImage) {
    return { kind: 'image', tileText: 'IMG' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  if (SHEET_EXTS.has(ext) || mime.includes('spreadsheet') || mime.includes('csv')) {
    return { kind: 'sheet', tileText: 'DATA' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  if (DOC_EXTS.has(ext) || mime.includes('wordprocessing') || mime.includes('presentation')) {
    return { kind: 'doc', tileText: 'DOC' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  if (CODE_EXTS.has(ext) || mime.includes('json')) {
    return { kind: 'code', tileText: 'CODE' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  if (mime.startsWith('audio/') || mime.startsWith('video/') || MEDIA_EXTS.has(ext)) {
    return { kind: 'media', tileText: 'AV' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  if (ARCHIVE_EXTS.has(ext) || mime.includes('zip')) {
    return { kind: 'archive', tileText: 'ZIP' } satisfies {
      kind: WorkspaceFileKind;
      tileText: string;
    };
  }

  return { kind: 'file', tileText: 'FILE' } satisfies {
    kind: WorkspaceFileKind;
    tileText: string;
  };
}

function resolveWorkspaceKindLabel(ext: string, mime: string, isSpill: boolean, isImage: boolean) {
  if (isSpill) {
    return 'Tool Spill';
  }

  const extLabel = EXT_LABEL_MAP.get(ext);

  if (extLabel) {
    return extLabel;
  }

  if (isImage) {
    return 'Image';
  }

  if (mime.startsWith('audio/')) {
    return 'Audio';
  }

  if (mime.startsWith('video/')) {
    return 'Video';
  }

  if (mime.startsWith('text/')) {
    return 'Text';
  }

  return 'File';
}

/**
 * Classify a workspace file item into direction, kind, badge text, and preview flags.
 */
export function classifyWorkspaceFile(item: WorkspaceFileItem | null | undefined) {
  const { direction, filename, folder } = parseWorkspacePath(item?.path || '');
  const ext = fileExt(filename);
  const mime = (item?.mime_type || '').toLowerCase();
  const source = (item?.source || '').toLowerCase();

  const isSpill =
    source === 'tool_output' || (direction === 'in' && /^out-[0-9a-f]{8,}\.txt$/i.test(filename));

  const isImage = mime.startsWith('image/') && !mime.includes('svg');
  const isPDF = ext === '.pdf' || mime === 'application/pdf';
  const { kind, tileText } = resolveWorkspaceKind(ext, mime, isSpill, isImage, isPDF);
  const kindLabel = resolveWorkspaceKindLabel(ext, mime, isSpill, isImage);

  return {
    direction,
    filename,
    folder,
    kind,
    tileText,
    kindLabel,
    isSpill,
    isImage,
    isPDF,
    isTextPreviewable: isTextPreviewableFile(item),
  } satisfies ClassifiedWorkspaceFile;
}

function buildTopicMetaMap(channelTopics: readonly TopicRecord[]) {
  const map = new Map<string, TopicRecord>();

  for (const t of isArrayOf(channelTopics) ? channelTopics : []) {
    if (t.id) {
      map.set(t.id, t);
    }
  }

  return map;
}

function applyKnownTopicMeta(existing: WorkspaceTopicSummary, known: TopicRecord | undefined) {
  if (!known) {
    return;
  }

  existing.slug = existing.slug || known.slug || '';
  existing.title = existing.title || known.title || '';
  existing.status = existing.status || known.status || '';
  existing.attention_state = known.attention_state || '';
}

function recordWorkspaceTopicItem(
  byID: Map<string, WorkspaceTopicSummary>,
  item: WorkspaceFileItem,
  topicMetaMap: Map<string, TopicRecord>
) {
  const topicID = item.topic_id || '';
  const cls = classifyWorkspaceFile(item);

  const existing: WorkspaceTopicSummary = byID.get(topicID) || {
    id: topicID,
    slug: item.topic_slug || '',
    title: item.topic_title || '',
    status: item.topic_status || '',
    attention_state: '',
    count: 0,
    outCount: 0,
    inCount: 0,
    totalBytes: 0,
    latestAt: '',
  };

  applyKnownTopicMeta(existing, topicMetaMap.get(topicID));
  existing.count++;

  if (cls.direction === 'out') {
    existing.outCount++;
  } else if (cls.direction === 'in') {
    existing.inCount++;
  }

  existing.totalBytes += item.size_bytes ?? 0;

  if (item.modified_at && (!existing.latestAt || item.modified_at > existing.latestAt)) {
    existing.latestAt = item.modified_at;
  }

  byID.set(topicID, existing);
}

/**
 * Summarize workspace files grouped by topic along with unassigned file count.
 */
export function collectWorkspaceTopics(
  listing: WorkspaceListing | null | undefined,
  channelTopics: readonly TopicRecord[] = []
) {
  const topicMetaMap = buildTopicMetaMap(channelTopics);

  const all: WorkspaceFileItem[] = [
    ...(isArrayOf(listing?.out) ? listing.out : []),
    ...(isArrayOf(listing?.in) ? listing.in : []),
    ...(isArrayOf(listing?.root) ? listing.root : []),
  ];

  const byID = new Map<string, WorkspaceTopicSummary>();
  let unassignedCount = 0;

  for (const item of all) {
    if (!item.topic_id) {
      unassignedCount++;
      continue;
    }

    recordWorkspaceTopicItem(byID, item, topicMetaMap);
  }

  const topics = Array.from(byID.values()).sort((a, b) => {
    if (a.latestAt !== b.latestAt) {
      return b.latestAt.localeCompare(a.latestAt);
    }

    return (a.title || a.slug || a.id).localeCompare(b.title || b.slug || b.id);
  });

  return { topics, unassignedCount } satisfies CollectWorkspaceTopicsResult;
}

function matchesTopicFilter(item: WorkspaceFileItem, topicFilter: string) {
  if (topicFilter === '__unassigned__') {
    return !item.topic_id;
  }

  if (topicFilter) {
    return item.topic_id === topicFilter;
  }

  return true;
}

function matchesWorkspaceFilter(
  item: WorkspaceFileItem,
  topicFilter: string,
  q: string,
  includeSpills: boolean
) {
  const cls = classifyWorkspaceFile(item);

  if (!includeSpills && cls.isSpill) {
    return false;
  }

  if (!matchesTopicFilter(item, topicFilter)) {
    return false;
  }

  if (!q) {
    return true;
  }

  const hay = [
    item.path,
    item.label,
    item.source,
    formatWorkspaceSourceLabel(item.source),
    item.topic_slug,
    item.topic_title,
    item.mime_type,
    cls.kindLabel,
  ]
    .filter(Boolean)
    .join(' ')
    .toLowerCase();

  return hay.includes(q);
}

/**
 * Filter workspace items by topic, search query, and spill visibility.
 */
export function filterWorkspaceItems(
  items: readonly WorkspaceFileItem[] | null | undefined,
  {
    topicFilter = '',
    query = '',
    includeSpills = false,
  }: { topicFilter?: string; query?: string; includeSpills?: boolean } = {}
) {
  const list = isArrayOf(items) ? items : [];
  const q = query.trim().toLowerCase();

  return list.filter((item) => matchesWorkspaceFilter(item, topicFilter, q, includeSpills));
}

function createTopicGroup(
  item: WorkspaceFileItem,
  key: string,
  topicMetaMap: Map<string, TopicRecord>
) {
  const known = item.topic_id ? topicMetaMap.get(item.topic_id) : null;

  return {
    id: item.topic_id || '',
    key,
    slug: item.topic_slug || known?.slug || '',
    title:
      item.topic_title ||
      known?.title ||
      (item.topic_id ? item.topic_id : 'Unassigned / Channel-wide'),
    status: item.topic_status || known?.status || '',
    attention_state: known?.attention_state || '',
    outputs: [],
    inputs: [],
    other: [],
    totalBytes: 0,
    latestAt: '',
  } satisfies WorkspaceTopicGroup;
}

function addItemToTopicGroup(
  groups: Map<string, WorkspaceTopicGroup>,
  item: WorkspaceFileItem,
  topicMetaMap: Map<string, TopicRecord>
) {
  const key = item.topic_id || '__unassigned__';
  let g = groups.get(key);

  if (!g) {
    g = createTopicGroup(item, key, topicMetaMap);
    groups.set(key, g);
  }

  const cls = classifyWorkspaceFile(item);

  if (cls.direction === 'out') {
    g.outputs.push(item);
  } else if (cls.direction === 'in') {
    g.inputs.push(item);
  } else {
    g.other.push(item);
  }

  g.totalBytes += item.size_bytes ?? 0;

  if (item.modified_at && (!g.latestAt || item.modified_at > g.latestAt)) {
    g.latestAt = item.modified_at;
  }
}

function compareWorkspaceTopicGroups(
  a: WorkspaceTopicGroup,
  b: WorkspaceTopicGroup,
  focusedTopicID: string
) {
  const aUnassigned = a.key === '__unassigned__';
  const bUnassigned = b.key === '__unassigned__';

  if (aUnassigned !== bUnassigned) {
    return aUnassigned ? 1 : -1;
  }

  if (focusedTopicID) {
    const aFocused = a.id === focusedTopicID;
    const bFocused = b.id === focusedTopicID;

    if (aFocused !== bFocused) {
      return aFocused ? -1 : 1;
    }
  }

  if (a.latestAt !== b.latestAt) {
    return b.latestAt.localeCompare(a.latestAt);
  }

  return a.title.localeCompare(b.title);
}

/**
 * Group workspace files by topic, placing focused topics first and unassigned last.
 */
export function groupWorkspaceByTopic(
  items: readonly WorkspaceFileItem[] | null | undefined,
  {
    focusedTopicID = '',
    channelTopics = [],
  }: { focusedTopicID?: string; channelTopics?: readonly TopicRecord[] } = {}
) {
  const topicMetaMap = buildTopicMetaMap(channelTopics);
  const groups = new Map<string, WorkspaceTopicGroup>();

  for (const item of isArrayOf(items) ? items : []) {
    addItemToTopicGroup(groups, item, topicMetaMap);
  }

  return Array.from(groups.values()).sort((a, b) =>
    compareWorkspaceTopicGroups(a, b, focusedTopicID)
  );
}
