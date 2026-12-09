import { describe, expect, it, vi } from 'vitest';
import {
  handleFormTextareaKeydown,
  handleTextareaSubmitKeydown,
  isTextareaSubmitKey,
} from './textareaSubmit';

function makeKeyEvent(init: {
  key: string;
  shiftKey?: boolean;
  ctrlKey?: boolean;
  metaKey?: boolean;
  altKey?: boolean;
  isComposing?: boolean;
}) {
  return new KeyboardEvent('keydown', {
    key: init.key,
    shiftKey: init.shiftKey,
    ctrlKey: init.ctrlKey,
    metaKey: init.metaKey,
    altKey: init.altKey,
    isComposing: init.isComposing,
    cancelable: true,
  });
}

describe('textareaSubmit', () => {
  it('submits on Shift+Enter, Ctrl+Enter, and Cmd+Enter while leaving Enter for newlines', () => {
    expect(isTextareaSubmitKey({ key: 'Enter', shiftKey: true })).toBe(true);
    expect(isTextareaSubmitKey({ key: 'Enter', ctrlKey: true })).toBe(true);
    expect(isTextareaSubmitKey({ key: 'Enter', metaKey: true })).toBe(true);

    expect(isTextareaSubmitKey({ key: 'Enter' })).toBe(false);
    expect(isTextareaSubmitKey({ key: 'Enter', altKey: true })).toBe(false);
    expect(isTextareaSubmitKey({ key: 'Enter', shiftKey: true, altKey: true })).toBe(false);
    expect(isTextareaSubmitKey({ key: 'Enter', shiftKey: true, isComposing: true })).toBe(false);
    expect(isTextareaSubmitKey({ key: 'Enter', shiftKey: true, keyCode: 229 })).toBe(false);
    expect(isTextareaSubmitKey(null)).toBe(false);
  });

  it('invokes callback and prevents default only for submit chords', () => {
    const onSubmit = vi.fn();

    const plainEnter = makeKeyEvent({ key: 'Enter' });
    expect(handleTextareaSubmitKeydown(plainEnter, onSubmit)).toBe(false);
    expect(plainEnter.defaultPrevented).toBe(false);
    expect(onSubmit).not.toHaveBeenCalled();

    const shiftEnter = makeKeyEvent({ key: 'Enter', shiftKey: true });
    expect(handleTextareaSubmitKeydown(shiftEnter, onSubmit)).toBe(true);
    expect(shiftEnter.defaultPrevented).toBe(true);
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });

  it('calls requestSubmit on the enclosing form for Shift+Enter and ignores plain Enter', () => {
    const form = document.createElement('form');
    const ta = document.createElement('textarea');
    form.appendChild(ta);

    const requestSubmitSpy = vi.fn();
    form.requestSubmit = requestSubmitSpy;

    const plainEnter = makeKeyEvent({ key: 'Enter' });
    Object.defineProperty(plainEnter, 'currentTarget', { value: ta });
    expect(handleFormTextareaKeydown(plainEnter)).toBe(false);
    expect(plainEnter.defaultPrevented).toBe(false);
    expect(requestSubmitSpy).not.toHaveBeenCalled();

    const shiftEnter = makeKeyEvent({ key: 'Enter', shiftKey: true });
    Object.defineProperty(shiftEnter, 'currentTarget', { value: ta });
    expect(handleFormTextareaKeydown(shiftEnter)).toBe(true);
    expect(shiftEnter.defaultPrevented).toBe(true);
    expect(requestSubmitSpy).toHaveBeenCalledTimes(1);
  });
});
