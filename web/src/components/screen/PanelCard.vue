<script lang="ts">
/** Where a panel's data is: still coming, failed to load, or here to show. */
export type PanelStatus = "loading" | "error" | "ready";
</script>

<script setup lang="ts">
import { useId } from "vue";

import { formatMoment } from "../../screens/values";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";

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
 * that panel's.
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
  }>(),
  {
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
    </component>
    <p class="text-text-2">Couldn't load. {{ errorReason }}</p>
    <ActionButton :disabled-reason="retryDisabledReason" @click="$emit('retry')"
      >Retry</ActionButton
    >
  </section>
  <!-- Not a named region: panels sit in the page's main landmark and are found by their
       headings, and a table panel's list is already a region of its own. -->
  <section
    v-else-if="status === 'ready' || !quietWhileLoading"
    class="flex flex-col gap-3"
    :class="framed ? 'h-full rounded-card border border-border bg-card p-4' : ''"
  >
    <h3 v-if="title && isDetail" class="text-body font-medium text-text">{{ title }}</h3>
    <h2 v-else-if="title" class="text-heading font-semibold text-text">
      {{ title }}
    </h2>
    <p v-if="status === 'loading'" role="status" class="text-text-secondary">Loading…</p>
    <template v-else>
      <div v-if="staleReason" class="flex flex-wrap items-center gap-2" data-stale>
        <p role="status" class="flex items-start gap-1.5 text-secondary text-text-secondary">
          <IconGlyph name="alert" class="mt-0.5 text-warning" />
          <span
            >Couldn't refresh, so this may be out of date.
            <template v-if="loadedAt !== undefined"
              >It's from {{ formatMoment(loadedAt) }}. </template
            >{{ staleReason }}</span
          >
        </p>
        <ActionButton @click="$emit('retry')">Retry</ActionButton>
      </div>
      <slot />
    </template>
  </section>
</template>
