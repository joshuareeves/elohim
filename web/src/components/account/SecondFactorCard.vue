<script setup lang="ts">
import { computed, nextTick, onScopeDispose, ref, shallowRef, useTemplateRef, watch } from "vue";

import type { AttemptFailure } from "../../session/attempts";
import type {
  AuthenticatorSetup,
  ChangeOutcome,
  CodeEntry,
  SecondFactor,
} from "../../session/secondFactor";
import { useSession } from "../../session/session";
import PanelCard from "../screen/PanelCard.vue";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import AccountForm, { type AccountField } from "./AccountForm.vue";
import AuthenticatorSetupForm from "./AuthenticatorSetupForm.vue";
import CodeForm from "./CodeForm.vue";
import RecoveryCodeList from "./RecoveryCodeList.vue";

/**
 * The second factor of the user who is signed in, on their account page: how it
 * stands, and what they can change. Each change goes through its steps in the card,
 * one after the other: the proof that it's the user, then for an authenticator its QR
 * code and first code, then any new recovery codes. The setup belongs to the session,
 * so a reload shows it again; the recovery codes are only here. What it reads goes
 * past the query cache, since the setup has a secret.
 */
defineProps<{ username: string }>();

const { secondFactor: operations } = useSession();

/** What needs a proof, by what the user wants to do. */
type Change = "turnOn" | "replace" | "renew" | "turnOff";

type Step =
  | { kind: "overview" }
  | { kind: "proof"; change: Change }
  | { kind: "setup"; setup: AuthenticatorSetup; isReplacement: boolean }
  | { kind: "recoveryCodes"; codes: string[]; note: string };

const secondFactor = shallowRef<SecondFactor>();
const loadFailure = ref<string>();
const step = shallowRef<Step>({ kind: "overview" });
/** What came of the last change, above the step. */
const note = shallowRef<{ text: string; isProblem: boolean }>();

const cardStatus = computed(() => {
  // The recovery codes show whatever became of reading how things stand by now.
  if (step.value.kind === "recoveryCodes" || secondFactor.value !== undefined) return "ready";
  return loadFailure.value === undefined ? "loading" : "error";
});

/** Whether the hub is at a change. It's made whatever the page does, so Cancel waits for it. */
const isChanging = ref(false);
const isCancelling = ref(false);
const cancelDisabledReason = computed(() => {
  if (isCancelling.value) return "Ending the setup…";
  return isChanging.value ? "Wait for the hub's answer first." : undefined;
});

const headingElement = useTemplateRef("headingElement");
/** Shows a step that the user went on to. One that begins with a field gives that the focus itself. */
async function goTo(nextStep: Step) {
  step.value = nextStep;
  await nextTick();
  if (nextStep.kind !== "proof") headingElement.value?.focus();
}

/** Reads how the second factor stands. The old state shows until then, but not after a failure. */
async function readState() {
  const read = await operations.read();
  secondFactor.value = read.isRead ? read.answer : undefined;
  loadFailure.value = read.isRead ? undefined : read.reason;
  return read.isRead ? read.answer : undefined;
}

/** Reads how it stands and what is being set up, and returns the step to show, or undefined after a failure. */
async function readStep(): Promise<Step | undefined> {
  const [state, setupRead] = await Promise.all([readState(), operations.readSetup()]);
  if (!setupRead.isRead) {
    secondFactor.value = undefined;
    loadFailure.value = setupRead.reason;
    return undefined;
  }
  if (state === undefined) return undefined;
  return setupRead.answer === undefined
    ? { kind: "overview" }
    : { kind: "setup", setup: setupRead.answer, isReplacement: state.isOn };
}

async function load() {
  const firstStep = await readStep();
  if (firstStep !== undefined) step.value = firstStep;
}
void load();

async function retry() {
  loadFailure.value = undefined;
  await goTo((await readStep()) ?? { kind: "overview" });
}

let setupTimer: ReturnType<typeof setTimeout> | undefined;
watch(step, (newStep) => {
  clearTimeout(setupTimer);
  if (newStep.kind !== "setup") return;
  setupTimer = setTimeout(() => {
    note.value = {
      text: "The time to set up the authenticator is over. Start again.",
      isProblem: true,
    };
    void goTo({ kind: "overview" });
  }, newStep.setup.endsAt - Date.now());
});
onScopeDispose(() => {
  clearTimeout(setupTimer);
});

function begin(change: Change) {
  note.value = undefined;
  void goTo({ kind: "proof", change });
}
function backToOverview() {
  void goTo({ kind: "overview" });
}

