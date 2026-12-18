// @vitest-environment node
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { describe, expect, it } from "vitest";

// Longer than Vitest's 5 s default: the first test to run pays for loading
// ESLint and the project config, and under load (parallel worktrees, `task
// check`) that took up to 7.5 s. 30 s is about four times the slowest run seen.
// It applies to every test in this file, not project-wide: the others should
// still fail fast.
const TimeoutMilliseconds = 30_000;
const webDirectory = fileURLToPath(new URL("..", import.meta.url));
const NamingRule = "@typescript-eslint/naming-convention";
// The fixtures' "naming" covers every rule that enforces quality.md §1 names.
const NamingRules = new Set([NamingRule, "id-denylist", "no-restricted-syntax"]);
// ignore: false, because the project's own lint run skips the fixtures.
const eslint = new ESLint({ cwd: webDirectory, ignore: false });

function readWebFile(relativePath: string): string {
  return readFileSync(fileURLToPath(new URL(`../${relativePath}`, import.meta.url)), "utf8");
}

/** The lines a fixture marks with a "ruleid: naming" comment on the line before. */
function markedLines(text: string): number[] {
  const marked: number[] = [];
  const lines = text.split("\n");
  for (const [lineIndex, line] of lines.entries())
    if (line.trim() === "// ruleid: naming") marked.push(lineIndex + 2);
  return marked;
}

/** The lines the naming rules report in a fixture, one entry per line. */
async function reportedLines(relativePath: string): Promise<number[]> {
  const results = await eslint.lintFiles(relativePath);
  const reported = new Set<number>();
  for (const result of results) {
    for (const message of result.messages) {
      // A parse error would report nothing for the rule, and pass as "no names flagged".
      expect(message.fatal ?? false, message.message).toBe(false);
      if (message.ruleId !== null && NamingRules.has(message.ruleId)) reported.add(message.line);
    }
  }
  return [...reported].sort((first, second) => first - second);
}

/** The naming rules' settings for a file, as the project config resolves them. */
async function namingSettings(relativePath: string): Promise<unknown[]> {
  const config = await eslint.calculateConfigForFile(relativePath);
  const settings: unknown[] = [];
  for (const rule of NamingRules) settings.push(config?.rules?.[rule]);
  return settings;
}

describe("naming rule (quality.md §1)", { timeout: TimeoutMilliseconds }, () => {
  it.each(["src/testing/namingRule.fixture.ts", "src/testing/namingRule.fixture.vue"])(
    "reports exactly the marked names in %s",
    async (fixture) => {
      const marked = markedLines(readWebFile(fixture));
      expect(marked.length).toBeGreaterThan(0);
      expect(await reportedLines(fixture)).toEqual(marked);
    },
  );

  it.each(["e2e/shell.spec.ts", "scripts/checkColorLiterals.ts"])(
    "applies to %s as it does to src/",
    async (otherPath) => {
      const sourceSettings = await namingSettings("src/main.ts");
      for (const setting of sourceSettings) expect(setting).toBeDefined();
      expect(await namingSettings(otherPath)).toEqual(sourceSettings);
    },
  );

  it("skips generated code", async () => {
    const projectLint = new ESLint({ cwd: webDirectory });
    expect(await projectLint.isPathIgnored("src/api/openapi.gen.ts")).toBe(true);
  });

  // The Go rule (.semgrep/naming.yml) and this one ban the same words with the
  // same regex, except "stat", the stat panel type in the UI.
  it("bans the same abbreviations as the Go rule", () => {
    const semgrepRegexMatch = /regex: '(.*\(\?i:\(\?:(.*?)\)\).*)'/.exec(
      readWebFile("../.semgrep/naming.yml"),
    );
    const eslintListMatch = /const abbreviations = \[([^\]]*)\]/.exec(
      readWebFile("eslint.config.js"),
    );
    if (semgrepRegexMatch === null || eslintListMatch === null)
      throw new Error("abbreviation list not found in naming.yml or eslint.config.js");
    const [, goPattern = "", goGroup = ""] = semgrepRegexMatch;
    const goWords = goGroup.split("|").filter((word) => word !== "stat");
    const typeScriptWords: string[] = [];
    for (const match of (eslintListMatch[1] ?? "").matchAll(/"(\w+)"/g))
      typeScriptWords.push(match[1] ?? "");
    expect(typeScriptWords).toEqual(goWords);
    expect(readWebFile("eslint.config.js")).toContain(
      `\`${goPattern.replace(goGroup, '${abbreviations.join("|")}')}\``,
    );
  });
});
