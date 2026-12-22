import { flushPromises, mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";
import { defineComponent, h } from "vue";

import type { Panel } from "../../api/screen.gen";
import { ConflictError } from "../../screens/dataSources";
import { provideSignedInUser } from "../../testing/users";
import { provideObjectEdit } from "../object/objectEdit";
import StoredFormPanel from "./StoredFormPanel.vue";

// m1/host-screens AC-11: a form for stored values whose declaration says
// nothing about conflicts.
const Panel: Panel & { type: "form" } = {
  id: "settings",
  type: "form",
  options: {
    schema: {
      type: "object",
      properties: { displayName: { type: "string", title: "Display name" } },
    },
    stored: { operation: "changeMachine" },
  },
  layout: { span: 12 },
};

describe("StoredFormPanel", () => {
  it("says the hub's words for a conflict in the Save bar when no field is declared for it", async () => {
    let edit: ReturnType<typeof provideObjectEdit> | undefined;
    const page = mount(
      defineComponent({
        setup() {
          edit = provideObjectEdit();
          return () =>
            h(StoredFormPanel, {
              panel: Panel,
              data: { displayName: "aspen" },
              store: () =>
                Promise.reject(new ConflictError("The hub answered 409 Conflict: Taken.")),
            });
        },
      }),
      { attachTo: document.body, global: { provide: provideSignedInUser() } },
    );
    await page.get("input").setValue("birch");
    edit?.value?.save();
    await flushPromises();
    expect(edit?.value?.saveFailure()).toBe("The hub answered 409 Conflict: Taken.");
    expect(page.get("input").attributes("aria-invalid")).toBeUndefined();
    page.unmount();
  });
});
