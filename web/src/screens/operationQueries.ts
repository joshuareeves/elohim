import type { Query, QueryKey } from "@tanstack/vue-query";

import type { OperationRequest } from "./dataSources";
import { hasGivenUp } from "./queryClient";

/** What the key of every operation's query begins with. */
export const OperationKeyKind = "operation";

/** What every query under an `operationKey` holds: the operation's whole answer. */
export interface OperationAnswer {
  data: unknown;
}

/**
 * The key of the query for an operation's answer on a screen. Not of the panel
 * that shows it: whatever asks the same on one screen shares the answer, so
 * each such query has to hold an `OperationAnswer`.
 */
export function operationKey(
  screenId: string,
  { operation, parameters }: OperationRequest,
): QueryKey {
  return [OperationKeyKind, screenId, operation, parameters];
}

/** Whether a query's key is an `operationKey` for `operation`, on any screen. */
export function isOperationKeyOf(queryKey: QueryKey, operation: string): boolean {
  const [kind, , keyOperation] = queryKey;
  return kind === OperationKeyKind && keyOperation === operation;
}

/** The shortest wait for a refetch that's due. */
const MinimumRefetchDelayMilliseconds = 1000;

/**
 * How long until a query is fetched again by itself, for TanStack's
 * refetchInterval; never without an interval. It counts from the last answer
 * or failure, and not from the query's last change as TanStack does: a live
 * sample is a change too, and there's one every 15 seconds.
 */
export function untilRefetch<TData>(
  { state }: Query<TData>,
  intervalMilliseconds: number | undefined,
): number | false {
  if (intervalMilliseconds === undefined || hasGivenUp(state)) return false;
  if (state.fetchStatus !== "idle") return intervalMilliseconds;
  const settledTime = Math.max(state.dataUpdatedAt, state.errorUpdatedAt);
  return Math.max(MinimumRefetchDelayMilliseconds, settledTime + intervalMilliseconds - Date.now());
}
