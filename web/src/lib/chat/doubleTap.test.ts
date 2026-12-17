import { describe, expect, it } from 'vitest';
import { createDoubleTapDetector, isInteractiveTapTarget } from './doubleTap';

describe('createDoubleTapDetector', () => {
  it('fires on two close taps within the delay window', () => {
    const det = createDoubleTapDetector();

    expect(det.tap({ x: 10, y: 10, time: 0 })).toBe(false);
    expect(det.tap({ x: 14, y: 12, time: 200 })).toBe(true);
    expect(det.tap({ x: 14, y: 12, time: 300 })).toBe(false);
  });

  it('ignores slow or distant taps', () => {
    const det = createDoubleTapDetector();

    det.tap({ x: 10, y: 10, time: 0 });
    expect(det.tap({ x: 10, y: 10, time: 500 })).toBe(false);
    expect(det.tap({ x: 80, y: 10, time: 600 })).toBe(false);
  });

  it('suppresses the native dblclick that trails a touch double tap', () => {
    const det = createDoubleTapDetector();

    det.tap({ x: 0, y: 0, time: 1000 });
    det.tap({ x: 0, y: 0, time: 1100 });

    expect(det.acceptDblClick(1150)).toBe(false);
    expect(det.acceptDblClick(5000)).toBe(true);
  });

  it('accepts dblclick when no touch double tap fired', () => {
    expect(createDoubleTapDetector().acceptDblClick(0)).toBe(true);
  });
});

describe('isInteractiveTapTarget', () => {
  it('detects interactive descendants inside the root only', () => {
    const root = document.createElement('div');
    const txt = document.createElement('span');
    const btn = document.createElement('button');
    const inner = document.createElement('span');

    txt.id = 'txt';
    inner.id = 'inner';
    btn.append(inner);
    root.append(txt, btn);
    document.body.append(root);

    expect(isInteractiveTapTarget(root.querySelector('#txt'), root)).toBe(false);
    expect(isInteractiveTapTarget(root.querySelector('#inner'), root)).toBe(true);
    expect(isInteractiveTapTarget(null, root)).toBe(false);

    const outer = document.createElement('a');
    outer.append(root);
    document.body.append(outer);

    expect(isInteractiveTapTarget(root.querySelector('#txt'), root)).toBe(false);

    outer.remove();
  });
});
