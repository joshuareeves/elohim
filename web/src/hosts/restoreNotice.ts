import { readTime } from "../backups/backups";
import { resolvePointer } from "../screens/pointer";
import { asText, formatMoment } from "../screens/values";
import { conditionOf, type Host, hostIdentity } from "./host";

/** The notice after a restore of the hub (the API's `RestoreNotice`). */
export interface RestoreNotice {
  /** Of the restore, for dismissing the notice about it. */
  id: string;
  /** The time that the hub's data is from, in Unix milliseconds. */
  dataFrom: number;
  /** Whether it was the data from before an earlier restore, and no backup. */
  isReplacedData: boolean;
}

/** Reads the API's notice, or undefined if the UI can't. */
export function readRestoreNotice(value: unknown): RestoreNotice | undefined {
  const id = asText(resolvePointer(value, "/id"));
  const dataFrom = readTime(resolvePointer(value, "/restored/dataFrom"));
  const isReplacedData = resolvePointer(value, "/restored/isReplacedData");
  return id === undefined || dataFrom === undefined || typeof isReplacedData !== "boolean"
    ? undefined
    : { id, dataFrom, isReplacedData };
}

/** What the hub was restored to, as the notice's heading. */
export function restoreNoticeTitle({ dataFrom, isReplacedData }: RestoreNotice): string {
  const time = formatMoment(dataFrom);
  return `This hub was restored to ${isReplacedData ? `the data that it had until ${time}` : time}`;
}

/** A host that the notice names, with its page if it has one. */
export type NoticedHost = Pick<Host, "id" | "name" | "link">;

/** Hosts that the restore left the same to do for. */
export interface NoticedGroup {
  /** What the group is for, the same for as long as the notice shows. */
  key: "refused" | "neverEnrolled" | "unanswered";
  /** How many they are and what's with them: "2 hosts need a new token". */
  lead: string;
  hosts: NoticedHost[];
  /** Why that is, and what to do. */
  advice: string;
}

// What the hub calls the hosts without an agent that have no token that one could use: the restore
// ended it, or the one that they got since ran out or was refused. With a usable token there's
// nothing to do for them here.
const TokenlessStates = new Set<unknown>(["tokenExpired", "tokenRejected"]);

/**
 * Which of the groups a machine of the API's is in, if any. A host that answers with something
 * else wrong, such as an agent of another version, is in none: its row says what.
 */
function groupOf(machine: unknown): NoticedGroup["key"] | undefined {
  const cause = resolvePointer(machine, "/healthCause/code");
  if (cause === "certificateNewerThanRestore") return "refused";
  if (resolvePointer(machine, "/isAwaitedSinceRestore") !== true) return undefined;
  const state = resolvePointer(machine, "/state");
  // "enrolled" is an agent that got a certificate and hasn't answered with it yet, also if its
  // host has a new token.
  if (state === "down" || conditionOf(machine, "enrolled") !== undefined) return "unanswered";
  return TokenlessStates.has(state) ? "neverEnrolled" : undefined;
}

function refusedGroup(hosts: NoticedHost[]): NoticedGroup {
  const whyToHurry = "Do it soon: until then, the hub would still accept the agent's old key.";
  return hosts.length === 1
    ? {
        key: "refused",
        lead: "1 host needs a new token",
        hosts,
        advice: `Its agent got a new certificate after that time, so the hub refuses it. Issue a new token in its Settings and run the new command on the host. ${whyToHurry}`,
      }
    : {
        key: "refused",
        lead: `${String(hosts.length)} hosts need a new token`,
        hosts,
        advice: `Their agents got a new certificate after that time, so the hub refuses them. For each one, issue a new token in its Settings and run the new command on the host. ${whyToHurry}`,
      };
}

function neverEnrolledGroup(hosts: NoticedHost[], isFirst: boolean): NoticedGroup {
  const moreOrNothing = isFirst ? "" : "more ";
  return hosts.length === 1
    ? {
        key: "neverEnrolled",
        lead: `1 ${moreOrNothing}host needs a new token`,
        hosts,
        advice:
          "In the backup, this host was still waiting for its agent. Issue a new token in its Settings and run the new command on the host.",
      }
    : {
        key: "neverEnrolled",
        lead: `${String(hosts.length)} ${moreOrNothing}hosts need a new token`,
        hosts,
        advice:
          "In the backup, these hosts were still waiting for their agents. For each one, issue a new token in its Settings and run the new command on the host.",
      };
}

function unansweredGroup(hosts: NoticedHost[]): NoticedGroup {
  return hosts.length === 1
    ? {
        key: "unanswered",
        lead: "1 host hasn't answered since the restore",
        hosts,
        advice: "If it needs a new token, it shows above as soon as it answers.",
      }
    : {
        key: "unanswered",
        lead: `${String(hosts.length)} hosts haven't answered since the restore`,
        hosts,
        advice: "If they need a new token, they show above as soon as they answer.",
      };
}

/**
 * The hosts among the API's `machines` that the restore left something to do for, in groups, in
 * the order of the list. The names are the user's: text only.
 */
export function noticedHosts(machines: unknown[]): NoticedGroup[] {
  const refused: NoticedHost[] = [];
  const neverEnrolled: NoticedHost[] = [];
  const unanswered: NoticedHost[] = [];
  const hostsByGroup = { refused, neverEnrolled, unanswered };
  for (const machine of machines) {
    const group = groupOf(machine);
    if (group !== undefined) hostsByGroup[group].push(hostIdentity(machine));
  }
  const groups: NoticedGroup[] = [];
  if (refused.length > 0) groups.push(refusedGroup(refused));
  if (neverEnrolled.length > 0)
    groups.push(neverEnrolledGroup(neverEnrolled, refused.length === 0));
  if (unanswered.length > 0) groups.push(unansweredGroup(unanswered));
  return groups;
}

/** What the notice always says: the restored hub can't know which hosts these are. */
export const AddedHostsText =
  "Hosts that were added after that time aren't in the list any more. Add them again.";
