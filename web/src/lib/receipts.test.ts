import { HttpResponse, http } from 'msw';
import { describe, expect, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import {
  buildReadReceiptPayload,
  createReceiptAckState,
  forgetDigestReadAck,
  sendReadReceipt,
} from './receipts';

setupFleetTestServer();

describe('read receipt digest helpers', () => {
  it('deduplicates digestIDs and tracks ack state', () => {
    const state = createReceiptAckState();

    const first = buildReadReceiptPayload(
      {
        source: 'web',
        digestIDs: ['dg-1', ' dg-1 ', 'dg-2', ''],
      },
      state
    );

    expect(first?.payload).toEqual({
      source: 'web',
      digest_ids: ['dg-1', 'dg-2'],
    });
    expect(first?.newDigests).toEqual(['dg-1', 'dg-2']);

    state.digestIDs.add('dg-1');

    const second = buildReadReceiptPayload(
      {
        digestIDs: ['dg-1', 'dg-2'],
      },
      state
    );

    expect(second?.payload.digest_ids).toEqual(['dg-2']);

    state.digestIDs.add('dg-2');
    expect(buildReadReceiptPayload({ digestIDs: ['dg-1', 'dg-2'] }, state)).toBeNull();
  });

  it('forgetDigestReadAck allows re-sending a receipt after marking unread', async () => {
    const sentPayloads: string[] = [];

    testServer.use(
      http.post('/v1/assistant/receipts', async ({ request }) => {
        sentPayloads.push(await request.text());

        return HttpResponse.json({ ok: true, recorded: 1 });
      })
    );

    const id = 'dg-forget-test';
    const firstSent = await sendReadReceipt({ digestIDs: [id] }, true);
    expect(firstSent).toBe(true);

    const dupSent = await sendReadReceipt({ digestIDs: [id] }, true);
    expect(dupSent).toBe(false);
    expect(sentPayloads).toHaveLength(1);

    forgetDigestReadAck(id);

    const reSent = await sendReadReceipt({ digestIDs: [id] }, true);
    expect(reSent).toBe(true);
    expect(sentPayloads).toHaveLength(2);
  });
});
