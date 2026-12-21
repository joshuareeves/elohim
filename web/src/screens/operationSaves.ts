import { type QueryClient, useQueryClient } from "@tanstack/vue-query";

import { type OperationRequest, useScreenDataSources } from "./dataSources";
import { type OperationAnswer, operationKey, OperationKeyKind } from "./operationQueries";

/** A change to what the hub stores, as `useOperationSave` sends it. */
export interface OperationSave {
  /** The operation that stores the changes, and answers with what's stored then. */
  request: OperationRequest;
  changes: Record<string, unknown>;
  /** The operation that reads the same, whose answer the page shows. */
  shown: OperationRequest;
}

/**
 * Reads every operation shown again, also one whose answer is still under way:
 * that may be from before the write. Call it after any write of a page's, also
 * one that failed, unless it goes through `useOperationSave`, which does.
 */
export async function readShownAgain(queryClient: QueryClient): Promise<void> {
  const filters = { queryKey: [OperationKeyKind] };
  await queryClient.cancelQueries(filters);
  await queryClient.invalidateQueries(filters);
}

/**
 * Stores changes from a page, so that all it shows follows: what the hub
 * answers shows at once wherever `shown` does, and then every operation shown is
 * read again. That one write can change what another operation answers (a new
 * release files URL, the release). After a failure they're read again too: the
 * page isn't as the hub has it, or the write went through and only its answer
 * got lost. It rejects as `saveOperation` does, without waiting for the reads.
 * Call it in setup; what it returns also works once the component is gone.
 */
export function useOperationSave(screenId: string): (save: OperationSave) => Promise<void> {
  const sources = useScreenDataSources();
  const queryClient = useQueryClient();
  return async ({ request, changes, shown }) => {
    try {
      const answer = await sources.saveOperation(request, changes);
      const queryKey = operationKey(screenId, shown);
      // A read that began before would put the old values back.
      await queryClient.cancelQueries({ queryKey, exact: true });
      queryClient.setQueryData<OperationAnswer>(queryKey, { data: answer });
    } finally {
      void readShownAgain(queryClient);
    }
  };
}
