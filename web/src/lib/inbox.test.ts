import { describe, expect, it } from 'vitest';
import { INBOX_VIEW_TABS, parseInboxRouteTarget } from './inbox';

describe('inbox routing helpers', () => {
  it('defines two primary views: Inbox and Workers', () => {
    expect(INBOX_VIEW_TABS).toEqual([
      { id: 'stream', label: 'Inbox' },
      { id: 'queue', label: 'Workers' },
    ]);
  });

  it('maps legacy deep links onto unified stream filters, queue, or triage settings', () => {
    expect(parseInboxRouteTarget('')).toEqual({
      view: 'stream',
      typeFilter: 'all',
      triageOpen: false,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('approvals')).toEqual({
      view: 'stream',
      typeFilter: 'approval',
      triageOpen: false,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('sessions')).toEqual({
      view: 'stream',
      typeFilter: 'session',
      triageOpen: false,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('topics')).toEqual({
      view: 'stream',
      typeFilter: 'topic',
      triageOpen: false,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('digest')).toEqual({
      view: 'stream',
      typeFilter: 'digest',
      triageOpen: false,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('queue')).toEqual({
      view: 'queue',
      typeFilter: 'all',
      triageOpen: false,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('workers')).toEqual({
      view: 'queue',
      typeFilter: 'all',
      triageOpen: false,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('triage')).toEqual({
      view: 'stream',
      typeFilter: 'all',
      triageOpen: true,
      triageSection: 'cadence',
    });

    expect(parseInboxRouteTarget('mutes')).toEqual({
      view: 'stream',
      typeFilter: 'all',
      triageOpen: true,
      triageSection: 'prefs',
    });
  });
});
