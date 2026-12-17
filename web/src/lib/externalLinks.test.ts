import { describe, expect, it } from 'vitest';
import {
  decodeExternalLinks,
  resolveExternalLink,
  sanitizeExternalAppUrl,
  sanitizeExternalWebUrl,
} from './externalLinks';

describe('externalLinks sanitization', () => {
  it('accepts valid https URLs and rejects unsafe or whitespace URLs', () => {
    expect(sanitizeExternalWebUrl('https://github.com/org/repo/pull/155')).toBe(
      'https://github.com/org/repo/pull/155'
    );
    expect(sanitizeExternalWebUrl('  https://acme.slack.com/archives/C1/p1  ')).toBe(
      'https://acme.slack.com/archives/C1/p1'
    );

    expect(sanitizeExternalWebUrl('http://github.com/org/repo')).toBe('');
    expect(sanitizeExternalWebUrl('javascript:alert(1)')).toBe('');
    expect(sanitizeExternalWebUrl('data:text/html,<h1>x</h1>')).toBe('');
    expect(sanitizeExternalWebUrl('file:///etc/passwd')).toBe('');
    expect(sanitizeExternalWebUrl('https://github.com/org/repo\n')).toBe('');
    expect(sanitizeExternalWebUrl(`https://example.com/${'a'.repeat(2040)}`)).toBe('');
  });

  it('validates allowlisted native app_urls schemes and blocks sms body injection', () => {
    expect(sanitizeExternalAppUrl('slack://channel?team=T123&id=C456')).toBe(
      'slack://channel?team=T123&id=C456'
    );
    expect(sanitizeExternalAppUrl('slack://evil.com/x')).toBe('');
    expect(sanitizeExternalAppUrl('message://%3CCABx123%40mail.example.com%3E')).toBe(
      'message://%3CCABx123%40mail.example.com%3E'
    );
    expect(sanitizeExternalAppUrl('message://')).toBe('');
    expect(sanitizeExternalAppUrl('imessage://+15550100100')).toBe('imessage://+15550100100');
    expect(sanitizeExternalAppUrl('sms://+15550100100')).toBe('sms://+15550100100');
    expect(sanitizeExternalAppUrl('sms:+15550100100?body=send+secret')).toBe('');
    expect(sanitizeExternalAppUrl('imessage://+15550100100?foo=1&body=hi')).toBe('');
    expect(sanitizeExternalAppUrl('sgnl://signal.me/#p/+15550100100')).toBe(
      'sgnl://signal.me/#p/+15550100100'
    );
    expect(sanitizeExternalAppUrl('googlegmail:///cv/thread-1')).toBe('googlegmail:///cv/thread-1');
    expect(sanitizeExternalAppUrl('javascript:alert(1)')).toBe('');
    expect(sanitizeExternalAppUrl('tel:+15550100100')).toBe('');
  });
});

describe('externalLinks decoding and platform resolution', () => {
  it('decodes valid links and drops unsafe fields without casts', () => {
    const links = decodeExternalLinks([
      {
        rel: 'source',
        provider: 'slack',
        label: 'Slack #eng',
        url: 'https://acme.slack.com/archives/C123/p1700000001100000',
        app_urls: {
          default: 'slack://channel?team=T123&id=C123',
          macos: 'javascript:alert(1)',
        },
      },
      {
        rel: 'source',
        provider: 'imessage',
        label: 'Messages',
        app_urls: {
          macos: 'imessage://+15550100100',
          ios: 'sms://+15550100100',
        },
      },
      {
        rel: 'web',
        url: 'http://insecure.example.com',
      },
    ]);

    expect(links).toHaveLength(2);
    expect(links?.[0].app_urls).toEqual({ default: 'slack://channel?team=T123&id=C123' });
    expect(links?.[1].url).toBeUndefined();
  });

  it('chooses platform-matching app_urls and respects preferApp toggle', () => {
    const slackLink = {
      rel: 'source',
      provider: 'slack',
      label: 'Slack #eng',
      url: 'https://acme.slack.com/archives/C123/p1',
      app_urls: {
        default: 'slack://channel?team=T123&id=C123',
      },
    };

    const webFirst = resolveExternalLink(slackLink, { platform: 'macos', preferApp: false });
    expect(webFirst?.primaryHref).toBe('https://acme.slack.com/archives/C123/p1');
    expect(webFirst?.isNativeApp).toBe(false);
    expect(webFirst?.appHref).toBe('slack://channel?team=T123&id=C123');

    const appFirst = resolveExternalLink(slackLink, { platform: 'macos', preferApp: true });
    expect(appFirst?.primaryHref).toBe('slack://channel?team=T123&id=C123');
    expect(appFirst?.isNativeApp).toBe(true);
    expect(appFirst?.webHref).toBe('https://acme.slack.com/archives/C123/p1');

    const msgLink = {
      rel: 'source',
      provider: 'imessage',
      label: 'Messages',
      app_urls: {
        macos: 'imessage://+15550100100',
        ios: 'sms://+15550100100',
      },
    };

    expect(resolveExternalLink(msgLink, { platform: 'macos' })?.primaryHref).toBe(
      'imessage://+15550100100'
    );
    expect(resolveExternalLink(msgLink, { platform: 'ios' })?.primaryHref).toBe(
      'sms://+15550100100'
    );
    expect(resolveExternalLink(msgLink, { platform: 'other' })).toBeNull();
  });
});
