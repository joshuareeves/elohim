import { type Query, useQuery } from "@tanstack/vue-query";
import { computed, type ComputedRef } from "vue";

import { PanelLoadError, useScreenDataSources } from "../screens/dataSources";
import { type OperationAnswer, operationKey, untilRefetch } from "../screens/operationQueries";
import { resolvePointer } from "../screens/pointer";

const RefetchMilliseconds = 15_000;

function isVerified(answer: OperationAnswer | undefined): boolean {
  return resolvePointer(answer?.data, "/status") === "verified";
}

/**
 * Why the hub has no update for an agent that it offers none for: it has no
 * verified release, or the agent already runs it. The machine itself doesn't
 * say which, so this asks the hub for its release, but only while `isNeeded`,
 * and again until it has a verified one.
 */
export function useNoUpdateReason(screenId: string, isNeeded: () => boolean): ComputedRef<string> {
  const sources = useScreenDataSources();
  const request = { operation: "getRelease", parameters: {} };
  const query = useQuery(
    computed(() => ({
      queryKey: operationKey(screenId, request),
      queryFn: async ({ signal }: { signal: AbortSignal }): Promise<OperationAnswer> => ({
        data: await sources.fetchOperation(request, signal),
      }),
      enabled: isNeeded(),
      refetchInterval: (shown: Query<OperationAnswer>) =>
        isVerified(shown.state.data) ? false : untilRefetch(shown, RefetchMilliseconds),
    })),
  );
  return computed(() => {
    if (isVerified(query.data.value)) return "The agent already runs the hub's release.";
    if (query.data.value !== undefined) return "The hub has no verified release to update to.";
    if (query.error.value === null) return "Asking the hub whether there's an update…";
    const reason =
      query.error.value instanceof PanelLoadError ? ` ${query.error.value.message}` : "";
    return `Couldn't find out whether there's an update.${reason}`;
  });
}
