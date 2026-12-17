<script setup lang="ts">
import { computed, reactive, ref, useId, watch } from "vue";

import {
  attentionSortKey,
  filterRows,
  healthStates,
  type ListColumn,
  type ListLayout,
  type ListRow,
  loadPreferences,
  nameColumnKey,
  pageOf,
  pageSizes,
  savePreferences,
  sortRows,
} from "../../lists/listModel";
import ActionButton from "../shared/ActionButton.vue";
import DisclosureMenu from "../shared/DisclosureMenu.vue";
import { type HealthState, stateWords } from "../shared/healthState";
import IconGlyph, { type IconName } from "../shared/IconGlyph.vue";
import ListTable from "./ListTable.vue";
import ListTiles from "./ListTiles.vue";
import SummaryStrip from "./SummaryStrip.vue";

/**
 * The one list pattern (style guide §4): summary strip, search and filter
 * chips, a toolbar (paging, table/tile toggle, Sort by for tiles, View) and
 * the list. Every list uses it; pass `tilesAllowed` false for long lists of
 * uniform records, which are table-only. Choices are remembered per `listId`.
 * The caller owns the data and its loading and error states.
 */
const properties = withDefaults(
  defineProps<{
    listId: string;
    /** What the rows are, plural, for the search box and messages ("hosts"). */
    itemName: string;
    columns: ListColumn[];
    rows: ListRow[];
    loading?: boolean;
    /** The reason a load failed, as a sentence ("The hub didn't answer within 10 s."): makes the list show its load-error state, titled "Couldn't load <items>", with a Retry button. */
    errorMessage?: string;
    emptyMessage: string;
    tilesAllowed?: boolean;
    tileIcon?: IconName;
  }>(),
  { loading: false, errorMessage: undefined, tilesAllowed: true, tileIcon: "host" },
);

defineEmits<{ retry: []; rowAction: [row: ListRow] }>();

const columnKeys = computed(() => {
  const keys: string[] = [];
  for (const column of properties.columns) keys.push(column.key);
  return keys;
});

const preferences = reactive(loadPreferences(properties.listId, columnKeys.value));
watch(preferences, () => {
  savePreferences(properties.listId, preferences);
});

const layout = computed<ListLayout>(() => (properties.tilesAllowed ? preferences.layout : "table"));

const search = ref("");
const statusFilter = ref(new Set<HealthState>());
const page = ref(1);

const hiddenKeys = computed(() =>
  layout.value === "table" ? preferences.hiddenColumns : preferences.hiddenTileFields,
);

// Radio groups are named per list instance, so two lists on a page don't share a group.
const sortKeyGroup = useId();
const sortDirectionGroup = useId();
const pageSizeGroup = useId();

const visibleColumns = computed(() => {
  const visible: ListColumn[] = [];
  for (const column of properties.columns)
    if (!hiddenKeys.value.has(column.key)) visible.push(column);

  return visible;
});

const matching = computed(() => filterRows(properties.rows, search.value, statusFilter.value));
const sorted = computed(() =>
  sortRows(matching.value, preferences.sortKey, preferences.sortDirection),
);
// pageOf clamps the page, so rows that shrink (a refetch) never leave an empty page.
const shown = computed(() => pageOf(sorted.value, page.value, preferences.pageSize));

// A new search, filter or page size starts again at page 1, so problem rows (which sort first) are never hidden on a later page.
watch(
  [search, statusFilter, () => preferences.pageSize],
  () => {
    page.value = 1;
  },
  { deep: true },
);

const hasFilters = computed(() => search.value.trim() !== "" || statusFilter.value.size > 0);

function toggleStatus(state: HealthState) {
  const next = new Set(statusFilter.value);
  if (next.has(state)) next.delete(state);
  else next.add(state);
  statusFilter.value = next;
}

function clearFilters() {
  search.value = "";
  statusFilter.value = new Set();
}

function sortBy(columnKey: string) {
  if (preferences.sortKey === columnKey && columnKey !== attentionSortKey) {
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
    { key: attentionSortKey, label: "Needs attention first" },
    { key: nameColumnKey, label: "Name" },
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
    <p v-else-if="rows.length === 0" class="text-text-secondary">{{ emptyMessage }}</p>

    <template v-else>
      <SummaryStrip :rows="rows" />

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
        <DisclosureMenu label="Status" icon="plus">
          <label
            v-for="state in healthStates"
            :key="state"
            class="flex h-8 items-center gap-2 px-2 text-body text-text-2"
          >
            <input
              type="checkbox"
              :checked="statusFilter.has(state)"
              @change="toggleStatus(state)"
            />
            {{ stateWords[state] }}
          </label>
        </DisclosureMenu>
        <ActionButton
          v-for="state in statusFilter"
          :key="state"
          :aria-label="`Remove filter Status: ${stateWords[state]}`"
          @click="toggleStatus(state)"
        >
          Status: {{ stateWords[state] }}
          <IconGlyph name="close" />
        </ActionButton>

        <div class="ml-auto flex items-center gap-2">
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
            <template v-if="preferences.sortKey !== attentionSortKey">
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
              v-for="size in pageSizes"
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
              v-for="column in columns"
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
        class="overflow-x-auto rounded-card border border-border bg-card"
      >
        <ListTable
          :columns="visibleColumns"
          :rows="shown.rows"
          :sort-key="preferences.sortKey"
          :sort-direction="preferences.sortDirection"
          :text-wrapped="preferences.textWrapped"
          @sort="sortBy"
          @row-action="$emit('rowAction', $event)"
        />
      </div>
      <ListTiles
        v-else
        :columns="visibleColumns"
        :rows="shown.rows"
        :icon="tileIcon"
        @row-action="$emit('rowAction', $event)"
      />
    </template>
  </section>
</template>
