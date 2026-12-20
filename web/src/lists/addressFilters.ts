import { computed, type WritableComputedRef } from "vue";
import { useRoute, useRouter } from "vue-router";

import type { ChosenFilters, ListFilter } from "./listModel";

/**
 * A list's chosen filters, kept in the page's address (`?status=down`), so a
 * link can open the list filtered, and reload and Back work. It's for
 * `ListPage`'s `keepsFiltersInAddress`, on one list of a page only: two would
 * share the parameters. Each of `filters` is a query parameter by its key,
 * repeated for several values. A value that isn't one of its options is
 * ignored, since anyone can write an address. Each choice is a step in the
 * browser's history; the rest of the query stays. Call it in a component's
 * setup.
 */
export function useAddressFilters(filters: () => ListFilter[]): WritableComputedRef<ChosenFilters> {
  const route = useRoute();
  const router = useRouter();
  return computed({
    get() {
      const chosen: ChosenFilters = {};
      for (const { key, options } of filters()) {
        const parameter = route.query[key];
        const requested = new Set(Array.isArray(parameter) ? parameter : [parameter]);
        const values: string[] = [];
        for (const option of options) if (requested.has(option.value)) values.push(option.value);
        chosen[key] = values;
      }
      return chosen;
    },
    set(chosen) {
      const query = { ...route.query };
      for (const { key } of filters()) query[key] = chosen[key] ?? [];
      void router.push({ query });
    },
  });
}
