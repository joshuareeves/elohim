<script setup lang="ts">
import { useTemplateRef } from "vue";

import type { CreateAction } from "../../lists/listModel";
import { useRoleReason } from "../../session/permissions";
import ActionButton from "./ActionButton.vue";
import ActionLink from "./ActionLink.vue";
import { useFocusHandover } from "./focusHandover";
import IconGlyph from "./IconGlyph.vue";

/**
 * The link to the page that creates something, such as + Add host. For a user
 * whose role doesn't allow that it's a disabled button that says so, since a
 * link can't be disabled. The focus stays on it when the role changes.
 */
const properties = defineProps<{ action: CreateAction }>();

const roleReason = useRoleReason(() => properties.action.permission);

const frame = useTemplateRef<HTMLElement>("frame");
const hasFocus = () => frame.value?.contains(document.activeElement) === true;
const focusControl = () => frame.value?.querySelector<HTMLElement>("a, button")?.focus();
useFocusHandover(() => roleReason.value === undefined, hasFocus, focusControl);
useFocusHandover(() => roleReason.value !== undefined, hasFocus, focusControl);
</script>

<template>
  <span ref="frame" class="inline-flex">
    <ActionLink v-if="roleReason === undefined" :to="action.to">
      <IconGlyph name="plus" />
      {{ action.label }}
    </ActionLink>
    <ActionButton v-else variant="primary" :disabled-reason="roleReason">
      <IconGlyph name="plus" />
      {{ action.label }}
    </ActionButton>
  </span>
</template>
