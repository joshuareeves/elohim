import { describe, expect, it } from "vitest";

import { exampleMachine, notUp } from "../fixtures/exampleMachines";
import {
  exampleRestoreNotice,
  hostWithNewToken,
  refusedHost,
  returnedHost,
  silentHost,
  unenrolledHost,
} from "../testing/exampleRestoredFleet";
import { noticedHosts, readRestoreNotice, restoreNoticeTitle } from "./restoreNotice";

// Spec m2/backup, AC-14: which hosts the notice after a restore names, and in what words.

/** Each group as it's read: its lead, its hosts and its advice. */
function sentences(machines: unknown[]): string[] {
  const texts: string[] = [];
  for (const { lead, hosts, advice } of noticedHosts(machines)) {
    const names: string[] = [];
    for (const { name } of hosts) names.push(name);
    texts.push(`${lead}: ${names.join(", ")}. ${advice}`);
  }
  return texts;
}

describe("the hosts in the notice after a restore", () => {
  it("are those that need a new token, those that never enrolled, and those that are silent", () => {
    const machines = [
      refusedHost("aspen"),
      silentHost("birch"),
      unenrolledHost("cedar"),
      returnedHost("dogwood"),
      refusedHost("elder"),
      silentHost("fir"),
      unenrolledHost("ginkgo"),
    ];
    expect(sentences(machines)).toEqual([
      "2 hosts need a new token: aspen, elder. Their agents got a new certificate after that time, so the hub refuses them. For each one, issue a new token in its Settings and run the new command on the host. Do it soon: until then, the hub would still accept the agent's old key.",
      "2 more hosts need a new token: cedar, ginkgo. In the backup, these hosts were still waiting for their agents. For each one, issue a new token in its Settings and run the new command on the host.",
      "2 hosts haven't answered since the restore: birch, fir. If they need a new token, they show above as soon as they answer.",
    ]);
  });

  it("are spoken of as one where there's only one", () => {
    expect(sentences([refusedHost("aspen"), unenrolledHost("cedar"), silentHost("birch")])).toEqual(
      [
        "1 host needs a new token: aspen. Its agent got a new certificate after that time, so the hub refuses it. Issue a new token in its Settings and run the new command on the host. Do it soon: until then, the hub would still accept the agent's old key.",
        "1 more host needs a new token: cedar. In the backup, this host was still waiting for its agent. Issue a new token in its Settings and run the new command on the host.",
        "1 host hasn't answered since the restore: birch. If it needs a new token, it shows above as soon as it answers.",
      ],
    );
    expect(sentences([unenrolledHost("cedar")])[0]).toMatch(/^1 host needs a new token: cedar\./);
  });

  it("have their page, and an ID that can't be in an address has none", () => {
    const [group] = noticedHosts([refusedHost("aspen"), { ...refusedHost("birch"), id: ".." }]);
    expect(group?.hosts).toEqual([
      { id: "example-aspen", name: "aspen", link: "/hosts/example-aspen" },
      { id: "..", name: "birch", link: undefined },
    ]);
  });

  it.each([
    // The agent answers, so a new token isn't sure to help, or won't at all.
    ["certificateRejected", "certificateRejected"],
    ["certificateRejected", "certificateOfOtherMachine"],
    ["incompatible", "incompatible"],
    ["certificateExpired", "certificateExpired"],
  ] as const)("don't include one that is %s for %s", (state, code) => {
    const cause = { code, severity: "down", reason: "The hub's words." } as const;
    const machine = exampleMachine({ ...notUp("down", cause), state, isAwaitedSinceRestore: true });
    expect(noticedHosts([machine])).toEqual([]);
  });

  it("don't include one that has answered since the restore, whatever is wrong now", () => {
    expect(
      noticedHosts([
        { ...silentHost("birch"), isAwaitedSinceRestore: false },
        { ...unenrolledHost("cedar"), isAwaitedSinceRestore: false },
        // The hub reads the state a moment after it has recorded that the agent answered.
        { ...returnedHost("dogwood"), isAwaitedSinceRestore: true },
      ]),
    ).toEqual([]);
  });

  it("include a refused one also if it answered in between, as with its old key", () => {
    const machine = { ...refusedHost("aspen"), isAwaitedSinceRestore: false };
    expect(noticedHosts([machine])[0]?.key).toBe("refused");
  });

  it("don't include one that never had an agent while it has a new token", () => {
    expect(sentences([hostWithNewToken("cedar")])).toEqual([]);
    // It isn't counted with the others either.
    expect(sentences([unenrolledHost("elder"), hostWithNewToken("cedar")])).toEqual([
      expect.stringMatching(/^1 host needs a new token: elder\. /),
    ]);
  });

  it.each([
    ["tokenExpired", "expired"],
    ["tokenRejected", "rejected"],
  ] as const)("include it again once its new token is of no use: %s", (state, tokenState) => {
    const machine = { ...unenrolledHost("cedar"), state, tokenState };
    expect(sentences([machine])).toEqual([
      expect.stringMatching(/^1 host needs a new token: cedar\. In the backup, /),
    ]);
  });

  it("include a refused one also with a new token, until its agent is accepted", () => {
    // Without an agent in the backup, the old one is refused as soon as the hub asks for the new.
    const machine = { ...refusedHost("cedar"), tokenState: "usable" };
    expect(noticedHosts([machine])[0]?.key).toBe("refused");
  });

  it("include one that got its certificate and never answered, also with a new token", () => {
    const { conditions } = hostWithNewToken("cedar");
    const enrolled = { code: "enrolled", severity: "informational", reason: "Waits." } as const;
    for (const itsConditions of [[enrolled], [...conditions, enrolled]]) {
      const machine = {
        ...hostWithNewToken("cedar"),
        healthCause: itsConditions[0],
        conditions: itsConditions,
      };
      expect(noticedHosts([machine])[0]?.key).toBe("unanswered");
    }
  });
});

describe("the notice after a restore", () => {
  it("says to which time, and whether that was the data from before a restore", () => {
    const titles: string[] = [];
    for (const isReplacedData of [false, true]) {
      const notice = readRestoreNotice(exampleRestoreNotice({ isReplacedData }).current);
      titles.push(notice === undefined ? "none" : restoreNoticeTitle(notice));
    }
    expect(titles).toEqual([
      "This hub was restored to 20 Dec 2026, 18:40",
      "This hub was restored to the data that it had until 20 Dec 2026, 18:40",
    ]);
  });

  it.each([
    [undefined],
    [{}],
    [{ id: "x", restored: { dataFrom: "soon", isReplacedData: false } }],
    [{ id: "x", restored: { dataFrom: "2026-12-20T18:40:00Z" } }],
    [{ restored: { dataFrom: "2026-12-20T18:40:00Z", isReplacedData: false } }],
  ])("isn't read from %j", (value) => {
    expect(readRestoreNotice(value)).toBeUndefined();
  });
});
