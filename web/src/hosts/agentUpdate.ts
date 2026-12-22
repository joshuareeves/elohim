import { useQueryClient } from "@tanstack/vue-query";
import {
  computed,
  type ComputedRef,
  inject,
  type InjectionKey,
  provide,
  readonly,
  type Ref,
  ref,
  shallowRef,
  type ShallowRef,
  watch,
} from "vue";

import { PanelLoadError, useScreenDataSources } from "../screens/dataSources";
import { operationKey } from "../screens/operationQueries";
import { resolvePointer } from "../screens/pointer";
import { asMoment, asText } from "../screens/values";
import { useRoleReason } from "../session/permissions";
import { conditionOf, type Host } from "./host";
import { useNoUpdateReason } from "./hubRelease";

/** Whether the last update of a machine's agent failed and still counts. */
export function hasFailedUpdate(machine: unknown): boolean {
  return resolvePointer(machine, "/update/state") === "failed";
}

/**
 * When the update that goes on was asked for, in Unix milliseconds. While the
 * hub has no verified release, the machine has that only in its condition.
 */
export function updateStartedAt(machine: unknown): number | undefined {
  return (
    asMoment(resolvePointer(machine, "/update/startedAt")) ??
    asMoment(resolvePointer(conditionOf(machine, "updating"), "/since"))
  );
}

/** Asking the hub to update the agent of one machine: what the panels of its page share. */
interface UpdateRequests {
  screenId: string;
  /** Whether the dialog that asks the user is open. */
  isConfirming: Readonly<Ref<boolean>>;
  /** Whether the hub was asked, and what came of it isn't on the page yet. */
  isRequesting: Readonly<Ref<boolean>>;
  /** Why the hub refused the last request, until the next one. */
  refusal: Readonly<Ref<string | undefined>>;
  /** Opens the dialog. */
  ask: () => void;
  cancel: () => void;
  request: () => Promise<void>;
  /** Forgets the refusal, once it no longer says anything about the machine. */
  forgetRefusal: () => void;
  /** The header's button, once it's there: where the focus goes when what had it is gone. */
  button: ShallowRef<{ focus(): void } | null>;
}

const updateRequestsKey: InjectionKey<UpdateRequests> = Symbol("updateRequests");

/**
 * Makes `useAgentUpdate` work in the panels below, for the machine of one page.
 * Give the component that calls it the machine's ID as its key, so that a
 * request or a refusal never shows on another machine's page.
 */
export function provideAgentUpdate(screenId: string, machineId: string): void {
  const sources = useScreenDataSources();
  const queryClient = useQueryClient();
  const isConfirming = ref(false);
  const isRequesting = ref(false);
  const refusal = ref<string>();

  async function request() {
    isConfirming.value = false;
    if (isRequesting.value) return;
    isRequesting.value = true;
    refusal.value = undefined;
    try {
      await sources.requestMachineUpdate(machineId);
    } catch (requestError) {
      if (!(requestError instanceof PanelLoadError)) console.error(requestError);
      refusal.value =
        requestError instanceof PanelLoadError
          ? requestError.message
          : "Something went wrong asking the hub.";
    }
    // Taken or refused, the machine isn't as the page has it. The button waits for the answer.
    const queryKey = operationKey(screenId, {
      operation: "getMachine",
      parameters: { id: machineId },
    });
    await queryClient.invalidateQueries({ queryKey, exact: true });
    isRequesting.value = false;
  }

  provide(updateRequestsKey, {
    screenId,
    isConfirming: readonly(isConfirming),
    isRequesting: readonly(isRequesting),
    refusal: readonly(refusal),
    ask: () => {
      isConfirming.value = true;
    },
    cancel: () => {
      isConfirming.value = false;
    },
    request,
    forgetRefusal: () => {
      refusal.value = undefined;
    },
    button: shallowRef(null),
  });
}

/** What a panel needs to offer the update of its machine's agent. */
export interface AgentUpdate extends UpdateRequests {
  /** Why the agent can't be updated now, as a sentence; undefined if it can. */
  blockedReason: ComputedRef<string | undefined>;
}

/**
 * The update of the agent of the machine that a panel shows, given as the
 * API's and as `readHost` reads it: whether it can be started, and starting it.
 * `ask` opens the one dialog, which the header has. The component has to be
 * below one that called `provideAgentUpdate`.
 */
export function useAgentUpdate(machine: () => unknown, host: () => Host): AgentUpdate {
  const requests = inject(updateRequestsKey);
  if (requests === undefined) throw new Error("no page provides the update of its agent");

  const updateState = computed(() => resolvePointer(machine(), "/update/state"));
  const ownReason = computed(() => {
    if (host().update?.state === "updating") return "An update of this agent is in progress.";
    if (resolvePointer(machine(), "/state") !== "up") return "The host isn't up.";
    if (host().agentVersion === undefined) return "The version of the agent isn't known yet.";
    return undefined;
  });
  const isOffered = computed(
    () => updateState.value === "available" || updateState.value === "failed",
  );
  const noUpdateReason = useNoUpdateReason(
    requests.screenId,
    () => ownReason.value === undefined && !isOffered.value,
  );

  const machineReason = computed(
    () => ownReason.value ?? (isOffered.value ? undefined : noUpdateReason.value),
  );
  const roleReason = useRoleReason("operateMachines");
  const blockedReason = computed(() => {
    if (roleReason.value !== undefined) return roleReason.value;
    return requests.isRequesting.value
      ? "Asking the hub to update the agent…"
      : machineReason.value;
  });

  // A refusal is about how the machine was. The page learns of that right after
  // it, so it's once that has passed that the refusal is old.
  watch(machineReason, (_, earlierReason) => {
    if (earlierReason !== undefined) requests.forgetRefusal();
  });
  return { ...requests, blockedReason };
}

/** The version that an update which is offered would bring. */
export function offeredVersion(machine: unknown): string | undefined {
  return asText(resolvePointer(machine, "/update/targetVersion"));
}
