<script setup lang="ts">
import { computed, ref } from "vue";
import { useRouter } from "vue-router";

import type { Panel } from "../../api/screen.gen";
import { formatRunDuration } from "../../screens/capabilityResults";
import {
  type CapabilityAnswer,
  CapabilityRunError,
  PanelLoadError,
} from "../../screens/dataSources";
import { moduleOriginNote } from "../../screens/modulePanels";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asText } from "../../screens/values";
import { useRoleReason } from "../../session/permissions";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import type { PanelStatus } from "../screen/PanelCard.vue";

/**
 * The header action panel: a button in the page header, labelled with the
 * panel's title. It runs a capability (`run`, from its binding) with an empty
 * input, or links to another page (its `action` option). An action that doesn't
 * apply is shown disabled with the reason (style guide §5): the user's role,
 * which doesn't matter for a link, the reason the data gives,
 * `runBlockedReason`, or that its data is still loading or failed to load; when
 * it failed, a Retry beside it loads it again (`retry`). While it
 * runs, and after, a status beside the button says how it went, "Done in 23 ms"
 * or why it failed, until the next press, which is the only way it runs
 * again. The title is cut there as on the button, so a module's can't draw
 * over the header. A module's (`moduleId`) says whose it is in its tooltip.
 */
const properties = defineProps<{
  panel: Panel & { type: "headerAction" };
  data: unknown;
  status: PanelStatus;
  errorReason?: string;
  run?: (input: Record<string, unknown>) => Promise<CapabilityAnswer>;
  /** Why running it can't work now, such as a host that isn't up. */
  runBlockedReason?: string;
  /** Why loading again can't help, as for a panel's Retry: it's disabled with it. */
  retryDisabledReason?: string;
  moduleId?: string;
}>();

defineEmits<{ retry: [] }>();

const router = useRouter();
const options = computed(() => optionsOf(properties.panel));
const running = ref(false);
/** How the last run went, until the next press: how long it took, or why it failed. */
const outcome = ref<{ text: string; isFailure: boolean }>();

// Also for a capability that only reads: the declaration doesn't say which do.
const roleReason = useRoleReason("operateMachines");
const disabledReason = computed(() => {
  if (options.value.action === undefined && roleReason.value !== undefined) return roleReason.value;
  if (properties.status === "loading") return "Checking whether this applies…";
  if (properties.status === "error")
    return `Couldn't check whether this applies. ${properties.errorReason ?? ""}`;
  if (running.value) return "Running…";
  if (properties.runBlockedReason !== undefined) return properties.runBlockedReason;
  const pointer = options.value.disabledReasonPointer;
  const reason =
    pointer === undefined ? undefined : asText(resolvePointer(properties.data, pointer));
  return reason === "" ? undefined : reason;
});

const note = computed(() =>
  properties.moduleId === undefined ? undefined : moduleOriginNote(properties.moduleId),
);

function failureText(runFailure: unknown): string {
  if (!(runFailure instanceof PanelLoadError)) {
    // Not the hub's answer: a bug, for the console.
    console.error(runFailure);
    return "Something went wrong running it.";
  }
  const mayHaveRun = runFailure instanceof CapabilityRunError && runFailure.mayHaveRun;
  return mayHaveRun ? `${runFailure.message} It may have run.` : runFailure.message;
}

async function act() {
  if (options.value.action) {
    await router.push(options.value.action.to);
    return;
  }
  if (properties.run === undefined) return;
  running.value = true;
  outcome.value = undefined;
  try {
    const { durationMilliseconds } = await properties.run({});
    outcome.value = {
      text: `Done in ${formatRunDuration(durationMilliseconds)}`,
      isFailure: false,
    };
  } catch (runFailure) {
    outcome.value = { text: failureText(runFailure), isFailure: true };
  } finally {
    running.value = false;
  }
}
</script>

<template>
  <span class="inline-flex max-w-full items-center gap-2">
    <!-- Always there, so that a screen reader says how a run went. Empty, it's out of the layout. -->
    <p
      role="status"
      class="flex min-w-0 items-center gap-1.5 text-secondary wrap-anywhere empty:sr-only"
      :class="outcome?.isFailure ? 'text-warning' : 'text-text-secondary'"
    >
      <template v-if="running">Running…</template>
      <template v-else-if="outcome?.isFailure"
        ><IconGlyph name="alert" /><span
          >Couldn't run
          <span class="inline-block max-w-cell truncate align-bottom">{{
            panel.title ?? "it"
          }}</span>. {{ outcome.text }}</span
        ></template
      >
      <span v-else-if="outcome">{{ outcome.text }}</span>
    </p>
    <ActionButton :disabled-reason="disabledReason" :note="note" @click="act"
      ><span class="max-w-cell truncate">{{ panel.title }}</span></ActionButton
    >
    <ActionButton
      v-if="status === 'error'"
      :aria-label="`Retry checking ${panel.title}`"
      :disabled-reason="retryDisabledReason"
      @click="$emit('retry')"
      >Retry</ActionButton
    >
  </span>
</template>