/** Ends the setup in the hub too: otherwise the next one at this browser could finish it after a reload. */
async function cancelSetup() {
  const cancelledStep = step.value;
  note.value = undefined;
  isCancelling.value = true;
  const failureReason = await operations.cancelSetup();
  if (failureReason === undefined) await readState();
  isCancelling.value = false;
  // Its time was over meanwhile, or the first code was faster: its recovery codes stay.
  if (step.value !== cancelledStep) return;
  if (failureReason === undefined) backToOverview();
  else {
    note.value = {
      text: `Couldn't end the setup, so it may still be open. ${failureReason}`,
      isProblem: true,
    };
  }
}

/**
 * Follows a change that was sent: `goOn` after a success. Where the card's state isn't
 * the hub's any more, it's read again. What the form has to say itself is returned to it.
 */
async function follow(
  sentChange: Promise<ChangeOutcome>,
  goOn: (recoveryCodes: string[]) => Promise<void>,
): Promise<AttemptFailure | undefined> {
  note.value = undefined;
  isChanging.value = true;
  try {
    const outcome = await sentChange;
    if (outcome.kind === "done") await goOn(outcome.recoveryCodes);
    else if (outcome.kind === "changed") {
      note.value = { text: outcome.text, isProblem: true };
      await goTo((await readStep()) ?? { kind: "overview" });
    } else return outcome;
    return undefined;
  } finally {
    isChanging.value = false;
  }
}

async function showSetup() {
  await goTo((await readStep()) ?? { kind: "overview" });
}

async function finish(text: string) {
  await readState();
  note.value = { text, isProblem: false };
  await goTo({ kind: "overview" });
}

async function showRecoveryCodes(codes: string[], codesNote: string) {
  await goTo({ kind: "recoveryCodes", codes, note: codesNote });
  // For the overview after them.
  void readState();
}

/** What sends the code that proves a change. */
function proofOf(change: Change) {
  return (entry: CodeEntry): Promise<AttemptFailure | undefined> => {
    switch (change) {
      case "renew":
        return follow(operations.renewRecoveryCodes(entry), (codes) =>
          showRecoveryCodes(codes, "Your old recovery codes don't work any more."),
        );
      case "turnOff":
        return follow(operations.turnOff(entry), () =>
          finish("Your second factor was turned off, and your other sessions were signed out."),
        );
      default:
        return follow(operations.startReplacing(entry), showSetup);
    }
  };
}

function provePassword(currentPassword: string) {
  return follow(operations.startTurningOn(currentPassword), showSetup);
}

/** What sends the first code of the authenticator that is being set up. */
function confirmationOf(isReplacement: boolean) {
  return (code: string): Promise<AttemptFailure | undefined> => {
    return follow(operations.confirm(code, isReplacement), (codes) =>
      isReplacement
        ? finish(
            "The new authenticator replaced the old one, and your other sessions were signed out. You can delete the old entry in the app.",
          )
        : showRecoveryCodes(
            codes,
            "Your second factor is on, and your other sessions were signed out.",
          ),
    );
  };
}

const PasswordFields: AccountField<"currentPassword">[] = [
  {
    name: "currentPassword",
    label: "Current password",
    type: "password",
    autocomplete: "current-password",
    emptyError: "Enter your current password.",
  },
];

/** What is said of each change: its button, what it does, and its proof. */
const ChangeTexts: Record<
  Change,
  { label: string; effect: string; proof: string; submitLabel: string; sendingLabel: string }
> = {
  turnOn: {
    label: "Turn on the second factor",
    effect:
      "Needs your current password and an authenticator app. Your other sessions are signed out.",
    proof: "First enter your current password.",
    submitLabel: "Continue",
    sendingLabel: "Checking the password…",
  },
  replace: {
    label: "Replace the authenticator",
    effect:
      "For a new phone or another app. Your recovery codes stay, and your other sessions are signed out.",
    proof:
      "First enter a code from the app that you have now, or a recovery code. The old authenticator works until the new one is set up.",
    submitLabel: "Continue",
    sendingLabel: "Checking the code…",
  },
  renew: {
    label: "Make new recovery codes",
    effect: "You get ten new ones, and the old ones stop working.",
    proof: "Enter a code from your authenticator app, or a recovery code.",
    submitLabel: "Make new recovery codes",
    sendingLabel: "Making new recovery codes…",
  },
  turnOff: {
    label: "Turn off the second factor",
    effect:
      "Your password alone signs you in then. Your recovery codes stop working, and your other sessions are signed out.",
    proof: "Enter a code from your authenticator app, or a recovery code.",
    submitLabel: "Turn off",
    sendingLabel: "Turning off the second factor…",
  },
};

const heading = computed(() => {
  switch (step.value.kind) {
    case "proof":
      return ChangeTexts[step.value.change].label;
    case "setup":
      return "Scan the QR code";
    case "recoveryCodes":
      return "Save your recovery codes";
    default:
      return `Your second factor is ${secondFactor.value?.isOn === true ? "on" : "off"}`;
  }
});

/** From this many recovery codes down, the card says that they're few. */
const FewRecoveryCodes = 3;

