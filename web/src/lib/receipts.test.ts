import { HttpResponse, http } from 'msw';
import { describe, expect, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import { buildReadReceiptPayload, createReceiptAckState, sendReadReceipt } from './receipts';

setupFleetTestServer();

describe('read receipt helpers', () => {
  it('deduplicates approvalIDs and tracks ack state', () => {
    const state = createReceiptAckState();

    const first = buildReadReceiptPayload(
      {
        source: 'web',
        approvalIDs: ['ap-1', ' ap-1 ', 'ap-2', ''],
      },
      state
    );

    expect(first?.payload).toEqual({
      source: 'web',
      approval_ids: ['ap-1', 'ap-2'],
    });
    expect(first?.newAprs).toEqual(['ap-1', 'ap-2']);

    state.approvalIDs.add('ap-1');

    const second = buildReadReceiptPayload(
      {
        approvalIDs: ['ap-1', 'ap-2'],
      },
      state
    );

    expect(second?.payload.approval_ids).toEqual(['ap-2']);

    state.approvalIDs.add('ap-2');
    expect(buildReadReceiptPayload({ approvalIDs: ['ap-1', 'ap-2'] }, state)).toBeNull();
  });

  it('sends each approval receipt once and skips duplicates', async () => {
    const sentPayloads: string[] = [];

    testServer.use(
      http.post('/v1/assistant/receipts', async ({ request }) => {
        sentPayloads.push(await request.text());

        return HttpResponse.json({ ok: true, recorded: 1 });
      })
    );

    const id = 'ap-send-once-test';
    expect(await sendReadReceipt({ approvalIDs: [id] }, true)).toBe(true);
    expect(await sendReadReceipt({ approvalIDs: [id] }, true)).toBe(false);
    expect(sentPayloads).toHaveLength(1);
  });
});
