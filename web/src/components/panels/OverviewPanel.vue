<script setup lang="ts">
import { AddHostAction, NoHostsMessage } from "../../hosts/addHost";
import { MetricsUnavailableMessage } from "../../hosts/metricsUnavailable";
import type { Overview } from "../../hosts/overview";
import HostCounts from "../overview/HostCounts.vue";
import HotSpots from "../overview/HotSpots.vue";
import ProblemList from "../overview/ProblemList.vue";
import PanelCard from "../screen/PanelCard.vue";
import ActionLink from "../shared/ActionLink.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import PageBanner from "../shared/PageBanner.vue";

/**
 * The overview panel (internal): the fleet summed up in three cards, the
 * hosts counted by state, what needs attention, and the hot spots. They are
 * one panel, since they're one answer of the hub: they load, fail and go out
 * of date together. The hot spots stand beside the list of what needs
 * attention, so a long one doesn't push them out of sight, and below it where
 * there's no room for both or nothing on the list. Without hosts there's only
 * the way to add one: "nothing needs attention" would be a false calm.
 */
defineProps<{ overview: Overview }>();
</script>

<template>
  <div v-if="overview.hostCount === 0" class="flex flex-col items-start gap-3">
    <p class="text-text-secondary">{{ NoHostsMessage }}</p>
    <ActionLink :to="AddHostAction.to">
      <IconGlyph name="plus" />
      {{ AddHostAction.label }}
    </ActionLink>
  </div>
  <template v-else>
    <BannerRegion>
      <PageBanner
        v-if="overview.isMetricsUnavailable"
        severity="warning"
        :message="MetricsUnavailableMessage"
      />
    </BannerRegion>
    <div class="@container">
      <div
        class="grid gap-3"
        :class="overview.problems.length > 0 ? '@3xl:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]' : ''"
      >
        <div class="col-span-full min-w-0">
          <PanelCard title="Hosts" status="ready" framed>
            <HostCounts :host-count="overview.hostCount" :counts="overview.counts" />
          </PanelCard>
        </div>
        <div class="min-w-0">
          <PanelCard title="Needs attention" status="ready" framed>
            <ProblemList
              :problems="overview.problems"
              :is-metrics-unavailable="overview.isMetricsUnavailable"
            />
          </PanelCard>
        </div>
        <!-- As high as its content, however long the list beside it is. -->
        <div class="min-w-0 self-start">
          <PanelCard title="Hot spots" status="ready" framed>
            <HotSpots :hot-spots="overview.hotSpots" />
          </PanelCard>
        </div>
      </div>
    </div>
  </template>
</template>
