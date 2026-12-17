<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { itemLinkPath } from "../../screens/links";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asProblemState, asText } from "../../screens/values";
import { AttentionRank, StateTextClass, StateTintClass } from "../shared/healthState";
import HostChip from "../shared/HostChip.vue";
import { asIdentityColor } from "../shared/identity";
import StateLabel from "../shared/StateLabel.vue";

/**
 * The Needs attention panel (internal): every problem in the data, worst
 * first, each tinted, its state in words, its reason, and its host's chip
 * linking to the host. Items that aren't a problem (no down, critical or
 * warning severity) are left out: quiet when healthy.
 */
const properties = defineProps<{ panel: Panel & { type: "needsAttention" }; data: unknown }>();

const options = computed(() => optionsOf(properties.panel));

const problems = computed(() => {
  const items: unknown[] = Array.isArray(properties.data) ? properties.data : [];
  const shown = [];
  for (const [itemIndex, item] of items.entries()) {
    const severity = asProblemState(resolvePointer(item, options.value.severityPointer));
    const reason = asText(resolvePointer(item, options.value.reasonPointer));
    if (severity === undefined || reason === undefined) continue;
    const host = options.value.host;
    shown.push({
      key: `${String(itemIndex)}-${reason}`,
      severity,
      reason,
      hostName: asText(resolvePointer(item, host.namePointer)),
      hostColor:
        host.colorPointer === undefined
          ? undefined
          : asIdentityColor(resolvePointer(item, host.colorPointer)),
      link: options.value.link ? itemLinkPath(options.value.link, item) : undefined,
    });
  }
  shown.sort((first, second) => AttentionRank[first.severity] - AttentionRank[second.severity]);
  return shown;
});
</script>

<template>
  <p v-if="problems.length === 0" class="text-text-secondary">
    {{ options.emptyMessage ?? "Nothing needs attention." }}
  </p>
  <ul v-else class="flex flex-col gap-2">
    <li
      v-for="problem in problems"
      :key="problem.key"
      class="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-card border px-3 py-2"
      :class="StateTintClass[problem.severity]"
    >
      <StateLabel :state="problem.severity" />
      <span class="min-w-0 flex-1" :class="StateTextClass[problem.severity]">{{
        problem.reason
      }}</span>
      <HostChip
        v-if="problem.hostName"
        :name="problem.hostName"
        :color="problem.hostColor"
        :to="problem.link"
      />
    </li>
  </ul>
</template>
