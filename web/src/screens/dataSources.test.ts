import createClient from "openapi-fetch";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { paths } from "../api/openapi.gen";
import { CapabilityFailureTexts, ModuleRefusalTexts } from "../hosts/moduleTexts";
import {
  CapabilityRunError,
  checkedMetricsHistory,
  checkedMetricsSeries,
  ConflictError,
  createHubDataSources,
  failureReason,
  MetricsTimeoutError,
  NotFoundError,
  PanelLoadError,
  readOperationPath,
  RefusedFieldsError,
} from "./dataSources";

const Requests: Request[] = [];

function sourcesAnswering(answer: (request: Request) => Response | Promise<Response>) {
  const client = createClient<paths>({
    baseUrl: "http://hub.test",
    fetch: (request: Request) => {
      Requests.push(request);
      return Promise.resolve(answer(request));
    },
  });
  return createHubDataSources(client);
}

function json(body: unknown, status = 200, type = "application/json"): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": type } });
}

afterEach(() => {
  Requests.length = 0;
  vi.restoreAllMocks();
});

const signal = new AbortController().signal;

// AC-8: the renderer reads screens and panel data through the generated client.
describe("hub data sources", () => {
  it("fetches a screen declaration by ID", async () => {
    const sources = sourcesAnswering(() =>
      json({ id: "overview", title: "Overview", sections: [] }),
    );
    await expect(sources.fetchScreen("overview", signal)).resolves.toMatchObject({
      id: "overview",
    });
    expect(new URL(Requests[0]?.url ?? "").pathname).toBe("/api/v1/screens/overview");
  });

  it("puts template parameters in the path and the rest in the query", async () => {
    const sources = sourcesAnswering(() => json({ id: "a b", title: "A", sections: [] }));
    await sources.fetchOperation(
      { operation: "getScreen", parameters: { id: "a b", extra: "1" } },
      signal,
    );
    const url = new URL(Requests[0]?.url ?? "");
    expect(url.pathname).toBe("/api/v1/screens/a%20b");
    expect(url.searchParams.get("extra")).toBe("1");
  });

  it("only reads from operations it knows", async () => {
    const sources = sourcesAnswering(() => json({}));
    expect(readOperationPath("getVersion")).toBe("/api/v1/version");
    expect(readOperationPath("toString")).toBeUndefined();
    // They have an authenticator's secret.
    expect(readOperationPath("getAuthenticatorSetup")).toBeUndefined();
    expect(readOperationPath("getSignInSetup")).toBeUndefined();
    await expect(
      sources.fetchOperation({ operation: "deleteEverything", parameters: {} }, signal),
    ).rejects.toThrow("The hub has no operation deleteEverything to read from.");
    expect(Requests).toHaveLength(0);
  });

  it("turns a problem answer into a reason a person can read", async () => {
    const sources = sourcesAnswering(() =>
      json(
        { type: "about:blank", title: "Not Found", status: 404, detail: "No screen has this ID." },
        404,
        "application/problem+json",
      ),
    );
    const failure = sources.fetchScreen("nope", signal);
    await expect(failure).rejects.toThrow(
      new PanelLoadError("The hub answered 404 Not Found: No screen has this ID."),
    );
    expect(failureReason(404, { title: "Not Found", status: 404, detail: "No period" })).toBe(
      "The hub answered 404 Not Found: No period.",
    );
    expect(failureReason(404, { title: "Not Found", status: 404 })).toBe(
      "The hub answered 404 Not Found.",
    );
    expect(failureReason(502, "Bad gateway")).toBe("The hub answered with status 502.");
  });

  // m1/host-screens: the page of a host that doesn't exist says so.
  it("tells what doesn't exist from what couldn't be read", async () => {
    const getMachine = { operation: "getMachine", parameters: { id: "m" } };
    for (const [status, wantKind] of [
      [404, NotFoundError],
      [500, PanelLoadError],
    ] as const) {
      const sources = sourcesAnswering(() => json({ title: "Title", status }, status));
      const failure: unknown = await sources
        .fetchOperation(getMachine, signal)
        .catch((loadError: unknown) => loadError);
      expect((failure as Error).constructor).toBe(wantKind);
    }
  });

  // openapi-fetch gives no error for a failure with an empty body.
  it("reads a failure without a body as one", async () => {
    const sources = sourcesAnswering(
      () => new Response(null, { status: 502, headers: { "Content-Length": "0" } }),
    );
    await expect(sources.fetchScreen("overview", signal)).rejects.toThrow(
      "The hub answered with status 502.",
    );
  });

  it("asks for a machine's update, and says why the hub refuses it", async () => {
    let answer = new Response(null, { status: 202 });
    const sources = sourcesAnswering(() => answer);
    await sources.requestMachineUpdate("a/b");
    expect(Requests[0]?.method).toBe("POST");
    expect(new URL(Requests[0]?.url ?? "").pathname).toBe("/api/v1/machines/a%2Fb/update");

    answer = json({ title: "Conflict", status: 409, detail: "The machine isn't up." }, 409);
    await expect(sources.requestMachineUpdate("m")).rejects.toThrow(
      new PanelLoadError("The hub answered 409 Conflict: The machine isn't up."),
    );
  });

  // m1/host-screens AC-11.
  it("saves changes with a PATCH, and returns what the hub has then", async () => {
    const sources = sourcesAnswering(() => json({ id: "m", address: "pi.example" }));
    const request = { operation: "changeMachine", parameters: { id: "a/b" } };
    await expect(sources.saveOperation(request, { address: "PI.example" })).resolves.toEqual({
      id: "m",
      address: "pi.example",
    });
    expect(Requests[0]?.method).toBe("PATCH");
    expect(new URL(Requests[0]?.url ?? "").pathname).toBe("/api/v1/machines/a%2Fb");
    await expect(Requests[0]?.json()).resolves.toEqual({ address: "PI.example" });
  });

  // m1/settings-screens AC-5.
  it("makes a zone with a POST, and gives its ID", async () => {
    let answer = json({ id: "abcdefghijklmnopqrstuvwxyz", name: "DMZ", exposed: true }, 201);
    const sources = sourcesAnswering(() => answer);
    await expect(sources.createZone({ name: "DMZ", exposed: true })).resolves.toBe(
      "abcdefghijklmnopqrstuvwxyz",
    );
    expect(Requests[0]?.method).toBe("POST");
    expect(new URL(Requests[0]?.url ?? "").pathname).toBe("/api/v1/zones");
    await expect(Requests[0]?.json()).resolves.toEqual({ name: "DMZ", exposed: true });

    // The ID goes into the page's address.
    answer = json({ id: "../hosts", name: "DMZ", exposed: true }, 201);
    await expect(sources.createZone({ name: "DMZ", exposed: true })).rejects.toThrow(
      new PanelLoadError("The hub sent the new zone in a shape the UI can't read."),
    );
    answer = json({ title: "Conflict", status: 409, detail: "Taken." }, 409);
    await expect(sources.createZone({ name: "DMZ", exposed: true })).rejects.toBeInstanceOf(
      ConflictError,
    );
  });

  // m1/settings-screens AC-5.
  it("deletes a zone, and says when the hub has none with the ID", async () => {
    let answer = new Response(null, { status: 204 });
    const sources = sourcesAnswering(() => answer);
    await sources.deleteZone("a/b");
    expect(Requests[0]?.method).toBe("DELETE");
    expect(new URL(Requests[0]?.url ?? "").pathname).toBe("/api/v1/zones/a%2Fb");

    answer = json({ title: "Not Found", status: 404, detail: "No zone has this ID." }, 404);
    await expect(sources.deleteZone("z")).rejects.toBeInstanceOf(NotFoundError);
  });

  // m2/backup AC-5, AC-12.
  it("begins a backup and deletes the replaced data, and refuses in the hub's own words", async () => {
    let answer = new Response(null, { status: 202 });
    const sources = sourcesAnswering(() => answer);
    await sources.createBackup();
    answer = new Response(null, { status: 204 });
    await sources.deleteReplacedData();
    const operations: string[] = [];
    for (const { method, url } of Requests) operations.push(`${method} ${new URL(url).pathname}`);
    expect(operations).toEqual(["POST /api/v1/backups", "DELETE /api/v1/backups/replaced-data"]);

    const conflictAnswer = () => json({ title: "Conflict", status: 409, detail: "Not now." }, 409);
    answer = conflictAnswer();
    await expect(sources.createBackup()).rejects.toThrow(new ConflictError("Not now."));
    answer = conflictAnswer();
    await expect(sources.deleteReplacedData()).rejects.toThrow(new ConflictError("Not now."));
    // Without words of the hub's there is still a reason.
    for (const detail of ["", 7, undefined]) {
      answer = json({ title: "Conflict", status: 409, detail }, 409);
      await expect(sources.createBackup()).rejects.toThrow(
        new PanelLoadError("The hub answered 409 Conflict."),
      );
    }
    answer = json({ title: "Not Found", status: 404, detail: "There is none." }, 404);
    await expect(sources.deleteReplacedData()).rejects.toBeInstanceOf(NotFoundError);
  });

  // m2/backup AC-14.
  it("dismisses the notice about a restore by its ID, and says if there is another one now", async () => {
    let answer = new Response(null, { status: 204 });
    const sources = sourcesAnswering(() => answer);
    await sources.dismissRestoreNotice("a/b");
    expect(Requests[0]?.method).toBe("DELETE");
    expect(new URL(Requests[0]?.url ?? "").pathname).toBe("/api/v1/restore-notice/a%2Fb");
    answer = json({ title: "Not Found", status: 404, detail: "It's another one." }, 404);
    await expect(sources.dismissRestoreNotice("x")).rejects.toBeInstanceOf(NotFoundError);
  });

  it("only saves with operations that it knows to write", async () => {
    const sources = sourcesAnswering(() => json({}));
    await expect(
      sources.saveOperation({ operation: "getMachine", parameters: { id: "m" } }, {}),
    ).rejects.toThrow("The hub has no operation getMachine to save with.");
    expect(Requests).toHaveLength(0);
  });

  it("says which fields the hub refuses, and what else is in the way", async () => {
    let answer = json(
      {
        title: "Bad Request",
        status: 400,
        errors: [{ pointer: "/address", detail: "Must be a hostname." }, { pointer: 7 }, null],
      },
      400,
    );
    const sources = sourcesAnswering(() => answer);
    const request = { operation: "changeMachine", parameters: { id: "m" } };
    const refusal: unknown = await sources
      .saveOperation(request, {})
      .catch((saveFailure: unknown) => saveFailure);
    expect(refusal).toBeInstanceOf(RefusedFieldsError);
    expect((refusal as RefusedFieldsError).fieldDetails).toEqual(
      new Map([["/address", "Must be a hostname."]]),
    );

    answer = json({ title: "Conflict", status: 409, detail: "Taken." }, 409);
    await expect(sources.saveOperation(request, {})).rejects.toThrow(
      new ConflictError("The hub answered 409 Conflict: Taken."),
    );
    // Without a field to blame it's the request as a whole.
    answer = json({ title: "Bad Request", status: 400, errors: "none" }, 400);
    await expect(sources.saveOperation(request, {})).rejects.toThrow(
      new PanelLoadError("The hub answered 400 Bad Request."),
    );
  });

  it("says when the hub can't be reached", async () => {
    const sources = sourcesAnswering(() => Promise.reject(new TypeError("Failed to fetch")));
    await expect(sources.fetchScreen("overview", signal)).rejects.toThrow(
      "Couldn't reach the hub.",
    );
  });
});

