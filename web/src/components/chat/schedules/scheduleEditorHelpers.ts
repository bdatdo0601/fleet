import {
  type CronPresetFrequency,
  parseCronToPreset,
  type RawTimerRecord,
  toDatetimeLocalValue,
} from '../../../lib/chat/schedules';
import type { JsonObject } from '../../../lib/decode';

export type ScheduleKind = 'cron' | 'interval' | 'once';

export type IntervalUnit = 'minutes' | 'hours';

export interface TimerSavePayload {
  name: string;
  prompt: string;
  channel_id: string;
  schedule_kind: ScheduleKind;
  model: string;
  max_runs: number;
  topic_id?: string;
  expires_at?: string;
  cron_expr?: string;
  interval_seconds?: number;
  fire_at?: string;
}

export interface ScheduleInitState {
  isEdit: boolean;
  name: string;
  channelId: string;
  topicId: string;
  kind: ScheduleKind;
  frequency: CronPresetFrequency;
  timeHHMM: string;
  weekdays: number[];
  customCron: string;
  intervalVal: string;
  intervalUnit: IntervalUnit;
  fireAt: string;
  prompt: string;
  model: string;
  maxRuns: string;
  expiresAt: string;
}

export interface SchedulePayloadInput {
  isEdit: boolean;
  cleanName: string;
  cleanPrompt: string;
  channelId: string;
  topicId: string;
  scheduleKind: ScheduleKind;
  currentCron: string;
  intervalVal: string;
  intervalUnit: IntervalUnit;
  fireAt: string;
  model: string;
  maxRuns: string;
  expiresAt: string;
}

function resolveScheduleKind(edit: boolean, rawKind: string | undefined) {
  if (!edit) {
    return 'cron' satisfies ScheduleKind;
  }

  const lower = (rawKind || 'cron').toLowerCase();

  if (lower === 'interval') {
    return 'interval' satisfies ScheduleKind;
  }

  if (lower === 'once') {
    return 'once' satisfies ScheduleKind;
  }

  return 'cron' satisfies ScheduleKind;
}

function resolveInitPreset(edit: boolean, kind: ScheduleKind, cronExpr: string | undefined) {
  if (edit && kind === 'cron') {
    return parseCronToPreset(cronExpr);
  }

  const fallbackFreq: CronPresetFrequency = 'weekly';

  return {
    frequency: fallbackFreq,
    timeHHMM: '16:00',
    weekdays: [5],
    customCron: '0 16 * * 5',
  };
}

function buildIntervalConfig(intervalSeconds: number | undefined) {
  const sec = intervalSeconds || 1800;
  const useHours = sec >= 3600 && sec % 3600 === 0;
  const intervalUnit: IntervalUnit = useHours ? 'hours' : 'minutes';

  const intervalNum = useHours
    ? Math.max(1, Math.round(sec / 3600))
    : Math.max(1, Math.round(sec / 60));

  return { intervalVal: String(intervalNum), intervalUnit };
}

function formatInitTimestamp(rawTimestamp: string | undefined) {
  return rawTimestamp ? toDatetimeLocalValue(rawTimestamp) : '';
}

