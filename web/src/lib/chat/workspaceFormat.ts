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
