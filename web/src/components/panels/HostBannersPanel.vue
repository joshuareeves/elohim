<script setup lang="ts">
import { computed, useTemplateRef } from "vue";

import { useAgentUpdate } from "../../hosts/agentUpdate";
import { readHost } from "../../hosts/host";
import { readBanners } from "../../hosts/hostConditions";
import { useFocusHandover } from "../shared/focusHandover";
import PageBanner from "../shared/PageBanner.vue";

/**
 * What is wrong with a host's connection (internal): a banner for each such
 * condition (`readBanners`), and nothing at all without one. A failed update has
 * the fix in its banner, which asks first like the header's button. `data` is
 * the API's machine.
 */
const properties = defineProps<{ data: unknown }>();

const banners = computed(() => readBanners(properties.data));
const host = computed(() => readHost(properties.data));
const { blockedReason, ask, button } = useAgentUpdate(
  () => properties.data,
  () => host.value,
);

// The code of the one condition that the page itself can do something about.
const RetryableCode = "updateFailed";
const list = useTemplateRef("list");
useFocusHandover(
  () => banners.value.some(({ code }) => code === RetryableCode),
  () => list.value?.contains(document.activeElement) ?? false,
  () => button.value?.focus(),
);
</script>

<template>
  <div v-if="banners.length > 0" ref="list" class="flex flex-col gap-3">
    <PageBanner
      v-for="banner in banners"
      :key="banner.key"
      :severity="banner.severity"
      :message="banner.message"
      :detail="banner.detail"
      :action-label="banner.code === RetryableCode ? 'Retry' : undefined"
      :action-disabled-reason="blockedReason"
      @action="ask"
    />
  </div>
</template>
