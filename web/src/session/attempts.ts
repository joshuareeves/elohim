import type { components } from "../api/openapi.gen";
import { failureReason, fieldDetailsOf, isProblem } from "../screens/dataSources";
import { placeRefusal } from "../screens/fieldRefusals";

/** A wait that the hub answered with after too many failures. */
export interface AttemptWait {
  /** How long it was as it began. */
  seconds: number;
  /** Unix milliseconds. */
  endsAt: number;
  /** The address that the hub sees this browser at, at sign-in. */
  address?: string;
  /** Whether wrong codes are a reason for it: somebody else may know the password then. */
  isForCodes: boolean;
}

/**
 * Why an attempt to set the hub up, to sign in or to change something of the
 * account failed, by where its form says it: at its fields, by their names, or
 * under them.
 */
export type AttemptFailure =
  | { kind: "fields"; errors: ReadonlyMap<string, string> }
  | { kind: "wait"; wait: AttemptWait }
  | { kind: "text"; text: string };

/** What the hub answered to a request, or undefined where no answer came. */
export type HubAnswer = { status: number; data?: unknown; problem?: unknown } | undefined;

/** What a call of the API client resolves with, as far as `answerTo` reads it. */
interface ClientAnswer {
  data?: unknown;
  error?: unknown;
  response: Response;
}

/**
 * The hub's answer to `send`, or undefined if the hub couldn't be reached, took
 * longer than `timeoutMilliseconds`, or its answer couldn't be read. What was
 * asked may have been done all the same.
 */
export async function answerTo(
  timeoutMilliseconds: number,
  send: (signal: AbortSignal) => Promise<ClientAnswer>,
): Promise<HubAnswer> {
  try {
    const { data, error: problem, response } = await send(AbortSignal.timeout(timeoutMilliseconds));
    return { status: response.status, data, problem };
  } catch {
    // Which of the three it was makes no difference to what the user can do. The
    // browser's own tools show the request, and what became of it.
    return undefined;
  }
}

const UnreachableText = "Couldn't reach the hub.";
const BusyText = "The hub is busy. Try again in a few seconds.";

/** Why there's no answer that can be used, as a sentence. */
export function unusableReason(answer: HubAnswer): string {
  if (answer === undefined) return UnreachableText;
  return answer.status >= 400
    ? failureReason(answer.status, answer.problem)
    : "The hub answered in a shape the UI can't read.";
}

type SignedInUser = components["schemas"]["SignedInUser"];

/** Each role in words. A role the API gets fails the build until it has its word. */
export const RoleNames: Record<SignedInUser["role"], string> = {
  viewer: "Viewer",
  operator: "Operator",
  admin: "Admin",
};

type Permission = SignedInUser["permissions"][number];

/** Every permission. One the API gets fails the build until it's here. */
const KnownPermissions: Record<Permission, true> = {
  read: true,
  ownAccount: true,
  operateMachines: true,
  manageMachines: true,
  manageHub: true,
};

function isPermission(text: string): text is Permission {
  return Object.hasOwn(KnownPermissions, text);
}

/** Whether an answer, or a part of one, has fields to read. */
export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

/**
 * The user in the hub's answer, or undefined for one that can't be read. A
 * permission that this page doesn't know is left out: a hub that was updated
 * since the page was loaded may have new ones.
 */
export function readUser(data: unknown): SignedInUser | undefined {
  if (!isRecord(data)) return undefined;
  const { id, username, role, permissions } = data;
  if (
    typeof id !== "string" ||
    typeof username !== "string" ||
    typeof role !== "string" ||
    !Object.hasOwn(RoleNames, role) ||
    !Array.isArray(permissions)
  )
    return undefined;
  const knownPermissions: Permission[] = [];
  for (const permission of permissions as unknown[]) {
    if (typeof permission !== "string") return undefined;
    if (isPermission(permission)) knownPermissions.push(permission);
  }
  return { id, username, role: role as SignedInUser["role"], permissions: knownPermissions };
}

const WaitProblemType = "urn:elohim:problem:too-many-failures";
/** Only the characters of an IP address, so that no sentence or markup can show in its place. */
const AddressPattern = /^[0-9A-Fa-f:.]{2,45}$/;

/**
 * The wait in the hub's answer, which is a problem for an attempt that ran into it,
 * and a part of the step for one that would. Undefined for one that can't be read.
 */
export function readWait(wait: unknown): AttemptWait | undefined {
  if (!isRecord(wait)) return undefined;
  const { retryAfterSeconds: seconds, address, isForCodes } = wait;
  if (typeof seconds !== "number" || !Number.isSafeInteger(seconds) || seconds <= 0)
    return undefined;
  return {
    seconds,
    endsAt: Date.now() + seconds * 1000,
    address: typeof address === "string" && AddressPattern.test(address) ? address : undefined,
    isForCodes: isForCodes === true,
  };
}

/** Whether the hub had no place to check the password, which is its own word and not a proxy's. */
export function isHashingBusy(answer: HubAnswer): boolean {
  return answer?.status === 503 && isProblem(answer.problem);
}

/**
 * Whether nobody can tell if the hub did what it was asked: no answer came, or a 5xx,
 * which can be a proxy's for a hub whose answer got lost.
 */
export function isAnswerLost(answer: HubAnswer): boolean {
  return answer === undefined || (answer.status >= 500 && !isHashingBusy(answer));
}

/**
 * Why the hub refused an attempt, or why there's no answer to it. `fieldNames`
 * are the form's, as the API names them: what the hub says about another is
 * said under the form.
 */
export function attemptFailure(answer: HubAnswer, fieldNames: readonly string[]): AttemptFailure {
  if (
    answer?.status === 429 &&
    isRecord(answer.problem) &&
    answer.problem.type === WaitProblemType
  ) {
    const wait = readWait(answer.problem);
    if (wait !== undefined) return { kind: "wait", wait };
  }
  if (isHashingBusy(answer)) return { kind: "text", text: BusyText };
  if (answer?.status === 400) {
    const { atFields, elsewhere } = placeRefusal(fieldDetailsOf(answer.problem), fieldNames);
    if (atFields.size > 0) return { kind: "fields", errors: atFields };
    if (elsewhere.length > 0) return { kind: "text", text: elsewhere.join(" ") };
  }
  return { kind: "text", text: unusableReason(answer) };
}
