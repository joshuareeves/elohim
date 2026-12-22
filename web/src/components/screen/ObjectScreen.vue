<script setup lang="ts">
import { type Query, useQuery } from "@tanstack/vue-query";
import { computed, ref, useTemplateRef, watch } from "vue";
import { useRoute } from "vue-router";

import type { Screen, ScreenObject } from "../../api/screen.gen";
import { resolveBinding } from "../../screens/bindings";
import { NotFoundError, PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { moduleOfSection } from "../../screens/modulePanels";
import { type OperationAnswer, operationKey, untilRefetch } from "../../screens/operationQueries";
import { resolvePointer } from "../../screens/pointer";
import { hasGivenUp } from "../../screens/queryClient";
import { asText } from "../../screens/values";
import { provideObjectEdit } from "../object/objectEdit";
import ObjectPage from "../object/ObjectPage.vue";
import { providePageHold } from "../object/pageHold";
import { useFocusHandover } from "../shared/focusHandover";
import { useDocumentTitle } from "../shell/documentTitle";
import PageFrame from "../shell/PageFrame.vue";
import ModuleSectionGone from "./ModuleSectionGone.vue";
import PanelCard from "./PanelCard.vue";
import PanelHost from "./PanelHost.vue";
import { provideObjectQuery, providePageObject } from "./screenObject";
import ScreenSection from "./ScreenSection.vue";
import { listedSections, sectionShown } from "./sections";
import StaleNotice from "./StaleNotice.vue";

/**
 * A declared screen that is the page of one object (`Screen.object`): the
 * object page pattern with a header and banners that stay whichever section is
 * shown. It reads the object first, through the query that its panels share. An
 * object that doesn't exist is one message with a link to its list, and one
 * that couldn't be read a warning with Retry; neither has any panel. Once the
 * object is there, a read that fails leaves it, and says so once for the whole
 * page, unless the hub says that it's gone: then the message takes the page's
 * place, with what was typed and any dialog. A form for stored values in one of
 * its sections gets the page's Save bar, and a panel that shows something only
 * once can hold the page to it (`registerPageHold`): a question before it's left,
 * and Save waiting, for which the form's own reasons go first: the user's role is
 * among them. `object` is the screen's own, which the caller has checked is
 * there. Its header actions go in the header (`PanelHost`'s `actions` slot). A
 * module's section that the page asks for and the screen doesn't have now
 * (`ModuleSectionGone`) says so in its place, and the focus goes to that if it
 * was in the section.
 */
const properties = defineProps<{ screenId: string; screen: Screen; object: ScreenObject }>();

const route = useRoute();
const sources = useScreenDataSources();

const binding = computed(() => {
  const resolved = resolveBinding(properties.object.header, route.params);
  return resolved.kind === "api" ? resolved : undefined;
});
const queryKey = computed(() =>
  operationKey(
    properties.screenId,
    binding.value?.request ?? { operation: "none", parameters: {} },
  ),
);
provideObjectQuery(() => queryKey.value);

const query = useQuery(
  computed(() => ({
    queryKey: queryKey.value,
    queryFn: async ({ signal }: { signal: AbortSignal }): Promise<OperationAnswer> => {
      if (binding.value === undefined) throw new Error("there is no object to read");
      return { data: await sources.fetchOperation(binding.value.request, signal) };
    },
    enabled: binding.value !== undefined,
    refetchInterval: (shown: Query<OperationAnswer>) =>
      untilRefetch(shown, binding.value?.refetchIntervalMilliseconds),
    refetchOnWindowFocus: ({ state }: Query<OperationAnswer>) => !hasGivenUp(state),
  })),
);

const hasObject = computed(() => query.data.value !== undefined);

// The last failure, until the object is there: TanStack forgets it as it tries
// again, and the warning and its Retry would come and go every 15 seconds.
const failure = ref<Error>();
watch(
  [query.error, hasObject],
  ([latest, isThere]) => {
    if (isThere) failure.value = undefined;
    else if (latest !== null) failure.value = latest;
  },
  { immediate: true },
);

// As in PanelHost: anything but the hub's answer is a bug, for the console.
watch(query.error, (latest) => {
  if (latest !== null && !(latest instanceof PanelLoadError)) console.error(latest);
});

function reasonOf(loadFailure: Error | null | undefined): string {
  return loadFailure instanceof PanelLoadError
    ? loadFailure.message
    : "Something went wrong loading it.";
}

// Whether the object was there and is gone, until the hub has it again: the
// query keeps its last answer, and its error until a read succeeds. A read that
// fails otherwise says nothing new.
const isGone = ref(false);
watch(query.error, (readError) => {
  if (readError === null) isGone.value = false;
  else if (readError instanceof NotFoundError) isGone.value = hasObject.value;
});

// An address without an ID that could be one names no object either.
const isUnknown = computed(
  () => binding.value === undefined || isGone.value || failure.value instanceof NotFoundError,
);
const staleReason = computed(() =>
  hasObject.value && query.isError.value ? reasonOf(query.error.value) : undefined,
);

const shownObject = computed(() =>
  resolvePointer(query.data.value?.data, binding.value?.pointer ?? ""),
);
providePageObject(() => shownObject.value);

const name = computed(() =>
  asText(resolvePointer(shownObject.value, properties.object.namePointer)),
);
useDocumentTitle(() => (isUnknown.value ? undefined : name.value));

const breadcrumbs = computed(() => [
  ...(properties.object.listPage === undefined ? [] : [properties.object.listPage]),
  properties.object.list,
  { label: name.value ?? properties.screen.title },
]);

const edit = provideObjectEdit();
const pageHold = providePageHold();

function retry() {
  void query.refetch();
}

const page = useTemplateRef("page");

// Where the Retry of a notice was pressed that is gone once it has worked.
function isRetryFocused(): boolean {
  const focused = document.activeElement;
  return focused !== null && focused.closest("[data-object-notice]") !== null;
}
function focusHeading() {
  page.value?.querySelector("h1")?.focus();
}
useFocusHandover(() => failure.value !== undefined, isRetryFocused, focusHeading);
useFocusHandover(() => staleReason.value !== undefined, isRetryFocused, focusHeading);

/**
 * The module whose section the URL asks for and isn't on the screen now, if one
 * is: the page keeps it as the current section (`keepsModuleSections`).
 */
const goneSectionModule = computed(() => {
  const requested = route.query.section;
  if (typeof requested !== "string") return undefined;
  for (const section of properties.screen.sections) if (section.id === requested) return undefined;
  return moduleOfSection(requested);
});
const sectionContent = useTemplateRef("sectionContent");
const goneMessage = useTemplateRef("goneMessage");
useFocusHandover(
  () => goneSectionModule.value === undefined,
  () => sectionContent.value?.contains(document.activeElement) === true,
  () => goneMessage.value?.focus(),
);

// An object that's gone takes the page with it, and what had the focus there or
// in a dialog.
const notFoundMessage = useTemplateRef("notFoundMessage");
useFocusHandover(
  () => !isUnknown.value,
  () => {
    const focused = document.activeElement;
    return (
      focused !== null &&
      (page.value?.contains(focused) === true || focused.closest("[role=alertdialog]") !== null)
    );
  },
  () => notFoundMessage.value?.focus(),
);
</script>

<template>
  <div ref="page" class="flex min-h-full flex-col">
    <PageFrame v-if="isUnknown" class="flex-1" :title="screen.title">
      <p ref="notFoundMessage" tabindex="-1">{{ object.notFoundMessage }}</p>
      <p>
        <RouterLink :to="object.list.to" class="text-link hover:text-link-hover hover:underline"
          >Go to {{ object.list.label }}</RouterLink
        >
      </p>
    </PageFrame>
    <PageFrame v-else-if="!hasObject" class="flex-1" :title="screen.title">
      <PanelCard
        data-object-notice
        :title="failure === undefined ? undefined : object.header.title"
        :status="failure === undefined ? 'loading' : 'error'"
        :error-reason="reasonOf(failure)"
        :retry-disabled-reason="query.isFetching.value ? 'Trying again…' : undefined"
        :framed="false"
        @retry="retry"
      />
    </PageFrame>
    <ObjectPage
      v-else
      class="flex-1"
      :title="name ?? screen.title"
      :breadcrumbs="breadcrumbs"
      :sections="listedSections(screen)"
      keeps-module-sections
      :dirty="edit?.isDirty() ?? false"
      :save-blocked-reason="edit?.saveBlockedReason() ?? pageHold?.saveBlockedReason()"
      :save-failure="edit?.saveFailure()"
      :leave-question="pageHold?.leaveQuestion"
      @save="edit?.save()"
      @discard="edit?.discard()"
    >
      <template #banners>
        <StaleNotice
          v-if="staleReason"
          data-object-notice
          :reason="staleReason"
          :loaded-at="query.dataUpdatedAt.value"
          @retry="retry"
        />
        <PanelHost
          v-for="panel in object.banners"
          :key="panel.id"
          :screen-id="screenId"
          :panel="panel"
        />
      </template>
      <template #header>
        <PanelHost :screen-id="screenId" :panel="object.header">
          <template #actions>
            <PanelHost
              v-for="action in object.headerActions ?? []"
              :key="action.id"
              :screen-id="screenId"
              :panel="action"
            />
          </template>
        </PanelHost>
      </template>
      <template #default="{ currentSection }">
        <div ref="sectionContent" class="contents">
          <ModuleSectionGone
            v-if="goneSectionModule !== undefined"
            ref="goneMessage"
            :module-id="goneSectionModule"
          />
          <ScreenSection
            v-else
            :key="currentSection"
            :screen-id="screenId"
            :section="sectionShown(screen, currentSection)"
          />
        </div>
      </template>
    </ObjectPage>
  </div>
</template>
