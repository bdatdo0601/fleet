// @vitest-environment node
import { describe, expect, it } from 'vitest';
import {
  executeTopicSlashCommand,
  isSlashTidy,
  parseSlashMergeMulti,
  parseSlashMove,
  parseSlashTopicStatus,
  resolveTopicBySlugCrossChannel,
} from './topicSlash';
import { canMergeTopics, type TopicRecord } from './topics';

const genTopic: TopicRecord = {
  id: 'top-gen',
  channel_id: 'general',
  slug: 'dns-fix',
  title: 'DNS Fix',
  status: 'ongoing',
  attention_state: 'open',
};

const workTopicA: TopicRecord = {
  id: 'top-work-a',
  channel_id: 'work',
  slug: 'api-alert',
  title: 'API Alert',
  status: 'ongoing',
  attention_state: 'needs_user',
};

const workTopicB: TopicRecord = {
  id: 'top-work-b',
  channel_id: 'work',
  slug: 'db-alert',
  title: 'DB Alert',
  status: 'ongoing',
  attention_state: 'open',
};

describe('topicSlash and cross-channel topic helpers', () => {
  it('allows cross-channel merges unless both topics are actively running', () => {
    expect(canMergeTopics(genTopic, workTopicA)).toBe(true);
    expect(canMergeTopics(genTopic, genTopic)).toBe(false);
    expect(
      canMergeTopics(
        { ...genTopic, attention_state: 'running' },
        { ...workTopicA, attention_state: 'running' }
      )
    ).toBe(false);
  });

  it('parses multi-slug /merge, /move, /done, /archive, and /tidy commands', () => {
    expect(parseSlashMergeMulti('/merge $api-alert $db-alert $dns-fix')).toEqual({
      sourceSlugs: ['api-alert', 'db-alert'],
      targetSlug: 'dns-fix',
    });
    expect(parseSlashMergeMulti('/merge $dns-fix')).toEqual({
      sourceSlugs: [],
      targetSlug: 'dns-fix',
    });
    expect(parseSlashMove('/move #work')).toEqual({ targetChannel: 'work' });
    expect(parseSlashMove('/move #events')).toBeNull();
    expect(parseSlashTopicStatus('/done $api-alert')).toEqual({
      status: 'done',
      targetSlug: 'api-alert',
    });
    expect(parseSlashTopicStatus('/archive')).toEqual({ status: 'archived', targetSlug: '' });
    expect(parseSlashTopicStatus('/reopen $api-alert')).toEqual({
      status: 'ongoing',
      targetSlug: 'api-alert',
    });
    expect(isSlashTidy('/tidy')).toBe(true);
  });

  it('resolves slugs across channels and executes slash actions', async () => {
    const allTopics = [genTopic, workTopicA, workTopicB];

    expect(resolveTopicBySlugCrossChannel(allTopics, [genTopic], 'api-alert')?.id).toBe(
      'top-work-a'
    );

    const mergeCalls: Array<{ srcs: string[]; dst: string }> = [];
    const moveCalls: Array<{ topicId: string; ch: string }> = [];
    const statusCalls: Array<{ topicId: string; status: string }> = [];
    let tidyCalls = 0;
    let cleared = 0;
    const toasts: string[] = [];

    const ctx = {
      allTopics,
      channelTopics: [genTopic],
      activeTopic: genTopic,
      clearInput: () => {
        cleared += 1;
      },
      onMerge: (srcs: string[], dst: string) => {
        mergeCalls.push({ srcs, dst });

        return Promise.resolve();
      },
      onMoveChannel: (topic: TopicRecord, ch: string) => {
        moveCalls.push({ topicId: topic.id, ch });

        return Promise.resolve();
      },
      onPatchStatus: (topic: TopicRecord, status: string) => {
        statusCalls.push({ topicId: topic.id, status });

        return Promise.resolve();
      },
      onTidy: () => {
        tidyCalls += 1;

        return Promise.resolve();
      },
      onToast: (msg: string) => {
        toasts.push(msg);
      },
    };

    const handledMerge = await executeTopicSlashCommand(
      '/merge $api-alert $db-alert $dns-fix',
      ctx
    );

    expect(handledMerge).toBe(true);
    expect(mergeCalls).toEqual([{ srcs: ['top-work-a', 'top-work-b'], dst: 'top-gen' }]);

    expect(await executeTopicSlashCommand('/move #work', ctx)).toBe(true);
    expect(moveCalls).toEqual([{ topicId: 'top-gen', ch: 'work' }]);

    expect(await executeTopicSlashCommand('/done $api-alert', ctx)).toBe(true);
    expect(await executeTopicSlashCommand('/reopen $api-alert', ctx)).toBe(true);
    expect(statusCalls).toEqual([
      { topicId: 'top-work-a', status: 'done' },
      { topicId: 'top-work-a', status: 'ongoing' },
    ]);

    expect(await executeTopicSlashCommand('/tidy', ctx)).toBe(true);
    expect(tidyCalls).toBe(1);
    expect(cleared).toBe(5);
    expect(toasts).toEqual([]);
  });
});
