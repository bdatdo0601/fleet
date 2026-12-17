import { hasScrollTo } from './chatHelpers';

const PROGRAMMATIC_GUARD_MS = 120;
const REENGAGE_THRESHOLD_PX = 20;
const JUMP_BUTTON_THRESHOLD_PX = 120;
const FOLLOW_SANITY_THRESHOLD_PX = 96;

function computeDistanceFromBottom(el: HTMLElement) {
  return Math.max(0, el.scrollHeight - el.scrollTop - el.clientHeight);
}

export function createChatScrollFollow(onJumpChange?: (show: boolean) => void) {
  let boundEl: HTMLElement | null = null;
  let autoFollow = true;
  let showJumpToLatest = false;
  let lastScrollTop = 0;
  let lastTouchY: number | null = null;
  let programmaticGuardUntil = 0;

  const notifyJump = () => {
    const nextShow =
      !autoFollow &&
      (boundEl ? computeDistanceFromBottom(boundEl) > JUMP_BUTTON_THRESHOLD_PX : false);

    if (nextShow !== showJumpToLatest) {
      showJumpToLatest = nextShow;
      onJumpChange?.(showJumpToLatest);
    }
  };

  const disengage = () => {
    autoFollow = false;
    programmaticGuardUntil = 0;
    notifyJump();
  };

  const applyScrollTop = (el: HTMLElement, smooth: boolean) => {
    programmaticGuardUntil = Date.now() + PROGRAMMATIC_GUARD_MS;

    if (smooth && hasScrollTo(el)) {
      el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' });
    } else {
      el.scrollTop = el.scrollHeight;
    }

    lastScrollTop = el.scrollTop;
  };

  const attach = (el: HTMLElement) => {
    boundEl = el;
    lastScrollTop = el.scrollTop;

    const onWheel = (ev: WheelEvent) => {
      if (ev.deltaY < 0) {
        disengage();
      }
    };

    const onTouchStart = (ev: TouchEvent) => {
      const touch = ev.touches.item(0);
      lastTouchY = touch ? touch.clientY : null;
    };

    const onTouchMove = (ev: TouchEvent) => {
      const touch = ev.touches.item(0);

      if (!touch) {
        return;
      }

      if (lastTouchY !== null && touch.clientY > lastTouchY + 4) {
        disengage();
      }

      lastTouchY = touch.clientY;
    };

    const onTouchEnd = () => {
      lastTouchY = null;
    };

    const onScroll = () => {
      const distance = computeDistanceFromBottom(el);
      const inGuard = Date.now() <= programmaticGuardUntil;

      if (inGuard && distance <= 24) {
        lastScrollTop = el.scrollTop;
        autoFollow = true;
        notifyJump();

        return;
      }

      if (distance <= REENGAGE_THRESHOLD_PX) {
        autoFollow = true;
      } else if (el.scrollTop < lastScrollTop - 2) {
        autoFollow = false;
      }

      lastScrollTop = el.scrollTop;
      notifyJump();
    };

    el.addEventListener('wheel', onWheel, { passive: true });
    el.addEventListener('touchstart', onTouchStart, { passive: true });
    el.addEventListener('touchmove', onTouchMove, { passive: true });
    el.addEventListener('touchend', onTouchEnd, { passive: true });
    el.addEventListener('scroll', onScroll, { passive: true });

    return () => {
      el.removeEventListener('wheel', onWheel);
      el.removeEventListener('touchstart', onTouchStart);
      el.removeEventListener('touchmove', onTouchMove);
      el.removeEventListener('touchend', onTouchEnd);
      el.removeEventListener('scroll', onScroll);

      if (boundEl === el) {
        boundEl = null;
      }
    };
  };

  const shouldFollow = () => {
    if (!autoFollow) {
      return false;
    }

    if (boundEl && computeDistanceFromBottom(boundEl) > FOLLOW_SANITY_THRESHOLD_PX) {
      return false;
    }

    return true;
  };

  const followIfSticky = () => {
    if (!(boundEl && autoFollow)) {
      return;
    }

    applyScrollTop(boundEl, false);
  };

  const forceScrollToBottom = (smooth = false) => {
    autoFollow = true;

    if (showJumpToLatest) {
      showJumpToLatest = false;
      onJumpChange?.(false);
    }

    if (boundEl) {
      applyScrollTop(boundEl, smooth);
    }
  };

  const resetForChannel = () => {
    autoFollow = true;
    lastScrollTop = 0;
    lastTouchY = null;
    programmaticGuardUntil = 0;

    if (showJumpToLatest) {
      showJumpToLatest = false;
      onJumpChange?.(false);
    }
  };

  const isFollowing = () => autoFollow;

  const isJumpVisible = () => showJumpToLatest;

  return {
    attach,
    disengage,
    shouldFollow,
    followIfSticky,
    forceScrollToBottom,
    resetForChannel,
    isFollowing,
    isJumpVisible,
  };
}
