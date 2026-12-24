import { defineConfigWithVueTs, vueTsConfigs } from "@vue/eslint-config-typescript";
import skipFormatting from "eslint-config-prettier/flat";
import pluginVue from "eslint-plugin-vue";

// Abbreviations banned in names (quality.md §1). Keep this list the same as
// the one in the elohim-no-abbreviations rule in .semgrep/naming.yml, which
// bans them in Go; scripts/namingRule.test.ts fails when the two differ. One
// word is left out on purpose: "stat", which in the UI is the stat panel type
// (ARCHITECTURE.md §8, api/screen.schema.json), a name the contract fixes.
// prettier-ignore
const abbreviations = [
  "args", "arg", "info", "stats", "chmod", "chown", "mkdir", "getenv", "stdout", "stderr", "stdin",
  "cfg", "conf", "req", "resp", "res", "tmp", "temp", "idx", "buf", "msg", "pkg", "dir", "dst", "src",
  "num", "cnt", "val", "str", "fn", "cb", "ptr", "obj", "elem", "env", "addr", "conn", "db", "tx",
  "cert", "priv", "pub", "der", "pem", "dist", "impl", "util", "init", "nav", "hex", "crumbs",
];

// The same regex as naming.yml's: a banned word as a whole camel-case word
// (buf, bufSize, readBuf, Buf2 match; buffer, Argument, RESTful don't).
// Its (?i:...) group needs Node 23 or later, hence engines in package.json.
const abbreviationPattern = `^.*?(?:^|(?=[A-Z]))(?=[A-Za-z][a-z])(?i:(?:${abbreviations.join("|")}))(?:[A-Z0-9]|$)`;

// Keys and members whose spelling an outside API fixes. Add a name here only
// for that reason, with the API it comes from.
// prettier-ignore
const outsideNames = [
  "queryFn", // TanStack Query's query option
  "CONNECTING", "OPEN", "CLOSED", // WebSocket's ready-state constants, on test fakes
  "ignoreDefaultArgs", // Playwright's option for launching a browser
  "baseURL", // Playwright's option for the origin of a test's pages
  "env", // Node's option for a child process's environment (child_process.spawn)
];

// A module-level const is Pascal case, like a property (quality.md §1):
// written-out values, lists, patterns, lookup tables, sets and maps of
// written-out values, and values derived from them (MaximumRetries,
// DustyColors, new Set(["a", "b"]), Margin.top + 1). It stays camel case when
// its value involves a function, or any call or new other than such a set or
// map (queryClient, properties = defineProps(), new AbortController().signal).
// A selector, because naming-convention can only tell values apart by type.
// Both directions are checked, from the same parts. A component or class
// bound to a const is Pascal case whatever its value: <script setup> resolves
// the tag <PanelHost> only to a binding named PanelHost. Components are
// recognized by Vue's define functions, also inside up to two wrappers (as,
// satisfies, markRaw); other forms, such as a typed FunctionalComponent arrow
// or an options-object stub, are left to review.
const writtenOutCollection =
  '[callee.name=/^(Set|Map)$/][arguments.length=1]:matches([arguments.0.type="ArrayExpression"], [arguments.0.type="Identifier"][arguments.0.name=/^[A-Z]/])';
const computedPart = [
  "ArrowFunctionExpression",
  "FunctionExpression",
  "CallExpression",
  "TaggedTemplateExpression",
  "ImportExpression",
  `NewExpression:not(${writtenOutCollection})`,
].join(", ");
const moduleConstant =
  ':matches(Program, ExportNamedDeclaration) > VariableDeclaration[kind="const"] > ' +
  'VariableDeclarator[id.type="Identifier"][init]';
const componentOrClassValue =
  ":matches(ClassExpression, CallExpression[callee.name=/^(defineComponent|defineAsyncComponent|defineCustomElement)$/])";
const componentWrapper =
  ':matches(TSAsExpression, TSSatisfiesExpression, CallExpression[callee.name="markRaw"])';
// esquery's :has(> A > B) matches nothing, hence the nesting.
const wrappedOnce = `${componentWrapper}:has(> ${componentOrClassValue})`;
const wrappedTwice = `${componentWrapper}:has(> ${wrappedOnce})`;
const componentOrClass = `:has(> :matches(${componentOrClassValue}, ${wrappedOnce}, ${wrappedTwice}))`;
const constantInCamelCase = `${moduleConstant}[id.name=/^[a-z]/]:not(:has(${computedPart}))`;
const computedInPascalCase = `${moduleConstant}[id.name=/^[A-Z]/]:has(${computedPart}):not(${componentOrClass})`;
// Names are checked for abbreviations and for being a single letter other
// than x and y, the coordinates (quality.md §1; review checks that they are).
// One check, because naming-convention takes one custom regex per name, and
// it reaches type parameters, interfaces and type members, which id-length
// doesn't. The lone _ throwaway has its own entry below.
const nameRules = {
  format: ["strictCamelCase", "StrictPascalCase"],
  custom: { regex: `^[^xy]$|(?:${abbreviationPattern})`, match: false },
};
// The same checks, as a selector, for the names naming-convention doesn't
// reach (catch parameters, and the names in types listed below): a single
// letter but x and y, an abbreviation, two capitals in a row or an
// underscore. One pattern for all of them, so T before a capital (infer
// TItem) passes on any of these names; review catches TCount elsewhere.
const misnamed = `:matches([name=/^[^xy]$/], [name=/${abbreviationPattern}/], [name=/^[A-SU-Z][A-Z]|.[A-Z]{2}|_/])`;
const signature =
  ":matches(TSFunctionType, TSConstructorType, TSMethodSignature, TSCallSignatureDeclaration, TSConstructSignatureDeclaration)";
