<script setup lang="ts">
import { computed, nextTick, reactive, ref, shallowReactive, useTemplateRef } from "vue";

import type { Panel, ResultField } from "../../api/screen.gen";
import {
  answerSummary,
  resultJson,
  type ShownResultValue,
  shownResultValues,
} from "../../screens/capabilityResults";
import {
  type CapabilityAnswer,
  CapabilityRunError,
  PanelLoadError,
  RefusedFieldsError,
} from "../../screens/dataSources";
import { placeModuleRefusal } from "../../screens/fieldRefusals";
import {
  fieldError,
  formFields,
  type FormFieldModel,
  formPayload,
  initialValues,
} from "../../screens/formModel";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { useRoleReason } from "../../session/permissions";
import ActionButton from "../shared/ActionButton.vue";
import CodeBlock from "../shared/CodeBlock.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import FormFields from "./FormFields.vue";

/**
 * The form panel, a one-shot input form in M1: fields rendered from the
 * declared JSON Schema (text, numbers, a choice from a list, a checkbox),
 * validated inline as the user types and again on submit, with the message
 * under the field in Down red (style guide §2). Submitting a valid form calls
 * `run` with its values (a capability binding), once for each press: never
 * again by itself, and not while a run is under way. Without `run`, or with
 * `runBlockedReason`, the submit button is disabled with the reason, and for a
 * user whose role doesn't allow it so is the whole form. A form for what the hub
 * stores is `StoredFormPanel`.
 *
 * One status line says "Running…" and then how it went: "Answered in 23 ms,
 * 16 KiB" with the values that the form declares of the result, or why it
 * failed, and whether it may have run all the same. A form that declares none
 * shows the result as JSON, outside the status line. What the hub refused of
 * the input shows at its fields, unless they were changed since, and what is
 * about none of them on the status line. The focus goes to the first of those
 * fields only if it's still where it was when the form was sent.
 * (docs/specs/m1/settings-screens.md, "Results" and "Answers that arrive late".)
 */
const properties = defineProps<{
  panel: Panel & { type: "form" };
  data: unknown;
  run?: (input: Record<string, unknown>) => Promise<CapabilityAnswer>;
  /** Why running it can't work now, such as a host that isn't up. */
  runBlockedReason?: string;
}>();

const options = computed(() => optionsOf(properties.panel));
const fields = computed(() => formFields(options.value.schema));
const values = reactive(
  initialValues(fields.value, resolvePointer(properties.data, options.value.valuePointer ?? "")),
);
const touched = reactive(new Set<string>());
const submitted = ref(false);
const running = ref(false);
/** What the hub refused of each field, until that field is changed. */
const refusals = shallowReactive(new Map<string, string>());

/** How the last run went. */
type Outcome =
  | { kind: "answered"; summary: string; shownValues: ShownResultValue[]; json?: string }
  | { kind: "failed"; text: string };
const outcome = ref<Outcome>();
const fieldList = useTemplateRef("fieldList");

/** Each field's problem with its current value, checked once per change. */
const problems = computed(() => {
  const byName = new Map<string, string | undefined>();
  for (const field of fields.value)
    byName.set(field.name, fieldError(field, values[field.name] ?? ""));
  return byName;
});

/** The problems shown: a field's own only once it's been touched or the form submitted, else what the hub said. */
const shownErrors = computed(() => {
  const byName = new Map<string, string | undefined>();
  for (const [name, problem] of problems.value) {
    const ownProblem = submitted.value || touched.has(name) ? problem : undefined;
    byName.set(name, ownProblem ?? refusals.get(name));
  }
  return byName;
});

function update(field: FormFieldModel, value: string | boolean) {
  values[field.name] = value;
  touched.add(field.name);
  refusals.delete(field.name);
}

// Also for a capability that only reads: the declaration doesn't say which do.
const roleReason = useRoleReason("operateMachines");
const submitBlockedReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  if (properties.run === undefined) return "This form has nowhere to send its values.";
  if (running.value) return "Running…";
  return properties.runBlockedReason;
});

/** What a run answered, as the form shows it with the result fields declared when it was sent. */
function answered(answer: CapabilityAnswer, declared: readonly ResultField[] | undefined): Outcome {
  return {
    kind: "answered",
    summary: answerSummary(answer),
    shownValues: declared === undefined ? [] : shownResultValues(declared, answer.result),
    json: declared === undefined ? resultJson(answer.result) : undefined,
  };
}

