import { type QueryClient, useQueryClient } from "@tanstack/vue-query";

import { useScreenDataSources, type ZoneCreation } from "../screens/dataSources";
import { isOperationKeyOf } from "../screens/operationQueries";
import { readShownAgain } from "../screens/operationSaves";

/**
 * After a zone was made or deleted, also after a failure, as the write may
 * have gone through and only its answer got lost: the Zones list isn't shown
 * from what was read before, which would have the zone, or lack it, until it's
 * read again. Call it before the page shows the list.
 */
function forgetZones(queryClient: QueryClient): void {
  queryClient.removeQueries({
    predicate: ({ queryKey }) => isOperationKeyOf(queryKey, "listZones"),
    type: "inactive",
  });
}

/**
 * Makes and deletes zones, so that what the pages show follows: Zones isn't
 * shown from what was read before (`forgetZones`), and every operation shown
 * is read again, as after any write: after making a zone at once, and after
 * deleting one once the caller calls `follow`, since the zone's own page
 * would read that it's gone, and say so in its place. They reject as the data
 * sources do, without waiting for the reads. Call it in setup; what it returns
 * also works once the component is gone.
 */
export function useZoneWrites() {
  const sources = useScreenDataSources();
  const queryClient = useQueryClient();
  return {
    async create(creation: ZoneCreation): Promise<string> {
      try {
        return await sources.createZone(creation);
      } finally {
        forgetZones(queryClient);
        void readShownAgain(queryClient);
      }
    },
    async delete(zoneId: string): Promise<void> {
      try {
        await sources.deleteZone(zoneId);
      } finally {
        forgetZones(queryClient);
      }
    },
    follow: () => {
      void readShownAgain(queryClient);
    },
  };
}
