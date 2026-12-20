import { useQuery } from "@tanstack/vue-query";
import { computed, type ComputedRef } from "vue";

import type { ChartOptions, Threshold } from "../api/screen.gen";
import type { HealthState } from "../components/shared/healthState";
import { PanelLoadError, useScreenDataSources } from "./dataSources";
import { resolvePointer } from "./pointer";
import { asFiniteNumber } from "./values";

/** A meter that has thresholds of the hub's. */
export type ThresholdMeter = NonNullable<ChartOptions["thresholdsOf"]>;

/** The thresholds of one meter, as the hub has them. */
export interface MeterThresholds {
  /** Empty until they're here, and if they couldn't be loaded. */
  thresholds: ComputedRef<Threshold[]>;
  isLoading: ComputedRef<boolean>;
  /** Why they couldn't be loaded, as a sentence: what's past a threshold then can't be told from what isn't. */
  failureReason: ComputedRef<string | undefined>;
  retry: () => void;
}

const Severities = ["warning", "critical"] as const;

function readThresholds(answer: unknown): Map<string, Threshold[]> {
  const meters: ThresholdMeter[] = ["memory", "disk"];
  const thresholdsByMeter = new Map<string, Threshold[]>();
  for (const meter of meters) {
    const thresholds: Threshold[] = [];
    for (const severity of Severities) {
      const value = asFiniteNumber(resolvePointer(answer, `/${meter}/${severity}`));
      if (value === undefined)
        throw new PanelLoadError("The hub sent thresholds in a shape the UI can't read.");

      thresholds.push({ value, severity });
    }
    thresholdsByMeter.set(meter, thresholds);
  }
  return thresholdsByMeter;
}

/**
 * The thresholds of the meter that `meter` gives, from the hub: the UI has no
 * copy of them. They're constants of the hub, so they are fetched once for
 * all panels, and not at all where `meter` gives none. Call it in setup.
 */
export function useMeterThresholds(meter: () => ThresholdMeter | undefined): MeterThresholds {
  const sources = useScreenDataSources();
  const isWanted = computed(() => meter() !== undefined);
  const query = useQuery({
    queryKey: ["meterThresholds"],
    queryFn: async ({ signal }) =>
      readThresholds(
        await sources.fetchOperation({ operation: "getMeterThresholds", parameters: {} }, signal),
      ),
    enabled: isWanted,
    staleTime: Infinity,
  });
  return {
    thresholds: computed(() => query.data.value?.get(meter() ?? "") ?? []),
    isLoading: computed(() => isWanted.value && query.isPending.value),
    failureReason: computed(() => {
      const failure = query.error.value;
      if (!isWanted.value || failure === null) return undefined;
      return failure instanceof PanelLoadError
        ? failure.message
        : "Something went wrong loading them.";
    }),
    retry: () => void query.refetch(),
  };
}

/** The state of a meter's value by its thresholds, as the hub decides it: one that reaches a threshold is past it. */
export function stateOf(value: number, thresholds: Threshold[]): HealthState {
  let state: HealthState = "healthy";
  for (const threshold of thresholds) {
    if (value < threshold.value) continue;
    if (threshold.severity === "critical") return "critical";
    state = "warning";
  }
  return state;
}
