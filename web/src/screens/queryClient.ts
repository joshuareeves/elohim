import { QueryClient } from "@tanstack/vue-query";

/**
 * The app's TanStack Query client: where every screen and panel fetch is
 * cached and retried. A failed fetch is retried once before the panel shows
 * its error (the default three retries leave a panel loading for about seven
 * seconds before it can say why); Retry then fetches again on demand.
 */
export function createAppQueryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: 1 } } });
}
