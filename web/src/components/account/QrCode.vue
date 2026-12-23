<script setup lang="ts">
import { computed } from "vue";

/**
 * A QR code for the camera of a phone, drawn as an SVG from the hub's `rows`: 1 is a
 * dark module and 0 a light one. It's dark on light whatever the theme, since not
 * every app reads the reverse, and has the margin of four modules that the standard
 * asks for.
 */
const properties = defineProps<{ rows: readonly string[]; label: string }>();

const MarginModules = 4;
/** Whole pixels, so that all modules are the same size. */
const ModulePixels = 5;

const sizeInModules = computed(() => properties.rows.length + 2 * MarginModules);

/** One rectangle for each run of dark modules in a row. */
const darkPath = computed(() => {
  const parts: string[] = [];
  for (const [rowIndex, row] of properties.rows.entries()) {
    for (const run of row.matchAll(/1+/g)) {
      const start = `M${String(run.index + MarginModules)} ${String(rowIndex + MarginModules)}`;
      const length = String(run[0].length);
      parts.push(`${start}h${length}v1h-${length}z`);
    }
  }
  return parts.join("");
});
</script>

<template>
  <svg
    role="img"
    :aria-label="label"
    :viewBox="`0 0 ${String(sizeInModules)} ${String(sizeInModules)}`"
    :width="sizeInModules * ModulePixels"
    :height="sizeInModules * ModulePixels"
    class="h-auto max-w-full"
    shape-rendering="crispEdges"
  >
    <rect width="100%" height="100%" class="fill-qr-tile" />
    <path :d="darkPath" class="fill-qr-module" />
  </svg>
</template>
