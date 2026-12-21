<script lang="ts">
import type { CountBadge } from "./NavigationRail.vue";

/** One entry of a page's section list; `id` is what the `section` query parameter holds. */
export interface Section {
  id: string;
  label: string;
  /** Sections with the same group sit under one small heading. The catalog defines groups; modules don't. */
  group?: string;
  badge?: CountBadge;
  /** The module whose section it is: its entry says so, since a module titles its section itself. */
  moduleId?: string;
}
</script>

<script setup lang="ts">
import { computed, useId } from "vue";

import { moduleOriginNote } from "../../screens/modulePanels";
import AppTooltip from "../shared/AppTooltip.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import CountBadgeView from "./CountBadgeView.vue";

/**
 * The vertical section list on the left of a page with sub-pages (never top
 * tabs). The current section lives in the `section` query parameter, so it
 * survives reloads and can be linked to. Use it even for a page with two sections.
 * A module's section has the module icon after its title, whose tooltip and
 * description say whose it is (docs/specs/m1/settings-screens.md, "A module's
 * panels say whose they are"); a long title is cut.
 */
const properties = defineProps<{ sections: Section[]; current: string }>();

interface SectionGroup {
  heading: string | undefined;
  sections: Section[];
}

// Groups appear in the order their first section does; ungrouped sections form one headingless group.
const groups = computed(() => {
  const byHeading = new Map<string, SectionGroup>();
  for (const section of properties.sections) {
    const key = section.group ?? "";
    let group = byHeading.get(key);
    if (group === undefined) {
      group = { heading: section.group, sections: [] };
      byHeading.set(key, group);
    }
    group.sections.push(section);
  }
  return [...byHeading.values()];
});

const notePrefix = useId();
</script>

<template>
  <nav aria-label="Sections" class="w-section-list shrink-0 bg-inset p-2 max-md:w-full">
    <div v-for="group in groups" :key="group.heading ?? ''" class="mb-3">
      <h2
        v-if="group.heading"
        class="px-3 py-1 text-badge font-medium uppercase tracking-[0.06em] text-text-secondary"
      >
        {{ group.heading }}
      </h2>
      <ul class="flex flex-col gap-0.5">
        <li v-for="section in group.sections" :key="section.id">
          <AppTooltip
            :text="section.moduleId === undefined ? '' : moduleOriginNote(section.moduleId)"
            :disabled="section.moduleId === undefined"
            side="right"
          >
            <RouterLink
              :to="{ query: { section: section.id } }"
              class="flex h-control items-center gap-2 rounded-card px-3 text-body hover:bg-hover"
              :class="section.id === current ? 'bg-selected text-text' : 'text-text-2'"
              :aria-current="section.id === current ? 'page' : undefined"
              :aria-describedby="
                section.moduleId === undefined ? undefined : `${notePrefix}-${section.id}`
              "
            >
              <span class="min-w-0 truncate">{{ section.label }}</span>
              <IconGlyph v-if="section.moduleId !== undefined" name="module" data-module-icon />
              <CountBadgeView v-if="section.badge" :badge="section.badge" class="ml-auto" />
            </RouterLink>
          </AppTooltip>
          <span
            v-if="section.moduleId !== undefined"
            :id="`${notePrefix}-${section.id}`"
            class="sr-only"
            >{{ moduleOriginNote(section.moduleId) }}</span
          >
        </li>
      </ul>
    </div>
  </nav>
</template>
