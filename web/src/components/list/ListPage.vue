<script setup lang="ts" generic="TRow extends ListRow">
import { computed, reactive, ref, type Ref, useId, watch } from "vue";

import {
  AttentionSortKey,
  type ChosenFilters,
  filterRows,
  HealthStates,
  type ListColumn,
  type ListFilter,
  type ListLayout,
  type ListRow,
  loadPreferences,
  NameColumnKey,
  pageOf,
  PageSizes,
  savePreferences,
  sortRows,
  statusFilterOf,
} from "../../lists/listModel";
import { useAddressFilters } from "../../lists/addressFilters";
import ActionButton from "../shared/ActionButton.vue";
import ActionLink from "../shared/ActionLink.vue";
import DisclosureMenu from "../shared/DisclosureMenu.vue";
import type { HealthState } from "../shared/healthState";
import IconGlyph, { type IconName } from "../shared/IconGlyph.vue";
import ListTable from "./ListTable.vue";
import ListTiles from "./ListTiles.vue";
import SummaryStrip from "./SummaryStrip.vue";

/**
 * The one list pattern (style guide §4): summary strip, search and filter
 * chips, a toolbar (paging, table/tile toggle, Sort by for tiles, View) and
 * the list. Every list uses it; pass `tilesAllowed` false for long lists of
 * uniform records, which are table-only. Choices are remembered per `listId`.
 * A list of things without health (`isWithoutHealth`) has no summary strip,
 * State column or Status filter, and is sorted by name until the user sorts it
 * otherwise. A list of records (`isRecords`), such as a module's events, has no
 * health either; its rows stay in the data's order, whose headers don't sort,
 * and the first column is their time.
 * The caller owns the data and its loading and error states. The slots `cell`
 * (a table's) and `tile` (a part of a tile's body, see `tileParts`) are those
 * of `ListTable` and `ListTiles`.
 */
const properties = withDefaults(
  defineProps<{
    listId: string;
    /** What the rows are, plural, for the search box and messages ("hosts"). */
    itemName: string;
    columns: ListColumn[];
    rows: TRow[];
    loading?: boolean;
    /** The reason a load failed, as a sentence ("The hub didn't answer within 10 s."): makes the list show its load-error state, titled "Couldn't load <items>", with a Retry button. */
    errorMessage?: string;
    emptyMessage: string;
    tilesAllowed?: boolean;
    /** The layout until the user chooses one. */
    defaultLayout?: ListLayout;
    /** The icon on tiles whose row has no `kind`. */
    tileIcon?: IconName;
    /** The states a row can be in, worst first, for the strip and the Status filter. */
    states?: HealthState[];
    /** The filters beside Status; rows say what they have of each in `filterValues`. */
    filters?: ListFilter[];
    /** Creating one: a link to the page that does, on the filter row and where the list is empty. */
    createAction?: { label: string; to: string };
    /**
     * Keeps the chosen filters in the page's address, for the list that its
     * page is about: any other one would share them. It can't change while
     * the list shows.
     */
    keepsFiltersInAddress?: boolean;
    /** The parts of a tile's body, if it has one of its own (`ListTiles`). */
    tileParts?: string[];
    /** Whether the rows are of things without health, such as zones: their `state` is shown nowhere. */
    isWithoutHealth?: boolean;
    /** Whether the rows are records in the data's order, each named by its time (table only). */
    isRecords?: boolean;
  }>(),
  {
    loading: false,
    errorMessage: undefined,
    tilesAllowed: true,
    defaultLayout: "table",
    tileIcon: "host",
    states: () => HealthStates,
    filters: () => [],
    createAction: undefined,
    keepsFiltersInAddress: false,
    tileParts: undefined,
    isWithoutHealth: false,
    isRecords: false,
  },
);

defineEmits<{ retry: []; rowAction: [row: TRow] }>();

defineSlots<{
  cell?: (properties: { row: TRow; column: ListColumn; textWrapped: boolean }) => unknown;
  tile?: (properties: { row: TRow; columns: ListColumn[]; part: string }) => unknown;
}>();

const columnKeys = computed(() => {
  const keys: string[] = [];
  for (const column of properties.columns) keys.push(column.key);
  return keys;
});

