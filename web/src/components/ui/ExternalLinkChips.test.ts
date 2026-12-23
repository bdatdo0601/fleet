import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ExternalLinkChips from './ExternalLinkChips.svelte';

afterEach(() => {
  cleanup();
});

describe('ExternalLinkChips', () => {
  it('sets target=_blank and rel=noopener noreferrer on https links only and exposes secondary App/Web links', async () => {
    const parentClick = vi.fn();

    const links = [
      {
        rel: 'source',
        provider: 'slack',
        label: 'Slack #eng',
        url: 'https://acme.slack.com/archives/C123/p1',
        app_urls: { default: 'slack://channel?team=T123&id=C123' },
      },
      {
        rel: 'related',
        provider: 'github',
        label: 'PR #155',
        url: 'https://github.com/org/repo/pull/155',
      },
      {
        rel: 'related',
        provider: 'linear',
        label: 'ENG-42',
        url: 'https://linear.app/org/issue/ENG-42',
      },
      {
        rel: 'related',
        provider: 'web',
        label: 'Runbook',
        url: 'https://docs.example.com/runbook',
      },
    ];

    const outer = document.createElement('div');
    const host = document.createElement('div');
    outer.appendChild(host);
    outer.addEventListener('click', parentClick);
    document.body.appendChild(outer);

    render(ExternalLinkChips, {
      target: host,
      props: { links, max: 3, preferApp: false },
    });

    const slackAnchor = screen.getByRole('link', { name: /^Slack #eng$/ });
    expect(slackAnchor.getAttribute('href')).toBe('https://acme.slack.com/archives/C123/p1');
    expect(slackAnchor.getAttribute('target')).toBe('_blank');
    expect(slackAnchor.getAttribute('rel')).toBe('noopener noreferrer');

    const slackAppAnchor = screen.getByRole('link', { name: 'Slack #eng (Open in app)' });
    slackAppAnchor.addEventListener('click', (ev) => ev.preventDefault());
    expect(slackAppAnchor.getAttribute('href')).toBe('slack://channel?team=T123&id=C123');
    expect(slackAppAnchor.getAttribute('target')).toBeNull();
    expect(slackAppAnchor.getAttribute('rel')).toBeNull();

    await fireEvent.click(slackAppAnchor);
    expect(parentClick).not.toHaveBeenCalled();

    const overflow = screen.getByRole('button', { name: '+1' });
    await fireEvent.click(overflow);
    expect(parentClick).not.toHaveBeenCalled();
    expect(screen.getByRole('link', { name: /Runbook/ }).getAttribute('href')).toBe(
      'https://docs.example.com/runbook'
    );
    outer.remove();
  });

  it('uses native app href as primary when preferApp is true and falls back cleanly', () => {
    render(ExternalLinkChips, {
      props: {
        preferApp: true,
        links: [
          {
            rel: 'source',
            provider: 'gmail',
            label: 'Gmail',
            url: 'https://mail.google.com/mail/u/0/#all/t1',
            app_urls: { default: 'message://%3Cabc%40example.com%3E' },
          },
        ],
      },
    });

    const primary = screen.getByRole('link', { name: /^Gmail$/ });
    expect(primary.getAttribute('href')).toBe('message://%3Cabc%40example.com%3E');
    expect(primary.getAttribute('target')).toBeNull();

    const secondary = screen.getByRole('link', { name: 'Gmail (Open in browser)' });
    expect(secondary.getAttribute('href')).toBe('https://mail.google.com/mail/u/0/#all/t1');
    expect(secondary.getAttribute('target')).toBe('_blank');
    expect(secondary.getAttribute('rel')).toBe('noopener noreferrer');
  });

  it('defaults Slack links to native slack:// app href while keeping Gmail web-first', () => {
    render(ExternalLinkChips, {
      props: {
        links: [
          {
            rel: 'source',
            provider: 'slack',
            label: 'Slack #eng',
            url: 'https://acme.slack.com/archives/C123/p1',
            app_urls: { default: 'slack://channel?team=T123&id=C123&message=1700000001.1' },
          },
          {
            rel: 'source',
            provider: 'gmail',
            label: 'Gmail',
            url: 'https://mail.google.com/mail/u/0/#all/t1',
            app_urls: { default: 'message://%3Cabc%40example.com%3E' },
          },
        ],
      },
    });

    const slackPrimary = screen.getByRole('link', { name: /^Slack #eng$/ });
    expect(slackPrimary.getAttribute('href')).toBe(
      'slack://channel?team=T123&id=C123&message=1700000001.1'
    );
    expect(slackPrimary.getAttribute('target')).toBeNull();
    expect(slackPrimary.getAttribute('rel')).toBeNull();

    const slackWeb = screen.getByRole('link', { name: 'Slack #eng (Open in browser)' });
    expect(slackWeb.getAttribute('href')).toBe('https://acme.slack.com/archives/C123/p1');
    expect(slackWeb.getAttribute('target')).toBe('_blank');
    expect(slackWeb.getAttribute('rel')).toBe('noopener noreferrer');

    const gmailPrimary = screen.getByRole('link', { name: /^Gmail$/ });
    expect(gmailPrimary.getAttribute('href')).toBe('https://mail.google.com/mail/u/0/#all/t1');
    expect(gmailPrimary.getAttribute('target')).toBe('_blank');

    const gmailApp = screen.getByRole('link', { name: 'Gmail (Open in app)' });
    expect(gmailApp.getAttribute('href')).toBe('message://%3Cabc%40example.com%3E');
    expect(gmailApp.getAttribute('target')).toBeNull();
  });

  it('defaults Gmail links to native Gmail app href on iOS and Android with Web fallback', () => {
    const androidIntent =
      'intent://mail.google.com/mail/u/0/#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=https%3A%2F%2Fmail.google.com%2Fmail%2Fu%2F0%2F%23all%2Ft1;end';

    const links = [
      {
        rel: 'source',
        provider: 'gmail',
        label: 'Gmail',
        url: 'https://mail.google.com/mail/u/0/#all/t1',
        app_urls: {
          macos: 'message://%3Cabc%40example.com%3E',
          ios: 'googlegmail:///',
          android: androidIntent,
        },
      },
    ];

    render(ExternalLinkChips, { props: { links, platform: 'ios' } });

    const iosPrimary = screen.getByRole('link', { name: /^Gmail$/ });
    expect(iosPrimary.getAttribute('href')).toBe('googlegmail:///');
    expect(iosPrimary.getAttribute('target')).toBeNull();

    const iosWeb = screen.getByRole('link', { name: 'Gmail (Open in browser)' });
    expect(iosWeb.getAttribute('href')).toBe('https://mail.google.com/mail/u/0/#all/t1');
    expect(iosWeb.getAttribute('target')).toBe('_blank');

    cleanup();

    render(ExternalLinkChips, { props: { links, platform: 'android' } });

    const androidPrimary = screen.getByRole('link', { name: /^Gmail$/ });
    expect(androidPrimary.getAttribute('href')).toBe(androidIntent);
    expect(androidPrimary.getAttribute('target')).toBeNull();

    const androidWeb = screen.getByRole('link', { name: 'Gmail (Open in browser)' });
    expect(androidWeb.getAttribute('href')).toBe('https://mail.google.com/mail/u/0/#all/t1');
    expect(androidWeb.getAttribute('target')).toBe('_blank');
  });
});
