import type { Client } from "openapi-fetch";

import type { components, paths } from "../api/openapi.gen";
import {
  answerTo,
  type AttemptFailure,
  attemptFailure,
  type HubAnswer,
  isAnswerLost,
  isRecord,
  unusableReason,
} from "./attempts";

/** Which kind of code the user typed, and the code: from the authenticator app, or a recovery code. */
export type CodeEntry = { code: string } | { recoveryCode: string };

/** How the user's second factor stands. */
export type SecondFactor = components["schemas"]["SecondFactor"];

/**
 * An authenticator that is being set up. It has the secret: keep it in the component
 * that shows it, never in the query cache or anywhere else that outlives that.
 */
export interface AuthenticatorSetup {
  /** The secret as text, for an app that can't read the QR code. */
  key: string;
  /** The rows of the QR code: 1 is a dark module, 0 a light one. */
  qrCode: string[];
  /** What the app calls the entry, beside the issuer Elohim. */
  accountName: string;
  /** Until when the first code can be entered, in Unix milliseconds. */
  endsAt: number;
}

/** What the hub said to a question, or why there is no usable answer, as a sentence. */
export type ReadAnswer<TAnswer> =
  { isRead: true; answer: TAnswer } | { isRead: false; reason: string };

/**
 * What came of an attempt to change the second factor. "changed" says that the page
 * shows it in a state that isn't the hub's any more, or may not be: read it again, and
 * show the text with it.
 */
export type ChangeOutcome =
  { kind: "done"; recoveryCodes: string[] } | { kind: "changed"; text: string } | AttemptFailure;

/** What the user can do about their second factor (docs/specs/m2/second-factor.md, "The account page"). */
export interface SecondFactorOperations {
  /**
   * How the second factor stands now, past any cache. Read it as the card comes and
   * after each change, whose outcome doesn't have it.
   */
  read(): Promise<ReadAnswer<SecondFactor>>;
  /** The authenticator that this session is setting up, or undefined if it's setting none up. */
  readSetup(): Promise<ReadAnswer<AuthenticatorSetup | undefined>>;
  /** Starts setting up the first authenticator, which `readSetup` then has. */
  startTurningOn(currentPassword: string): Promise<ChangeOutcome>;
  /** Starts setting up another authenticator. The old one stays valid until `confirm`. */
  startReplacing(entry: CodeEntry): Promise<ChangeOutcome>;
  /**
   * Confirms the authenticator that is being set up with its first code. The recovery
   * codes in the outcome are the only copy, and there are none if it replaced another.
   */
  confirm(code: string, isReplacement: boolean): Promise<ChangeOutcome>;
  /**
   * Ends the session's setup in the hub, so that nobody at this browser can confirm it
   * any more. Resolves with undefined once there is none, also if a first code was
   * faster (`read` tells), or with why it may still be open, as a sentence.
   */
  cancelSetup(): Promise<string | undefined>;
  /** Makes new recovery codes, whose only copy is in the outcome. */
  renewRecoveryCodes(entry: CodeEntry): Promise<ChangeOutcome>;
  /**
   * Turns the second factor off, which cancels the recovery codes and ends the user's
   * other sessions. The hub refuses it to a user whose role needs one: offer it only
   * while `isRequired` is false. If the answer gets lost, the outcome is "changed",
   * since the second factor may be off.
   */
  turnOff(entry: CodeEntry): Promise<ChangeOutcome>;
}

/** For what the hub answers at once: it has no password or code to check. */
const PlainTimeoutMilliseconds = 10_000;
/** The hub may have other passwords to check first. */
const ChangeTimeoutMilliseconds = 30_000;

const CodeFields = ["code", "recoveryCode"];

const LostStartText =
  "The hub's answer got lost, so the setup may have started. If no QR code shows, start again.";
const LostTurningOnText =
  "The hub's answer got lost, so your second factor may be on. If it is, make new recovery codes here: the first ones can't be shown again.";
const LostReplacementText =
  "The hub's answer got lost, so the new authenticator may have replaced the old one. If it has, only codes from the new one work.";
const LostRenewalText =
  "The hub's answer got lost, so your old recovery codes may not work any more. Make new ones again.";
const LostTurningOffText = "The hub's answer got lost, so your second factor may be off.";

/** Whether it's a list of texts, such as the recovery codes in an answer. */
export function isTextList(value: unknown): value is string[] {
  if (!Array.isArray(value)) return false;
  for (const item of value as unknown[]) if (typeof item !== "string") return false;
  return true;
}

function readSecondFactor(data: unknown): SecondFactor | undefined {
  if (!isRecord(data)) return undefined;
  const { isOn, isRequired, recoveryCodesLeft } = data;
  return typeof isOn === "boolean" &&
    typeof isRequired === "boolean" &&
    typeof recoveryCodesLeft === "number"
    ? { isOn, isRequired, recoveryCodesLeft }
    : undefined;
}

