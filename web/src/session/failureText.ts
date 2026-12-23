import { computed, type ComputedRef, onScopeDispose, ref, type Ref, watch } from "vue";

import type { AttemptFailure, AttemptWait } from "./attempts";

const RetryNowText = "You can try again now.";

/** What a form says of a failure that is about no field of it. */
export interface FailureText {
  /** What shows, which counts a wait down. */
  shownText: ComputedRef<string | undefined>;
  /** What a screen reader says: of a wait only its start and its end. */
  announcedText: ComputedRef<string>;
  /** Whether nothing is in the way any more. */
  isWaitOver: ComputedRef<boolean>;
}

function formatCount(count: number, unit: string): string {
  return `${String(count)} ${unit}${count === 1 ? "" : "s"}`;
}

function formatWait(seconds: number): string {
  const minutes = Math.floor(seconds / 60);
  const remainingSeconds = seconds % 60;
  if (minutes === 0) return formatCount(remainingSeconds, "second");
  const wholeMinutes = formatCount(minutes, "minute");
  return remainingSeconds === 0
    ? wholeMinutes
    : `${wholeMinutes} ${formatCount(remainingSeconds, "second")}`;
}

function waitText(seconds: number, { address, isForCodes }: AttemptWait): string {
  const sentences = [
    isForCodes ? "Too many codes were wrong." : "Too many attempts have failed.",
    `Try again in ${formatWait(seconds)}.`,
  ];
  if (isForCodes) sentences.push("If you didn't enter them, somebody else may know your password.");
  if (address !== undefined) sentences.push(`The hub sees your address as ${address}.`);
  return sentences.join(" ");
}

/**
 * Puts a failed attempt in words, and counts its wait down by the clock, so
 * that a computer that slept meanwhile shows what is left. Call it in the
 * form's setup.
 */
export function useFailureText(failure: Readonly<Ref<AttemptFailure | undefined>>): FailureText {
  const wait = computed(() => (failure.value?.kind === "wait" ? failure.value.wait : undefined));
  const now = ref(Date.now());
  const secondsLeft = computed(() =>
    wait.value === undefined ? 0 : Math.max(0, Math.ceil((wait.value.endsAt - now.value) / 1000)),
  );
  const isWaitOver = computed(() => wait.value !== undefined && secondsLeft.value === 0);

  let clock: ReturnType<typeof setInterval> | undefined;
  function stopClock() {
    clearInterval(clock);
  }
  watch(wait, (newWait) => {
    stopClock();
    now.value = Date.now();
    if (newWait === undefined) return;
    clock = setInterval(() => {
      now.value = Date.now();
      if (isWaitOver.value) stopClock();
    }, 1000);
  });
  onScopeDispose(stopClock);

  const text = computed(() => (failure.value?.kind === "text" ? failure.value.text : undefined));
  return {
    shownText: computed(() => {
      if (wait.value === undefined) return text.value;
      return isWaitOver.value ? RetryNowText : waitText(secondsLeft.value, wait.value);
    }),
    announcedText: computed(() => {
      if (wait.value === undefined) return text.value ?? "";
      return isWaitOver.value ? RetryNowText : waitText(wait.value.seconds, wait.value);
    }),
    isWaitOver,
  };
}
