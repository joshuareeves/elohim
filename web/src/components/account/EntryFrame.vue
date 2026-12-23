<script setup lang="ts">
import { onMounted, useTemplateRef } from "vue";

import IconGlyph from "../shared/IconGlyph.vue";
import { useDocumentTitle } from "../shell/documentTitle";

/**
 * The frame of every page outside the app shell, which shows while nobody is
 * signed in (style guide §5): a strip with the logo and the name, and the page's
 * title and form beside it. In a narrow window the strip is a bar above them.
 * The browser tab is named after the title, never after the page behind. The title
 * takes the focus on a page that has something to read before its first field.
 */
const properties = defineProps<{ title: string; titleTakesFocus?: boolean }>();

useDocumentTitle(() => properties.title);

const titleElement = useTemplateRef("titleElement");
onMounted(() => {
  if (properties.titleTakesFocus) titleElement.value?.focus();
});
</script>

<template>
  <div class="flex h-full max-md:flex-col">
    <header
      class="flex w-2/5 shrink-0 items-center justify-center gap-3 border-r border-divider bg-rail p-6 text-text max-md:w-full max-md:justify-start max-md:gap-2 max-md:border-r-0 max-md:border-b max-md:px-6 max-md:py-3"
    >
      <IconGlyph name="cube" class="size-8 max-md:size-4" />
      <span class="text-title font-semibold max-md:text-heading">Elohim</span>
    </header>
    <main class="flex min-w-0 flex-1 overflow-y-auto p-6">
      <!-- Its margins centre it, and unlike the flex box's own alignment keep its top in reach. -->
      <div class="m-auto flex w-full max-w-entry-form flex-col gap-4 max-md:mt-0">
        <h1 ref="titleElement" tabindex="-1" class="text-title font-semibold text-text">
          {{ title }}
        </h1>
        <slot />
      </div>
    </main>
  </div>
</template>
