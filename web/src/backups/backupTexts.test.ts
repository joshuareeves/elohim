import { existsSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { ComposeLine, folderCommand, guideUrl } from "./backupTexts";

const HubUserId = 10443;

// m2/backup AC-15: Settings → Backups and the page for users say the same.
describe("docs/backing-up-the-hub.md", () => {
  it("has the line for compose.yaml and the command for an ordinary folder", () => {
    const guide = readFileSync("../docs/backing-up-the-hub.md", "utf8");
    const lines = new Set<string>();
    for (const line of guide.split("\n")) lines.add(line.trim());
    expect(lines).toContain(ComposeLine.trim());
    expect(lines).toContain(folderCommand(HubUserId));
  });

  it("is what the page links to", () => {
    const [, path = ""] = guideUrl("v0.3.0").split("/blob/v0.3.0/");
    expect(path).toMatch(/^docs\/.+\.md$/);
    expect(existsSync(`../${path}`)).toBe(true);
  });
});
