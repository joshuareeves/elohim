<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";

import { moduleOfSection } from "../../screens/modulePanels";
import SectionList, { type Section } from "./SectionList.vue";

/**
 * The common page layout: a title (20px, the page's one h1) and, for pages
 * with sections, the section list beside the content. The default slot
 * receives the current section's id (the first one when the URL names none
 * or an unknown one, but see `keepsModuleSections`). Object pages fill `breadcrumbs` and replace the plain
 * title with their own header through `heading`. The title can take the focus
 * from code, as after signing in. In a narrow window the section
 * list stands above the content instead.
 */
const properties = defineProps<{
  title: string;
  sections?: Section[];
  /**
   * Whether a module's section that the URL names and that isn't listed now
   * stays the current one, with no entry marked, so that it comes back by
   * itself: on a page whose screen has modules' sections.
   */
  keepsModuleSections?: boolean;
}>();

const route = useRoute();

const currentSection = computed(() => {
  const sections = properties.sections ?? [];
  const requested = route.query.section;
  for (const section of sections) if (section.id === requested) return section.id;
  if (
    properties.keepsModuleSections &&
    typeof requested === "string" &&
    moduleOfSection(requested) !== undefined
  )
    return requested;

  return sections[0]?.id ?? "";
});
</script>

<template>
  <div class="flex min-h-full max-md:flex-col">
    <SectionList v-if="sections" :sections="sections" :current="currentSection" />
    <div class="min-w-0 flex-1 p-6">
      <slot name="breadcrumbs" />
      <slot name="heading">
        <h1
          tabindex="-1"
          class="text-title font-semibold text-text"
          :class="$slots.breadcrumbs ? 'mt-2' : ''"
        >
          {{ title }}
        </h1>
      </slot>
      <div class="mt-6 flex flex-col gap-6">
        <slot :current-section="currentSection" />
      </div>
    </div>
  </div>
</template>
