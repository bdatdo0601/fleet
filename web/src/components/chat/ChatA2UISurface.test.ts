import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { A2UISurface } from '../../lib/chat/a2ui';
import type { JsonObject } from '../../lib/decode';
import ChatA2UISurface from './ChatA2UISurface.svelte';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('Native A2UI widgets', () => {
  it('renders signed bars and bound labels with an accessible data summary', () => {
    const surfaceData: A2UISurface = {
      dataModel: { counts: [-2, 0, 4], days: ['Mon', 'Tue', 'Wed'] },
      components: [
        {
          id: 'a',
          component: 'Chart',
          title: 'Change',
          variant: 'bar',
          values: { path: '/counts' },
          labels: { path: '/days' },
        },
      ],
    };

    render(ChatA2UISurface, { props: { surfaceData } });
    const chart = screen.getByRole('img', { name: 'Change bar chart. Mon: -2, Tue: 0, Wed: 4' });
    const bars = chart.querySelectorAll('rect');

    expect(bars).toHaveLength(3);
    expect(bars[1].getAttribute('height')).toBe('0');
    expect(Number(bars[0].getAttribute('y'))).toBeGreaterThan(Number(bars[2].getAttribute('y')));
  });

  it.each(['line', 'sparkline'])(
    'draws finite %s coordinates for flat and single series',
    (variant) => {
      const surfaceData: A2UISurface = {
        components: [
          {
            id: 'trend',
            component: 'Chart',
            title: 'Time',
            variant,
            values: variant === 'line' ? [0, 0, 0] : [12],
          },
        ],
      };

      render(ChatA2UISurface, { props: { surfaceData } });
      const chart = screen.getByRole('img');

      expect(chart.querySelector('polyline')?.getAttribute('points')).toMatch(/^[\d., ]+$/);
      expect(chart.querySelector('circle')).toBeTruthy();
    }
  );

  it('updates bound progress and callout text when the slider changes', async () => {
    const surfaceData: A2UISurface = {
      dataModel: { pct: 0 },
      components: [
        { id: 'root', component: 'Column', children: ['input', 'progress', 'note'] },
        { id: 'input', component: 'Slider', label: 'Set rollout', value: { path: '/pct' } },
        {
          id: 'progress',
          component: 'Progress',
          label: 'Rollout',
          value: { path: '/pct' },
          tone: 'ok',
        },
        {
          id: 'note',
          component: 'Callout',
          title: 'Status',
          text: '{{ /pct }}% ready',
          tone: 'warn',
        },
      ],
    };

    render(ChatA2UISurface, { props: { surfaceData } });
    const progress = screen.getByRole('progressbar', { name: 'Rollout' });

    expect(progress.getAttribute('aria-valuenow')).toBe('0');
    await fireEvent.input(screen.getByRole('slider'), { target: { value: '72' } });
    expect(progress.getAttribute('aria-valuenow')).toBe('72');
    expect(screen.getByText('72%')).toBeTruthy();
    expect(screen.getByRole('status').textContent).toContain('72% ready');
  });

  it('keeps list item bindings inside tabs and routes the selected action', async () => {
    const onAction = vi.fn();

    const surfaceData: A2UISurface = {
      dataModel: { hosts: [{ name: 'east' }, { name: 'west' }] },
      components: [
        { id: 'root', component: 'Card', child: 'tabs' },
        {
          id: 'tabs',
          component: 'Tabs',
          tabItems: [
            { title: 'Overview', child: 'metric' },
            { title: 'Hosts', child: 'hosts' },
          ],
        },
        { id: 'metric', component: 'Metric', label: 'Available', value: 2 },
        { id: 'hosts', component: 'List', children: { componentId: 'host', path: '/hosts' } },
        { id: 'host', component: 'Button', label: '{{ name }}', action: 'Inspect {{ name }}' },
      ],
    };

    render(ChatA2UISurface, { props: { surfaceData, onAction } });
    expect(screen.getByText('Available')).toBeTruthy();
    await fireEvent.click(screen.getByRole('tab', { name: 'Hosts' }));
    await fireEvent.click(screen.getByRole('button', { name: 'west' }));
    expect(onAction).toHaveBeenCalledWith('Inspect west', { label: 'west', button_id: 'host' });
  });

  it('expands a section and selects literal code for clipboard fallback without sending a chat action', async () => {
    const code = '  echo "{{ .Name }}"\n<em>literal</em>';
    const selection = vi.spyOn(HTMLTextAreaElement.prototype, 'select');
    const onAction = vi.fn();

    const surfaceData: A2UISurface = {
      components: [
        { id: 'a', component: 'Accordion', sections: [{ title: 'Inspect', child: 'snippet' }] },
        { id: 'snippet', component: 'CodeBlock', code, language: 'sh' },
      ],
    };

    render(ChatA2UISurface, { props: { surfaceData, onAction } });
    const summary = screen.getByText('Inspect');

    expect(summary.closest('details')?.open).toBe(false);
    await fireEvent.click(summary);
    expect(summary.closest('details')?.open).toBe(true);
    expect(summary.closest('details')?.querySelector('code')?.textContent).toBe(code);
    await fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
    expect(selection.mock.contexts[0]).toMatchObject({ value: code });
    expect(onAction).not.toHaveBeenCalled();
  });

  it('extracts edited dataModel values merged with event context via onSubmitData', async () => {
    const submissions: { eventName: string; data: JsonObject }[] = [];

    const surfaceData: A2UISurface = {
      dataModel: { title: 'buy eggs', preset: '' },
      components: [
        { id: 'card', component: 'Card', child: 'col' },
        { id: 'col', component: 'Column', children: ['title_in', 'preset_in', 'submit_btn'] },
        {
          id: 'title_in',
          component: 'TextField',
          label: 'Remind me to',
          value: { path: '/title' },
        },
        {
          id: 'preset_in',
          component: 'ChoicePicker',
          label: 'Quick time',
          value: { path: '/preset' },
          options: [
            { label: 'In 30m', value: '30m' },
            { label: 'In 1h', value: '1h' },
          ],
        },
        {
          id: 'submit_btn',
          component: 'Button',
          label: 'Set Reminder',
          variant: 'primary',
          action: {
            event: {
              name: 'submit_action',
              context: {
                title: { path: '/title' },
                preset: { path: '/preset' },
                source: 'popover',
              },
            },
          },
        },
      ],
    };

    render(ChatA2UISurface, {
      props: {
        embedded: true,
        surfaceData,
        onSubmitData: (eventName: string, data: JsonObject) => {
          submissions.push({ eventName, data });
        },
      },
    });

    const input = screen.getByLabelText('Remind me to');
    await fireEvent.input(input, { target: { value: 'buy organic eggs' } });
    await fireEvent.click(screen.getByRole('button', { name: 'In 30m' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Set Reminder' }));

    expect(submissions).toEqual([
      {
        eventName: 'submit_action',
        data: {
          title: 'buy organic eggs',
          preset: '30m',
          source: 'popover',
        },
      },
    ]);
  });
});
