// What the hub serves of a module's panels on the host screen
// (docs/specs/m1/settings-screens.md, "Settled before building task c"): every
// ID of a module's section and panels begins with the module's ID and "--",
// which no ID of the core has.

const ServedIdSeparator = "--";

/** A module's ID (api/screen.schema.json's ModuleID). */
export const ModuleIdPattern = /^[a-z][a-z0-9_]{0,31}$/;

// What the hub serves a module's one section under.
const OwnSectionId = "section";

/**
 * The ID of the module that a served section or panel is from, or undefined for
 * one of the core's. The hub checks the ID and puts it there, so unlike a title it
 * can't imitate anything: it's what the page says a module's panels are from.
 */
export function moduleIdOf(servedId: string): string | undefined {
  const separatorIndex = servedId.indexOf(ServedIdSeparator);
  if (separatorIndex < 0) return undefined;
  const moduleId = servedId.slice(0, separatorIndex);
  return ModuleIdPattern.test(moduleId) ? moduleId : undefined;
}

/**
 * The module whose own section a section ID is, such as one in the page's
 * address: undefined for anything else, the core's sections included.
 */
export function moduleOfSection(sectionId: unknown): string | undefined {
  if (typeof sectionId !== "string") return undefined;
  const moduleId = moduleIdOf(sectionId);
  return moduleId !== undefined && sectionId === `${moduleId}${ServedIdSeparator}${OwnSectionId}`
    ? moduleId
    : undefined;
}

/**
 * What a module's panel or section says of whose it is, where its own words could
 * pass for Elohim's (a header action's tooltip, a section's entry in the list).
 */
export function moduleOriginNote(moduleId: string): string {
  return `From the module ${moduleId} of this host's agent, not from Elohim itself.`;
}

/**
 * The ID of the host page's section where its modules are enabled, configured
 * and retried (m1/settings-screens AC 8), which a module's panels link to.
 */
export const ModulesSectionId = "modules";
