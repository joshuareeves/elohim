// Test cases for the naming rule in eslint.config.js, which scripts/namingRule.test.ts
// lints this file against: each "ruleid" line must be reported, nothing else may be.
// It's never imported, and the project's own lint run skips it.
import * as path from "node:path";
// ruleid: naming
import * as utilModule from "node:util";

// A call result, so the cases below are checked as camel-case names, not as
// module-level constants (which are Pascal case; see the end of the file).
function sample(): string {
  return "x";
}

// ruleid: naming
export const navItems = sample();

// ruleid: naming
export const hexDigest = sample();

// ruleid: naming
export const crumbs = sample();

// Abbreviations, in each kind of declaration.

// ruleid: naming
export const buf = new Uint8Array(1);

// ruleid: naming
export const msgText = sample();

// ruleid: naming
export function parseArgs(): void {}

// ruleid: naming
export function describe(cfg: string): string {
  return cfg;
}

// ruleid: naming
export class ReqHandler {}

// ruleid: naming
export interface RespBody {
  // ruleid: naming
  addrList: string[];
}

// ruleid: naming
export type TmpValue = number;

// ruleid: naming
export enum DirKind {
  // ruleid: naming
  SrcTree,
}

export class Holder {
  // ruleid: naming
  connCount = 0;

  // ruleid: naming
  initState(): void {}

  // ok: naming
  initialize(): void {}

  // ruleid: naming
  resolveAddr(): void {}
}

export const settings = {
  // ruleid: naming
  srcPath: "x",
  // ruleid: naming
  envName() {
    return "x";
  },
};

// ruleid: naming
export const hubCert2 = sample();

// ruleid: naming
export const hubDb = sample();

// ruleid: naming
export function identity<ArgValue>(value: ArgValue): ArgValue {
  return value;
}

// All-caps initialisms and SCREAMING_CASE.

// ruleid: naming
export const machineID = sample();

// ruleid: naming
export const hubURL = sample();

// ruleid: naming
export function parseJSON(): void {}

// ruleid: naming
export class APIClient {}

// ruleid: naming
export const MAX_RETRIES = 3;

// err, as in Go: errors are named after what failed.

// ruleid: naming
export const err = new Error("x");

export function parse(text: string): unknown {
  try {
    return JSON.parse(text);
    // ruleid: naming
  } catch (err) {
    return null;
  }
}

// Destructuring under a new name is checked.
export function renamed({
  // ruleid: naming
  innerHTML: markupHTML,
}: Element): string {
  return markupHTML;
}

// Names that pass.

// ok: naming
export const buffer = new Uint8Array(1);

// ok: naming
export const machineId = sample();

// ok: naming
export const hubUrl = sample();

// ok: naming
export function parseJson(): void {}

// ok: naming
export class ApiClient {}

// ok: naming
export const informationText = sample();

// ok: naming
export const restfulTransaction = sample();

// ok: naming
export const Breadcrumbs = { navigation: "x", hexadecimal: "x" };

// ok: naming
export const parseError = new Error("x");

// ok: naming
export const Point = { x: 1, y: 2, id: 3, config: 4 };

// The stat panel type is a contract name, not an abbreviation (eslint.config.js).
// ok: naming
export const StatOptions = { stat: true };

// Names an outside format fixes.

export const requestHeaders = {
  // ok: naming
  "Content-Type": "application/json",
  // ok: naming
  "aria-label": "x",
  // ok: naming
  "onUpdate:modelValue"() {},
};

// ok: naming
export const query = { queryFn: () => 1 };

export class FakeSocket {
  // ok: naming
  static readonly CONNECTING = 0;
}

// ok: naming
export function destructured({ innerHTML }: Element): string {
  return innerHTML;
}

// ok: naming
export const second = ["a", "b"].map((_, position) => position);

// ruleid: naming
export const third = ["a", "b"].map((_item, position) => position);

// ruleid: naming
export const fourth = ["a", "b"].map((__, position) => position);

// A used parameter is named; _ is only for one that's thrown away.
// ruleid: naming
export const tripled = [1].map((_) => _ * 3);

// Generic type parameters may start with T, followed by what the type is.
// Interfaces take no I prefix.

// ok: naming
export function first<TValue>(values: TValue[]): TValue | undefined {
  return values[0];
}

// ok: naming
export function last<Value>(values: Value[]): Value | undefined {
  return values.at(-1);
}

// ruleid: naming
export function only<TValueID>(value: TValueID): TValueID {
  return value;
}

// ruleid: naming
export function wrap<TArg>(value: TArg): TArg {
  return value;
}

// ruleid: naming
export interface IList {
  // ok: naming
  size: number;
}

// ok: naming
export interface List {
  size: number;
}

// ruleid: naming
export interface IUIState {
  size: number;
}

// A module-level const is Pascal case, like a property, unless its value
// involves a function, or a call or new other than a set or map of
// written-out values.

// ok: naming
export const MaximumRetries = 3;

// ok: naming
export const DefaultRange = "1h" as const;

// ok: naming
export const Names = ["x"];

// ok: naming
export const KnownNames = new Set(["a", "b"]);

// ok: naming
export const OptionalLimits: { retries: number } | undefined = { retries: 3 };

// ruleid: naming
export const maximumRetries = 3;

// ruleid: naming
const defaultLabel = "x";

// ruleid: naming
export const isEnabled = true;

// ruleid: naming
export const offset = -1 as const;

// ruleid: naming
export const dayMilliseconds = 24 * 60 * 60 * 1000;

// ruleid: naming
export const greeting = `hello`;

// ruleid: naming
export const range = "1h" as const;

// ruleid: naming
export const typedLabel: string = "x";

// ruleid: naming
export const limits = { retries: 3 };

// ruleid: naming
export const names = ["x"];

// ruleid: naming
export const namePattern = /^[a-z]+$/;

// ruleid: naming
export const doubled = MaximumRetries * 2;

// ruleid: naming
export const firstName = Names[0];

// ruleid: naming
export const retries = OptionalLimits?.retries;

// ruleid: naming
export const used = [path, utilModule, defaultLabel];

// ruleid: naming
export const knownNames = new Set(["a", "b"]);

// ruleid: naming
export const labelsByName = new Map([["a", "A"]]);

// ruleid: naming
export const knownNamesCopy = new Set(Names);

// Anything involving a function, or any other call or new, stays camel case,
// as do locals.

// ok: naming
export const seen = new Set<string>();

// ok: naming
export const sampledNames = new Set([sample()]);

// ok: naming
export const namesFromCall = new Set(sample());

// ok: naming
export const signal = new AbortController().signal;

// ok: naming
export const sampleLength = sample().length;

// ok: naming
export const parsed = sample() as unknown as { value: string };

// ok: naming
export const address = `${sample()}/api`;

// ok: naming
export const total = sample().length + 1;

// ok: naming
export const sources = {
  load() {
    return 1;
  },
};

// ok: naming
export const label = defaultLabel.toUpperCase();

// ok: naming
export const joined = Names.map((name) => name.trim()).join(",");

// ok: naming
export const loaded = await Promise.resolve(1);

// ok: naming
export const castLabel = sample() as string;

// ok: naming
export const greetingFor = (name: string) => `hello ${name}`;

// ok: naming
export const formatter = function (value: number): string {
  return String(value);
};

export function local(): number {
  // ok: naming
  const retryLimit = 3;
  return retryLimit;
}
