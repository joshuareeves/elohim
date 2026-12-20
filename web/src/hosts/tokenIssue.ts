import { useQueryClient } from "@tanstack/vue-query";
import {
  computed,
  type ComputedRef,
  inject,
  type InjectionKey,
  onScopeDispose,
  provide,
  readonly,
  type Ref,
  ref,
} from "vue";

import { type Platform, useScreenDataSources } from "../screens/dataSources";
import { operationKey } from "../screens/operationQueries";
import { dropKeptBundle, keepBundle, type KeptBundle, keptBundleOf } from "./enrollment";

/** Issuing new tokens for the machine of one page: what its banner and its Settings share. */
export interface TokenIssue {
  machineId: string;
  /** What the page keeps of the last bundle it showed. */
  kept: ComputedRef<KeptBundle | undefined>;
  /** Whether the hub was asked, and hasn't answered yet. */
  isIssuing: Readonly<Ref<boolean>>;
  /**
   * Asks the hub for a new token for an agent on `platform`, and keeps its
   * bundle, made for `port`, which the banner then shows and takes the focus
   * to. The page then reads the machine again. An answer that comes after the
   * page was left keeps nothing. Rejects as `issueMachineToken` does.
   */
  issue: (platform: Platform, port: number) => Promise<void>;
}

const tokenIssueKey: InjectionKey<TokenIssue> = Symbol("tokenIssue");

/**
 * Makes `useTokenIssue` work in the panels below, for the machine of one page.
 * Give the component that calls it the machine's ID as its key. What the page
 * kept for the machine, bundle and all, is dropped once that component goes:
 * once the page is left.
 */
export function provideTokenIssue(screenId: string, machineId: string): void {
  const sources = useScreenDataSources();
  const queryClient = useQueryClient();
  const isIssuing = ref(false);
  let isPageLeft = false;

  async function issue(platform: Platform, port: number) {
    if (isIssuing.value) return;
    isIssuing.value = true;
    try {
      const issued = await sources.issueMachineToken(machineId, platform);
      if (isPageLeft) return;
      keepBundle({ ...issued, machineId }, port, platform, true);
    } finally {
      isIssuing.value = false;
    }
    // The machine's token isn't the one the page has.
    const queryKey = operationKey(screenId, {
      operation: "getMachine",
      parameters: { id: machineId },
    });
    await queryClient.invalidateQueries({ queryKey, exact: true });
  }

  onScopeDispose(() => {
    isPageLeft = true;
    dropKeptBundle(machineId);
  });
  provide(tokenIssueKey, {
    machineId,
    kept: computed(() => keptBundleOf(machineId)),
    isIssuing: readonly(isIssuing),
    issue,
  });
}

/** Issuing a new token for the machine of the page. The component has to be below one that called `provideTokenIssue`. */
export function useTokenIssue(): TokenIssue {
  const tokenIssue = inject(tokenIssueKey);
  if (tokenIssue === undefined) throw new Error("no page provides new tokens for its machine");
  return tokenIssue;
}
