import { hashKey, type QueryClient, type QueryKey } from "@tanstack/vue-query";

import { hasGivenUp } from "./queryClient";

/**
 * How long a refetch waits for more of what asks for it. What happens in one
 * moment (several machines' events, the acknowledgments of a page's topics, a
 * reconnect that every panel hears of) comes well within it, and nobody sees
 * it pass.
 */
export const GatheringMilliseconds = 50;

/** A refetch of one query that was asked for and isn't done. */
interface PendingRefetch {
  /** Once it has started: whether one more has to follow, for what it may not have. */
  isAskedForAgain: boolean;
}

// The refetches of each client that aren't done, by the hash of their query's
// key: the panels that share a query share its refetches too.
const pendingByClient = new WeakMap<QueryClient, Map<string, PendingRefetch>>();

function pendingRefetchesOf(queryClient: QueryClient): Map<string, PendingRefetch> {
  const known = pendingByClient.get(queryClient);
  if (known !== undefined) return known;
  const pending = new Map<string, PendingRefetch>();
  pendingByClient.set(queryClient, pending);
  return pending;
}

/**
 * Refetches what the queries with exactly this key show, in place: they keep
 * their data until the answer is in. Call it each time something says that the
 * data may have changed, as often as that happens: what asks within
 * `GatheringMilliseconds` gets one refetch between them. A fetch that is
 * running is never aborted, and at most one more follows it, started once it's
 * done, so it has every change asked about; none does if the hub gave that
 * fetch up (`hasGivenUp`). A disabled query, and one that nothing shows any
 * more, isn't fetched.
 */
export function refetchSoon(queryClient: QueryClient, queryKey: QueryKey): void {
  const pending = pendingRefetchesOf(queryClient);
  const hash = hashKey(queryKey);
  const earlier = pending.get(hash);
  if (earlier !== undefined) {
    // One that hasn't started yet forgets this when it does: it will have this change too.
    earlier.isAskedForAgain = true;
    return;
  }

  const refetch: PendingRefetch = { isAskedForAgain: false };
  pending.set(hash, refetch);
  const filters = { queryKey, exact: true };
  setTimeout(() => {
    // A fetch already running (the first load, say) may have been answered
    // before this change: let it finish, then fetch again.
    refetch.isAskedForAgain = queryClient.isFetching(filters) > 0;
    void queryClient.invalidateQueries(filters, { cancelRefetch: false }).finally(() => {
      pending.delete(hash);
      if (refetch.isAskedForAgain && !hasGivenUp(queryClient.getQueryState(queryKey)))
        refetchSoon(queryClient, queryKey);
    });
  }, GatheringMilliseconds);
}
