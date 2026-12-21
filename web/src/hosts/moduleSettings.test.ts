import { describe, expect, it } from "vitest";

import {
  configFieldDetails,
  configForm,
  isSameConfig,
  type ModuleEntry,
  ModuleStateTexts,
  readModuleList,
  shownModuleState,
  wholeConfig,
} from "./moduleSettings";

// m1/settings-screens AC-8: what Host → Modules shows of a module and what its
// form sends. "Settled" refers to the spec's Decisions "Settled before building
// tasks f and g".

function entry(changes: Partial<ModuleEntry> = {}): ModuleEntry {
  return {
    id: "backup",
    title: "Backup",
    available: true,
    stale: false,
    enabled: true,
    config: {},
    configSchema: { type: "object", properties: {} },
    state: "running",
    ...changes,
  };
}

describe("AC-8: the modules of a host's list", () => {
  it("are in the order of their IDs, once each, without what isn't a module", () => {
    const listedModules = readModuleList([
      { ...entry({ id: "zfs", title: "ZFS" }) },
      { ...entry({ id: "backup" }) },
      { ...entry({ id: "backup", title: "Another" }) },
      { id: "Not an ID", available: true, stale: false, enabled: false, state: "disabled" },
      { id: "docker", available: "yes", stale: false, enabled: false, state: "disabled" },
      null,
    ]);
    const ids: string[] = [];
    for (const module of listedModules) ids.push(module.id);
    expect(ids).toEqual(["backup", "zfs"]);
    expect(listedModules[0]?.title).toBe("Backup");
  });

  it("are named by their ID without a title, and keep a config and schema only if they're objects", () => {
    const [module] = readModuleList([
      {
        id: "docker",
        available: false,
        stale: true,
        enabled: false,
        state: "disabled",
        config: [1],
        configSchema: "{}",
      },
    ]);
    expect(module).toMatchObject({ id: "docker", title: "docker", config: {} });
    expect(module?.configSchema).toBeUndefined();
  });

  it("is none for an answer that isn't a list", () => {
    expect(readModuleList({ modules: [] })).toEqual([]);
  });
});

// Settled: "States in words".
describe("AC-8: a module's state in words", () => {
  it("says each of the API's states, with its health", () => {
    expect(ModuleStateTexts).toEqual({
      running: { word: "Running", health: "healthy" },
      pending: { word: "Starting", health: "informational" },
      failed: { word: "Failed", health: "warning" },
      unavailable: { word: "Not reported", health: "warning" },
      disabled: { word: "Disabled", health: "off" },
    });
    expect(shownModuleState(entry({ state: "failed" }), true)).toEqual(ModuleStateTexts.failed);
  });

  // Settled: "A host that isn't up".
  it("is what the agent said last, in grey, while the host isn't up or the state is from before", () => {
    expect(shownModuleState(entry(), false)).toEqual({
      word: "Last reported: running",
      health: "informational",
    });
    expect(shownModuleState(entry({ state: "failed", stale: true }), true)).toEqual({
      word: "Last reported: failed",
      health: "informational",
    });
    expect(shownModuleState(entry({ state: "unavailable", stale: true }), true)).toEqual({
      word: "Not reported",
      health: "informational",
    });
    expect(shownModuleState(entry({ state: "disabled", enabled: false }), false)).toEqual(
      ModuleStateTexts.disabled,
    );
  });

  it("says that it doesn't know a newer hub's state", () => {
    expect(shownModuleState(entry({ state: "hibernating" }), true)).toEqual({
      word: "Unknown",
      health: "informational",
    });
  });
});

