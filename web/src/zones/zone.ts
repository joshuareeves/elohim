import type { CreateAction } from "../lists/listModel";
import { resolvePointer } from "../screens/pointer";
import { asFiniteNumber } from "../screens/values";

/** A zone as the screens show it, read from the API's zone. */
export interface Zone {
  id: string;
  name: string;
  exposed: boolean;
  /** How many hosts are in it. */
  machineCount: number;
  /** Its page; absent if its ID can't be in an address. */
  link?: string;
}

// A zone's ID goes into the page's address.
const ZoneIdPattern = /^[a-z2-7]{26}$/;

/** Whether a text is a zone's ID, or could be one. */
export function isZoneId(text: string): boolean {
  return ZoneIdPattern.test(text);
}

/** The page of the zone with an ID, or undefined if the ID can't be in an address. */
export function zoneLink(zoneId: string): string | undefined {
  return isZoneId(zoneId) ? `/settings/zones/${zoneId}` : undefined;
}

/** Reads the API's zone; undefined for one without an ID and a name. */
export function readZone(answer: unknown): Zone | undefined {
  const id = resolvePointer(answer, "/id");
  const name = resolvePointer(answer, "/name");
  if (typeof id !== "string" || typeof name !== "string") return undefined;
  return {
    id,
    name,
    exposed: resolvePointer(answer, "/exposed") === true,
    machineCount: asFiniteNumber(resolvePointer(answer, "/machineCount")) ?? 0,
    link: zoneLink(id),
  };
}

/** "1 host", "3 hosts". */
export function hostCount(count: number): string {
  return count === 1 ? "1 host" : `${String(count)} hosts`;
}

/** What the Zones list says while there are none. */
export const NoZonesMessage =
  "No zones yet. A zone is a label for hosts, such as those that face the internet.";

/** What a host that is in no zone has instead of one. */
export const NoZoneLabel = "No zone";

/** The link to the page that makes a zone. */
export const NewZoneAction: CreateAction = {
  label: "New zone",
  to: "/settings/zones/new",
  permission: "manageHub",
};

/** Where Zones is: a section of Settings. */
export const ZonesPath = "/settings?section=zones";
