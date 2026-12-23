// @vitest-environment node
import { describe, expect, it } from 'vitest';
import {
  actionHasForm,
  actionToEditorDraft,
  buildActionSavePayload,
  type ComposerActionRecord,
  countActionsBySource,
  createEmptyActionDraft,
  filterComposerActions,
} from './actionLibrary';

function sampleAction(overrides: Partial<ComposerActionRecord> = {}) {
  return {
    id: 'remind_me',
    source: 'builtin',
    enabled: true,
    label: 'Set reminder',
    description: 'Create a scheduled reminder timer',
    trigger: 'User asks to be reminded about something later',
    examples: ['remind me to buy eggs', 'ping me at 5pm'],
    target_kind: 'builtin',
    target_ref: 'reminder_create',
    execution_policy: 'auto',
    transcript_mode: 'silent_toast',
    ...overrides,
  } satisfies ComposerActionRecord;
}

describe('actionLibrary helpers', () => {
  it('counts and filters actions by source and search query', () => {
    const actions: ComposerActionRecord[] = [
      sampleAction(),
      sampleAction({
        id: 'plugin.datadog.mute',
        source: 'plugin',
        plugin_name: 'datadog',
        label: 'Mute monitor',
        trigger: 'Silence an alert monitor',
        examples: ['mute disk alert'],
        target_kind: 'mcp',
        target_ref: 'mcp.datadog.mute_monitor',
      }),
      sampleAction({
        id: 'custom.nav_logs',
        source: 'custom',
        label: 'Open service logs',
        trigger: 'Open telemetry logs for a service',
        examples: ['show api logs'],
        target_kind: 'client',
        target_ref: 'navigate',
      }),
    ];

    expect(countActionsBySource(actions)).toEqual({
      all: 3,
      builtin: 1,
      plugin: 1,
      custom: 1,
    });

    expect(filterComposerActions(actions, 'all', '')).toHaveLength(3);
    expect(filterComposerActions(actions, 'plugin', '')).toHaveLength(1);
    expect(filterComposerActions(actions, 'custom', 'telemetry').map((a) => a.id)).toEqual([
      'custom.nav_logs',
    ]);
    expect(filterComposerActions(actions, 'all', 'eggs').map((a) => a.id)).toEqual(['remind_me']);
    expect(filterComposerActions(actions, 'all', 'datadog').map((a) => a.id)).toEqual([
      'plugin.datadog.mute',
    ]);
  });

  it('detects form capability from ui_dsl or input_schema properties', () => {
    expect(actionHasForm(sampleAction())).toBe(false);
    expect(actionHasForm(sampleAction({ ui_dsl: 'text title "Hi"' }))).toBe(true);
    expect(
      actionHasForm(
        sampleAction({
          input_schema: { type: 'object', properties: { what: { type: 'string' } } },
        })
      )
    ).toBe(true);
    expect(actionHasForm(sampleAction({ input_schema: { type: 'object', properties: {} } }))).toBe(
      false
    );
  });

  it('converts actions to editor drafts for edit vs clone modes', () => {
    const src = sampleAction({
      when: {
        requires_focused_topic: true,
        min_ongoing_topics: 2,
        channels: ['general', 'ops'],
      },
      input_schema: { type: 'object', properties: { message: { type: 'string' } } },
    });

    const editDraft = actionToEditorDraft(src, false);

    expect(editDraft.id).toBe('remind_me');
    expect(editDraft.label).toBe('Set reminder');
    expect(editDraft.examples_text).toBe('remind me to buy eggs\nping me at 5pm');
    expect(editDraft.requires_focused_topic).toBe(true);
    expect(editDraft.min_ongoing_topics).toBe(2);
    expect(editDraft.channels_csv).toBe('general, ops');
    expect(editDraft.input_schema_json).toContain('"message"');

    const cloneDraft = actionToEditorDraft(src, true);

    expect(cloneDraft.id).toBe('custom.remind_me_copy');
    expect(cloneDraft.label).toBe('Set reminder (Copy)');
  });

  it('validates and builds action save payloads', () => {
    const empty = createEmptyActionDraft();

    expect(buildActionSavePayload(empty)).toEqual({
      payload: null,
      error: 'ID, label, trigger, and target ref are required.',
    });

    const badSchema = createEmptyActionDraft();

    badSchema.id = 'custom.ping';
    badSchema.label = 'Ping';
    badSchema.trigger = 'Ping service';
    badSchema.target_ref = 'mcp.srv.ping';
    badSchema.input_schema_json = '{not-json';

    expect(buildActionSavePayload(badSchema)).toEqual({
      payload: null,
      error: 'Input Schema must be a valid JSON object.',
    });

    const badExtract = createEmptyActionDraft();

    badExtract.id = 'custom.ping';
    badExtract.label = 'Ping';
    badExtract.trigger = 'Ping service';
    badExtract.target_ref = 'mcp.srv.ping';
    badExtract.extract_fields_json = '["array"]';

    expect(buildActionSavePayload(badExtract)).toEqual({
      payload: null,
      error: 'Extract Fields must be a valid JSON object.',
    });

    const valid = createEmptyActionDraft();

    valid.id = '  Custom.Log_Metric  ';
    valid.label = 'Log metric';
    valid.description = 'Record a metric point';
    valid.trigger = 'User asks to log a metric';
    valid.examples_text = 'log metric latency 42ms\n\nrecord latency';
    valid.target_kind = 'mcp';
    valid.target_ref = 'mcp.metrics.record';
    valid.execution_policy = 'form';
    valid.transcript_mode = 'compact_log';
    valid.enabled = false;
    valid.requires_online_devices = true;
    valid.channels_csv = 'ops, general';
    valid.input_schema_json = '{"type":"object","properties":{"name":{"type":"string"}}}';
    valid.extract_fields_json = '{"name":{"type":"text","instructions":"Metric name"}}';

    const built = buildActionSavePayload(valid);

    expect(built.error).toBe('');
    expect(built.payload).toEqual({
      id: 'custom.log_metric',
      label: 'Log metric',
      description: 'Record a metric point',
      enabled: false,
      trigger: 'User asks to log a metric',
      examples: ['log metric latency 42ms', 'record latency'],
      when: {
        requires_online_devices: true,
        channels: ['ops', 'general'],
      },
      target_kind: 'mcp',
      target_ref: 'mcp.metrics.record',
      execution_policy: 'form',
      transcript_mode: 'compact_log',
      ui_dsl: '',
      input_schema: {
        type: 'object',
        properties: { name: { type: 'string' } },
      },
      extract_fields: {
        name: { type: 'text', instructions: 'Metric name' },
      },
    });
  });
});
