/** How long something that the user did counts for. The hub goes by the same time (api/openapi.yaml). */
const PresenceMilliseconds = 60_000;

/**
 * What only a person causes. Not `scroll`: a page that grows causes that too.
 */
const SignsOfTheUser = ["keydown", "pointerdown", "touchmove", "wheel"] as const;

/** Whether somebody is at the page, which decides if a request counts as use of the session. */
export interface UserPresence {
  /** Whether the user did something within the last minute, or opened the page then. */
  isPresent(): boolean;
  /** Calls `listener` each time the user does something, which counts by then. */
  onActivity(listener: () => void): void;
}

/**
 * Whether the user opened the page just now: it's visible, and it isn't a reload,
 * which a page can do by itself.
 */
function isOpenedByUser(page: Window): boolean {
  if (page.document.visibilityState !== "visible") return false;
  const [navigation] = page.performance.getEntriesByType("navigation");
  return (navigation as PerformanceNavigationTiming | undefined)?.type !== "reload";
}

/**
 * Follows what the user does on `page`, for as long as it's there: key and pointer
 * presses, touch moves and the mouse wheel, and only real ones, never events that
 * a script makes. Opening the page counts too (docs/specs/m2/accounts-and-sessions.md).
 * One for each page load, made as it begins.
 */
export function createUserPresence(page: Window): UserPresence {
  let lastActivityTime = isOpenedByUser(page) ? Date.now() : undefined;
  const listeners: (() => void)[] = [];

  function countActivity(event: Event) {
    if (!event.isTrusted) return;
    lastActivityTime = Date.now();
    for (const listener of listeners) listener();
  }
  // As the window gets them: what is pressed may keep an event to itself.
  for (const sign of SignsOfTheUser)
    page.addEventListener(sign, countActivity, { capture: true, passive: true });

  return {
    isPresent: () =>
      lastActivityTime !== undefined && Date.now() - lastActivityTime <= PresenceMilliseconds,
    onActivity(listener) {
      listeners.push(listener);
    },
  };
}
