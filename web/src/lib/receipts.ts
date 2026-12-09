import { api } from './api';
import type { ReceiptAckState } from './types';

export function createReceiptAckState() {
  return {
    channelWatermark: new Map<string, number>(),
    messageIDs: new Set<number>(),
    approvalIDs: new Set<string>(),
    outboxIDs: new Set<number>(),
    digestIDs: new Set<string>(),
  } satisfies ReceiptAckState;
}

function trimBoundedSet<T>(set: Set<T>, maxSize = 500) {
  while (set.size > maxSize) {
    const first = set.values().next().value;

    if (first === undefined) {
      break;
    }

    set.delete(first);
  }
}

export interface ReadReceiptInput {
  source?: string;
  channelID?: string;
  topicID?: string;
  upToMessageID?: number;
  messageIDs?: number[];
  approvalIDs?: string[];
  outboxIDs?: number[];
  digestIDs?: string[];
}

export interface BuiltReadReceipt {
  payload: {
    source: string;
    channel_id?: string;
    topic_id?: string;
    up_to_message_id?: number;
    message_ids?: number[];
    approval_ids?: string[];
    outbox_ids?: number[];
    digest_ids?: string[];
  };
  newWatermark: number;
  newMsgs: number[];
  newAprs: string[];
  newOutbox: number[];
  newDigests: string[];
}

function collectNewPositiveIDs(
  rawIDs: number[],
  seenSet: Set<number> | undefined,
  watermark: number
) {
  const out: number[] = [];

  for (const rawID of rawIDs) {
    if (!Number.isFinite(rawID) || rawID <= 0) {
      continue;
    }

    if (watermark > 0 && rawID <= watermark) {
      continue;
    }

    if (seenSet?.has(rawID)) {
      continue;
    }

    if (!out.includes(rawID)) {
      out.push(rawID);
    }
  }

  return out;
}

function collectNewStringIDs(rawIDs: string[], seenSet: Set<string> | undefined) {
  const out: string[] = [];

  for (const rawID of rawIDs) {
    const id = rawID.trim();

    if (!id || seenSet?.has(id) || out.includes(id)) {
      continue;
    }

    out.push(id);
  }

  return out;
}

function computeWatermarkUpdate(channelID: string, upTo: number, ackState: ReceiptAckState | null) {
  const prev = ackState && channelID ? ackState.channelWatermark.get(channelID) || 0 : 0;

  if (channelID && upTo > 0 && upTo > prev) {
    return { newWatermark: upTo, effectiveWatermark: upTo };
  }

  return { newWatermark: 0, effectiveWatermark: prev };
}

function assembleReceiptPayload(
  source: string,
  channelID: string,
  topicID: string,
  newWatermark: number,
  newMsgs: number[],
  newAprs: string[],
  newOutbox: number[],
  newDigests: string[]
) {
  const payload: BuiltReadReceipt['payload'] = {
    source,
  };

  if (channelID) {
    payload.channel_id = channelID;
  }

  if (topicID) {
    payload.topic_id = topicID;
  }

  if (newWatermark > 0) {
    payload.up_to_message_id = newWatermark;
  }

  if (newMsgs.length > 0) {
    payload.message_ids = newMsgs;
  }

  if (newAprs.length > 0) {
    payload.approval_ids = newAprs;
  }

  if (newOutbox.length > 0) {
    payload.outbox_ids = newOutbox;
  }

  if (newDigests.length > 0) {
    payload.digest_ids = newDigests;
  }

  return {
    payload,
    newWatermark,
    newMsgs,
    newAprs,
    newOutbox,
    newDigests,
  } satisfies BuiltReadReceipt;
}

export function buildReadReceiptPayload(
  input: ReadReceiptInput = {},
  ackState: ReceiptAckState | null = null
) {
  const channelID = (input.channelID || '').trim();
  const topicID = (input.topicID || '').trim();
  const upTo = input.upToMessageID || 0;
  const { newWatermark, effectiveWatermark } = computeWatermarkUpdate(channelID, upTo, ackState);

  const newMsgs = collectNewPositiveIDs(
    input.messageIDs ?? [],
    ackState?.messageIDs,
    effectiveWatermark
  );

  const newAprs = collectNewStringIDs(input.approvalIDs ?? [], ackState?.approvalIDs);
  const newOutbox = collectNewPositiveIDs(input.outboxIDs ?? [], ackState?.outboxIDs, 0);
  const newDigests = collectNewStringIDs(input.digestIDs ?? [], ackState?.digestIDs);

  if (
    newWatermark === 0 &&
    newMsgs.length === 0 &&
    newAprs.length === 0 &&
    newOutbox.length === 0 &&
    newDigests.length === 0
  ) {
    return null;
  }

  const source = (input.source || 'web').trim() || 'web';

  return assembleReceiptPayload(
    source,
    channelID,
    topicID,
    newWatermark,
    newMsgs,
    newAprs,
    newOutbox,
    newDigests
  );
}

const defaultReceiptAckState = createReceiptAckState();

export function forgetDigestReadAck(id: string) {
  const cleanID = id.trim();

  if (cleanID) {
    defaultReceiptAckState.digestIDs.delete(cleanID);
  }
}

function recordAckState(built: BuiltReadReceipt, channelID: string) {
  const prevWatermark = channelID ? defaultReceiptAckState.channelWatermark.get(channelID) || 0 : 0;

  if (built.newWatermark > 0 && channelID) {
    defaultReceiptAckState.channelWatermark.set(channelID, built.newWatermark);
  }

  for (const id of built.newMsgs) {
    defaultReceiptAckState.messageIDs.add(id);
  }

  for (const id of built.newAprs) {
    defaultReceiptAckState.approvalIDs.add(id);
  }

  for (const id of built.newOutbox) {
    defaultReceiptAckState.outboxIDs.add(id);
  }

  for (const id of built.newDigests) {
    defaultReceiptAckState.digestIDs.add(id);
  }

  trimBoundedSet(defaultReceiptAckState.messageIDs);
  trimBoundedSet(defaultReceiptAckState.approvalIDs);
  trimBoundedSet(defaultReceiptAckState.outboxIDs);
  trimBoundedSet(defaultReceiptAckState.digestIDs);

  return prevWatermark;
}

function rollbackAckState(built: BuiltReadReceipt, channelID: string, prevWatermark: number) {
  if (built.newWatermark > 0 && channelID) {
    if (prevWatermark > 0) {
      defaultReceiptAckState.channelWatermark.set(channelID, prevWatermark);
    } else {
      defaultReceiptAckState.channelWatermark.delete(channelID);
    }
  }

  for (const id of built.newMsgs) {
    defaultReceiptAckState.messageIDs.delete(id);
  }

  for (const id of built.newAprs) {
    defaultReceiptAckState.approvalIDs.delete(id);
  }

  for (const id of built.newOutbox) {
    defaultReceiptAckState.outboxIDs.delete(id);
  }

  for (const id of built.newDigests) {
    defaultReceiptAckState.digestIDs.delete(id);
  }
}

export async function sendReadReceipt(input: ReadReceiptInput = {}, isAdmin = true) {
  if (!isAdmin || typeof fetch === 'undefined') {
    return false;
  }

  const built = buildReadReceiptPayload(input, defaultReceiptAckState);

  if (!built) {
    return false;
  }

  const channelID = built.payload.channel_id || '';
  const prevWatermark = recordAckState(built, channelID);

  try {
    await api('POST', '/v1/assistant/receipts', built.payload);

    return true;
  } catch {
    rollbackAckState(built, channelID, prevWatermark);

    return false;
  }
}
