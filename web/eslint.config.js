import { defineConfigWithVueTs, vueTsConfigs } from "@vue/eslint-config-typescript";
import skipFormatting from "eslint-config-prettier/flat";
import pluginVue from "eslint-plugin-vue";

// Rules mirror docs/standards/quality.md. Prettier owns formatting; the rules
// re-enabled after skipFormatting are the owner's deliberate choices.
export default defineConfigWithVueTs(
  // openapi.gen.ts is generated from api/openapi.yaml (task generate).
  { ignores: ["dist/**", "coverage/**", "test-results/**", ".e2e/**", "src/api/openapi.gen.ts"] },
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
);
