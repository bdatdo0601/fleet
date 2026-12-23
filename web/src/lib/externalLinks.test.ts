import { afterEach, describe, expect, it } from 'vitest';
import {
  decodeExternalLinks,
  PREFER_NATIVE_APP_KEY,
  readPreferNativeAppLinks,
  resolveExternalLink,
  resolveExternalLinks,
  sanitizeExternalAppUrl,
  sanitizeExternalWebUrl,
  writePreferNativeAppLinks,
} from './externalLinks';

afterEach(() => {
  localStorage.removeItem(PREFER_NATIVE_APP_KEY);
});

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
    expect(sanitizeExternalAppUrl('googlegmail:///')).toBe('googlegmail:///');
    expect(sanitizeExternalAppUrl('googlegmail:///cv/thread-1')).toBe('googlegmail:///cv/thread-1');

    const validAndroidIntent =
      'intent://mail.google.com/mail/?authuser=user%40example.com#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=https%3A%2F%2Fmail.google.com%2Fmail%2F%3Fauthuser%3Duser%2540example.com%23all%2Fthr-100;end';

    expect(sanitizeExternalAppUrl(validAndroidIntent)).toBe(validAndroidIntent);
    expect(
      sanitizeExternalAppUrl(
        'intent://evil.example.com/mail/#Intent;scheme=https;package=com.google.android.gm;end'
      )
    ).toBe('');
    expect(
      sanitizeExternalAppUrl(
        'intent://mail.google.com/mail/#Intent;scheme=https;package=com.evil.app;end'
      )
    ).toBe('');
    expect(
      sanitizeExternalAppUrl(
        'intent://mail.google.com/mail/#Intent;scheme=https;package=com.google.android.gm;action=android.intent.action.VIEW;end'
      )
    ).toBe('');
    expect(
      sanitizeExternalAppUrl(
        'intent://mail.google.com/mail/#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=https%3A%2F%2Fevil.example.com;end'
      )
    ).toBe('');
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

    const defaultSlack = resolveExternalLink(slackLink, { platform: 'macos' });
    expect(defaultSlack?.primaryHref).toBe('slack://channel?team=T123&id=C123');
    expect(defaultSlack?.isNativeApp).toBe(true);
    expect(defaultSlack?.webHref).toBe('https://acme.slack.com/archives/C123/p1');

    const appFirst = resolveExternalLink(slackLink, { platform: 'macos', preferApp: true });
    expect(appFirst?.primaryHref).toBe('slack://channel?team=T123&id=C123');
    expect(appFirst?.isNativeApp).toBe(true);
    expect(appFirst?.webHref).toBe('https://acme.slack.com/archives/C123/p1');

    const androidGmailIntent =
      'intent://mail.google.com/mail/u/0/#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=https%3A%2F%2Fmail.google.com%2Fmail%2Fu%2F0%2F%23all%2Ft1;end';

    const gmailLink = {
      rel: 'source',
      provider: 'gmail',
      label: 'Gmail',
      url: 'https://mail.google.com/mail/u/0/#all/t1',
      app_urls: {
        macos: 'message://%3Cabc%40example.com%3E',
        ios: 'googlegmail:///',
        android: androidGmailIntent,
      },
    };

    const defaultGmail = resolveExternalLink(gmailLink, { platform: 'macos' });
    expect(defaultGmail?.primaryHref).toBe('https://mail.google.com/mail/u/0/#all/t1');
    expect(defaultGmail?.isNativeApp).toBe(false);
    expect(defaultGmail?.appHref).toBe('message://%3Cabc%40example.com%3E');

    const iosGmail = resolveExternalLink(gmailLink, { platform: 'ios' });
    expect(iosGmail?.primaryHref).toBe('googlegmail:///');
    expect(iosGmail?.isNativeApp).toBe(true);
    expect(iosGmail?.webHref).toBe('https://mail.google.com/mail/u/0/#all/t1');

    const androidGmail = resolveExternalLink(gmailLink, { platform: 'android' });
    expect(androidGmail?.primaryHref).toBe(androidGmailIntent);
    expect(androidGmail?.isNativeApp).toBe(true);
    expect(androidGmail?.webHref).toBe('https://mail.google.com/mail/u/0/#all/t1');

    const iosGmailWebOverride = resolveExternalLink(gmailLink, {
      platform: 'ios',
      preferApp: false,
    });

    expect(iosGmailWebOverride?.primaryHref).toBe('https://mail.google.com/mail/u/0/#all/t1');
    expect(iosGmailWebOverride?.isNativeApp).toBe(false);
    expect(iosGmailWebOverride?.appHref).toBe('googlegmail:///');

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

  it('reads and writes tri-state native app link preference', () => {
    expect(readPreferNativeAppLinks()).toBeUndefined();

    writePreferNativeAppLinks(true);
    expect(readPreferNativeAppLinks()).toBe(true);

    writePreferNativeAppLinks(false);
    expect(readPreferNativeAppLinks()).toBe(false);

    writePreferNativeAppLinks(undefined);
    expect(readPreferNativeAppLinks()).toBeUndefined();
  });

  it('suppresses duplicate bare Slack channel fallback links when channel is already covered', () => {
    const resolved = resolveExternalLinks([
      {
        rel: 'source',
        provider: 'slack',
        label: 'Slack #eng',
        url: 'https://acme.slack.com/archives/C123/p1',
        app_urls: { default: 'slack://channel?team=T123&id=C123&message=1700000001.1' },
      },
      {
        rel: 'source',
        provider: 'slack',
        label: 'Slack',
        url: 'https://acme.slack.com/archives/C123',
      },
      {
        rel: 'related',
        provider: 'slack',
        label: 'Slack #ops',
        url: 'https://acme.slack.com/archives/C999',
      },
    ]);

    expect(resolved).toHaveLength(2);
    expect(resolved[0].primaryHref).toBe('slack://channel?team=T123&id=C123&message=1700000001.1');
    expect(resolved[1].primaryHref).toBe('https://acme.slack.com/archives/C999');

    const standaloneOnly = resolveExternalLinks([
      {
        rel: 'source',
        provider: 'slack',
        label: 'Slack',
        url: 'https://acme.slack.com/archives/C123',
      },
    ]);

    expect(standaloneOnly).toHaveLength(1);
    expect(standaloneOnly[0].primaryHref).toBe('https://acme.slack.com/archives/C123');
  });
});
