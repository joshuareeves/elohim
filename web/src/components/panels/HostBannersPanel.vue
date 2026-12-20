<script setup lang="ts">
import { computed, useTemplateRef } from "vue";

import { useAgentUpdate } from "../../hosts/agentUpdate";
import { readHost } from "../../hosts/host";
import { type HostBanner, readBanners } from "../../hosts/hostConditions";
import { useFocusHandover } from "../shared/focusHandover";
import BannerRegion from "../shared/BannerRegion.vue";
import PageBanner from "../shared/PageBanner.vue";

/**
 * What is wrong with a host's connection (internal): a banner for each such
 * condition (`readBanners`), and nothing to see without one. A failed update has
 * the fix in its banner, which asks first like the header's button. `data` is
 * the API's machine. Its regions are there before any banner, so that a screen
 * reader says each that comes: one that interrupts for what is down, and one
 * for the rest, which come after those in the hub's order.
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
const bannersByRegion = computed(() => {
  const byRegion = { down: [] as HostBanner[], others: [] as HostBanner[] };
  for (const banner of banners.value)
    byRegion[banner.severity === "down" ? "down" : "others"].push(banner);
  return byRegion;
});
const downRegion = useTemplateRef("downRegion");
const othersRegion = useTemplateRef("othersRegion");
function holdsFocus(region: { $el: unknown } | null): boolean {
  return region?.$el instanceof HTMLElement && region.$el.contains(document.activeElement);
}
useFocusHandover(
  () => banners.value.some(({ code }) => code === RetryableCode),
  () => holdsFocus(downRegion.value) || holdsFocus(othersRegion.value),
  () => button.value?.focus(),
);
</script>

<template>
  <BannerRegion ref="downRegion" is-assertive>
    <PageBanner
      v-for="banner in bannersByRegion.down"
      :key="banner.key"
      :severity="banner.severity"
      :message="banner.message"
      :detail="banner.detail"
    />
  </BannerRegion>
  <BannerRegion ref="othersRegion">
    <PageBanner
      v-for="banner in bannersByRegion.others"
      :key="banner.key"
      :severity="banner.severity"
      :message="banner.message"
      :detail="banner.detail"
      :action-label="banner.code === RetryableCode ? 'Retry' : undefined"
      :action-disabled-reason="blockedReason"
      @action="ask"
    />
  </BannerRegion>
</template>
