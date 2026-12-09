import { isNumber, isString } from '../decode';

export interface SlashCommandDef {
  readonly command: string;
  readonly description: string;
}

export const SLASH_COMMANDS: readonly SlashCommandDef[] = [
  { command: '/new', description: 'Start a fresh topic for this message' },
  { command: '/merge', description: 'Merge topics (/merge $target or /merge $src $dst)' },
  {
    command: '/grant',
    description: 'Grant Full authorization (/grant [15m|30m|2h|topic|session] [purpose])',
  },
  { command: '/revoke', description: 'Revoke active Full authorization grant' },
  { command: '/haiku', description: 'Route this message with Claude Haiku' },
  { command: '/sol', description: 'Route this message with GPT-6.2 Sol' },
  { command: '/sonnet', description: 'Route this message with Claude Sonnet' },
  { command: '/opus', description: 'Route this message with Claude Opus' },
];

export type GrantMode = 'ttl_15m' | 'ttl_30m' | 'ttl_2h' | 'topic' | 'session';

export interface ParsedSlashGrant {
  mode: GrantMode;
  purpose: string;
}

export interface SlashTrigger {
  start: number;
  end: number;
  query: string;
}

export interface ComposerKeyEventLike {
  key?: string;
  shiftKey?: boolean;
  altKey?: boolean;
  ctrlKey?: boolean;
  metaKey?: boolean;
  isComposing?: boolean;
  keyCode?: number;
}

export interface ComposerKeyOptions {
  autocompleteOpen?: boolean;
}

export type ComposerKeyAction =
  | 'ignore'
  | 'send'
  | 'newline'
  | 'ac_next'
  | 'ac_prev'
  | 'ac_close'
  | 'ac_apply';

export interface ComposerHeightNode {
  value: string;
  style: { height?: string };
  offsetHeight?: number;
  clientHeight?: number;
  scrollHeight?: number;
}

export interface ComposerHeightResult {
  height: string;
  overflowY: 'hidden' | 'auto';
}

export type SandboxMode = 'auto' | 'force' | 'off';

export const COMPOSER_TOOLTIP =
  'Shift+Enter to send · Enter for newline · Tip: $topic, /new, /haiku, /sol';

const MODE_ALIASES = new Map<string, GrantMode>([
  ['15m', 'ttl_15m'],
  ['ttl_15m', 'ttl_15m'],
  ['30m', 'ttl_30m'],
  ['ttl_30m', 'ttl_30m'],
  ['2h', 'ttl_2h'],
  ['ttl_2h', 'ttl_2h'],
  ['topic', 'topic'],
  ['session', 'session'],
]);

/**
 * Parse a `/grant [15m|30m|2h|topic|session] [purpose]` slash command.
 */
export function parseSlashGrant(text: string | null | undefined) {
  const trimmed = (text ?? '').trim();
  const m = trimmed.match(/^\/grant(?:\s+(.*))?$/i);

  if (!m) {
    return null;
  }

  const rest = (m[1] || '').trim();

  if (!rest) {
    return { mode: 'ttl_30m', purpose: '' } satisfies ParsedSlashGrant;
  }

  const sp = rest.match(/^(\S+)(?:\s+(.*))?$/);
  const first = (sp ? sp[1] : rest).toLowerCase();
  const tail = sp?.[2] ? sp[2].trim() : '';
  const aliasMode = MODE_ALIASES.get(first);

  if (aliasMode) {
    return { mode: aliasMode, purpose: tail } satisfies ParsedSlashGrant;
  }

  return { mode: 'ttl_30m', purpose: rest } satisfies ParsedSlashGrant;
}

/**
 * Return true when text is a `/revoke` slash command.
 */
export function isSlashRevoke(text: string | null | undefined) {
  return /^\/revoke(?:\s+.*)?$/i.test((text ?? '').trim());
}

/**
 * Detect a leading slash-command autocomplete trigger at the caret position.
 */
