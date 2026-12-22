<script setup lang="ts">
import { ref } from "vue";

import EntryFrame from "../components/account/EntryFrame.vue";
import ActionButton from "../components/shared/ActionButton.vue";
import IconGlyph from "../components/shared/IconGlyph.vue";
import { useSession } from "../session/session";

/**
 * Shows while the app can't start, or can't show again (`PageCover`), since the hub doesn't say who is signed in,
 * with the `reason` as a sentence. The session tries again by itself.
 */
defineProps<{ reason: string }>();

const session = useSession();

const isRetrying = ref(false);
async function retry() {
  isRetrying.value = true;
  await session.check();
  isRetrying.value = false;
}
</script>

<template>
  <EntryFrame title="The hub isn't available">
    <p class="flex items-start gap-1.5 text-secondary text-warning">
      <IconGlyph name="alert" class="mt-0.5" />
      <span class="min-w-0 wrap-anywhere">{{ reason }}</span>
    </p>
    <p class="text-text-secondary">This page tries again every few seconds.</p>
    <div class="flex">
      <ActionButton
        variant="primary"
        :disabled-reason="isRetrying ? 'Trying again…' : undefined"
        @click="retry"
      >
        Retry
      </ActionButton>
    </div>
  </EntryFrame>
</template>
