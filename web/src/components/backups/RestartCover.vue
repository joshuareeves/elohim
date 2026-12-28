<script setup lang="ts">
import { onScopeDispose, ref } from "vue";

import { useSession } from "../../session/session";
import EntryFrame from "../account/EntryFrame.vue";
import PageCover from "../shell/PageCover.vue";

/**
 * Covers the app while the hub restarts for a restore: every request fails then, which
 * is no error. It asks who is signed in until the hub answers, which after a restore ends
 * on the sign-in page. Take it away once the hub answers with its data as it was.
 */
const session = useSession();

const AskIntervalMilliseconds = 2000;
const UsualLimitMilliseconds = 120_000;

let timer: ReturnType<typeof setTimeout> | undefined;
let isGone = false;
async function ask() {
  await session.check();
  if (!isGone) timer = setTimeout(() => void ask(), AskIntervalMilliseconds);
}
void ask();

const takesLong = ref(false);
const limitTimer = setTimeout(() => {
  takesLong.value = true;
}, UsualLimitMilliseconds);

onScopeDispose(() => {
  isGone = true;
  clearTimeout(timer);
  clearTimeout(limitTimer);
});
</script>

<template>
  <PageCover>
    <!-- The title has the focus for screen readers. It comes by itself, without a key or a
         click, so a frame around it would look like a field. -->
    <EntryFrame title="The hub is restarting…" title-takes-focus class="[&_h1]:outline-none">
      <p>It's putting the restored data in place. The sign-in page shows here once that's done.</p>
      <!-- Always there, so that a screen reader says the text when it comes. -->
      <div role="status" class="flex flex-col gap-4 empty:sr-only">
        <template v-if="takesLong">
          <p>This takes longer than usual. Look at the hub's log for the reason.</p>
          <p>
            If your browser warned you about the hub's certificate before, reload this page: the
            restored hub can have another certificate, which the browser refuses until then.
          </p>
        </template>
      </div>
    </EntryFrame>
  </PageCover>
</template>
