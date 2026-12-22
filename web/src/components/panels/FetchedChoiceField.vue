<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed, onScopeDispose, shallowReactive, watch } from "vue";

import type { FetchedChoices } from "../../api/screen.gen";
import { useLiveChannel } from "../../live/liveChannel";
import { PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { type OperationAnswer, operationKey } from "../../screens/operationQueries";
import { resolvePointer } from "../../screens/pointer";
import type { Choice } from "../shared/ChoiceField.vue";
import ActionButton from "../shared/ActionButton.vue";
import FieldFrame from "../shared/FieldFrame.vue";

/**
 * An optional field picked from what the hub has, such as a host's zone: a
 * dropdown with the choice for no value first. The choices are read as the
 * field shows, again after the live channel is back after a drop, after any
 * write (`useOperationSave` reads every operation again), and after the hub
 * refuses the field's value: what it refused may be gone. While they can't be
 * read the field can't be changed, shows the value that is stored, and has
 * Retry; the rest of the form can still be saved. A value that isn't among the
 * choices stays one, by the last name the page had for it: the stored one by
 * the name in `storedItem` (what the bound data has of it), and one picked here
 * by the name it had then. Without any items, the hint says where they're made.
 */
const properties = defineProps<{
  label: string;
  choices: FetchedChoices;
  /** The value that the hub stores now; empty for none. */
  storedValue: string;
  /** What the bound data has of the stored value's item: its name and mark. */
  storedItem: unknown;
  hint?: string;
  error?: string;
  /** Whether it can't be changed, whatever there is to choose from. */
  isDisabled?: boolean;
}>();

const value = defineModel<string>({ required: true });

// Shared by every field that asks the same, on any page: these aren't what a
// screen shows, but what it offers.
const ChoicesScreenId = "fieldChoices";

const sources = useScreenDataSources();
const request = computed(() => ({ operation: properties.choices.operation, parameters: {} }));
const query = useQuery({
  queryKey: computed(() => operationKey(ChoicesScreenId, request.value)),
  queryFn: async ({ signal }): Promise<OperationAnswer> => ({
    data: await sources.fetchOperation(request.value, signal),
  }),
});

const live = useLiveChannel();
onScopeDispose(
  live.onResubscribed(() => {
    void query.refetch();
  }),
);

// What the hub refused may be a choice that is gone.
watch(
  () => properties.error,
  (error) => {
    if (error !== undefined) void query.refetch();
  },
);

/** An item's name, with the mark after it if it has one. */
function labelOf(item: unknown): string | undefined {
  const name = resolvePointer(item, properties.choices.labelPointer);
  if (typeof name !== "string") return undefined;
  const { mark } = properties.choices;
  return mark !== undefined && resolvePointer(item, mark.pointer) === true
    ? `${name} ${mark.text}`
    : name;
}

/** The choices that the hub answered with, in its order; undefined without an answer it can read. */
const fetchedChoices = computed(() => {
  const answer = query.data.value;
  if (answer === undefined) return undefined;
  const items = resolvePointer(answer.data, properties.choices.listPointer);
  if (!Array.isArray(items)) return undefined;
  const read: Choice[] = [];
  for (const item of items as unknown[]) {
    const itemValue = resolvePointer(item, properties.choices.valuePointer);
    const label = labelOf(item);
    if (typeof itemValue === "string" && itemValue !== "" && label !== undefined)
      read.push({ value: itemValue, label });
  }
  return read;
});

/** The last name that the page had for each value it was offered. */
const lastLabels = shallowReactive(new Map<string, string>());
watch(
  fetchedChoices,
  (read) => {
    for (const choice of read ?? []) lastLabels.set(choice.value, choice.label);
  },
  { immediate: true },
);

function lastLabelOf(wanted: string): string {
  const fromList = lastLabels.get(wanted);
  if (fromList !== undefined) return fromList;
  if (wanted === properties.storedValue) return labelOf(properties.storedItem) ?? wanted;
  return wanted;
}

const offeredChoices = computed(() => {
  const offered: Choice[] = [{ value: "", label: properties.choices.noneLabel }];
  const offeredValues = new Set<string>();
  for (const choice of fetchedChoices.value ?? []) {
    offered.push(choice);
    offeredValues.add(choice.value);
  }
  for (const wanted of [properties.storedValue, value.value]) {
    if (wanted === "" || offeredValues.has(wanted)) continue;
    offered.push({ value: wanted, label: lastLabelOf(wanted) });
    offeredValues.add(wanted);
  }
  return offered;
});

const failure = computed(() => {
  if (fetchedChoices.value !== undefined) return undefined;
  if (query.data.value !== undefined) return "The hub sent them in a shape the UI can't read.";
  // Still on the way.
  if (!query.isError.value) return undefined;
  return query.error.value instanceof PanelLoadError
    ? query.error.value.message
    : "Something went wrong loading them.";
});

// Until the choices are there, as with `isDisabled`, the field shows only what is stored.
const isUnavailable = computed(() => properties.isDisabled || fetchedChoices.value === undefined);

const shownHint = computed(() =>
  fetchedChoices.value?.length === 0 ? properties.choices.emptyHint : properties.hint,
);
</script>

<template>
  <div class="flex flex-col gap-2" :data-fetched-choices="choices.operation">
    <FieldFrame
      v-slot="control"
      :label="label"
      :error="error"
      :hint="shownHint"
      :is-disabled="isUnavailable"
    >
      <select
        :id="control.id"
        v-model="value"
        :class="control.controlClass"
        :disabled="isUnavailable"
        :aria-invalid="control.invalid"
        :aria-describedby="control.describedBy"
      >
        <option v-for="choice in offeredChoices" :key="choice.value" :value="choice.value">
          {{ choice.label }}
        </option>
      </select>
    </FieldFrame>
    <div v-if="failure !== undefined" class="flex flex-wrap items-center gap-3">
      <p class="text-secondary text-text-2">
        The choices of {{ label }} couldn't be read. {{ failure }}
      </p>
      <ActionButton @click="query.refetch()">Retry</ActionButton>
    </div>
  </div>
</template>