const preferences = reactive(
  loadPreferences(properties.listId, columnKeys.value, properties.defaultLayout),
);
// Without health, what needs attention first is nothing.
if (properties.isWithoutHealth && preferences.sortKey === AttentionSortKey)
  preferences.sortKey = NameColumnKey;
watch(preferences, () => {
  savePreferences(properties.listId, preferences);
});

const layout = computed<ListLayout>(() => (properties.tilesAllowed ? preferences.layout : "table"));

const search = ref("");
const page = ref(1);

const hiddenKeys = computed(() =>
  layout.value === "table" ? preferences.hiddenColumns : preferences.hiddenTileFields,
);

// Radio groups are named per list instance, so two lists on a page don't share a group.
const sortKeyGroup = useId();
const sortDirectionGroup = useId();
const pageSizeGroup = useId();

// What the View menu offers to hide in this layout.
const offeredColumns = computed(() => {
  const offered: ListColumn[] = [];
  for (const column of properties.columns)
    if (layout.value === "table" || !column.tableOnly) offered.push(column);

  return offered;
});

const visibleColumns = computed(() => {
  const visible: ListColumn[] = [];
  for (const column of offeredColumns.value)
    if (!hiddenKeys.value.has(column.key)) visible.push(column);

  return visible;
});

const allFilters = computed(() =>
  properties.isWithoutHealth || properties.isRecords
    ? properties.filters
    : [statusFilterOf(properties.states), ...properties.filters],
);

/** The values chosen of each filter. */
const chosenFilters: Ref<ChosenFilters> = properties.keepsFiltersInAddress
  ? useAddressFilters(() => allFilters.value)
  : ref({});

const matching = computed(() => filterRows(properties.rows, search.value, chosenFilters.value));
const sorted = computed(() =>
  properties.isRecords
    ? matching.value
    : sortRows(matching.value, preferences.sortKey, preferences.sortDirection),
);
// pageOf clamps the page, so rows that shrink (a refetch) never leave an empty page.
const shown = computed(() => pageOf(sorted.value, page.value, preferences.pageSize));

// A new search, filter or page size starts again at page 1, so problem rows (which sort first) are never hidden on a later page.
watch([search, chosenFilters, () => preferences.pageSize], () => {
  page.value = 1;
});

const chosenByKey = computed(() => {
  const chosen = new Map<string, Set<string>>();
  for (const [key, values] of Object.entries(chosenFilters.value)) chosen.set(key, new Set(values));
  return chosen;
});

/** The values chosen now, each a chip that can be removed, in the order the menus list them. */
const chosenChips = computed(() => {
  const chips: { key: string; value: string; text: string }[] = [];
  for (const { key, label, options } of allFilters.value) {
    const chosen = chosenByKey.value.get(key);
    for (const option of options) {
      if (chosen?.has(option.value))
        chips.push({ key, value: option.value, text: `${label}: ${option.label}` });
    }
  }
  return chips;
});

const hasFilters = computed(() => search.value.trim() !== "" || chosenChips.value.length > 0);

const hasActions = computed(() => {
  for (const row of properties.rows) if (row.actionLabel !== undefined) return true;
  return false;
});

function toggleFilter(filterKey: string, value: string) {
  const chosen = new Set(chosenByKey.value.get(filterKey));
  if (!chosen.delete(value)) chosen.add(value);
  chosenFilters.value = { ...chosenFilters.value, [filterKey]: [...chosen] };
}

function clearFilters() {
  search.value = "";
  chosenFilters.value = {};
}

function sortBy(columnKey: string) {
  if (preferences.sortKey === columnKey && columnKey !== AttentionSortKey) {
    preferences.sortDirection =
      preferences.sortDirection === "ascending" ? "descending" : "ascending";
  } else {
    preferences.sortKey = columnKey;
    preferences.sortDirection = "ascending";
  }
}

function toggleHidden(hidden: Set<string>, columnKey: string) {
  if (hidden.has(columnKey)) hidden.delete(columnKey);
  else hidden.add(columnKey);
}

