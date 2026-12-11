import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it } from 'vitest';
import SubTabs from './SubTabs.svelte';

afterEach(() => {
  cleanup();
});

describe('SubTabs keyboard navigation', () => {
  it('supports ArrowRight, ArrowLeft, Home, End and roving tabindex', async () => {
    const selected: string[] = [];

    const tabs = [
      { id: 'one', label: 'One' },
      { id: 'two', label: 'Two' },
      { id: 'three', label: 'Three' },
    ] as const;

    const onSelect = (id: string) => {
      selected.push(id);
      void view.rerender({
        tabs,
        active: id,
        ariaLabel: 'Sample tabs',
        onSelect,
      });
    };

    const view = render(SubTabs, {
      props: {
        tabs,
        active: 'one',
        ariaLabel: 'Sample tabs',
        onSelect,
      },
    });

    const first = screen.getByRole('tab', { name: 'One' });
    const second = screen.getByRole('tab', { name: 'Two' });
    const third = screen.getByRole('tab', { name: 'Three' });
    expect(first.getAttribute('tabindex')).toBe('0');
    expect(second.getAttribute('tabindex')).toBe('-1');

    first.focus();
    await fireEvent.keyDown(first, { key: 'ArrowRight' });
    expect(selected.at(-1)).toBe('two');
    expect(document.activeElement).toBe(second);
    expect(second.getAttribute('tabindex')).toBe('0');

    await fireEvent.keyDown(second, { key: 'End' });
    expect(selected.at(-1)).toBe('three');
    expect(document.activeElement).toBe(third);

    await fireEvent.keyDown(third, { key: 'Home' });
    expect(selected.at(-1)).toBe('one');
    expect(document.activeElement).toBe(first);

    await fireEvent.keyDown(first, { key: 'ArrowLeft' });
    expect(selected.at(-1)).toBe('three');
    expect(document.activeElement).toBe(third);
  });
});
