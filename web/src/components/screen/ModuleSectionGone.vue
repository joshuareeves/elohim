<script setup lang="ts">
import { useTemplateRef } from "vue";

import { ModulesSectionId } from "../../screens/modulePanels";

/**
 * What takes the place of a module's section that the page asks for and the hub
 * doesn't serve now (docs/specs/m1/settings-screens.md, "The section being
 * looked at goes away"): that it isn't there, why that can be, and a link to the
 * host's Modules. The address stays, so the section comes back by itself once
 * the hub serves it again. Its message can take the focus from code, for when
 * what had it went with the section.
 */
defineProps<{ moduleId: string }>();

const message = useTemplateRef("message");
defineExpose({
  /** Moves the focus to the message. */
  focus: () => message.value?.focus(),
});
</script>

<template>
  <div class="flex max-w-dialog flex-col gap-2" data-module-section-gone>
    <p ref="message" tabindex="-1" class="text-text">
      The section of the module <span class="font-mono">{{ moduleId }}</span> isn't on this page
      now.
    </p>
    <p class="text-text-2">
      That happens when the module is disabled on this host, when developer mode is turned off, or
      when the hub has restarted and this host's agent hasn't said yet which modules it has. The
      section comes back by itself once the module's panels are there again.
    </p>
    <p>
      <RouterLink
        :to="{ query: { section: ModulesSectionId } }"
        class="text-link hover:text-link-hover hover:underline"
        >Go to Modules</RouterLink
      >
    </p>
  </div>
</template>
