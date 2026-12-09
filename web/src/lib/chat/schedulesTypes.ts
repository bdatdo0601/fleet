export const DAY_NAMES_PLURAL: readonly string[] = [
  'Sundays',
  'Mondays',
  'Tuesdays',
  'Wednesdays',
  'Thursdays',
  'Fridays',
  'Saturdays',
];

export const DAY_NAMES_SHORT: readonly string[] = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];

export type ScheduleKind = 'timer' | 'notify_job' | 'event_rule' | 'watch' | 'builtin';

export interface ScheduleFilterChip {
  readonly id: 'all' | ScheduleKind;
  readonly label: string;
}

export const SCHEDULE_FILTER_CHIPS: readonly ScheduleFilterChip[] = [
  { id: 'all', label: 'All' },
  { id: 'timer', label: 'Timers' },
  { id: 'notify_job', label: 'Notify' },
  { id: 'event_rule', label: 'Rules' },
  { id: 'watch', label: 'Watches' },
  { id: 'builtin', label: 'Built-in' },
];

export interface NextRunFormat {
  primary: string;
  countdown: string;
  overdue: boolean;
  exact: string;
}

export type CronPresetFrequency = 'daily' | 'weekdays' | 'weekly' | 'custom';

export interface CronPresetOptions {
  frequency?: string;
  timeHHMM?: string;
  weekdays?: readonly (number | string)[];
  customCron?: string;
}

export interface CronPresetState {
  frequency: CronPresetFrequency;
  timeHHMM: string;
  weekdays: number[];
  customCron: string;
}

export interface RawTimerRecord {
  id: string;
  name?: string;
  prompt?: string;
  channel_id?: string;
  topic_id?: string;
  topic_slug?: string;
  topic_title?: string;
  schedule_kind?: string;
  enabled?: boolean;
  next_run_at?: string;
  last_run_at?: string;
  updated_at?: string;
  created_at?: string;
  run_count?: number;
  max_runs?: number;
  expires_at?: string;
  model?: string;
  cron_expr?: string;
  interval_seconds?: number;
  fire_at?: string;
}

export interface RawNotifyJobRecord {
  id: string;
  title?: string;
  description?: string;
  mode?: string;
  status?: string;
  channel_id?: string;
  topic_id?: string;
  next_check_at?: string;
  last_checked_at?: string;
  last_matched_at?: string;
  updated_at?: string;
  created_at?: string;
  trigger_count?: number;
  expires_at?: string;
  interval_seconds?: number;
  priority?: string;
  always_notify?: boolean;
  indefinite?: boolean;
  match_query?: string;
  evaluator?: string;
  routing_action?: string;
  debounce_seconds?: number;
  auto_complete?: boolean;
}

export interface RawWatchRecord {
  id: string;
  events?: readonly string[];
  target_name?: string;
  target_session?: string;
  target_device?: string;
  once?: boolean;
  channel_id?: string;
  topic_id?: string;
  updated_at?: string;
  created_at?: string;
}

export interface RawBuiltinScheduleRecord {
  id: string;
  kind?: string;
  name?: string;
  description?: string;
  channel_id?: string;
  enabled?: boolean;
  next_run_at?: string;
  last_run_at?: string;
  interval_seconds?: number;
  timezone?: string;
  settings_tab?: string;
  schedule_label?: string;
}

export interface SchedulesPayload {
  server_timezone?: string;
  server_tz_abbr?: string;
  server_tz_offset?: string;
  timers?: readonly (RawTimerRecord | null | undefined)[];
  notify_jobs?: readonly (RawNotifyJobRecord | null | undefined)[];
  event_rules?: readonly (RawNotifyJobRecord | null | undefined)[];
  watches?: readonly (RawWatchRecord | null | undefined)[];
  builtin?: readonly (RawBuiltinScheduleRecord | null | undefined)[];
  counts?: { total_active?: number };
}

export interface NormalizedScheduleItem {
  kind: ScheduleKind;
  subkind: string;
  id: string;
  title: string;
  description: string;
  channel_id: string;
  topic_id: string;
  topic_slug: string;
  topic_title: string;
  enabled: boolean;
  status?: string;
  next_run_at: string;
  last_run_at: string;
  updated_at: string;
  run_count: number;
  max_runs: number;
  expires_at: string;
  model: string;
  cron_expr: string;
  interval_seconds: number;
  fire_at?: string;
  priority?: string;
  always_notify?: boolean;
  indefinite?: boolean;
  match_query?: string;
  evaluator?: string;
  debounce_seconds?: number;
  auto_complete?: boolean;
  timezone?: string;
  settings_tab?: string;
  cadence: string;
  raw: RawTimerRecord | RawNotifyJobRecord | RawWatchRecord | RawBuiltinScheduleRecord;
}

export interface NormalizedSchedulesResult {
  active: NormalizedScheduleItem[];
  inactive: NormalizedScheduleItem[];
}

export interface FilterScheduleItemsOptions {
  kindFilter?: string;
  query?: string;
}
