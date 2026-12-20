import { QueryClient } from "@tanstack/vue-query";

import { MetricsTimeoutError, NotFoundError } from "./dataSources";

// A failed fetch is retried this many times before the panel shows its error.
const MaximumRetries = 1;

/**
 * The app's TanStack Query client: where every screen and panel fetch is
 * cached and retried. A failed fetch is retried once before the panel shows
 * its error (the default three retries leave a panel loading for about seven
 * seconds before it can say why); Retry then fetches again on demand. A
 * metrics query that the hub gave up after 10 seconds isn't retried: its panel
 * says so at once, and not after two of them. Nor is one for what doesn't exist.
 */
export function createAppQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: (failureCount, failure) => failureCount < MaximumRetries && !isFinal(failure),
      },
    },
  });
}

/** Whether a failure is the hub's last word, so that asking again wouldn't help. */
function isFinal(failure: unknown): boolean {
  return failure instanceof MetricsTimeoutError || failure instanceof NotFoundError;
}

/**
 * Whether a query has nothing to show because the hub gave it up, or because
 * what it asks for doesn't exist. Nothing fetches it again by itself then, only
 * the user's Retry, the live channel's reconnect, or the browser when it's
 * online again (TanStack's refetchOnReconnect, which isn't guarded): each try
 * would replace the reason with "Loading…" for 10 seconds.
 * A panel that has data goes on refetching, and says that it may be out of date.
 */
export function hasGivenUp(state: { data: unknown; error: unknown } | undefined): boolean {
  return state !== undefined && state.data === undefined && isFinal(state.error);
}
