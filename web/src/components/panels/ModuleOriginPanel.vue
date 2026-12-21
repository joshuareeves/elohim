<script setup lang="ts">
import { computed } from "vue";

import { moduleStateReasonText } from "../../hosts/moduleTexts";
import { ModulesSectionId } from "../../screens/modulePanels";
import ActionButton from "../shared/ActionButton.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import PageBanner from "../shared/PageBanner.vue";
import type { PanelStatus } from "../screen/PanelCard.vue";

/**
 * The panel that the hub puts first in a module's section (internal; docs/specs/m1/settings-screens.md,
 * "A module's panels say whose they are" and "A failed module's section says so"):
 * always that the section's panels come from a module of the host's agent and not
 * from Elohim, by the module's ID, whatever the list of modules says or whether
 * it can be read; and a banner while the module is failed, with the reason and a
 * link to the host's Modules, where it can be retried. Not unless the host is
 * known to be up (`isHostUp`), nor while the hub has the module's state from before
 * (`stale`): then it's only what the agent said last. `data` is the API's list
 * of the machine's modules.
 */
const properties = defineProps<{
  moduleId: string;
  data: unknown;
  status: PanelStatus;
  errorReason?: string;
  /** Why loading again can't help, as for a panel's Retry: it's disabled with it. */
  retryDisabledReason?: string;
  /** Whether the page's host is known to be up. */
  isHostUp?: boolean;
}>();

defineEmits<{ retry: [] }>();

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

const entry = computed(() => {
  if (!Array.isArray(properties.data)) return undefined;
  for (const listed of properties.data as unknown[])
    if (isRecord(listed) && listed.id === properties.moduleId) return listed;

  return undefined;
});

const failureReason = computed(() => {
  const module = entry.value;
  if (!properties.isHostUp || module === undefined) return undefined;
  if (module.state !== "failed" || module.stale === true) return undefined;
  return moduleStateReasonText(module.stateReason);
});
</script>

<template>
  <div class="flex flex-col gap-3" data-module-origin>
    <p class="flex items-start gap-2 text-text-2">
      <IconGlyph name="module" class="mt-0.5" />
      <span
        >These panels come from a module of this host's agent, not from Elohim itself. Its ID:
        <span class="font-mono text-text">{{ moduleId }}</span></span
      >
    </p>
    <p v-if="status === 'error'" class="flex flex-wrap items-center gap-2 text-warning">
      <IconGlyph name="alert" />
      <span>Couldn't check how the module is. {{ errorReason }}</span>
      <ActionButton :disabled-reason="retryDisabledReason" @click="$emit('retry')"
        >Retry</ActionButton
      >
    </p>
    <BannerRegion>
      <PageBanner
        v-if="failureReason !== undefined"
        severity="warning"
        message="The module has failed, so its panels can't show what it has now."
        :detail="failureReason"
      >
        <RouterLink
          :to="{ query: { section: ModulesSectionId } }"
          class="shrink-0 text-link hover:text-link-hover hover:underline"
          >Go to Modules</RouterLink
        >
      </PageBanner>
    </BannerRegion>
  </div>
</template>
