import type { FetchedChoices, FieldChoices, Panel } from "../api/screen.gen";
import type { CreateAction } from "../lists/listModel";
import type { Platform } from "../screens/dataSources";
import { NoZoneLabel } from "../zones/zone";
import { PlatformChoices } from "./enrollment";

/** What every screen about hosts says while there are none, above `AddHostAction`. */
export const NoHostsMessage = "No hosts yet. Add one to start monitoring.";

/** The link to the page that adds a host. */
export const AddHostAction: CreateAction = {
  label: "Add host",
  to: "/hosts/new",
  permission: "manageMachines",
};

/** The port that an agent listens on unless it's told otherwise, as registration has it. */
export const DefaultAgentPort = 7475;

/** The platform that Add host starts with: the first of the choices. */
export const DefaultPlatform: Platform = "docker";

// As in the host's Settings (host.json), in the palette's default order.
const ChipColorChoices: FieldChoices = {
  options: [
    { value: "aqua", label: "Aqua", swatch: "aqua" },
    { value: "violet", label: "Violet", swatch: "violet" },
    { value: "pink", label: "Pink", swatch: "pink" },
    { value: "teal", label: "Teal", swatch: "teal" },
    { value: "orchid", label: "Orchid", swatch: "orchid" },
    { value: "mint", label: "Mint", swatch: "mint" },
    { value: "magenta", label: "Magenta", swatch: "magenta" },
    { value: "periwinkle", label: "Periwinkle", swatch: "periwinkle" },
  ],
};

// As in the host's Settings (host.json).
const ZoneChoices: FetchedChoices = {
  operation: "listZones",
  listPointer: "/zones",
  valuePointer: "/id",
  labelPointer: "/name",
  mark: { pointer: "/exposed", text: "(exposed)" },
  noneLabel: NoZoneLabel,
  emptyHint: "There are no zones yet. They're made in Settings, under Zones.",
};

/**
 * The form of Add host, which registers the host: the page of a host that
 * doesn't exist yet, with the fields that Settings has but the icon, and the
 * platform, whose bundle the page shows next. Its 409 is an address and port
 * that another host has, or a registration whose answer was lost, which is the
 * same to the user.
 */
export const AddHostForm: Panel & { type: "form" } = {
  id: "add-host",
  type: "form",
  title: "General",
  options: {
    schema: {
      type: "object",
      properties: {
        displayName: { type: "string", title: "Display name", maxLength: 64 },
        address: {
          type: "string",
          title: "Address",
          description: "A hostname or an IP address.",
          maxLength: 253,
        },
        port: {
          type: "integer",
          title: "Port",
          description: "The port that the agent listens on, and the hub connects to.",
          minimum: 1,
          maximum: 65535,
        },
        zoneId: {
          type: "string",
          title: "Zone",
          description: "A label for the part of the network that this host is in.",
        },
        platform: {
          type: "string",
          title: "Platform",
          description: "What the agent is installed on. It decides the form of the bundle.",
        },
        chipColor: {
          type: "string",
          title: "Chip color",
          description: "Marks this host where other pages refer to it.",
        },
      },
      required: ["displayName", "address", "port", "platform", "chipColor"],
    },
    stored: {
      operation: "registerMachine",
      conflict: {
        field: "address",
        message:
          "A host with this address and port is already registered. Open it from Hosts and issue a new token there.",
      },
      choices: { platform: { options: PlatformChoices }, chipColor: ChipColorChoices },
      fetchedChoices: { zoneId: ZoneChoices },
    },
  },
  layout: { span: 12 },
};
