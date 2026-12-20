import type { TopicRecord } from './topicsTone';

export interface MultiSlashMergeResult {
  sourceSlugs: string[];
  targetSlug: string;
}

export interface SlashMoveResult {
  targetChannel: string;
}

export interface SlashTopicStatusResult {
  status: 'done' | 'archived' | 'ongoing';
  targetSlug: string;
}

/**
 * Resolve a topic by `$slug` across the active channel first, then across all channels.
 */
export function resolveTopicBySlugCrossChannel(
  allTopics: readonly TopicRecord[],
  channelTopics: readonly TopicRecord[],
  slug: string
) {
  const clean = slug.replace(/^\$/, '').trim().toLowerCase();

  if (!clean) {
    return null;
  }

  const searchList = (list: readonly TopicRecord[]) => {
    const exact = list.find((t) => (t.slug || '').toLowerCase() === clean);

    if (exact) {
      return exact;
    }

    if (clean.length >= 3) {
      const prefixed = list.filter((t) => (t.slug || '').toLowerCase().startsWith(clean));

      if (prefixed.length === 1) {
        return prefixed[0];
      }
    }

    return null;
  };

  return searchList(channelTopics) || searchList(allTopics);
}

/**
 * Parse `/merge $src [$src2 ...] $dst` or `/merge $dst`.
 */
export function parseSlashMergeMulti(text: string | null | undefined) {
  const parts = (text || '').trim().split(/\s+/).filter(Boolean);

  if (parts.length < 2 || parts[0].toLowerCase() !== '/merge') {
    return null;
  }

  const cleanTok = (tok: string) => tok.replace(/^\$/, '').trim().toLowerCase();

  if (parts.length === 2) {
    const targetSlug = cleanTok(parts[1]);

    return targetSlug ? ({ sourceSlugs: [], targetSlug } satisfies MultiSlashMergeResult) : null;
  }

  const targetSlug = cleanTok(parts[parts.length - 1]);

  const sourceSlugs: string[] = [];

  for (const tok of parts.slice(1, -1)) {
    const cleaned = cleanTok(tok);

    if (cleaned && cleaned !== targetSlug) {
      sourceSlugs.push(cleaned);
    }
  }

  if (!targetSlug || sourceSlugs.length === 0) {
    return null;
  }

  return { sourceSlugs, targetSlug } satisfies MultiSlashMergeResult;
}

/**
 * Parse `/move #channel` or `/move channel`.
 */
