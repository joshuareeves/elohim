import { type ShallowRef, shallowReadonly, shallowRef, watch } from "vue";

import type { AttemptFailure, AttemptWait } from "../../session/attempts";

/**
 * What the hub said last of a step of signing in, with the wait that a code would run
 * into, if there is one: another object for each answer, so that a wait that is over is
 * noticed too.
 */
export interface StepAnswer {
  wait?: AttemptWait;
}

/** The wait that a form for codes shows without sending anything. */
export interface KnownWait {
  /** For the form's `knownWait`. */
  readonly wait: Readonly<ShallowRef<AttemptWait | undefined>>;
  /** Takes over what came of sending a code. */
  followAttempt(failure: AttemptFailure | undefined): void;
  /** Forgets a wait that is over, for a form that comes in place of the one that said so. */
  dropIfOver(): void;
}

/** How far the ends of the same wait can be apart, which each answer has in whole seconds from its arrival. */
const SameWaitMilliseconds = 5000;

/** Follows the wait in the hub's answers. Call it in the setup of the component that has the form. */
export function useKnownWait(lastAnswer: () => StepAnswer | undefined): KnownWait {
  const knownWait = shallowRef(lastAnswer()?.wait);

  watch(lastAnswer, (answer) => {
    const newWait = answer?.wait;
    const shownWait = knownWait.value;
    if (shownWait === undefined || shownWait.endsAt <= Date.now()) {
      if (newWait !== undefined) knownWait.value = newWait;
      return;
    }
    // The hub has forgotten it: the form says that trying again is possible now.
    if (newWait === undefined) knownWait.value = { ...shownWait, endsAt: Date.now() };
    // The same one stays, so that a screen reader doesn't say it again with each answer.
    else if (
      newWait.isForCodes !== shownWait.isForCodes ||
      Math.abs(newWait.endsAt - shownWait.endsAt) > SameWaitMilliseconds
    )
      knownWait.value = newWait;
  });

  return {
    wait: shallowReadonly(knownWait),
    followAttempt(failure) {
      knownWait.value = failure?.kind === "wait" ? failure.wait : undefined;
    },
    dropIfOver() {
      if (knownWait.value !== undefined && knownWait.value.endsAt <= Date.now())
        knownWait.value = undefined;
    },
  };
}
