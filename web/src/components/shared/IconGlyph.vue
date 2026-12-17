<script setup lang="ts">
/** Simple line icons (style guide §6): no emoji, currentColor so the surrounding token colors them. */
export type IconName =
  | "overview"
  | "hosts"
  | "settings"
  | "host"
  | "search"
  | "close"
  | "table"
  | "tiles"
  | "sort"
  | "view"
  | "plus"
  | "chevron-left"
  | "chevron-right"
  | "alert"
  | "cube";

defineProps<{ name: IconName }>();

const Paths: Record<IconName, string> = {
  overview: "M4 4h7v7H4zM13 4h7v4h-7zM13 10h7v10h-7zM4 13h7v7H4z",
  hosts: "M4 5h16v5H4zM4 14h16v5H4zM7 7.5h.01M7 16.5h.01",
  settings: "M4 7h9M17 7h3M4 17h3M11 17h9M15 4v6M9 14v6",
  host: "M4 5h16v14H4zM8 19v2M16 19v2M8 9h8",
  search: "M11 4a7 7 0 1 0 0 14 7 7 0 0 0 0-14zM16 16l4 4",
  close: "M6 6l12 12M18 6L6 18",
  table: "M4 5h16v14H4zM4 10h16M4 15h16",
  tiles: "M4 4h7v7H4zM13 4h7v7h-7zM4 13h7v7H4zM13 13h7v7h-7z",
  sort: "M8 5v14M8 19l-3-3M8 19l3-3M16 19V5M16 5l-3 3M16 5l3 3",
  view: "M4 12s3-6 8-6 8 6 8 6-3 6-8 6-8-6-8-6zM12 9.5a2.5 2.5 0 1 0 0 5 2.5 2.5 0 0 0 0-5z",
  plus: "M12 5v14M5 12h14",
  "chevron-left": "M15 5l-7 7 7 7",
  "chevron-right": "M9 5l7 7-7 7",
  alert: "M12 4l9 16H3zM12 10v4M12 17h.01",
  cube: "M12 3l8 4.5v9L12 21l-8-4.5v-9zM12 12l8-4.5M12 12L4 7.5M12 12v9",
};
</script>

<template>
  <svg
    class="size-4 shrink-0"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-width="1.75"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
    focusable="false"
  >
    <path :d="Paths[name]" />
  </svg>
</template>