/** Why a run failed; what the hub refused at a field that wasn't changed since goes there. */
function failed(runFailure: unknown, sent: Record<string, string | boolean>): Outcome {
  if (!(runFailure instanceof PanelLoadError)) {
    // Not the hub's answer: a bug, for the console.
    console.error(runFailure);
    return { kind: "failed", text: "Couldn't run it. Something went wrong running it." };
  }
  if (runFailure instanceof RefusedFieldsError) {
    const fieldNames = fields.value.map((field) => field.name);
    // Only a module's capability is run, so what checks the input is a module's schema.
    const { atFields, elsewhere } = placeModuleRefusal(runFailure.fieldDetails, fieldNames);
    for (const [name, detail] of atFields)
      if (values[name] === sent[name]) refusals.set(name, detail);
    const besides = elsewhere.length === 0 ? "" : ` The hub refused ${elsewhere.join(" ")}`;
    const atFieldsText = atFields.size === 0 ? "" : " Fix the highlighted fields.";
    return { kind: "failed", text: `Couldn't run it.${atFieldsText}${besides}` };
  }
  const mayHaveRun = runFailure instanceof CapabilityRunError && runFailure.mayHaveRun;
  const text = `Couldn't run it. ${runFailure.message}`;
  return { kind: "failed", text: mayHaveRun ? `${text} It may have run.` : text };
}

async function submit() {
  submitted.value = true;
  let valid = true;
  for (const problem of problems.value.values()) if (problem !== undefined) valid = false;

  if (!valid) {
    // The errors show from this submit on: wait for them to render before focusing the first.
    await nextTick();
    fieldList.value?.focusFirstError();
    return;
  }
  // One run at a time: Enter in a field submits as well as the button does.
  if (properties.run === undefined || submitBlockedReason.value !== undefined) return;
  const declared = options.value.result;
  const sent = { ...values };
  const focusedAtSubmit = document.activeElement;
  running.value = true;
  outcome.value = undefined;
  refusals.clear();
  try {
    outcome.value = answered(await properties.run(formPayload(fields.value, values)), declared);
  } catch (runFailure) {
    outcome.value = failed(runFailure, sent);
  } finally {
    running.value = false;
  }
  // An answer never takes the focus from where the user has gone since.
  if (refusals.size > 0 && document.activeElement === focusedAtSubmit) {
    await nextTick();
    fieldList.value?.focusFirstError();
  }
}
</script>

<template>
  <!-- A module's form isn't one for the browser to fill in from what was typed elsewhere. -->
  <form class="flex max-w-lg flex-col gap-4" novalidate autocomplete="off" @submit.prevent="submit">
    <FormFields
      v-if="fields.length > 0"
      ref="fieldList"
      :fields="fields"
      :values="values"
      :errors="shownErrors"
      :disabled-reason="roleReason"
      @update="update"
    />
    <div class="flex">
      <ActionButton
        type="submit"
        variant="primary"
        class="max-w-full"
        :disabled-reason="submitBlockedReason"
      >
        <span class="truncate">{{ options.submitLabel ?? "Run" }}</span>
      </ActionButton>
    </div>
    <!-- Always there, so that a screen reader says how a run went, and the values the form
         declares of its result, but never JSON. Empty, it's out of the layout. -->
    <div role="status" class="flex flex-col gap-2 empty:sr-only">
      <p v-if="running" class="text-text-secondary">Running…</p>
      <template v-else-if="outcome?.kind === 'answered'">
        <p class="text-secondary text-text-secondary">{{ outcome.summary }}</p>
        <dl
          v-if="outcome.shownValues.length > 0"
          class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1"
        >
          <template v-for="(shown, shownIndex) in outcome.shownValues" :key="shownIndex">
            <dt class="text-text-secondary wrap-anywhere">{{ shown.label }}</dt>
            <dd class="wrap-anywhere text-text">
              <bdi>{{ shown.text }}</bdi><span v-if="shown.isCut" class="text-text-secondary"
                >… (cut: it's longer)</span
              >
            </dd>
          </template>
        </dl>
      </template>
      <p
        v-else-if="outcome?.kind === 'failed'"
        class="flex items-start gap-1.5 text-secondary text-warning"
      >
        <IconGlyph name="alert" class="mt-0.5" />
        <span class="wrap-anywhere">{{ outcome.text }}</span>
      </p>
    </div>
    <CodeBlock
      v-if="!running && outcome?.kind === 'answered' && outcome.json !== undefined"
      :text="outcome.json"
      label="result"
    />
  </form>
</template>
