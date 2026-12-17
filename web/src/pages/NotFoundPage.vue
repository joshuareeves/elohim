<script setup lang="ts">
import PageFrame from "../components/shell/PageFrame.vue";

/** Shown for any route the app does not know, inside the shell so the nav stays usable. */
</script>

<template>
  <PageFrame title="Page not found">
    <p>There is nothing at this address.</p>
    <p>
      <RouterLink to="/" class="text-link hover:text-link-hover hover:underline"
        >Go to the overview</RouterLink
      >
    </p>
  </PageFrame>
</template>
