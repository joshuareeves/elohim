import createClient from "openapi-fetch";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { paths } from "../api/openapi.gen";
import {
  checkedMetricsSeries,
  createHubDataSources,
  failureReason,
  PanelLoadError,
  readOperationPath,
} from "./dataSources";

const requests: Request[] = [];

function sourcesAnswering(answer: (request: Request) => Response | Promise<Response>) {
  const client = createClient<paths>({
    baseUrl: "http://hub.test",
    fetch: (request: Request) => {
      requests.push(request);
      return Promise.resolve(answer(request));
    },
  });
  return createHubDataSources(client);
}

function json(body: unknown, status = 200, type = "application/json"): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": type } });
}

afterEach(() => {
  requests.length = 0;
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
    expect(new URL(requests[0]?.url ?? "").pathname).toBe("/api/v1/screens/overview");
  });

  it("puts template parameters in the path and the rest in the query", async () => {
    const sources = sourcesAnswering(() => json({ id: "a b", title: "A", sections: [] }));
    await sources.fetchOperation(
      { panelId: "panel", operation: "getScreen", parameters: { id: "a b", extra: "1" } },
      signal,
    );
    const url = new URL(requests[0]?.url ?? "");
    expect(url.pathname).toBe("/api/v1/screens/a%20b");
    expect(url.searchParams.get("extra")).toBe("1");
  });

  it("only reads from operations it knows", async () => {
    const sources = sourcesAnswering(() => json({}));
    expect(readOperationPath("getVersion")).toBe("/api/v1/version");
    expect(readOperationPath("toString")).toBeUndefined();
    await expect(
      sources.fetchOperation(
        { panelId: "panel", operation: "deleteEverything", parameters: {} },
        signal,
      ),
    ).rejects.toThrow("The hub has no operation deleteEverything to read from.");
    expect(requests).toHaveLength(0);
  });

  it("turns a problem answer into a reason a person can read", async () => {
    const sources = sourcesAnswering(() =>
      json(
        { type: "about:blank", title: "Not Found", status: 404, detail: "No screen nope." },
        404,
        "application/problem+json",
      ),
    );
    const failure = sources.fetchScreen("nope", signal);
    await expect(failure).rejects.toBeInstanceOf(PanelLoadError);
    await expect(failure).rejects.toThrow("The hub answered 404 Not Found: No screen nope.");
    expect(failureReason(502, "Bad gateway")).toBe("The hub answered with status 502.");
  });

  it("says when the hub can't be reached", async () => {
    const sources = sourcesAnswering(() => Promise.reject(new TypeError("Failed to fetch")));
    await expect(sources.fetchScreen("overview", signal)).rejects.toThrow(
      "Couldn't reach the hub.",
    );
  });

  it("says metrics and capabilities aren't served yet, without calling the hub", async () => {
    const sources = sourcesAnswering(() => json({}));
    await expect(
      sources.fetchMetrics(
        {
          panelId: "p",
          machineId: "m",
          series: ["core.cpu_usage_ratio"],
          labels: {},
          from: 0,
          to: 1,
          points: 300,
        },
        signal,
      ),
    ).rejects.toThrow("The hub doesn't serve metrics history yet.");
    await expect(
      sources.runCapability({
        panelId: "p",
        module: "diagnostics",
        capability: "echo",
        machineId: "m",
        input: {},
      }),
    ).rejects.toThrow("The hub can't run module capabilities yet.");
    expect(requests).toHaveLength(0);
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
    ["too many series", Array.from({ length: 257 }, () => good)],
    ["too many points", [{ ...good, points: Array.from({ length: 10_001 }, () => [0, 1, 1, 1]) }]],
  ])("rejects %s with a reason", (_name, answer) => {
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
