<script setup lang="ts">
import { computed } from "vue";
import { useRouter } from "vue-router";

import type { Panel } from "../../api/screen.gen";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asProblemState, asText } from "../../screens/values";
import BannerRegion from "../shared/BannerRegion.vue";
import PageBanner from "../shared/PageBanner.vue";

/**
 * The banner panel: a problem, in words, with its fix action (style guide
 * §5). Quiet when healthy: it shows only while the data holds a message.
 * The severity comes from the data where the declaration points to one,
 * else from the declaration (Warning by default). Its regions are there before
 * it, so that a screen reader says it when it comes: one that interrupts, for
 * what is down.
 */
const properties = defineProps<{ panel: Panel & { type: "banner" }; data: unknown }>();

const router = useRouter();
const options = computed(() => optionsOf(properties.panel));

const message = computed(() =>
  asText(resolvePointer(properties.data, options.value.messagePointer)),
);
const severity = computed(() => {
  const pointer = options.value.severityPointer;
  const fromData =
    pointer === undefined ? undefined : asProblemState(resolvePointer(properties.data, pointer));
  return fromData ?? options.value.severity ?? "warning";
});

function act() {
  if (options.value.action) void router.push(options.value.action.to);
}
</script>

<template>
  <BannerRegion is-assertive>
    <PageBanner
      v-if="message && severity === 'down'"
      :severity="severity"
      :message="message"
      :action-label="options.action?.label"
      @action="act"
    />
  </BannerRegion>
  <BannerRegion>
    <PageBanner
      v-if="message && severity !== 'down'"
      :severity="severity"
      :message="message"
      :action-label="options.action?.label"
      @action="act"
    />
  </BannerRegion>
</template>
