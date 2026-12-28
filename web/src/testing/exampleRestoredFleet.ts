import type { components } from "../api/openapi.gen";
import { exampleMachine, NeverConnected, NoAnswer, notUp } from "../fixtures/exampleMachines";

type Machine = components["schemas"]["Machine"];
type NoticeAnswer = components["schemas"]["CurrentRestoreNotice"];

/** The API's notice about a restore of the backup of 20 December, unless `changes` say otherwise. */
export function exampleRestoreNotice(
  changes: { id?: string; isReplacedData?: boolean } = {},
): NoticeAnswer {
  const { id = "firstrestore", isReplacedData = false } = changes;
  return { current: { id, restored: { dataFrom: "2026-12-20T18:40:00Z", isReplacedData } } };
}

/** What a host answers with that got its certificate after the time that the hub was restored to. */
const refusedSinceRestore: Partial<Machine> = {
  ...notUp("down", {
    code: "certificateNewerThanRestore",
    severity: "down",
    reason: "The agent's certificate is newer than the one the restored hub knows.",
  }),
  state: "certificateRejected",
  isAwaitedSinceRestore: true,
};
/** What a host has whose agent hasn't answered since the restore. */
const silentSinceRestore: Partial<Machine> = {
  ...notUp("down", NoAnswer),
  isAwaitedSinceRestore: true,
};
/** What a host has that was waiting for its agent in the backup. */
const unenrolledInBackup: Partial<Machine> = {
  ...notUp("down", {
    code: "tokenExpired",
    severity: "down",
    reason: "The enrollment token ran out before an agent used it.",
  }),
  ...NeverConnected,
  state: "tokenExpired",
  tokenState: "used",
  isAwaitedSinceRestore: true,
};

/** What such a host has once it got a new token, until its agent comes. */
const withNewToken: Partial<Machine> = {
  ...notUp("informational", {
    code: "waitingForAgent",
    severity: "informational",
    reason: "The hub waits for an agent to enroll with the token.",
  }),
  ...NeverConnected,
  state: "awaitingEnrollment",
  tokenState: "usable",
  isAwaitedSinceRestore: true,
};

function hostNamed(name: string, changes: Partial<Machine> = {}): Machine {
  return exampleMachine({ id: `example-${name}`, displayName: name, ...changes });
}

/** A host whose agent the hub refuses since the restore. */
export const refusedHost = (name: string) => hostNamed(name, refusedSinceRestore);
/** A host whose agent hasn't answered since the restore. */
export const silentHost = (name: string) => hostNamed(name, silentSinceRestore);
/** A host that was still waiting for its agent in the backup. */
export const unenrolledHost = (name: string) => hostNamed(name, unenrolledInBackup);
/** A host that was still waiting for its agent in the backup, and has a new token since. */
export const hostWithNewToken = (name: string) => hostNamed(name, withNewToken);
/** A host whose agent is back. */
export const returnedHost = (name: string) => hostNamed(name);
