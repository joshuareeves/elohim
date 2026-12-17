<script setup lang="ts">
import { computed } from "vue";

import { useLiveChannel } from "../../live/liveChannel";
import IconGlyph from "../shared/IconGlyph.vue";

/**
 * The quiet sign that live updates have stopped: while the live channel is
 * reconnecting and something on screen follows it, a small note in the
 * corner says so in words. It's Elohim's own view that's impaired, so it
 * takes Warning's ⚠ beside neutral text (style guide §2, §5), and it's never
 * a banner: what's on screen is still there, only not updating. It goes as
 * soon as the channel is live again (every subscription answered), when the
 * panels start their refetches; or when nothing on screen follows a topic.
 */
const live = useLiveChannel();

const shown = computed(() => live.state.value === "reconnecting" && live.followedCount.value > 0);
</script>

<template>
  <!-- The live region is always there, so its note is announced when it appears. -->
  <div role="status" class="pointer-events-none fixed bottom-4 right-4">
    <p
      v-if="shown"
      class="flex items-center gap-1.5 rounded-control border border-border bg-card px-3 py-2 text-secondary text-text-2 shadow-floating"
      data-live-indicator
    >
      <IconGlyph name="alert" class="text-warning" />
      Live updates paused. Reconnecting…
    </p>
  </div>
</template>