// Settled: "A schema that the form can't render".
describe("AC-8: the form of a module's settings", () => {
  const schemaWith = (properties: Record<string, unknown>, more: object = {}) => ({
    type: "object",
    properties,
    ...more,
  });

  it("has a field for each property, in its order, with its title, hint and limits", () => {
    const form = configForm(
      schemaWith(
        {
          note: { type: "string", title: "Note", description: "A hint.", maxLength: 64 },
          retries: { type: "integer", minimum: 0, maximum: 5, default: 3, pattern: "^x$" },
          verbose: { type: "boolean", title: "Verbose" },
        },
        { required: ["retries"], additionalProperties: false },
      ),
    );
    expect(form).toEqual({
      kind: "fields",
      allowsOtherNames: false,
      fields: [
        {
          name: "note",
          required: false,
          schema: { type: "string", title: "Note", description: "A hint.", maxLength: 64 },
        },
        {
          name: "retries",
          required: true,
          schema: { type: "integer", title: "retries", minimum: 0, maximum: 5, default: 3 },
        },
        { name: "verbose", required: false, schema: { type: "boolean", title: "Verbose" } },
      ],
    });
  });

  it("names a field whose title can't be shown by its name, and leaves out such a hint", () => {
    const form = configForm(
      schemaWith({
        hidden: { type: "string", title: "Settings\u202E", description: "Two\nlines" },
        long: { type: "string", title: "x".repeat(201), description: "x".repeat(501) },
        empty: { type: "string", title: " " },
      }),
    );
    if (form.kind !== "fields") throw new Error(`the form is ${form.kind}`);
    const shownTexts: unknown[] = [];
    for (const field of form.fields)
      shownTexts.push([field.schema.title, field.schema.description]);
    expect(shownTexts).toEqual([
      ["hidden", undefined],
      ["long", undefined],
      ["empty", undefined],
    ]);
  });

  it("offers a text's choices once each, and leaves other choices to the hub", () => {
    const form = configForm(
      schemaWith({
        mode: { type: "string", enum: ["fast", "safe", "fast"] },
        level: { type: "integer", enum: [1, 2] },
        mixed: { type: "string", enum: ["a", 1] },
      }),
    );
    if (form.kind !== "fields") throw new Error(`the form is ${form.kind}`);
    expect(form.fields[0]?.schema.enum).toEqual(["fast", "safe"]);
    expect(form.fields[1]?.schema.enum).toBeUndefined();
    expect(form.fields[2]?.schema.enum).toBeUndefined();
  });

  // "Found in task g's security review": held to what titles are.
  it("is a plain text field with a choice that can't be shown, and leaves out such a default", () => {
    const unshowableTexts = ["safe\u202E", "x".repeat(201), "two\nlines", " "];
    for (const text of unshowableTexts) {
      const form = configForm(
        schemaWith({ mode: { type: "string", enum: ["fast", text], default: text } }),
      );
      expect(form).toEqual({
        kind: "fields",
        allowsOtherNames: true,
        fields: [{ name: "mode", required: false, schema: { type: "string", title: "mode" } }],
      });
    }
    const shownForm = configForm(
      schemaWith({
        mode: { type: "string", enum: ["fast", "x".repeat(200)], default: "x".repeat(200) },
      }),
    );
    if (shownForm.kind !== "fields") throw new Error(`the form is ${shownForm.kind}`);
    expect(shownForm.fields[0]?.schema.enum).toEqual(["fast", "x".repeat(200)]);
    expect(shownForm.fields[0]?.schema.default).toBe("x".repeat(200));
  });

  it("is none for a schema without fields", () => {
    expect(configForm({ type: "object" })).toEqual({ kind: "none" });
    expect(configForm(schemaWith({}))).toEqual({ kind: "none" });
  });

  it("can't be one for a nested schema, a list, a value without a type, 33 fields or a name outside the form's", () => {
    const tooManyProperties: Record<string, unknown> = {};
    for (let fieldNumber = 1; fieldNumber <= 33; fieldNumber += 1)
      tooManyProperties[`field${String(fieldNumber)}`] = { type: "string" };
    const schemas: Record<string, unknown>[] = [
      schemaWith({ nested: { type: "object", properties: {} } }),
      schemaWith({ list: { type: "array", items: { type: "string" } } }),
      schemaWith({ untyped: { title: "Untyped" } }),
      schemaWith({ either: { type: ["string", "null"] } }),
      schemaWith(tooManyProperties),
      schemaWith({ "with-dash": { type: "string" } }),
      schemaWith(Object.fromEntries([["_private", { type: "string" }]])),
      { properties: { note: { type: "string" } } },
      { type: "object", properties: [] },
    ];
    for (const schema of schemas) expect(configForm(schema)).toEqual({ kind: "unrenderable" });
    delete tooManyProperties.field33;
    expect(configForm(schemaWith(tooManyProperties)).kind).toBe("fields");
  });
});

