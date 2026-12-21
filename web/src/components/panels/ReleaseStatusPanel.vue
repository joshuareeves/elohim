<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { releaseSummaryOf } from "../../hosts/releaseStatus";
import { formatMoment } from "../../screens/values";
import PanelCard from "../screen/PanelCard.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import NoValue from "../shared/NoValue.vue";
import PageBanner from "../shared/PageBanner.vue";

/**
 * The release status (internal), read-only: the hub's version and whether it
 * has the verified files of its release, which agents are installed and updated
 * from. A failure is a banner above it with the reason, and no button: the API
 * has nothing that starts a fetch. `data` is the API's release status.
 */
const properties = defineProps<{ panel: Panel; data: unknown }>();

const summary = computed(() => releaseSummaryOf(properties.data));
</script>

<template>
  <BannerRegion>
    <PageBanner
      v-if="summary.failure"
      severity="warning"
      :message="summary.failure.message"
      :detail="summary.failure.detail"
    />
  </BannerRegion>
  <PanelCard :title="panel.title" status="ready" framed>
    <dl class="flex flex-wrap gap-x-8 gap-y-3">
      <div class="min-w-0">
        <dt class="text-secondary font-medium text-text-secondary">Hub version</dt>
        <dd class="wrap-anywhere text-text">
          <template v-if="summary.version">{{ summary.version }}</template>
          <NoValue v-else />
        </dd>
      </div>
      <div class="min-w-0">
        <dt class="text-secondary font-medium text-text-secondary">Status</dt>
        <!-- A screen reader says how a fetch ends, which nobody asked for by a press here. -->
        <dd class="text-text">
          <span role="status">{{ summary.state }}</span>
        </dd>
      </div>
      <div v-if="summary.fetchedAt !== undefined" class="min-w-0">
        <dt class="text-secondary font-medium text-text-secondary">Fetched</dt>
        <dd class="text-text">{{ formatMoment(summary.fetchedAt) }}</dd>
      </div>
    </dl>
    <p v-if="summary.explanation" class="max-w-lg text-text-2">{{ summary.explanation }}</p>
  </PanelCard>
</template>
