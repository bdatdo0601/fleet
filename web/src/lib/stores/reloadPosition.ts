import { getNumberProp, getStringProp, parseJsonObject } from '../decode';

const positionKey = 'fleet_reload_position';

export function saveReloadPosition(channel: string, topic: string) {
  const list = document.querySelector<HTMLElement>('[data-chat-message-list]');
  const top = list?.getBoundingClientRect().top ?? 0;
  const reading = list && list.scrollHeight - list.scrollTop - list.clientHeight > 20;

  const anchor = reading
    ? Array.from(list.querySelectorAll<HTMLElement>('[data-msg-id]')).find(
        (el) => el.getBoundingClientRect().bottom > top
      )
    : null;

  const position = {
    hash: location.hash,
    channel,
    topic,
    y: window.scrollY,
    chat: reading ? list.scrollTop : -1,
    message: anchor?.dataset.msgId ?? '',
    offset: anchor ? anchor.getBoundingClientRect().top - top : 0,
    time: Date.now(),
  };

  sessionStorage.setItem(positionKey, JSON.stringify(position));
}

function readPosition() {
  try {
    const raw = sessionStorage.getItem(positionKey);

    if (!raw) {
      return null;
    }

    const position = parseJsonObject(raw);

    if (
      getStringProp(position, 'hash') === location.hash &&
      Date.now() - getNumberProp(position, 'time') < 60_000
    ) {
      return position;
    }

    sessionStorage.removeItem(positionKey);
  } catch {
    return null;
  }

  return null;
}

export function restorePagePosition() {
  const position = readPosition();

  if (!position || getStringProp(position, 'channel')) {
    return;
  }

  sessionStorage.removeItem(positionKey);
  const y = getNumberProp(position, 'y');

  if (y <= 0 || typeof ResizeObserver === 'undefined') {
    return;
  }

  const observer = new ResizeObserver(() => {
    if (document.documentElement.scrollHeight - window.innerHeight >= y) {
      window.scrollTo(0, y);
      cleanup();
    }
  });

  const timer = setTimeout(() => cleanup(), 8000);

  function cleanup() {
    observer.disconnect();
    clearTimeout(timer);
    window.removeEventListener('wheel', cleanup);
    window.removeEventListener('touchstart', cleanup);
    window.removeEventListener('hashchange', cleanup);
  }

  window.addEventListener('wheel', cleanup);
  window.addEventListener('touchstart', cleanup);
  window.addEventListener('hashchange', cleanup);
  observer.observe(document.body);

  return cleanup;
}

export function savedChatPosition() {
  const position = readPosition();

  if (!(position && getStringProp(position, 'channel'))) {
    return null;
  }

  return {
    channel: getStringProp(position, 'channel'),
    topic: getStringProp(position, 'topic'),
  };
}

export function restoreChatPosition(list: HTMLElement | null, channel: string, topic: string) {
  const position = readPosition();

  if (!position) {
    return false;
  }

  sessionStorage.removeItem(positionKey);
  const scroll = getNumberProp(position, 'chat', -1);

  if (
    !list ||
    scroll < 0 ||
    getStringProp(position, 'channel') !== channel ||
    getStringProp(position, 'topic') !== topic
  ) {
    return false;
  }

  const id = getStringProp(position, 'message');
  const anchor = id ? list.querySelector<HTMLElement>(`[data-msg-id="${CSS.escape(id)}"]`) : null;

  list.scrollTop = anchor
    ? list.scrollTop +
      anchor.getBoundingClientRect().top -
      list.getBoundingClientRect().top -
      getNumberProp(position, 'offset')
    : scroll;

  return true;
}