const unreachedTypeName = `:matches(${[
  `${signature} > Identifier.params`,
  `${signature} > RestElement.params > Identifier.argument`,
  "TSIndexSignature > Identifier.parameters",
  "TSMappedType > Identifier.key",
  "TSInferType > TSTypeParameter > Identifier.name",
].join(", ")})${misnamed}`;

// What a caught error may not be called, in a catch clause or in the function given
// to a promise's catch: these say only that something failed, not what. id-denylist
// has "err". The function given to then as its second is left to review.
const generalErrorName = "[name=/^(error|exception|failure|reason|thrown)$/]";
const caughtError = `:matches(${[
  "CatchClause > Identifier.param",
  'CallExpression[callee.property.name="catch"] > :function.arguments > Identifier.params',
].join(", ")})`;

// Rules mirror docs/standards/quality.md. Prettier owns formatting; the rules
// re-enabled after skipFormatting are the owner's deliberate choices.
export default defineConfigWithVueTs(
  // src/api/*.gen.ts are generated from api/ (task generate). The fixtures
  // break rules on purpose; scripts/namingRule.test.ts lints them itself.
  {
    ignores: [
      "dist/**",
      "dist-with-fixtures/**",
      "coverage/**",
      "test-results/**",
      ".e2e/**",
      "src/api/*.gen.ts",
      "src/testing/*.fixture.*",
    ],
  },
  pluginVue.configs["flat/recommended"],
  vueTsConfigs.strictTypeChecked,
  skipFormatting,
  {
    rules: {
      curly: ["error", "multi-or-nest"],
      "no-nested-ternary": "error",
      "no-empty": "error",
      "@typescript-eslint/no-unnecessary-condition": "error",
    },
  },
  {
    // Names (quality.md §1): no abbreviations, and camel or Pascal case with
    // no two capitals in a row (machineId, not machineID), which strict camel
    // case enforces. That also rules out SCREAMING_CASE and underscores.
    // vite.config.ts and playwright.config.ts stay out: nearly every key in
    // them is the tool's own (outDir, testDir, env), not a name we chose.
    files: ["src/**/*.{ts,vue}", "e2e/**/*.ts", "scripts/**/*.ts"],
    rules: {
      // Errors are named after what failed (openError), as in Go, where
      // .semgrep/naming.yml bans err.
      "id-denylist": ["error", "err"],
      "no-restricted-syntax": [
        "error",
        {
          selector: constantInCamelCase,
          message:
            "A module-level const is Pascal case, like a property (MaximumRetries), unless it holds a function or the result of a call or new (quality.md §1).",
        },
        {
          selector: computedInPascalCase,
          message:
            "A module-level const that holds a function or the result of a call or new is camel case (queryClient), not Pascal case (quality.md §1).",
        },
        {
          selector: `CatchClause > Identifier.param${misnamed}`,
          message:
            "A caught error is named after what failed (parseError), in full, in camel case (quality.md §1).",
        },
        {
          selector: `${caughtError}${generalErrorName}`,
          message:
            "A caught error is named after what failed: parseError, not error (quality.md §1).",
        },
        {
          selector: unreachedTypeName,
          message:
            "A parameter, key or inferred type in a type is named for what it holds, in full, in camel or Pascal case: no single letter but x and y (quality.md §1).",
        },
      ],
      "@typescript-eslint/naming-convention": [
        "error",
        { selector: "default", ...nameRules },
        {
          // Keys that need quotes ("Content-Type", "aria-label",
          // "onUpdate:modelValue") belong to an outside format, not to us.
          selector: ["objectLiteralProperty", "objectLiteralMethod", "typeProperty"],
          modifiers: ["requiresQuotes"],
          format: null,
        },
        {
          selector: ["objectLiteralProperty", "objectLiteralMethod", "classProperty"],
          filter: { regex: `^(?:${outsideNames.join("|")})$`, match: true },
          format: null,
        },
        {
          // const { baseURL } = ... takes the source's property name, which is
          // checked where it's declared (or is an outside API's). Renamed
          // bindings ({ baseURL: hubOrigin }) are still checked.
          selector: ["variable", "parameter"],
          modifiers: ["destructured"],
          format: null,
        },
        {
          // A lone _ is the throwaway: an unused parameter before a used one.
          selector: "parameter",
          modifiers: ["unused"],
          filter: { regex: "^_$", match: true },
          format: null,
        },
        {
          // The one allowed pair of capitals: T before a generic type
          // parameter, followed by what the type is (TItem, TKey). The rest
          // of the name is checked as usual.
          selector: "typeParameter",
          filter: { regex: "^T[A-Z]", match: true },
          prefix: ["T"],
          ...nameRules,
        },
      ],
    },
  },
);
