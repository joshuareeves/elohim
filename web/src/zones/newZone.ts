import type { Panel } from "../api/screen.gen";

/**
 * The form of a new zone: the fields of a zone's page (zone.json). Its 409 is
 * a name that another zone has, also one whose save got its answer lost.
 */
export const NewZoneForm: Panel & { type: "form" } = {
  id: "new-zone",
  type: "form",
  title: "General",
  options: {
    schema: {
      type: "object",
      properties: {
        name: { type: "string", title: "Name", maxLength: 64 },
        exposed: {
          type: "boolean",
          title: "Exposed",
          description:
            "The zone faces the internet. It's only a label: it changes nothing about what a host may do.",
        },
      },
      required: ["name"],
    },
    stored: {
      operation: "createZone",
      conflict: {
        field: "name",
        message: "A zone with this name already exists. Open it from Zones.",
      },
    },
  },
  layout: { span: 12 },
};
