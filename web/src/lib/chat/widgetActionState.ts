import {
  getNumberProp,
  getStringProp,
  isJsonArray,
  isJsonObject,
  isNumber,
  type JsonObject,
  type JsonValue,
} from '../decode';
import type { ChatWidget } from '../types';

export type WidgetActionStatus = 'open' | 'selected' | 'expired' | 'superseded' | 'resolved';

export interface WidgetActionState {
  status: string;
  selected_label?: string;
  selected_index?: number;
  button_id?: string;
  reason?: string;
  resolved_by?: string;
  expires_at?: string;
  resolved_at?: string;
}

export interface WidgetActionSelection {
  message_id: number;
  widget_index: number;
  label?: string;
  button_id?: string;
  choice_index?: number;
}

export interface ResolvedWidgetActionView {
  interactive: boolean;
  status: WidgetActionStatus;
  badgeText: string;
  badgeVariant: 'ok' | 'warn' | 'neutral' | 'info';
  detailText: string;
  selectedLabel: string;
  selectedIndex: number | undefined;
  buttonId: string;
}

const MAX_TIMER_DELAY_MS = 2_147_483_647;

function normalizeActionStatus(raw: string | undefined) {
  const low = (raw || '').trim().toLowerCase();

  switch (low) {
    case 'selected':
    case 'expired':
    case 'superseded':
    case 'resolved':
      return low;
    default:
      return 'open' satisfies WidgetActionStatus;
  }
}

function readOptionalActionString(obj: JsonObject, key: string) {
  const val = getStringProp(obj, key);

  return val || undefined;
}

export function decodeWidgetActionState(raw: JsonValue | undefined) {
  if (!isJsonObject(raw)) {
    return undefined;
  }

  return {
    status: getStringProp(raw, 'status') || 'open',
    selected_label: readOptionalActionString(raw, 'selected_label'),
    selected_index: isNumber(raw.selected_index) ? raw.selected_index : undefined,
    button_id: readOptionalActionString(raw, 'button_id'),
    reason: readOptionalActionString(raw, 'reason'),
    resolved_by: readOptionalActionString(raw, 'resolved_by'),
    expires_at: readOptionalActionString(raw, 'expires_at'),
    resolved_at: readOptionalActionString(raw, 'resolved_at'),
  } satisfies WidgetActionState;
}

export function decodeChatWidgets(raw: JsonValue | undefined) {
  const widgets: ChatWidget[] = [];

  if (!isJsonArray(raw)) {
    return widgets;
  }

  for (const item of raw) {
    if (!isJsonObject(item)) {
      continue;
    }

    widgets.push({
      kind: readOptionalActionString(item, 'kind'),
      title: readOptionalActionString(item, 'title'),
      summary: readOptionalActionString(item, 'summary'),
      html: readOptionalActionString(item, 'html'),
      data: item.data,
      action_state: decodeWidgetActionState(item.action_state),
    });
  }

  return widgets;
}

function resolveEffectiveStatus(state: WidgetActionState, nowMs: number) {
  const status = normalizeActionStatus(state.status);

  if (status !== 'open' || !state.expires_at) {
    return status;
  }

  const expiresMs = Date.parse(state.expires_at);

  return Number.isFinite(expiresMs) && nowMs >= expiresMs ? 'expired' : status;
}

function buildTerminalActionView(
  status: Exclude<WidgetActionStatus, 'open'>,
  selectedLabel: string,
  selectedIndex: number | undefined,
  buttonId: string,
  reason: string
) {
  const base = {
    interactive: false,
    selectedLabel,
    selectedIndex,
    buttonId,
  };

  switch (status) {
    case 'selected':
      return {
        ...base,
        status: 'selected',
        badgeText: selectedLabel ? `Selected: ${selectedLabel}` : 'Selected',
        badgeVariant: 'ok',
        detailText: '',
      } satisfies ResolvedWidgetActionView;
    case 'resolved':
      return {
        ...base,
        status: 'resolved',
        badgeText: reason || 'Topic resolved',
        badgeVariant: 'ok',
        detailText: '',
      } satisfies ResolvedWidgetActionView;
    case 'superseded':
      return {
        ...base,
        status: 'superseded',
        badgeText: 'Superseded',
        badgeVariant: 'neutral',
        detailText: reason && reason.toLowerCase() !== 'superseded' ? reason : '',
      } satisfies ResolvedWidgetActionView;
    case 'expired':
      return {
        ...base,
        status: 'expired',
        badgeText: 'Expired',
        badgeVariant: 'warn',
        detailText: reason && reason.toLowerCase() !== 'action expired' ? reason : '',
      } satisfies ResolvedWidgetActionView;
  }
}

export function resolveEffectiveWidgetActionState(
  state: WidgetActionState | undefined,
  nowMs: number = Date.now()
) {
  if (!state) {
    return {
      interactive: true,
      status: 'open',
      badgeText: '',
      badgeVariant: 'neutral',
      detailText: '',
      selectedLabel: '',
      selectedIndex: undefined,
      buttonId: '',
    } satisfies ResolvedWidgetActionView;
  }

  const status = resolveEffectiveStatus(state, nowMs);
  const selectedLabel = (state.selected_label || '').trim();
  const selectedIndex = isNumber(state.selected_index) ? state.selected_index : undefined;
  const buttonId = (state.button_id || '').trim();

  if (status === 'open') {
    return {
      interactive: true,
      status: 'open',
      badgeText: '',
      badgeVariant: 'neutral',
      detailText: '',
      selectedLabel,
      selectedIndex,
      buttonId,
    } satisfies ResolvedWidgetActionView;
  }

  return buildTerminalActionView(
    status,
    selectedLabel,
    selectedIndex,
    buttonId,
    (state.reason || '').trim()
  );
}

export function earliestWidgetExpiryDelayMs(
  widgets: readonly { widget: ChatWidget }[],
  nowMs: number = Date.now()
) {
  let earliestDelay: number | null = null;

  for (const entry of widgets) {
    const st = entry.widget.action_state;

    if (!st || normalizeActionStatus(st.status) !== 'open' || !st.expires_at) {
      continue;
    }

    const expMs = Date.parse(st.expires_at);

    if (!Number.isFinite(expMs)) {
      continue;
    }

    const delay = expMs - nowMs;

    if (delay <= 0) {
      continue;
    }

    const clamped = Math.min(delay, MAX_TIMER_DELAY_MS);

    if (earliestDelay === null || clamped < earliestDelay) {
      earliestDelay = clamped;
    }
  }

  return earliestDelay;
}

export function isWidgetActionChoiceSelected(
  view: ResolvedWidgetActionView,
  idx: number,
  label: string,
  buttonId = ''
) {
  if (view.status !== 'selected') {
    return false;
  }

  if (buttonId && view.buttonId) {
    return view.buttonId === buttonId;
  }

  if (view.selectedIndex !== undefined && idx >= 0) {
    return view.selectedIndex === idx;
  }

  return (
    view.selectedLabel !== '' && view.selectedLabel.toLowerCase() === label.trim().toLowerCase()
  );
}

export function extractUpdatedWidgetMessageID(data: JsonValue | undefined) {
  return isJsonObject(data) ? getNumberProp(data, 'id') : 0;
}
