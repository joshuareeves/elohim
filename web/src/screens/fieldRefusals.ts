/** What the hub refused of a form's values (`RefusedFieldsError`), sorted by where the form shows it. */
export interface PlacedRefusal {
  /** What the hub said about each field, by its name. */
  atFields: Map<string, string>;
  /** What it said about no field of the form, each as a sentence that names what it's about. */
  elsewhere: string[];
}

/** A JSON pointer's first token, unescaped (RFC 6901), or undefined for the empty pointer. */
function firstToken(pointer: string): string | undefined {
  if (!pointer.startsWith("/")) return undefined;
  const end = pointer.indexOf("/", 1);
  const token = end < 0 ? pointer.slice(1) : pointer.slice(1, end);
  return token.replaceAll("~1", "/").replaceAll("~0", "~");
}

/**
 * Sorts the hub's details by field (docs/specs/m1/settings-screens.md, "Errors
 * at fields"): a detail at a field's pointer, or below it, belongs to that
 * field; several for one field are one message. What isn't about one of
 * `fieldNames` is named by what it's about, never shown as a pointer, for the
 * Save bar or beside the button.
 */
export function placeRefusal(
  fieldDetails: ReadonlyMap<string, string>,
  fieldNames: readonly string[],
): PlacedRefusal {
  const names = new Set(fieldNames);
  const atFields = new Map<string, string>();
  const elsewhere: string[] = [];
  for (const [pointer, detail] of fieldDetails) {
    const name = firstToken(pointer);
    if (name === undefined) elsewhere.push(detail);
    else if (!names.has(name)) elsewhere.push(`${name}: ${detail}`);
    else {
      const earlier = atFields.get(name);
      atFields.set(name, earlier === undefined ? detail : `${earlier} ${detail}`);
    }
  }
  return { atFields, elsewhere };
}
