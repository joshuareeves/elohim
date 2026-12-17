import type { ItemLink } from "../api/screen.gen";
import { resolvePointer } from "./pointer";
import { asText } from "./values";

// Encoding leaves these as they are, and a router reads them as "this
// segment" and "the one above".
const pathSegmentsThatMove = new Set([".", ".."]);

/**
 * The page an item links to: the declared path with each {name} filled from
 * the item and percent-encoded, so a value from the API (a machine ID) can't
 * add path segments or a query. A value of "." or "..", which would remove
 * segments, counts as missing. Returns undefined when a value is missing,
 * so the item shows without a link rather than with a broken one.
 */
export function itemLinkPath(link: ItemLink, item: unknown): string | undefined {
  const missing: string[] = [];
  const path = link.path.replace(/\{([a-z][A-Za-z0-9]*)\}/g, (_placeholder, name: string) => {
    const pointer = Object.hasOwn(link.parameters, name) ? link.parameters[name] : undefined;
    const value = pointer === undefined ? undefined : asText(resolvePointer(item, pointer));
    if (value === undefined || value === "" || pathSegmentsThatMove.has(value)) {
      missing.push(name);
      return "";
    }
    return encodeURIComponent(value);
  });
  return missing.length > 0 ? undefined : path;
}
