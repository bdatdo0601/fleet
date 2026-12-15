import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ActionSplitButton from './ActionSplitButton.svelte';

afterEach(() => {
  cleanup();
});

describe('ActionSplitButton', () => {
  it('renders a single button when items are empty and runs onPrimary', async () => {
    const onPrimary = vi.fn();

    render(ActionSplitButton, {
      props: {
        label: 'Approve',
        variant: 'primary',
        onPrimary,
      },
    });

    const btn = screen.getByRole('button', { name: 'Approve' });
    expect(screen.queryByRole('button', { name: /More Approve/i })).toBeNull();

    await fireEvent.click(btn);
    expect(onPrimary).toHaveBeenCalledTimes(1);
  });

  it('opens dropdown menu from caret, invokes menu item, and closes menu', async () => {
    const onPrimary = vi.fn();
    const onAllow30m = vi.fn();
    const onAllowSession = vi.fn();

    render(ActionSplitButton, {
      props: {
        label: 'Approve',
        variant: 'primary',
        onPrimary,
        items: [
          { id: '30m', label: 'Allow for 30 minutes', onSelect: onAllow30m },
          {
            id: 'session',
            label: 'Allow for session',
            description: 'Applies to active topic',
            onSelect: onAllowSession,
          },
        ],
      },
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Approve' }));
    expect(onPrimary).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('menu')).toBeNull();

    const caret = screen.getByRole('button', { name: 'More Approve actions' });
    await fireEvent.click(caret);

    expect(screen.getByRole('menu')).toBeTruthy();
    await fireEvent.click(screen.getByRole('menuitem', { name: /Allow for 30 minutes/i }));
    expect(onAllow30m).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('menu')).toBeNull();
  });

  it('closes menu on Escape and outside pointerdown', async () => {
    render(ActionSplitButton, {
      props: {
        label: 'Done',
        onPrimary: vi.fn(),
        items: [{ id: 'snooze', label: 'Snooze 4h', onSelect: vi.fn() }],
      },
    });

    const caret = screen.getByRole('button', { name: 'More Done actions' });
    await fireEvent.click(caret);
    expect(screen.getByRole('menu')).toBeTruthy();

    await fireEvent.keyDown(document, { key: 'Escape' });
    expect(screen.queryByRole('menu')).toBeNull();

    await fireEvent.click(caret);
    expect(screen.getByRole('menu')).toBeTruthy();

    await fireEvent.pointerDown(document.body);
    expect(screen.queryByRole('menu')).toBeNull();
  });

  it('disables primary and caret buttons when disabled', () => {
    render(ActionSplitButton, {
      props: {
        label: 'Triage',
        active: true,
        disabled: true,
        onPrimary: vi.fn(),
        items: [{ id: 'run', label: 'Run Triage sweep now', onSelect: vi.fn() }],
      },
    });

    const primary = screen.getByRole<HTMLButtonElement>('button', { name: 'Triage' });
    const caret = screen.getByRole<HTMLButtonElement>('button', { name: 'More Triage actions' });
    expect(primary.disabled).toBe(true);
    expect(caret.disabled).toBe(true);
    expect(primary.getAttribute('aria-pressed')).toBe('true');
  });

  it('renders a mobile bottom sheet with backdrop when mobileSheet is active', async () => {
    render(ActionSplitButton, {
      props: {
        label: 'Done',
        mobileSheet: true,
        menuHeader: 'Topic actions',
        onPrimary: vi.fn(),
        items: [{ id: 'defer-4h', label: 'Defer 4h', onSelect: vi.fn() }],
      },
    });

    await fireEvent.click(screen.getByRole('button', { name: 'More Done actions' }));
    await screen.findByText('Topic actions');

    const backdrop = screen.getByRole('button', { name: 'Close menu' });

    expect(backdrop).toBeTruthy();

    await fireEvent.click(backdrop);
    expect(screen.queryByRole('menu')).toBeNull();
  });
});
