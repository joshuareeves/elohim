<script setup lang="ts">
import { computed, ref } from "vue";
import { useRouter } from "vue-router";

import type { Panel } from "../../api/screen.gen";
import { PanelLoadError } from "../../screens/dataSources";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asText } from "../../screens/values";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import type { PanelStatus } from "../screen/PanelCard.vue";

/**
 * The header action panel: a button in the page header, labelled with the
 * panel's title. It runs a capability (`run`, from its binding) or links to
 * another page (its `action` option). An action that doesn't apply is shown
 * disabled with the reason (style guide §5): the reason the data gives, or
 * that its data is still loading or failed to load; when it failed, a Retry
 * beside it loads it again (`retry`). A failed run says why beside the
 * button; pressing it again retries.
 */
const properties = defineProps<{
  panel: Panel & { type: "headerAction" };
  data: unknown;
  status: PanelStatus;
  errorReason?: string;
  run?: (input: Record<string, unknown>) => Promise<unknown>;
  /** Why loading again can't help, as for a panel's Retry: it's disabled with it. */
  retryDisabledReason?: string;
}>();

defineEmits<{ retry: [] }>();

const router = useRouter();
const options = computed(() => optionsOf(properties.panel));
const running = ref(false);
const runError = ref<string>();

const disabledReason = computed(() => {
  if (properties.status === "loading") return "Checking whether this applies…";
  if (properties.status === "error")
    return `Couldn't check whether this applies. ${properties.errorReason ?? ""}`;
  if (running.value) return "Running…";
  const pointer = options.value.disabledReasonPointer;
  const reason =
    pointer === undefined ? undefined : asText(resolvePointer(properties.data, pointer));
  return reason === "" ? undefined : reason;
});

async function act() {
  if (options.value.action) {
    await router.push(options.value.action.to);
    return;
  }
  if (properties.run === undefined) return;
  running.value = true;
  runError.value = undefined;
  try {
    await properties.run({});
  } catch (runFailure) {
    if (runFailure instanceof PanelLoadError) runError.value = runFailure.message;
    else {
      // Not the hub's answer: a bug, for the console.
      console.error(runFailure);
      runError.value = "Something went wrong running it.";
    }
  } finally {
    running.value = false;
  }
}
</script>

<template>
  <span class="inline-flex items-center gap-2">
    <p v-if="runError" role="alert" class="flex items-center gap-1.5 text-secondary text-warning">
      <IconGlyph name="alert" />
      <span>Couldn't run {{ panel.title }}. {{ runError }}</span>
    </p>
    <ActionButton :disabled-reason="disabledReason" @click="act">{{ panel.title }}</ActionButton>
    <ActionButton
      v-if="status === 'error'"
      :aria-label="`Retry checking ${panel.title}`"
      :disabled-reason="retryDisabledReason"
      @click="$emit('retry')"
      >Retry</ActionButton
    >
  </span>
</template>
