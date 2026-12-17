import type { Panel, Screen } from "../api/screen.gen";
// The gallery the hub embeds and validates against api/screen.schema.json
// (internal/hub/screens tests): the panel declarations tests render.
import declaration from "../../../internal/hub/screens/core/panel-gallery.json";

/** The panel gallery screen declaration. */
export const GalleryScreen = declaration as Screen;

/** A panel of the gallery by ID; throws if there's none, so a renamed panel fails loudly. */
export function galleryPanel(id: string): Panel {
  for (const section of GalleryScreen.sections)
    for (const panel of section.panels) if (panel.id === id) return panel;

  throw new Error(`the panel gallery has no panel ${id}`);
}