const recoveryCodesText = computed(() => {
  const count = secondFactor.value?.recoveryCodesLeft ?? 0;
  if (count === 0)
    return "You have no recovery codes left. Make new ones: without them you can't sign in if you lose your authenticator app.";
  const countText = `${String(count)} recovery ${count === 1 ? "code" : "codes"} left`;
  return count <= FewRecoveryCodes
    ? `You have only ${countText}. Make new ones before you run out.`
    : `You have ${countText}.`;
});

const changes = computed<Change[]>(() =>
  secondFactor.value?.isOn === true ? ["replace", "renew", "turnOff"] : ["turnOn"],
);
function disabledReason(change: Change): string | undefined {
  // In the hub's words, which refuses it too.
  return change === "turnOff" && secondFactor.value?.isRequired === true
    ? "Your role needs a second factor, so you can only replace it."
    : undefined;
}
</script>

<template>
  <PanelCard
    title="Second factor"
    :status="cardStatus"
    :error-reason="loadFailure"
    framed
    data-second-factor
    @retry="retry"
  >
    <h3 ref="headingElement" tabindex="-1" class="text-body font-medium text-text">
      {{ heading }}
    </h3>
    <!-- Always there, so that a screen reader says each note when it comes. -->
    <p role="status" class="flex items-start gap-1.5 empty:sr-only" data-change-note>
      <template v-if="note">
        <IconGlyph v-if="note.isProblem" name="alert" class="mt-0.5 text-warning" />
        <span class="min-w-0 wrap-anywhere" :class="note.isProblem ? 'text-warning' : ''">{{
          note.text
        }}</span>
      </template>
    </p>

    <template v-if="step.kind === 'overview'">
      <template v-if="secondFactor?.isOn">
        <p>
          Signing in takes a code from your authenticator app after the password. A recovery code
          works in its place, but only once.
        </p>
        <p data-recovery-codes-left>{{ recoveryCodesText }}</p>
        <p>Each of these changes needs a code from the app, or a recovery code.</p>
      </template>
      <p v-else>
        With a second factor, signing in takes a code from an authenticator app after the password,
        so that a stolen password alone isn't enough.
      </p>
      <ul class="flex max-w-2xl flex-col">
        <li
          v-for="change in changes"
          :key="change"
          class="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 border-t border-divider py-3 last:pb-0"
        >
          <p class="min-w-0 flex-1 basis-menu text-secondary text-text-secondary">
            {{ disabledReason(change) ?? ChangeTexts[change].effect }}
          </p>
          <ActionButton :disabled-reason="disabledReason(change)" @click="begin(change)">{{
            ChangeTexts[change].label
          }}</ActionButton>
        </li>
      </ul>
    </template>

    <div v-else-if="step.kind === 'proof'" class="flex max-w-lg flex-col gap-4">
      <p>{{ ChangeTexts[step.change].proof }}</p>
      <AccountForm
        v-if="step.change === 'turnOn'"
        :fields="PasswordFields"
        :submit-label="ChangeTexts.turnOn.submitLabel"
        :sending-label="ChangeTexts.turnOn.sendingLabel"
        :send="({ currentPassword }) => provePassword(currentPassword)"
        takes-focus
      >
        <!-- Says to a password manager whose password it is. -->
        <input
          type="text"
          name="username"
          autocomplete="username"
          :value="username"
          readonly
          hidden
        />
        <template #actions
          ><ActionButton :disabled-reason="cancelDisabledReason" @click="backToOverview"
            >Cancel</ActionButton
          ></template
        >
      </AccountForm>
      <CodeForm
        v-else
        :submit-label="ChangeTexts[step.change].submitLabel"
        :sending-label="ChangeTexts[step.change].sendingLabel"
        :send="proofOf(step.change)"
      >
        <ActionButton :disabled-reason="cancelDisabledReason" @click="backToOverview"
          >Cancel</ActionButton
        >
      </CodeForm>
    </div>

    <div v-else-if="step.kind === 'setup'" class="flex max-w-lg flex-col gap-4">
      <p>Scan it with your authenticator app, then enter the first code that the app shows.</p>
      <AuthenticatorSetupForm
        :setup="step.setup"
        :submit-label="ChangeTexts[step.isReplacement ? 'replace' : 'turnOn'].label"
        sending-label="Checking the code…"
        :send="confirmationOf(step.isReplacement)"
      >
        <ActionButton :disabled-reason="cancelDisabledReason" @click="cancelSetup"
          >Cancel</ActionButton
        >
      </AuthenticatorSetupForm>
    </div>

    <div v-else class="flex max-w-lg flex-col gap-4">
      <p>{{ step.note }}</p>
      <RecoveryCodeList :codes="step.codes" :username="username" @continue="backToOverview" />
    </div>
  </PanelCard>
</template>
