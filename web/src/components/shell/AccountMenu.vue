<script setup lang="ts">
import { PopoverClose, PopoverContent, PopoverPortal, PopoverRoot, PopoverTrigger } from "reka-ui";

import { RoleNames } from "../../session/attempts";
import type { SignedInUser } from "../../session/session";
import AppTooltip from "../shared/AppTooltip.vue";
import IconGlyph from "../shared/IconGlyph.vue";

/**
 * Who is signed in, at the bottom of the nav rail: an icon, with the name and
 * the role beside it while the rail is `expanded`. It opens a menu with both,
 * the way to the user's account, and signing out. A popover, as
 * `DisclosureMenu` is.
 */
defineProps<{ user: SignedInUser; expanded: boolean }>();

defineEmits<{ signOut: [] }>();

const EntryClass =
  "flex h-control w-full items-center rounded-control px-2 text-body text-text-2 hover:bg-hover hover:text-text";
</script>

<template>
  <PopoverRoot>
    <AppTooltip :text="`Account: ${user.username}`" side="right" :disabled="expanded">
      <PopoverTrigger
        class="flex items-center gap-3 rounded-card px-3 text-left text-text-secondary hover:bg-hover hover:text-text data-[state=open]:bg-selected data-[state=open]:text-text"
        :class="expanded ? 'py-1.5' : 'h-control'"
      >
        <IconGlyph name="person" class="size-4" />
        <span class="sr-only">Account:</span>
        <span :class="expanded ? 'min-w-0' : 'sr-only'">
          <span class="block truncate text-body font-medium">{{ user.username }}</span>
          <span class="block text-secondary">{{ RoleNames[user.role] }}</span>
        </span>
      </PopoverTrigger>
    </AppTooltip>
    <PopoverPortal>
      <PopoverContent
        side="right"
        align="end"
        :side-offset="8"
        :collision-padding="8"
        aria-label="Account"
        class="z-40 flex w-menu flex-col gap-1 rounded-card border border-border bg-card p-2 shadow-floating"
      >
        <div class="border-b border-divider px-2 pb-2 pt-1">
          <p class="text-body font-medium wrap-anywhere text-text">{{ user.username }}</p>
          <p class="text-secondary text-text-secondary">{{ RoleNames[user.role] }}</p>
        </div>
        <PopoverClose as-child>
          <RouterLink to="/account" :class="EntryClass">Your account</RouterLink>
        </PopoverClose>
        <PopoverClose as-child>
          <button type="button" :class="EntryClass" @click="$emit('signOut')">Sign out</button>
        </PopoverClose>
      </PopoverContent>
    </PopoverPortal>
  </PopoverRoot>
</template>
