import type { components } from "../api/openapi.gen";

type Schemas = components["schemas"];

// What the API's codes about modules mean, in words
// (docs/specs/m1/settings-screens.md, "Reasons, refusals and failures in
// words"). Each table has every code that the API has, so a new one fails the
// build until it has its words. They say "host", and what to do where there's
// something.

const AgentLogHasDetails = "The agent's log has the details.";

/** Why a module is in its state (the API's `MachineModuleStateReason`), and what to do. */
export const ModuleStateReasonTexts: Record<Schemas["MachineModuleStateReason"], string> = {
  declarationInvalid:
    "The module runs, but none of its panels is shown: what it declares of them isn't valid.",
  configInvalid:
    "Its stored settings don't fit this version of the module. Correct them and save them.",
  describeInvalid:
    "What the module says of itself isn't valid, so it can't be used. That's a fault of the module.",
  panicked: `The module stopped on a fault of its own (a panic). ${AgentLogHasDetails}`,
  timedOut: `The module didn't answer in time, so the agent stopped it. ${AgentLogHasDetails}`,
  crashed: `The module stopped by itself. ${AgentLogHasDetails}`,
  configRefused: "The module refused its settings. Correct them and save them.",
  exited: "The module's process ended. The agent keeps trying to start it again.",
  handshakeFailed:
    "The module's process couldn't be started, or the agent couldn't talk to it. The agent keeps trying.",
  versionMismatch:
    "The module speaks no version of the module protocol that this host's agent does. Update the agent or the module.",
  other: `The agent gave a reason that Elohim doesn't know. ${AgentLogHasDetails}`,
};

/** A reason from the API in words; one from a newer hub reads as `other`. */
export function moduleStateReasonText(reason: unknown): string {
  return typeof reason === "string" && Object.hasOwn(ModuleStateReasonTexts, reason)
    ? ModuleStateReasonTexts[reason as Schemas["MachineModuleStateReason"]]
    : ModuleStateReasonTexts.other;
}

/** Why the hub won't do something with a module now (409, the API's `ModuleProblemCode`). */
export const ModuleRefusalTexts: Record<Schemas["ModuleProblemCode"], string> = {
  machineNotUp: "The host isn't up. Try again once it is.",
  moduleNotReported:
    "The host's agent doesn't report this module now. If it has only just connected, try again in a moment.",
  moduleNotAvailable: "The module can't run on this host.",
  developerModeOff:
    "The module is offered only in developer mode, which is off. It's turned on in Settings.",
  moduleDisabled: "The module isn't enabled on this host. It's enabled in the host's Modules.",
  moduleNotApplied:
    "The host's agent hasn't applied the module's latest settings yet. Try again in a moment.",
  unknownCapability:
    "The module doesn't offer this now: its agent may have changed since the page was read.",
};

/**
 * How a call of a capability failed on its way or at the agent (502, the API's
 * `CapabilityProblemCode`), and whether the module may have done some or all of
 * it all the same.
 */
export const CapabilityFailureTexts: Record<
  Schemas["CapabilityProblemCode"],
  { text: string; mayHaveRun: boolean }
> = {
  moduleFailed: {
    text: `The module failed, or answered with an error. ${AgentLogHasDetails}`,
    mayHaveRun: true,
  },
  resultInvalid: {
    text: "The module ran, but its answer isn't in the form that it declares or has text that can't be shown, so it isn't shown.",
    mayHaveRun: false,
  },
  resultTooLarge: {
    text: "The module ran, but its answer is over 256 KiB, so it isn't shown.",
    mayHaveRun: false,
  },
  agentRefused: {
    text: `The host's agent refused the call. ${AgentLogHasDetails}`,
    mayHaveRun: false,
  },
  connectionLost: {
    text: "The connection to the host's agent was lost during the call.",
    mayHaveRun: true,
  },
};