// m1/settings-screens AC-9 and AC-10: forms and header actions run a module's
// capability through the hub, and say what became of it in words.
describe("running a capability", () => {
  const request = {
    panelId: "diagnostics--echo",
    module: "diagnostics",
    capability: "echo",
    machineId: "m 1",
    input: { message: "hi" },
  };

  function problem(status: number, body: Record<string, unknown>): Response {
    return json(
      { type: "about:blank", title: "", status, ...body },
      status,
      "application/problem+json",
    );
  }

  it("posts the input to the machine's module and gives the result and the duration", async () => {
    const sources = sourcesAnswering(() =>
      json({ result: { text: "hi" }, durationMilliseconds: 23 }),
    );
    await expect(sources.runCapability(request)).resolves.toEqual({
      result: { text: "hi" },
      durationMilliseconds: 23,
    });
    const sent = Requests[0];
    expect(sent?.method).toBe("POST");
    expect(new URL(sent?.url ?? "").pathname).toBe(
      "/api/v1/machines/m%201/modules/diagnostics/capabilities/echo",
    );
    expect(await sent?.json()).toEqual({ message: "hi" });
  });

  it("refuses an answer that isn't the API's, as one that may have run", async () => {
    for (const answer of [
      { result: 1 },
      { durationMilliseconds: 3 },
      { result: 1, durationMilliseconds: -1 },
      { result: 1, durationMilliseconds: 1.5 },
      { result: 1, durationMilliseconds: "3" },
      [1],
    ]) {
      const sources = sourcesAnswering(() => json(answer));
      const failure: unknown = await sources
        .runCapability(request)
        .catch((runFailure: unknown) => runFailure);
      expect(failure).toBeInstanceOf(CapabilityRunError);
      expect((failure as CapabilityRunError).mayHaveRun).toBe(true);
    }
  });

  it("puts what the hub refused of the input at its pointers", async () => {
    const sources = sourcesAnswering(() =>
      problem(400, { errors: [{ pointer: "/message", detail: "Too long." }] }),
    );
    const failure: unknown = await sources
      .runCapability(request)
      .catch((runFailure: unknown) => runFailure);
    expect(failure).toBeInstanceOf(RefusedFieldsError);
    expect((failure as RefusedFieldsError).fieldDetails).toEqual(
      new Map([["/message", "Too long."]]),
    );
  });

  // Settled before building tasks f and g, "Reasons, refusals and failures in
  // words": from the UI's own tables by the API's codes, never the hub's or a
  // module's text; one whose answer got lost, came too late or was cut off may
  // have run.
  it("says why it wasn't run, or what became of it, in its own words", async () => {
    const cases: [Response | Error, string, boolean][] = [
      [
        problem(409, { code: "machineNotUp", detail: "<b>x</b>" }),
        ModuleRefusalTexts.machineNotUp,
        false,
      ],
      [problem(409, { code: "developerModeOff" }), ModuleRefusalTexts.developerModeOff, false],
      [problem(502, { code: "moduleFailed" }), CapabilityFailureTexts.moduleFailed.text, true],
      [problem(502, { code: "resultTooLarge" }), CapabilityFailureTexts.resultTooLarge.text, false],
      [problem(502, { code: "connectionLost" }), CapabilityFailureTexts.connectionLost.text, true],
      [problem(504, {}), "The host's agent didn't answer within 30 seconds.", true],
      [problem(429, {}), "4 other calls wait for this host. Try again in a moment.", false],
      [
        new TypeError("Failed to fetch"),
        "The hub couldn't be reached, or its answer got lost.",
        true,
      ],
      [problem(500, { detail: "Couldn't audit the call." }), "Couldn't audit the call.", true],
    ];
    for (const [answer, text, mayHaveRun] of cases) {
      const sources = sourcesAnswering(() =>
        answer instanceof Error ? Promise.reject(answer) : answer,
      );
      const failure: unknown = await sources
        .runCapability(request)
        .catch((runFailure: unknown) => runFailure);
      expect(failure).toBeInstanceOf(CapabilityRunError);
      expect((failure as CapabilityRunError).message).toContain(text);
      expect((failure as CapabilityRunError).mayHaveRun).toBe(mayHaveRun);
    }
  });

  it("says that a machine it doesn't know is gone", async () => {
    const sources = sourcesAnswering(() => problem(404, { detail: "No machine has this ID." }));
    await expect(sources.runCapability(request)).rejects.toBeInstanceOf(NotFoundError);
  });

  // Settled before building task c: the host screen is read for its machine.
  it("reads the host screen for its machine", async () => {
    const sources = sourcesAnswering(() => json({ id: "host", title: "Host", sections: [] }));
    await sources.fetchScreen("host", signal, "m 1");
    expect(new URL(Requests[0]?.url ?? "").searchParams.get("machine")).toBe("m 1");
  });
});