/** The setup in the hub's answer to a question from `askedAt`, from which its time counts. */
export function readAuthenticatorSetup(
  data: unknown,
  askedAt: number,
): AuthenticatorSetup | undefined {
  if (!isRecord(data)) return undefined;
  const { key, qrCode, accountName, remainingSeconds } = data;
  return typeof key === "string" &&
    isTextList(qrCode) &&
    typeof accountName === "string" &&
    typeof remainingSeconds === "number"
    ? { key, qrCode, accountName, endsAt: askedAt + remainingSeconds * 1000 }
    : undefined;
}

/** Why a change failed, for a form with `fieldNames`. A 409 says that the hub's state isn't what the page shows. */
function changeFailure(answer: HubAnswer, fieldNames: readonly string[]): ChangeOutcome {
  if (answer?.status !== 409) return attemptFailure(answer, fieldNames);
  const detail = isRecord(answer.problem) ? answer.problem.detail : undefined;
  return { kind: "changed", text: typeof detail === "string" ? detail : unusableReason(answer) };
}

/** What came of starting a setup, which may be open in the hub if the answer got lost. */
function startOutcome(answer: HubAnswer, fieldNames: readonly string[]): ChangeOutcome {
  if (answer?.status === 204) return { kind: "done", recoveryCodes: [] };
  return isAnswerLost(answer)
    ? { kind: "changed", text: LostStartText }
    : changeFailure(answer, fieldNames);
}

/** What came of a change that takes a code. `lostText` says what may have happened if the answer got lost. */
function changeOutcome(answer: HubAnswer, lostText: string): ChangeOutcome {
  if (answer?.status === 204) return { kind: "done", recoveryCodes: [] };
  if (answer?.status === 200 && isRecord(answer.data)) {
    const { recoveryCodes } = answer.data;
    if (isTextList(recoveryCodes)) return { kind: "done", recoveryCodes };
  }
  return answer?.status === 200 || isAnswerLost(answer)
    ? { kind: "changed", text: lostText }
    : changeFailure(answer, CodeFields);
}

/** Makes the operations, over the client of the session that they belong to. */
export function createSecondFactorOperations(client: Client<paths>): SecondFactorOperations {
  return {
    async read() {
      const answer = await answerTo(PlainTimeoutMilliseconds, (signal) =>
        client.GET("/api/v1/account/second-factor", { signal }),
      );
      const secondFactor = answer?.status === 200 ? readSecondFactor(answer.data) : undefined;
      return secondFactor === undefined
        ? { isRead: false, reason: unusableReason(answer) }
        : { isRead: true, answer: secondFactor };
    },
    async readSetup() {
      const askedAt = Date.now();
      const answer = await answerTo(PlainTimeoutMilliseconds, (signal) =>
        client.GET("/api/v1/account/second-factor/setup", { signal }),
      );
      if (answer?.status === 200 && isRecord(answer.data)) {
        const { current } = answer.data;
        const setup = readAuthenticatorSetup(current, askedAt);
        if (setup !== undefined || current === undefined) return { isRead: true, answer: setup };
      }
      return { isRead: false, reason: unusableReason(answer) };
    },
    async startTurningOn(currentPassword) {
      const answer = await answerTo(ChangeTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/account/second-factor/turn-on", { body: { currentPassword }, signal }),
      );
      return startOutcome(answer, ["currentPassword"]);
    },
    async startReplacing(entry) {
      const answer = await answerTo(ChangeTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/account/second-factor/replace", { body: entry, signal }),
      );
      return startOutcome(answer, CodeFields);
    },
    async confirm(code, isReplacement) {
      const answer = await answerTo(ChangeTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/account/second-factor/setup/code", { body: { code }, signal }),
      );
      return changeOutcome(answer, isReplacement ? LostReplacementText : LostTurningOnText);
    },
    async cancelSetup() {
      const answer = await answerTo(PlainTimeoutMilliseconds, (signal) =>
        client.DELETE("/api/v1/account/second-factor/setup", { signal }),
      );
      return answer?.status === 204 ? undefined : unusableReason(answer);
    },
    async renewRecoveryCodes(entry) {
      const answer = await answerTo(ChangeTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/account/second-factor/recovery-codes", { body: entry, signal }),
      );
      return changeOutcome(answer, LostRenewalText);
    },
    async turnOff(entry) {
      const answer = await answerTo(ChangeTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/account/second-factor/turn-off", { body: entry, signal }),
      );
      return changeOutcome(answer, LostTurningOffText);
    },
  };
}
