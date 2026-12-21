import { describe, expect, it } from "vitest";

import { emptyDraft, moduleCardModel } from "./moduleDrafts";
import { configForm, type ModuleEntry } from "./moduleSettings";

// m1/settings-screens AC-8: a module's card from its list entry and its draft.

describe("AC-8: the card of a module being edited", () => {
  // Every keystroke makes every card again.
  it("builds the form of the schema it's edited with once", () => {
    let propertyReads = 0;
    const configSchema: Record<string, unknown> = {
      type: "object",
      get properties() {
        propertyReads += 1;
        return { path: { type: "string" } };
      },
    };
    configForm(configSchema);
    const readsForOneForm = propertyReads;
    const entry: ModuleEntry = {
      id: "backup",
      title: "Backup",
      available: true,
      stale: false,
      enabled: true,
      config: { path: "/srv" },
      configSchema,
      state: "running",
    };
    const draft = { ...emptyDraft(), editedEntry: entry };
    draft.typedValues.set("path", "/data");
    propertyReads = 0;
    const card = moduleCardModel({ ...entry, configSchema: { type: "object" } }, draft);
    expect(card?.changes).toEqual(new Map([["path", "/data"]]));
    expect(card?.entry.configSchema).toBe(configSchema);
    expect(propertyReads).toBe(readsForOneForm);
  });
});
