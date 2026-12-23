<script setup lang="ts">
import { computed, onBeforeUnmount } from "vue";

import ActionButton from "../shared/ActionButton.vue";
import CodeBlock from "../shared/CodeBlock.vue";

/**
 * New recovery codes, the only time that they show: with Copy and Download, until the
 * user chooses Continue. It asks for no confirmation; that they won't be shown again
 * stands above them. It depends on nothing around it, on the account page or while
 * signing in; the heading is the page's.
 */
const properties = defineProps<{ codes: readonly string[]; username: string }>();

defineEmits<{ continue: [] }>();

const FileName = "elohim-recovery-codes.txt";

const text = computed(() => properties.codes.join("\n"));

/** Where the browser finds the file. It leads to the codes only while they show anyway. */
let fileAddress: string | undefined;
function dropFile() {
  if (fileAddress !== undefined) URL.revokeObjectURL(fileAddress);
  fileAddress = undefined;
}
onBeforeUnmount(dropFile);

function download() {
  dropFile();
  const file = new Blob(
    [`Elohim recovery codes for ${properties.username}. Each works once.\n\n${text.value}\n`],
    { type: "text/plain" },
  );
  fileAddress = URL.createObjectURL(file);
  const link = document.createElement("a");
  link.href = fileAddress;
  link.download = FileName;
  link.click();
}
</script>

<template>
  <div class="flex flex-col gap-4">
    <p>
      Each of these signs you in once in place of a code from your authenticator app. Keep them
      where you can get at them without your phone.
      <span class="text-text"
        >They won't be shown again. If you lose them, you have to make new ones.</span
      >
    </p>
    <CodeBlock :text="text" label="recovery codes">
      <ActionButton aria-label="Download recovery codes" @click="download">Download</ActionButton>
    </CodeBlock>
    <div class="flex">
      <ActionButton variant="primary" @click="$emit('continue')">Continue</ActionButton>
    </div>
  </div>
</template>
