import { describe, expect, it } from "vitest";

import type { FormSchema } from "../api/screen.gen";
import {
  areStoredAlike,
  fieldError,
  formFields,
  formPayload,
  initialValues,
  storedChanges,
  tidyListText,
} from "./formModel";

const Schema: FormSchema = {
  type: "object",
  properties: {
    name: { type: "string", title: "Name", minLength: 2, maxLength: 4 },
    port: { type: "integer", title: "Port", minimum: 1, maximum: 65535 },
    ratio: { type: "number", title: "Ratio", maximum: 1 },
    platform: { type: "string", title: "Platform", enum: ["Docker", "Linux"] },
    paused: { type: "boolean", title: "Paused", default: true },
    note: { type: "string", title: "Note", pattern: "^(a+)+$" },
  },
  required: ["name", "port"],
};
const fields = formFields(Schema);

function field(name: string) {
  for (const candidate of fields) if (candidate.name === name) return candidate;
  throw new Error(`no field ${name}`);
}

// AC-10: the form panel validates against its JSON Schema, inline.
describe("form model", () => {
  it("lists fields in the schema's order, marking the required ones", () => {
    const summary: string[] = [];
    for (const candidate of fields)
      summary.push(`${candidate.name}${candidate.required ? "*" : ""}`);
    expect(summary).toEqual(["name*", "port*", "ratio", "platform", "paused", "note"]);
  });

  it("starts from the bound data, then the defaults, then empty", () => {
    expect(initialValues(fields, { name: "nas", port: 7475, ratio: "wrong type" })).toEqual({
      name: "nas",
      port: "7475",
      ratio: "",
      platform: "",
      paused: true,
      note: "",
    });
    // A bound value of the wrong kind falls back to the default, not into the field.
    expect(initialValues(fields, { name: 7, paused: "no" })).toMatchObject({
      name: "",
      paused: true,
    });
    expect(initialValues(fields, { paused: false })).toMatchObject({ paused: false });
  });

  it("says what's wrong and how to fix it", () => {
    expect(fieldError(field("name"), "")).toBe("Enter a value.");
    expect(fieldError(field("name"), "n")).toBe("Enter at least 2 characters.");
    expect(fieldError(field("name"), "nasty")).toBe("Enter at most 4 characters.");
    // Characters are code points: four emoji fit four characters.
    expect(fieldError(field("name"), "😀😀😀😀")).toBeUndefined();
    expect(fieldError(field("port"), "7475.5")).toBe("Enter a whole number.");
    expect(fieldError(field("port"), "port")).toBe("Enter a whole number.");
    expect(fieldError(field("port"), "0")).toBe("Enter a whole number from 1 to 65535.");
    expect(fieldError(field("ratio"), "1.5")).toBe("Enter a number of 1 or less.");
    expect(fieldError(field("platform"), "Windows")).toBe("Pick one of the choices.");
    expect(fieldError(field("ratio"), "")).toBeUndefined();
    expect(fieldError(field("port"), " 7475 ")).toBeUndefined();
  });

  // A module's pattern could backtrack for ever in the browser; the hub checks it.
  it("leaves pattern to the hub", () => {
    expect(fieldError(field("note"), `${"a".repeat(40)}!`)).toBeUndefined();
  });

  it("submits numbers as numbers and leaves empty optional fields out", () => {
    expect(
      formPayload(fields, {
        name: "nas",
        port: " 7475 ",
        ratio: "",
        platform: "Docker",
        paused: false,
        note: "",
      }),
    ).toEqual({ name: "nas", port: 7475, platform: "Docker", paused: false });
  });
});

// m1/host-screens AC-11: a form for stored values sends only what was changed.
describe("stored changes", () => {
  const stored = { name: "nas", port: "7475", ratio: "0.5", platform: "Docker", paused: true };
  const changesTo = (typed: Record<string, string | boolean>) =>
    Object.fromEntries(storedChanges(fields, new Map(Object.entries(typed)), stored));

  it("are the fields that aren't what's stored, as the hub is sent them", () => {
    expect(changesTo({ name: " pi ", port: "22", paused: false })).toEqual({
      name: "pi",
      port: 22,
      paused: false,
    });
    expect(changesTo({})).toEqual({});
  });

  it("leave out what comes to the same as what's stored", () => {
    expect(changesTo({ name: " nas ", port: "07475", ratio: ".50", paused: true })).toEqual({});
  });

  it("have null for an optional field that was emptied, and nothing if it was empty", () => {
    expect(changesTo({ platform: " ", note: "" })).toEqual({ platform: null });
  });

  it("have what isn't a number as it was typed, so that it's a change to put right", () => {
    expect(changesTo({ port: "ssh" })).toEqual({ port: "ssh" });
  });
});

// m2/accounts-and-sessions AC-18: a field that holds a list has an entry on each line.
describe("a field that holds a list", () => {
  const [servers, name] = formFields(
    {
      type: "object",
      properties: {
        servers: { type: "string", title: "Servers" },
        name: { type: "string", title: "Name" },
      },
    },
    { servers: { default: ["one.example.com"] } },
  );
  if (servers === undefined || name === undefined) throw new Error("the form has two fields");
  const changesTo = (typed: string, stored: string) =>
    Object.fromEntries(
      storedChanges([servers, name], new Map([["servers", typed]]), { servers: stored }),
    );

  it("shows the stored entries, and none for an empty list instead of the default", () => {
    const shown = (current: unknown) =>
      initialValues([servers, name], { servers: current }).servers;
    expect(shown(["two.example.com", "three.example.com:8443"])).toBe(
      "two.example.com\nthree.example.com:8443",
    );
    expect(shown([])).toBe("");
    expect(shown("two.example.com")).toBe("");
    expect(shown(["two.example.com", 3])).toBe("");
  });

  it("is sent as a list, trimmed and without empty lines, also when it's empty", () => {
    expect(changesTo(" two.example.com \n\n\tthree.example.com", "")).toEqual({
      servers: ["two.example.com", "three.example.com"],
    });
    expect(changesTo(" \n ", "two.example.com")).toEqual({ servers: [] });
  });

  it("isn't changed by spaces and empty lines, but by the order", () => {
    expect(changesTo("two.example.com\n\n", "two.example.com")).toEqual({});
    expect(areStoredAlike(servers, "a\nb", "b\na")).toBe(false);
  });

  it("is tidied to the lines that are sent", () => {
    expect(tidyListText("\n a \n \nb c\n")).toBe("a\nb c");
  });
});