// m1/metrics-store AC-11: the UI's client for the metrics history.
describe("hub metrics history", () => {
  const query = {
    panelId: "network",
    machineId: "m2",
    series: ["core.network_receive_bytes_per_second", "core.network_transmit_bytes_per_second"],
    labels: { interface: "enp3s0" },
    from: 1_000,
    to: 2_000,
    points: 300,
  };

  function answerFor(name: string) {
    const labels = { interface: "enp3s0" };
    return {
      pointIntervalMilliseconds: 15_000,
      series: [{ name, labels, points: [[1_500, 2, 1, 3]] }],
    };
  }

  it("asks for each name and gives their series in the order asked for", async () => {
    const sources = sourcesAnswering(async (request) => {
      const name = new URL(request.url).searchParams.get("name") ?? "";
      // The first is answered last.
      if (name === query.series[0]) await new Promise((resolve) => setTimeout(resolve, 10));
      return json(answerFor(name));
    });
    const answer = await sources.fetchMetrics(query, signal);

    expect(checkedMetricsHistory(answer)).toEqual({
      pointIntervalMilliseconds: 15_000,
      series: [
        ...answerFor("core.network_receive_bytes_per_second").series,
        ...answerFor("core.network_transmit_bytes_per_second").series,
      ],
    });
    const sentQueries: Record<string, string>[] = [];
    for (const request of Requests) {
      const url = new URL(request.url);
      expect(url.pathname).toBe("/api/v1/machines/m2/metrics");
      sentQueries.push(Object.fromEntries(url.searchParams));
    }
    const range = { from: "1000", to: "2000", points: "300", "label[interface]": "enp3s0" };
    expect(sentQueries).toEqual([
      { name: "core.network_receive_bytes_per_second", ...range },
      { name: "core.network_transmit_bytes_per_second", ...range },
    ]);
  });

  // A binding's labels are parsed JSON, so __proto__ is a property of its own.
  it.each([
    ["{}", []],
    ['{"from": "a=b&c", "__proto__": "ü + [x] 100%"}', ["a=b&c", "ü + [x] 100%"]],
  ])("sends the label filters %s", async (labels, wantValues) => {
    const sources = sourcesAnswering(() => json(answerFor("x")));
    const filteredQuery = { ...query, labels: JSON.parse(labels) as Record<string, string> };
    await sources.fetchMetrics({ ...filteredQuery, series: ["core.load_average"] }, signal);

    const values: string[] = [];
    for (const [name, value] of new URL(Requests[0]?.url ?? "").searchParams)
      if (name.startsWith("label[")) values.push(value);

    expect(values).toEqual(wantValues);
  });

  it.each(["a]=1&points=1&label[b", "a&b", "a=b", "a]", "", "Mount", "a".repeat(65)])(
    "refuses the label name %j without calling the hub",
    async (name) => {
      const sources = sourcesAnswering(() => json(answerFor("x")));
      await expect(
        sources.fetchMetrics({ ...query, labels: { mount: "/var", [name]: "1" } }, signal),
      ).rejects.toThrow(new PanelLoadError("This panel asks for a label name the hub can't have."));
      expect(Requests).toHaveLength(0);
    },
  );

  it("gives no series when the hub has none", async () => {
    const sources = sourcesAnswering(() => json({ pointIntervalMilliseconds: 15_000, series: [] }));
    await expect(sources.fetchMetrics(query, signal)).resolves.toEqual({
      pointIntervalMilliseconds: 15_000,
      series: [],
    });
  });

  // The history ages into a coarser tier between two requests.
  it("takes the longest point interval of the answers", async () => {
    const sources = sourcesAnswering((request) =>
      json({
        pointIntervalMilliseconds: request.url.includes("transmit") ? 60_000 : 15_000,
        series: [],
      }),
    );
    await expect(sources.fetchMetrics(query, signal)).resolves.toMatchObject({
      pointIntervalMilliseconds: 60_000,
    });
  });

  it("gives the reason when one of the requests fails", async () => {
    const sources = sourcesAnswering((request) =>
      request.url.includes("transmit")
        ? json({ title: "Not Found", status: 404, detail: "No machine has this ID." }, 404)
        : json(answerFor("x")),
    );
    await expect(sources.fetchMetrics(query, signal)).rejects.toThrow(
      new PanelLoadError("The hub answered 404 Not Found: No machine has this ID."),
    );
  });

  // m1/host-screens, "A chart whose query timed out": only these aren't asked again.
  it.each([
    [503, true],
    [500, false],
    [429, false],
  ])("tells a query that took too long from other failures: %d", async (status, isTimeout) => {
    const sources = sourcesAnswering(() =>
      json({ title: "Busy", status, detail: "The query took too long." }, status),
    );
    const failure: unknown = await sources
      .fetchMetrics(query, signal)
      .catch((fetchError: unknown) => fetchError);
    expect(failure).toBeInstanceOf(PanelLoadError);
    expect(failure instanceof MetricsTimeoutError).toBe(isTimeout);
    expect(String(failure)).toContain(`The hub answered ${String(status)} Busy: The query took`);
  });

  it.each([
    [{}],
    [{ pointIntervalMilliseconds: 15_000, series: "x" }],
    [{ pointIntervalMilliseconds: "15000", series: [] }],
    [{ series: [] }],
    [[]],
  ])("can't read an answer of %j", async (body) => {
    const sources = sourcesAnswering(() => json(body));
    await expect(sources.fetchMetrics(query, signal)).rejects.toThrow(
      new PanelLoadError("The hub sent metrics in a shape the UI can't read."),
    );
  });
});