export function buildInitialScheduleState(
  timer: RawTimerRecord | null,
  defaultChannel: string,
  defaultTopicId: string
) {
  if (!timer?.id) {
    const fallbackFreq: CronPresetFrequency = 'weekly';

    return {
      isEdit: false,
      name: '',
      channelId: defaultChannel || 'general',
      topicId: defaultTopicId || '',
      kind: 'cron',
      frequency: fallbackFreq,
      timeHHMM: '16:00',
      weekdays: [5],
      customCron: '0 16 * * 5',
      intervalVal: '30',
      intervalUnit: 'minutes',
      fireAt: '',
      prompt: '',
      model: '',
      maxRuns: '',
      expiresAt: '',
    } satisfies ScheduleInitState;
  }

  const kind = resolveScheduleKind(true, timer.schedule_kind);
  const preset = resolveInitPreset(true, kind, timer.cron_expr);
  const intervalCfg = buildIntervalConfig(timer.interval_seconds);

  const weekdays =
    Array.isArray(preset.weekdays) && preset.weekdays.length > 0 ? preset.weekdays : [5];

  const maxRunsNum = timer.max_runs || 0;

  return {
    isEdit: true,
    name: timer.name || '',
    channelId: timer.channel_id || 'general',
    topicId: timer.topic_id || '',
    kind,
    frequency: preset.frequency,
    timeHHMM: preset.timeHHMM || '09:00',
    weekdays,
    customCron: preset.customCron || '0 16 * * 5',
    intervalVal: intervalCfg.intervalVal,
    intervalUnit: intervalCfg.intervalUnit,
    fireAt: formatInitTimestamp(timer.fire_at),
    prompt: timer.prompt || '',
    model: timer.model || '',
    maxRuns: maxRunsNum > 0 ? String(maxRunsNum) : '',
    expiresAt: formatInitTimestamp(timer.expires_at),
  } satisfies ScheduleInitState;
}

function applyScheduleFields(payload: TimerSavePayload, input: SchedulePayloadInput) {
  if (input.scheduleKind === 'cron') {
    const expr = input.currentCron;

    if (expr.split(/\s+/).length !== 5) {
      return 'Enter a valid 5-field cron expression';
    }

    payload.cron_expr = expr;

    return '';
  }

  if (input.scheduleKind === 'interval') {
    const rawN = Number.parseFloat(input.intervalVal || '0');

    if (!Number.isFinite(rawN) || rawN <= 0) {
      return 'Interval must be > 0';
    }

    payload.interval_seconds = Math.max(
      60,
      Math.round(rawN * (input.intervalUnit === 'hours' ? 3600 : 60))
    );

    return '';
  }

  if (!input.fireAt) {
    return 'Run time is required for one-shot timers';
  }

  const fireMs = Date.parse(input.fireAt);

  if (Number.isNaN(fireMs)) {
    return 'Invalid run timestamp';
  }

  payload.fire_at = new Date(fireMs).toISOString();

  return '';
}

export function buildTimerSavePayload(input: SchedulePayloadInput) {
  const payload: TimerSavePayload = {
    name: input.cleanName,
    prompt: input.cleanPrompt,
    channel_id: input.channelId.trim() || 'general',
    schedule_kind: input.scheduleKind,
    model: input.model.trim(),
    max_runs: Number.parseInt(input.maxRuns || '0', 10) || 0,
  };

  if (!input.isEdit && input.topicId.trim()) {
    payload.topic_id = input.topicId.trim();
  }

  if (input.expiresAt) {
    const expMs = Date.parse(input.expiresAt);

    if (!Number.isNaN(expMs)) {
      payload.expires_at = new Date(expMs).toISOString();
    }
  } else if (input.isEdit) {
    payload.expires_at = '';
  }

  const validationError = applyScheduleFields(payload, input);

  if (validationError) {
    return { error: validationError, payload: null };
  }

  const jsonPayload: JsonObject = {
    name: payload.name,
    prompt: payload.prompt,
    channel_id: payload.channel_id,
    schedule_kind: payload.schedule_kind,
    model: payload.model,
    max_runs: payload.max_runs,
  };

  if (payload.topic_id !== undefined) {
    jsonPayload.topic_id = payload.topic_id;
  }

  if (payload.expires_at !== undefined) {
    jsonPayload.expires_at = payload.expires_at;
  }

  if (payload.cron_expr !== undefined) {
    jsonPayload.cron_expr = payload.cron_expr;
  }

  if (payload.interval_seconds !== undefined) {
    jsonPayload.interval_seconds = payload.interval_seconds;
  }

  if (payload.fire_at !== undefined) {
    jsonPayload.fire_at = payload.fire_at;
  }

  return { error: '', payload: jsonPayload };
}