// Settled: "What a save sends".
describe("AC-8: the whole config that a save sends", () => {
  const form = configForm({
    type: "object",
    additionalProperties: false,
    required: ["path", "retries", "verbose"],
    properties: {
      path: { type: "string" },
      retries: { type: "integer", default: 3 },
      verbose: { type: "boolean" },
      note: { type: "string" },
      level: { type: "string", default: "low" },
    },
  });

  it("is the stored one with the changed fields, and optional fields that were emptied left out", () => {
    const storedConfig = { path: "/srv", retries: 5, verbose: true, note: "old" };
    expect(
      wholeConfig(
        form,
        storedConfig,
        new Map<string, unknown>([
          ["path", "/data"],
          ["note", null],
        ]),
      ),
    ).toEqual({ path: "/data", retries: 5, verbose: true });
  });

  it("has each required field without a stored value as the form shows it, and no other default", () => {
    expect(wholeConfig(form, { path: "/srv" }, new Map())).toEqual({
      path: "/srv",
      retries: 3,
      verbose: false,
    });
    // An empty text isn't sent: the hub says at its field that it's required.
    expect(wholeConfig(form, {}, new Map())).toEqual({ retries: 3, verbose: false });
  });

  it("leaves out the names that the schema doesn't allow any more, and keeps those that it does", () => {
    const storedConfig = { path: "/srv", retries: 1, verbose: false, removed: "x" };
    expect(wholeConfig(form, storedConfig, new Map())).not.toHaveProperty("removed");
    const openForm = configForm({ type: "object", properties: { path: { type: "string" } } });
    expect(wholeConfig(openForm, { path: "/srv", extra: { kept: true } }, new Map())).toEqual({
      path: "/srv",
      extra: { kept: true },
    });
  });

  it("keeps a name such as __proto__ as a name", () => {
    const openForm = configForm({ type: "object", properties: { path: { type: "string" } } });
    const storedConfig = JSON.parse('{"__proto__": {"polluted": true}, "path": "/srv"}') as Record<
      string,
      unknown
    >;
    const config = wholeConfig(openForm, storedConfig, new Map());
    expect(Object.hasOwn(config, "__proto__")).toBe(true);
    expect(Object.getPrototypeOf(config)).toBe(Object.prototype);
  });

  it("is the stored one as it is without a form to change it", () => {
    const storedConfig = { nested: { depth: 1 } };
    expect(wholeConfig({ kind: "unrenderable" }, storedConfig, new Map())).toBe(storedConfig);
    expect(wholeConfig({ kind: "none" }, storedConfig, new Map())).toBe(storedConfig);
  });

  it("is the same as the stored one only with the same names and values", () => {
    const nestedValue = { depth: 1 };
    expect(
      isSameConfig({ path: "/a", extra: nestedValue }, { extra: nestedValue, path: "/a" }),
    ).toBe(true);
    expect(isSameConfig({ path: "/a" }, { path: "/a", retries: 2 })).toBe(false);
    expect(isSameConfig({ path: "/a", note: undefined }, { path: "/a", label: undefined })).toBe(
      false,
    );
    expect(isSameConfig({ extra: { depth: 1 } }, { extra: { depth: 1 } })).toBe(false);
  });
});

// Settled before building task b, "Config errors name their field".
describe("AC-8: what the hub refused of a config", () => {
  it("is at the form's fields, the config as a whole at none, and the rest as it is", () => {
    expect(
      configFieldDetails(
        new Map([
          ["/config/note", "Required."],
          ["/config", "Must be an object."],
          ["/config/a~1b", "Unknown field."],
          ["/configuration", "Odd."],
          ["/enabled", "Must be a boolean."],
        ]),
      ),
    ).toEqual(
      new Map([
        ["/note", "Required."],
        ["", "Must be an object."],
        ["/a~1b", "Unknown field."],
        ["/configuration", "Odd."],
        ["/enabled", "Must be a boolean."],
      ]),
    );
  });
});