// m1/host-screens AC-9: breaks are judged by the history's point interval, so it's checked too.
describe("checkedMetricsHistory", () => {
  it("reads the point interval and the series", () => {
    const history = { pointIntervalMilliseconds: 60_000, series: [] };
    expect(checkedMetricsHistory(history)).toEqual(history);
  });

  it.each([
    ["no object", []],
    ["no interval", { series: [] }],
    ["an interval of 0", { pointIntervalMilliseconds: 0, series: [] }],
    ["an interval below 0", { pointIntervalMilliseconds: -1, series: [] }],
    ["an endless interval", { pointIntervalMilliseconds: Infinity, series: [] }],
    ["an interval in text", { pointIntervalMilliseconds: "15000", series: [] }],
    ["no series", { pointIntervalMilliseconds: 15_000 }],
  ])("rejects an answer with %s", (_, answer) => {
    expect(() => checkedMetricsHistory(answer)).toThrow(
      new PanelLoadError("The hub sent metrics in a shape the UI can't read."),
    );
  });
});

// Security review X4: metrics come from agents through the hub; a panel reads them only once checked.
describe("checkedMetricsSeries", () => {
  const good = {
    name: "core.cpu_usage_ratio",
    labels: { cpu: "total" },
    points: [[0, 0.5, 0.4, 0.6]],
  };

  it("reads series of four-number points", () => {
    expect(checkedMetricsSeries([good])).toEqual([good]);
    expect(checkedMetricsSeries([])).toEqual([]);
  });

  it.each([
    ["not a list", { series: [] }],
    ["a series without a name", [{ ...good, name: 7 }]],
    ["a series without points", [{ name: "x", labels: {} }]],
    ["a point of three numbers", [{ ...good, points: [[0, 1, 2]] }]],
    ["a point holding text", [{ ...good, points: [[0, "1", 2, 3]] }]],
    ["labels that aren't text", [{ ...good, labels: { cpu: 1 } }]],
    ["labels that are a list", [{ ...good, labels: ["cpu"] }]],
    ["too many series", Array.from({ length: 501 }, () => good)],
    ["too many points", [{ ...good, points: Array.from({ length: 10_001 }, () => [0, 1, 1, 1]) }]],
  ])("rejects %s with a reason", (_, answer) => {
    expect(() => checkedMetricsSeries(answer)).toThrow(
      new PanelLoadError("The hub sent metrics in a shape the UI can't read."),
    );
  });

  it("keeps a label named like an inherited property only as a label", () => {
    const [series] = checkedMetricsSeries([
      { ...good, labels: JSON.parse('{"__proto__": "x", "constructor": "y"}') as unknown },
    ]);
    expect(series?.labels.constructor).toBe("y");
    expect(Object.getPrototypeOf(series?.labels)).toBeNull();
    expect(Object.hasOwn(series?.labels ?? {}, "__proto__")).toBe(true);
  });
});

