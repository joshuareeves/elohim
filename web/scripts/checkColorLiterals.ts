// Run by `npm run check:colors` (part of task check): fails on a color
// literal in web/src outside the token definitions.
import { fileURLToPath } from "node:url";

import { findColorLiteralsInDirectory } from "./colorLiterals.ts";

const sourceDirectory = fileURLToPath(new URL("../src", import.meta.url));
const found = findColorLiteralsInDirectory(sourceDirectory);
for (const literal of found) {
  console.error(
    `${literal.file}:${String(literal.line)}: color literal "${literal.text}"; use a token from tokens.css`,
  );
}
if (found.length > 0) process.exit(1);
