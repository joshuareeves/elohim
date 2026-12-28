<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from "vue";

import ActionButton from "./ActionButton.vue";
import IconGlyph from "./IconGlyph.vue";

/**
 * Read-only text in Roboto Mono (code, bundles, results) with a Copy button.
 * `label` names the block for assistive technology and the button ("Copy
 * bundle"). The copy is confirmed in words beside the button. The copy is
 * always exact; text holding characters that don't show (control and format
 * characters other than tab and line endings: bidi, zero-width, tags...;
 * separators, Hangul fillers, variation selectors) is flagged, since what's
 * pasted could differ from what was read. The slot is for another way to take the
 * text along, beside Copy.
 */
const properties = defineProps<{ text: string; label: string }>();

// Characters that change or hide what text says without showing: controls
// (Cc) but tab and newline, format characters (Cf: zero-width, bidi, soft
// hyphen, tags...), line and paragraph separators, and the invisible letters
// and marks the categories miss: Hangul fillers and variation selectors.
const HiddenCategories =
  /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\u115F\u1160\u3164\uFFA0\u180B-\u180D\u180F\uFE00-\uFE0F\u{E0100}-\u{E01EF}]/u;

/**
 * How many characters of the text don't show. Tab and newline show as what
 * they are, and so does a carriage return right before a newline: a CRLF
 * line ending.
 */
const hiddenCount = computed(() => {
  const characters = Array.from(properties.text);
  let count = 0;
  for (const [characterIndex, character] of characters.entries()) {
    if (character === "\t" || character === "\n") continue;
    if (character === "\r" && characters[characterIndex + 1] === "\n") continue;
    if (HiddenCategories.test(character)) count += 1;
  }
  return count;
});

const hiddenNotice = computed(() => {
  const hiddenDescription =
    hiddenCount.value === 1
      ? "a character that doesn't show"
      : `${String(hiddenCount.value)} characters that don't show`;
  return `This text holds ${hiddenDescription}, so what you copy differs from what you read. Check it before you use it.`;
});

const copyMessage = ref("");
let clearMessageTimer: ReturnType<typeof setTimeout> | undefined;

async function copy() {
  try {
    await navigator.clipboard.writeText(properties.text);
    copyMessage.value = "Copied.";
  } catch {
    // The browser refused (no permission, or the page isn't focused): the
    // text is still there to select by hand.
    copyMessage.value = "Couldn't copy: select the text and copy it instead.";
  }
  clearTimeout(clearMessageTimer);
  clearMessageTimer = setTimeout(() => {
    copyMessage.value = "";
  }, 4000);
}

onBeforeUnmount(() => {
  clearTimeout(clearMessageTimer);
});
</script>

<template>
  <div class="flex flex-col gap-2">
    <p
      v-if="hiddenCount > 0"
      class="flex items-start gap-1.5 text-secondary text-warning"
      data-hidden-characters
    >
      <IconGlyph name="alert" class="mt-0.5" />
      <span>{{ hiddenNotice }}</span>
    </p>
    <pre
      :aria-label="label"
      tabindex="0"
      class="max-h-code overflow-auto rounded-control border border-border bg-inset p-3 font-mono text-secondary text-text-2"
    ><code>{{ text }}</code></pre>
    <div class="flex items-center gap-2">
      <ActionButton :aria-label="`Copy ${label}`" @click="copy">Copy</ActionButton>
      <slot />
      <span class="text-secondary text-text-secondary" aria-live="polite">{{ copyMessage }}</span>
    </div>
  </div>
</template>