const sortOptions = computed(() => {
  const options = [
    { key: AttentionSortKey, label: "Needs attention first" },
    { key: NameColumnKey, label: "Name" },
  ];
  for (const column of properties.columns) options.push({ key: column.key, label: column.label });
  return options;
});
</script>

<template>
  <section :aria-label="itemName" class="flex flex-col gap-4">
    <!-- Warning, never Down: it is our view that is impaired, not a confirmed outage (style guide §2). -->
    <div
      v-if="errorMessage !== undefined"
      role="alert"
      class="flex items-center gap-3 rounded-card border border-warning-border bg-warning-tint px-4 py-3"
    >
      <IconGlyph name="alert" class="text-warning" />
      <div class="flex-1">
        <p class="font-medium text-warning">Couldn't load {{ itemName }}</p>
        <p class="text-text-2">{{ errorMessage }}</p>
      </div>
      <ActionButton @click="$emit('retry')">Retry</ActionButton>
    </div>
    <p v-else-if="loading" role="status" class="text-text-secondary">Loading {{ itemName }}…</p>
    <div v-else-if="rows.length === 0" class="flex flex-col items-start gap-3">
      <p class="text-text-secondary">{{ emptyMessage }}</p>
      <ActionLink v-if="createAction" :to="createAction.to">
        <IconGlyph name="plus" />
        {{ createAction.label }}
      </ActionLink>
    </div>

    <template v-else>
      <SummaryStrip v-if="!isWithoutHealth && !isRecords" :rows="rows" :states="states" />

      <div class="flex flex-wrap items-center gap-2">
        <label class="relative">
          <span class="sr-only">Search {{ itemName }}</span>
          <IconGlyph
            name="search"
            class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-text-secondary"
          />
          <input
            v-model="search"
            type="search"
            :placeholder="`Search ${itemName}`"
            class="h-control w-search rounded-control border border-border bg-card pl-8 pr-3 text-body text-text placeholder:text-text-secondary"
          />
        </label>
        <DisclosureMenu
          v-for="filter in allFilters"
          :key="filter.key"
          :label="filter.label"
          icon="plus"
        >
          <label
            v-for="option in filter.options"
            :key="option.value"
            class="flex h-8 items-center gap-2 px-2 text-body text-text-2"
          >
            <input
              type="checkbox"
              :checked="chosenByKey.get(filter.key)?.has(option.value)"
              @change="toggleFilter(filter.key, option.value)"
            />
            {{ option.label }}
          </label>
        </DisclosureMenu>
        <ActionButton
          v-for="chip in chosenChips"
          :key="`${chip.key}/${chip.value}`"
          :aria-label="`Remove filter ${chip.text}`"
          @click="toggleFilter(chip.key, chip.value)"
        >
          {{ chip.text }}
          <IconGlyph name="close" />
        </ActionButton>

        <div class="ml-auto flex flex-wrap items-center gap-2">
          <span class="text-secondary text-text-secondary" aria-live="polite">
            {{ shown.firstShown }}–{{ shown.lastShown }} of {{ shown.total }}
          </span>
          <button
            type="button"
            class="flex size-control items-center justify-center rounded-control border border-border bg-card text-text-secondary hover:border-border-strong disabled:opacity-50"
            :disabled="shown.page <= 1"
            aria-label="Previous page"
            @click="page = shown.page - 1"
          >
            <IconGlyph name="chevron-left" />
          </button>
          <button
            type="button"
            class="flex size-control items-center justify-center rounded-control border border-border bg-card text-text-secondary hover:border-border-strong disabled:opacity-50"
            :disabled="shown.page >= shown.pageCount"
            aria-label="Next page"
            @click="page = shown.page + 1"
          >
            <IconGlyph name="chevron-right" />
          </button>

          <div v-if="tilesAllowed" role="group" aria-label="Layout" class="flex gap-1">
            <button
              v-for="option in ['table', 'tiles'] as const"
              :key="option"
              type="button"
              class="flex size-control items-center justify-center rounded-control border"
              :class="
                layout === option
                  ? 'border-border-strong bg-selected text-text'
                  : 'border-border bg-card text-text-secondary hover:border-border-strong'
              "
              :aria-label="option === 'table' ? 'Table layout' : 'Tile layout'"
              :aria-pressed="layout === option"
              @click="preferences.layout = option"
            >
              <IconGlyph :name="option" />
            </button>
          </div>

          <DisclosureMenu v-if="layout === 'tiles'" label="Sort by" icon="sort">
            <label
              v-for="option in sortOptions"
              :key="option.key"
              class="flex h-8 items-center gap-2 px-2 text-body text-text-2"
            >
              <input
                v-model="preferences.sortKey"
                type="radio"
                :name="sortKeyGroup"
                :value="option.key"
              />
              {{ option.label }}
            </label>
            <template v-if="preferences.sortKey !== AttentionSortKey">
              <label
                class="flex h-8 items-center gap-2 border-t border-divider px-2 pt-2 text-body text-text-2"
              >
                <input
                  v-model="preferences.sortDirection"
                  type="radio"
                  :name="sortDirectionGroup"
                  value="ascending"
                />
                Ascending
              </label>
              <label class="flex h-8 items-center gap-2 px-2 text-body text-text-2">
                <input
                  v-model="preferences.sortDirection"
                  type="radio"
                  :name="sortDirectionGroup"
                  value="descending"
                />
                Descending
              </label>
            </template>
          </DisclosureMenu>

          <DisclosureMenu label="View" icon="view">
            <p class="px-2 py-1 text-secondary text-text-secondary">Rows per page</p>
            <label
              v-for="size in PageSizes"
              :key="size"
              class="flex h-8 items-center gap-2 px-2 text-body text-text-2"
            >
              <input
                v-model="preferences.pageSize"
                type="radio"
                :name="pageSizeGroup"
                :value="size"
              />
              {{ size }}
            </label>
            <p class="border-t border-divider px-2 py-1 pt-2 text-secondary text-text-secondary">
              {{ layout === "table" ? "Columns" : "Show on tiles" }}
            </p>
            <label
              v-for="column in offeredColumns"
              :key="column.key"
              class="flex h-8 items-center gap-2 px-2 text-body text-text-2"
            >
              <input
                type="checkbox"
                :checked="!hiddenKeys.has(column.key)"
                @change="
                  toggleHidden(
                    layout === 'table' ? preferences.hiddenColumns : preferences.hiddenTileFields,
                    column.key,
                  )
                "
              />
              {{ column.label }}
            </label>
            <label
              v-if="layout === 'table'"
              class="flex h-8 items-center gap-2 border-t border-divider px-2 pt-2 text-body text-text-2"
            >
              <input v-model="preferences.textWrapped" type="checkbox" />
              Wrap text
            </label>
          </DisclosureMenu>

          <ActionLink v-if="createAction" :to="createAction.to">
            <IconGlyph name="plus" />
            {{ createAction.label }}
          </ActionLink>
        </div>
      </div>

      <div v-if="shown.total === 0" class="text-text-secondary">
        <p>No {{ itemName }} match.</p>
        <button
          v-if="hasFilters"
          type="button"
          class="text-link hover:text-link-hover hover:underline"
          @click="clearFilters"
        >
          Clear filters
        </button>
      </div>
      <div
        v-else-if="layout === 'table'"
        class="@container overflow-x-auto rounded-card border border-border bg-card"
      >
        <ListTable
          :columns="visibleColumns"
          :rows="shown.rows"
          :sort-key="preferences.sortKey"
          :sort-direction="preferences.sortDirection"
          :text-wrapped="preferences.textWrapped"
          :has-actions="hasActions"
          :has-state="!isWithoutHealth && !isRecords"
          :is-records="isRecords"
          @sort="sortBy"
          @row-action="$emit('rowAction', $event)"
        >
          <template v-if="$slots.cell" #cell="cell"><slot name="cell" v-bind="cell" /></template>
        </ListTable>
      </div>
      <ListTiles
        v-else
        :columns="visibleColumns"
        :rows="shown.rows"
        :icon="tileIcon"
        :tile-parts="tileParts"
        @row-action="$emit('rowAction', $event)"
      >
        <template v-if="$slots.tile" #tile="tile"><slot name="tile" v-bind="tile" /></template>
      </ListTiles>
    </template>
  </section>
</template>