export function parseSlashMove(text: string | null | undefined) {
  const parts = (text || '').trim().split(/\s+/).filter(Boolean);

  if (parts.length !== 2 || parts[0].toLowerCase() !== '/move') {
    return null;
  }

  const targetChannel = parts[1].replace(/^#/, '').trim().toLowerCase();

  if (!targetChannel || targetChannel === 'events') {
    return null;
  }

  return { targetChannel } satisfies SlashMoveResult;
}

/**
 * Parse `/done [$slug]`, `/archive [$slug]`, or `/reopen [$slug]`.
 */
export function parseSlashTopicStatus(text: string | null | undefined) {
  const parts = (text || '').trim().split(/\s+/).filter(Boolean);

  if (parts.length < 1 || parts.length > 2) {
    return null;
  }

  const cmd = parts[0].toLowerCase();

  if (cmd !== '/done' && cmd !== '/archive' && cmd !== '/reopen') {
    return null;
  }

  const targetSlug = parts[1] ? parts[1].replace(/^\$/, '').trim().toLowerCase() : '';

  const status = cmd === '/done' ? 'done' : cmd === '/archive' ? 'archived' : 'ongoing';

  return {
    status,
    targetSlug,
  } satisfies SlashTopicStatusResult;
}

/**
 * Return true when input is `/tidy`.
 */
export function isSlashTidy(text: string | null | undefined) {
  return (text || '').trim().toLowerCase() === '/tidy';
}

export function isSlashCompact(text: string | null | undefined) {
  return (text || '').trim().toLowerCase() === '/compact';
}

export interface TopicSlashContext {
  allTopics: readonly TopicRecord[];
  channelTopics: readonly TopicRecord[];
  activeTopic: TopicRecord | null;
  clearInput: () => void;
  onMerge: (sourceIDs: string[], targetID: string) => Promise<void>;
  onMoveChannel?: (topic: TopicRecord, targetChannel: string) => Promise<void>;
  onPatchStatus?: (topic: TopicRecord, status: string) => Promise<void>;
  onTidy?: () => Promise<void>;
  onCompact?: (topic: TopicRecord) => Promise<void>;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
}

function resolveMergeSourceTopics(ctx: TopicSlashContext, mergeCmd: MultiSlashMergeResult) {
  if (mergeCmd.sourceSlugs.length === 0) {
    return ctx.activeTopic ? [ctx.activeTopic] : [];
  }

  const resolved: TopicRecord[] = [];

  for (const slug of mergeCmd.sourceSlugs) {
    const found = resolveTopicBySlugCrossChannel(ctx.allTopics, ctx.channelTopics, slug);

    if (found) {
      resolved.push(found);
    }
  }

  return resolved;
}

async function runSlashMerge(ctx: TopicSlashContext, mergeCmd: MultiSlashMergeResult) {
  const srcTopics = resolveMergeSourceTopics(ctx, mergeCmd);

  const dstTop = resolveTopicBySlugCrossChannel(
    ctx.allTopics,
    ctx.channelTopics,
    mergeCmd.targetSlug
  );

  if (srcTopics.length === 0 || !dstTop) {
    ctx.onToast(
      'Usage: /merge $source [$source2 ...] $target (or focus/reply to source and use /merge $target)',
      'warn'
    );

    return true;
  }

  const srcIDs = srcTopics.map((t) => t.id).filter((id) => id !== dstTop.id);

  if (srcIDs.length === 0) {
    ctx.onToast('Source and target topics must differ', 'warn');

    return true;
  }

  ctx.clearInput();
  await ctx.onMerge(srcIDs, dstTop.id);

  return true;
}

async function runSlashMove(ctx: TopicSlashContext, moveCmd: SlashMoveResult) {
  if (!ctx.onMoveChannel) {
    return false;
  }

  if (!ctx.activeTopic) {
    ctx.onToast('Focus a topic or reply to a topic message before using /move #channel', 'warn');

    return true;
  }

  ctx.clearInput();
  await ctx.onMoveChannel(ctx.activeTopic, moveCmd.targetChannel);

  return true;
}

async function runSlashStatus(ctx: TopicSlashContext, statusCmd: SlashTopicStatusResult) {
  if (!ctx.onPatchStatus) {
    return false;
  }

  const target = statusCmd.targetSlug
    ? resolveTopicBySlugCrossChannel(ctx.allTopics, ctx.channelTopics, statusCmd.targetSlug)
    : ctx.activeTopic;

  if (!target) {
    ctx.onToast('Specify /$slug or focus a topic first', 'warn');

    return true;
  }

  ctx.clearInput();
  await ctx.onPatchStatus(target, statusCmd.status);

  return true;
}

/**
 * Execute `/merge`, `/move`, `/done`, `/archive`, `/reopen`, or `/tidy` slash commands; returns true when handled.
 */
export async function executeTopicSlashCommand(text: string, ctx: TopicSlashContext) {
  const mergeCmd = parseSlashMergeMulti(text);

  if (mergeCmd) {
    return runSlashMerge(ctx, mergeCmd);
  }

  const moveCmd = parseSlashMove(text);

  if (moveCmd) {
    return runSlashMove(ctx, moveCmd);
  }

  const statusCmd = parseSlashTopicStatus(text);

  if (statusCmd) {
    return runSlashStatus(ctx, statusCmd);
  }

  if (isSlashCompact(text)) {
    if (!ctx.activeTopic) {
      ctx.onToast('Focus a topic before using /compact', 'warn');

      return true;
    }

    if (ctx.onCompact) {
      ctx.clearInput();
      await ctx.onCompact(ctx.activeTopic);

      return true;
    }
  }

  if (isSlashTidy(text) && ctx.onTidy) {
    ctx.clearInput();
    await ctx.onTidy();

    return true;
  }

  return false;
}
