export interface TextareaSubmitKeyEvent {
  key?: string;
  shiftKey?: boolean;
  altKey?: boolean;
  ctrlKey?: boolean;
  metaKey?: boolean;
  isComposing?: boolean;
  keyCode?: number;
}

/**
 * Return true when a keydown event should submit a textarea (Shift+Enter or Ctrl/Cmd+Enter),
 * leaving unmodified Enter free to insert a newline.
 */
export function isTextareaSubmitKey(ev: TextareaSubmitKeyEvent | null | undefined) {
  if (!ev || ev.isComposing || ev.keyCode === 229) {
    return false;
  }

  return (
    ev.key === 'Enter' &&
    (Boolean(ev.shiftKey) || Boolean(ev.ctrlKey) || Boolean(ev.metaKey)) &&
    !ev.altKey
  );
}

/**
 * Invoke `onSubmit` and prevent default newline insertion when Shift+Enter or Ctrl/Cmd+Enter is pressed.
 */
export function handleTextareaSubmitKeydown(ev: KeyboardEvent, onSubmit: () => void) {
  if (!isTextareaSubmitKey(ev)) {
    return false;
  }

  ev.preventDefault();
  onSubmit();

  return true;
}

/**
 * Submit the enclosing `<form>` via `requestSubmit()` when Shift+Enter or Ctrl/Cmd+Enter is pressed in a textarea.
 */
export function handleFormTextareaKeydown(ev: KeyboardEvent) {
  if (!isTextareaSubmitKey(ev)) {
    return false;
  }

  const target = ev.currentTarget;

  if (target instanceof HTMLTextAreaElement && target.form) {
    ev.preventDefault();
    target.form.requestSubmit();

    return true;
  }

  return false;
}