// m1/settings-screens AC-8: Host → Modules saves through PUT
// /api/v1/machines/{id}/modules/{module}; a 400 is at its fields, and a 409 says
// in the UI's words why the hub won't now.
describe("changing a module on a machine", () => {
  function problem(status: number, body: Record<string, unknown>): Response {
    return json(
      { type: "about:blank", title: "Refused", status, ...body },
      status,
      "application/problem+json",
    );
  }

  it("puts the change to the machine's module, and gives what the hub has then", async () => {
    const sources = sourcesAnswering(() => json({ id: "backup", enabled: true }));
    await expect(
      sources.saveMachineModule("m 1", "backup", { enabled: true, config: { note: "hi" } }),
    ).resolves.toEqual({ id: "backup", enabled: true });
    const sent = Requests[0];
    expect(sent?.method).toBe("PUT");
    expect(new URL(sent?.url ?? "").pathname).toBe("/api/v1/machines/m%201/modules/backup");
    expect(await sent?.json()).toEqual({ enabled: true, config: { note: "hi" } });
  });

  it("says why the hub refused it: at the fields, in words for a 409, gone for a 404", async () => {
    let answer = problem(400, { errors: [{ pointer: "/config/note", detail: "Required." }] });
    const sources = sourcesAnswering(() => answer);
    const refusal: unknown = await sources
      .saveMachineModule("m", "backup", {})
      .catch((saveError: unknown) => saveError);
    expect(refusal).toBeInstanceOf(RefusedFieldsError);
    expect((refusal as RefusedFieldsError).fieldDetails).toEqual(
      new Map([["/config/note", "Required."]]),
    );

    answer = problem(409, { code: "machineNotUp", detail: "<b>The hub's words</b>" });
    await expect(sources.saveMachineModule("m", "backup", {})).rejects.toThrow(
      new ConflictError(ModuleRefusalTexts.machineNotUp),
    );
    answer = problem(409, { code: "somethingNewer", detail: "Taken." });
    await expect(sources.saveMachineModule("m", "backup", {})).rejects.toThrow(
      new ConflictError("The hub answered 409 Refused: Taken."),
    );
    answer = problem(404, { detail: "No machine has this ID." });
    await expect(sources.saveMachineModule("m", "backup", {})).rejects.toBeInstanceOf(
      NotFoundError,
    );
  });
});
