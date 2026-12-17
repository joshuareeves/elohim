/**
 * Picks a field out of a panel's data with a JSON pointer (RFC 6901), as
 * screen declarations name fields. The empty pointer is the whole document.
 * Returns `undefined` when anything along the way is missing, so a field the
 * hub didn't send reads as absent rather than throwing. Only the data's own
 * properties are followed (never `__proto__` or inherited ones), and array
 * indexes must be plain decimal numbers, as the RFC requires.
 */
export function resolvePointer(document: unknown, pointer: string): unknown {
  if (pointer === "") return document;
  if (!pointer.startsWith("/")) return undefined;
  let current = document;
  for (const escaped of pointer.slice(1).split("/")) {
    // ~1 before ~0, so "~01" unescapes to "~1" and not "/" (RFC 6901 §4).
    const token = escaped.replaceAll("~1", "/").replaceAll("~0", "~");
    if (Array.isArray(current)) {
      if (!/^(?:0|[1-9][0-9]*)$/.test(token)) return undefined;
      current = current[Number(token)];
    } else if (typeof current === "object" && current !== null && Object.hasOwn(current, token))
      current = (current as Record<string, unknown>)[token];
    else return undefined;
  }
  return current;
}
