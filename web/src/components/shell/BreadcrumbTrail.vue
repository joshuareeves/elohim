<script lang="ts">
/** One step of the trail to an object. */
export interface Breadcrumb {
  label: string;
  /** Where the step links; absent on the last one, which is the current page. */
  to?: string;
}
</script>

<script setup lang="ts">
/** Section / list / object, on every object page. The last breadcrumb is the current page. */
defineProps<{ breadcrumbs: Breadcrumb[] }>();
</script>

<template>
  <nav aria-label="Breadcrumb">
    <ol class="flex flex-wrap items-center gap-2 text-secondary text-text-secondary">
      <li
        v-for="(breadcrumb, breadcrumbIndex) in breadcrumbs"
        :key="breadcrumbIndex"
        class="flex min-w-0 items-center gap-2"
      >
        <span v-if="breadcrumbIndex > 0" aria-hidden="true">/</span>
        <RouterLink
          v-if="breadcrumb.to !== undefined"
          :to="breadcrumb.to"
          class="text-link hover:text-link-hover hover:underline"
        >
          {{ breadcrumb.label }}
        </RouterLink>
        <span
          v-else
          :aria-current="breadcrumbIndex === breadcrumbs.length - 1 ? 'page' : undefined"
          class="min-w-0 wrap-anywhere text-text-2"
        >
          {{ breadcrumb.label }}
        </span>
      </li>
    </ol>
  </nav>
</template>
