import type { TopicRecord } from './topics';

interface MultiSlashMergeResult {
  sourceSlugs: string[];
  targetSlug: string;
}

interface SlashMoveResult {
  targetChannel: string;
}

interface SlashTopicStatusResult {
  status: 'done' | 'archived' | 'ongoing';
  targetSlug: string;
}

export function resolveTopicBySlugCrossChannel(
  allTopics: readonly TopicRecord[],
  channelTopics: readonly TopicRecord[],
  slug: string
) {
  const clean = slug.replace(/^\$/, '').trim().toLowerCase();

  if (!clean) {
    return null;
  }

  const findIn = (list: readonly TopicRecord[]) => {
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

  return findIn(channelTopics) || findIn(allTopics);
}

const cleanSlug = (tok: string) => tok.replace(/^\$/, '').trim().toLowerCase();

export function parseSlashMergeMulti(text: string | null | undefined) {
  const parts = (text || '').trim().split(/\s+/).filter(Boolean);

  if (parts.length < 2 || parts[0].toLowerCase() !== '/merge') {
    return null;
  }

  if (parts.length === 2) {
    const targetSlug = cleanSlug(parts[1]);

    return targetSlug ? ({ sourceSlugs: [], targetSlug } satisfies MultiSlashMergeResult) : null;
  }

  const targetSlug = cleanSlug(parts[parts.length - 1]);

  const sourceSlugs = parts.slice(1, -1).flatMap((tok) => {
    const cleaned = cleanSlug(tok);

    return cleaned && cleaned !== targetSlug ? [cleaned] : [];
  });

  return targetSlug && sourceSlugs.length > 0
    ? ({ sourceSlugs, targetSlug } satisfies MultiSlashMergeResult)
    : null;
}

export function parseSlashMove(text: string | null | undefined) {
  const parts = (text || '').trim().split(/\s+/).filter(Boolean);

  if (parts.length !== 2 || parts[0].toLowerCase() !== '/move') {
    return null;
  }

  const targetChannel = parts[1].replace(/^#/, '').trim().toLowerCase();

  return targetChannel && targetChannel !== 'events'
    ? ({ targetChannel } satisfies SlashMoveResult)
    : null;
}

export function parseSlashTopicStatus(text: string | null | undefined) {
  const parts = (text || '').trim().split(/\s+/).filter(Boolean);

  if (parts.length < 1 || parts.length > 2) {
    return null;
  }

  const cmd = parts[0].toLowerCase();

  if (cmd !== '/done' && cmd !== '/archive' && cmd !== '/reopen') {
    return null;
  }

  const status = cmd === '/done' ? 'done' : cmd === '/archive' ? 'archived' : 'ongoing';

  return {
    status,
    targetSlug: parts[1] ? cleanSlug(parts[1]) : '',
  } satisfies SlashTopicStatusResult;
}

export function isSlashTidy(text: string | null | undefined) {
  return (text || '').trim().toLowerCase() === '/tidy';
}

function isSlashCompact(text: string | null | undefined) {
  return (text || '').trim().toLowerCase() === '/compact';
}

interface TopicSlashContext {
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

async function runSlashMerge(ctx: TopicSlashContext, mergeCmd: MultiSlashMergeResult) {
  const srcTopics =
    mergeCmd.sourceSlugs.length === 0
      ? ctx.activeTopic
        ? [ctx.activeTopic]
        : []
      : mergeCmd.sourceSlugs.flatMap((slug) => {
          const found = resolveTopicBySlugCrossChannel(ctx.allTopics, ctx.channelTopics, slug);

          return found ? [found] : [];
        });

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

  const srcIDs = srcTopics.flatMap((t) => (t.id !== dstTop.id ? [t.id] : []));

  if (srcIDs.length === 0) {
    ctx.onToast('Source and target topics must differ', 'warn');

    return true;
  }

  ctx.clearInput();
  await ctx.onMerge(srcIDs, dstTop.id);

  return true;
}

async function runSlashMove(ctx: TopicSlashContext, targetChannel: string) {
  if (!ctx.onMoveChannel) {
    return false;
  }

  if (!ctx.activeTopic) {
    ctx.onToast('Focus a topic or reply to a topic message before using /move #channel', 'warn');

    return true;
  }

  ctx.clearInput();
  await ctx.onMoveChannel(ctx.activeTopic, targetChannel);

  return true;
}

async function runSlashStatus(ctx: TopicSlashContext, targetSlug: string, status: string) {
  if (!ctx.onPatchStatus) {
    return false;
  }

  const target = targetSlug
    ? resolveTopicBySlugCrossChannel(ctx.allTopics, ctx.channelTopics, targetSlug)
    : ctx.activeTopic;

  if (!target) {
    ctx.onToast('Specify /$slug or focus a topic first', 'warn');

    return true;
  }

  ctx.clearInput();
  await ctx.onPatchStatus(target, status);

  return true;
}

async function runSlashCompact(ctx: TopicSlashContext) {
  if (!ctx.activeTopic) {
    ctx.onToast('Focus a topic before using /compact', 'warn');

    return true;
  }

  if (!ctx.onCompact) {
    return false;
  }

  ctx.clearInput();
  await ctx.onCompact(ctx.activeTopic);

  return true;
}

export async function executeTopicSlashCommand(text: string, ctx: TopicSlashContext) {
  const mergeCmd = parseSlashMergeMulti(text);

  if (mergeCmd) {
    return runSlashMerge(ctx, mergeCmd);
  }

  const moveCmd = parseSlashMove(text);

  if (moveCmd) {
    return runSlashMove(ctx, moveCmd.targetChannel);
  }

  const statusCmd = parseSlashTopicStatus(text);

  if (statusCmd) {
    return runSlashStatus(ctx, statusCmd.targetSlug, statusCmd.status);
  }

  if (isSlashCompact(text)) {
    return runSlashCompact(ctx);
  }

  if (isSlashTidy(text) && ctx.onTidy) {
    ctx.clearInput();
    await ctx.onTidy();

    return true;
  }

  return false;
}
