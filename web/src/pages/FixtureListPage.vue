<script setup lang="ts">
import { computed } from "vue";
import { useRoute, useRouter } from "vue-router";

import ListPage from "../components/list/ListPage.vue";
import PageFrame from "../components/shell/PageFrame.vue";
import { exampleColumns, exampleRows } from "../fixtures/exampleRows";
import type { ListRow } from "../lists/listModel";

/**
 * Exercises the list pattern with made-up rows (end-to-end tests and axe run
 * against it). `?state=error` shows the load-error state, whose Retry returns
 * to the rows.
 */
const router = useRouter();
const route = useRoute();

const errorMessage = computed(() =>
  route.query.state === "error" ? "The hub didn't answer within 10 s." : undefined,
);

function openRow(row: ListRow) {
  void router.push(`/fixtures/object/${row.id}`);
}
</script>

<template>
  <PageFrame title="List pattern fixture">
    <ListPage
      list-id="fixture"
      item-name="examples"
      :columns="exampleColumns"
      :rows="exampleRows"
      :error-message="errorMessage"
      empty-message="No examples yet."
      @retry="router.replace({ query: {} })"
      @row-action="openRow"
    />
  </PageFrame>
</template>
