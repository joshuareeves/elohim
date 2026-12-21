<script lang="ts">
/** Where a panel's data is: still coming, failed to load, or here to show. */
export type PanelStatus = "loading" | "error" | "ready";
</script>

<script setup lang="ts">
import { useId } from "vue";

import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import ModuleChip from "../shared/ModuleChip.vue";
import StaleNotice from "./StaleNotice.vue";

/**
 * The frame every grid panel shares: its title, and its loading and error
 * states, so each looks and behaves the same whatever the type. A panel that
 * fails to load shows the Warning tint, its title in Warning text with ⚠, the
 * reason as a sentence and Retry: it's Elohim's view that's impaired, not a
 * confirmed outage (style guide §5). The default slot is the ready panel,
 * which shows its own empty state. `framed` puts the panel on a card; lists,
 * strips and banners bring their own. `quietWhileLoading` shows nothing
 * until the data is in, for panels that are usually absent (banners).
 * `staleReason` says why a loaded panel couldn't refresh, quietly, above
 * what it still shows and with when that is from (`loadedAt`), with a Retry
 * (capability panels don't refetch by themselves): the error state is for a
 * panel with nothing to show.
 * `isDetail` is for a chart in another panel's card: its heading is one under
 * that panel's. `moduleId` names the module that a card outside the module's own
 * section is from, in its heading (`ModuleChip`), whatever state it's in.
 */
withDefaults(
  defineProps<{
    title?: string;
    status: PanelStatus;
    errorReason?: string;
    framed: boolean;
    quietWhileLoading?: boolean;
    /** Why trying again can't help (the page's address lacks what the panel needs): Retry is disabled with it. */
    retryDisabledReason?: string;
    staleReason?: string;
    /** When what the panel shows was loaded, in Unix milliseconds. */
    loadedAt?: number;
    isDetail?: boolean;
    moduleId?: string;
  }>(),
  {
    moduleId: undefined,
    title: undefined,
    errorReason: undefined,
    quietWhileLoading: false,
    retryDisabledReason: undefined,
    staleReason: undefined,
    loadedAt: undefined,
  },
);

defineEmits<{ retry: [] }>();

const headingId = useId();
</script>

<template>
  <section
    v-if="status === 'error'"
    role="alert"
    :aria-labelledby="headingId"
    class="flex h-full flex-col items-start gap-2 rounded-card border border-warning-border bg-warning-tint p-4"
  >
    <component
      :is="isDetail ? 'h3' : 'h2'"
      :id="headingId"
      class="flex items-center gap-2 font-semibold text-warning"
      :class="isDetail ? 'text-body' : 'text-heading'"
    >
      <IconGlyph name="alert" />
      {{ title ?? "This panel" }}
      <ModuleChip v-if="moduleId" :module-id="moduleId" class="font-normal" />
    </component>
    <p class="text-text-2">Couldn't load. {{ errorReason }}</p>
    <ActionButton :disabled-reason="retryDisabledReason" @click="$emit('retry')"
      >Retry</ActionButton
    >
  </section>
  <!-- Not a named region: panels sit in the page's main landmark and are found by their
       headings, and a table panel's list is already a region of its own. One that has nothing
       but what is out of the layout (live regions without text yet, text for screen readers
       only) stays out of it too: a box there would add a gap. -->
  <section
    v-else-if="status === 'ready' || !quietWhileLoading"
    class="flex flex-col gap-3 empty:hidden [&:not(:has(>:not(.sr-only,:empty)))]:absolute"
    :class="framed ? 'h-full rounded-card border border-border bg-card p-4' : ''"
  >
    <h3 v-if="title && isDetail" class="text-body font-medium text-text">{{ title }}</h3>
    <h2
      v-else-if="title && moduleId"
      class="flex flex-wrap items-center gap-x-2 gap-y-1 text-heading font-semibold text-text"
    >
      {{ title }}
      <ModuleChip :module-id="moduleId" class="font-normal" />
    </h2>
    <h2 v-else-if="title" class="text-heading font-semibold text-text">
      {{ title }}
    </h2>
    <ModuleChip v-else-if="moduleId" :module-id="moduleId" class="self-start" />
    <p v-if="status === 'loading'" role="status" class="text-text-secondary">Loading…</p>
    <template v-else>
      <StaleNotice
        v-if="staleReason"
        :reason="staleReason"
        :loaded-at="loadedAt"
        @retry="$emit('retry')"
      />
      <slot />
    </template>
  </section>
</template>