export function findSlashTrigger(
  text: string | null | undefined,
  caretPos: number | null | undefined
) {
  if (!(isString(text) && isNumber(caretPos))) {
    return null;
  }

  const before = text.slice(0, caretPos);
  const m = before.match(/^(\s*)(\/[a-zA-Z0-9_-]*)$/);

  if (!m) {
    return null;
  }

  return {
    start: m[1].length,
    end: caretPos,
    query: m[2].slice(1).toLowerCase(),
  } satisfies SlashTrigger;
}

/**
 * Filter slash commands by command prefix or description substring.
 */
export function filterSlashCommands(query: string = '') {
  const q = query.trim().toLowerCase();

  if (!q) {
    return SLASH_COMMANDS.slice();
  }

  return SLASH_COMMANDS.filter(
    (item) => item.command.slice(1).startsWith(q) || item.description.toLowerCase().includes(q)
  );
}

function isUnmodifiedEnter(ev: ComposerKeyEventLike) {
  return ev.key === 'Enter' && !ev.shiftKey && !ev.altKey && !ev.ctrlKey && !ev.metaKey;
}

function classifyAutocompleteKey(ev: ComposerKeyEventLike) {
  if (ev.key === 'ArrowDown') {
    return 'ac_next' satisfies ComposerKeyAction;
  }

  if (ev.key === 'ArrowUp') {
    return 'ac_prev' satisfies ComposerKeyAction;
  }

  if (ev.key === 'Escape') {
    return 'ac_close' satisfies ComposerKeyAction;
  }

  if (ev.key === 'Tab' || isUnmodifiedEnter(ev)) {
    return 'ac_apply' satisfies ComposerKeyAction;
  }

  return null;
}

/**
 * Classify a keydown event on the chat composer textarea into an action.
 */
export function classifyChatComposerKey(
  ev: ComposerKeyEventLike | null | undefined,
  opts: ComposerKeyOptions = {}
) {
  if (!ev || ev.isComposing || ev.keyCode === 229) {
    return 'ignore' satisfies ComposerKeyAction;
  }

  if (ev.key === 'Enter' && ev.shiftKey && !ev.altKey) {
    return 'send' satisfies ComposerKeyAction;
  }

  if (opts.autocompleteOpen) {
    const acAction = classifyAutocompleteKey(ev);

    if (acAction !== null) {
      return acAction;
    }
  }

  if (ev.key === 'Enter' && (ev.ctrlKey || ev.metaKey) && !ev.altKey) {
    return 'send' satisfies ComposerKeyAction;
  }

  if (ev.key === 'Enter' && !ev.shiftKey && !ev.altKey) {
    return 'newline' satisfies ComposerKeyAction;
  }

  return 'ignore' satisfies ComposerKeyAction;
}

/**
 * Compute target height and overflowY for the chat composer textarea.
 */
export function computeComposerHeight(
  elNode: ComposerHeightNode | null | undefined,
  maxHeight: number = 128
) {
  if (!elNode || elNode.value === '') {
    return { height: '', overflowY: 'hidden' } satisfies ComposerHeightResult;
  }

  elNode.style.height = 'auto';
  const borderY = Math.max(0, (elNode.offsetHeight || 0) - (elNode.clientHeight || 0));
  const contentHeight = (elNode.scrollHeight || 0) + borderY;
  const next = Math.min(contentHeight, maxHeight);

  return {
    height: next > 0 ? `${next}px` : '',
    overflowY: contentHeight > maxHeight ? 'auto' : 'hidden',
  } satisfies ComposerHeightResult;
}

/**
 * Cycle per-turn sandbox execution mode: auto -> force -> off -> auto.
 */
export function nextSandboxMode(cur: string = 'auto') {
  const norm = (cur || 'auto').toLowerCase();

  if (norm === 'auto' || norm === '') {
    return 'force' satisfies SandboxMode;
  }

  if (norm === 'force') {
    return 'off' satisfies SandboxMode;
  }

  return 'auto' satisfies SandboxMode;
}

/**
 * Format human-readable label for a per-turn sandbox mode.
 */
export function formatSandboxModeLabel(mode: string = 'auto') {
  const norm = (mode || 'auto').toLowerCase();

  if (norm === 'force') {
    return 'Sandbox: Force';
  }

  if (norm === 'off') {
    return 'Sandbox: Off';
  }

  return 'Sandbox: Auto';
}
