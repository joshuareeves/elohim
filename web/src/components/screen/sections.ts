import type { Screen, Section as DeclaredSection } from "../../api/screen.gen";
import { moduleOfSection } from "../../screens/modulePanels";
import type { Section } from "../shell/SectionList.vue";

/**
 * The entries of a screen's section list, a module's with its ID; undefined for
 * a screen with one section, which has no list.
 */
export function listedSections(screen: Screen): Section[] | undefined {
  const sections: Section[] = [];
  for (const { id, title, group } of screen.sections)
    sections.push({ id, label: title, group, moduleId: moduleOfSection(id) });

  return sections.length > 1 ? sections : undefined;
}

/** The declared section with this ID, or else the first. */
export function sectionShown(screen: Screen, sectionId: string): DeclaredSection {
  for (const section of screen.sections) if (section.id === sectionId) return section;

  return screen.sections[0];
}
