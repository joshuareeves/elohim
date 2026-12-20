import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Panel } from "../../api/screen.gen";
import { panelGallerySources } from "../../fixtures/panelGallery";
import { PanelLoadError, type ScreenDataSources } from "../../screens/dataSources";
import type { MetricsSeries } from "../../screens/metrics";
import { galleryPanel } from "../../testing/gallery";
import { mountWithScreens, stubResizeObserver, testSources } from "../../testing/screenTesting";
import PanelHost from "../screen/PanelHost.vue";

// AC-10: each panel type's empty and problem states, and what it does,
// rendered through the panel host from the gallery's declarations.

let wrapper: VueWrapper | undefined;

beforeEach(() => {
  stubResizeObserver();
});

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function show(panel: Panel, sources: ScreenDataSources = panelGallerySources) {
  wrapper = await mountWithScreens(PanelHost, { screenId: "panel-gallery", panel }, sources);
  return wrapper;
}

function answering(data: unknown) {
  return testSources({ fetchOperation: () => Promise.resolve(data) });
}

function answeringSeries(series: MetricsSeries[]) {
  return testSources({
    fetchMetrics: () => Promise.resolve({ pointIntervalMilliseconds: 15_000, series }),
  });
}

// The time of a made-up point, at the gallery's fixture times.
const firstPointTime = Date.UTC(2026, 11, 1, 12);

describe("summary strip", () => {
  it("colors a figure by its state only while it counts something", async () => {
    const strip = await show(
      galleryPanel("fleet-summary"),
      answering({ total: 7, down: 1, critical: 0 }),
    );
    const figures = strip.findAll("li");
    expect(figures.map((figure) => figure.text())).toEqual(["7Hosts", "1Down", "0Critical"]);
    expect(figures[1]?.get("span").classes()).toContain("text-down");
    expect(figures[2]?.get("span").classes()).toContain("text-text");
  });

  it("is empty when no figure has a value", async () => {
    const strip = await show(galleryPanel("fleet-summary"), answering({}));
    expect(strip.text()).toBe("FleetNothing to show yet.");
  });
});

describe("table", () => {
  it("lists items with their state and reason, problems tinted, values formatted", async () => {
    const table = await show(galleryPanel("hosts"));
    const rows = table.findAll("tbody tr");
    // Problems first, the worst first.
    expect(rows[0]?.text()).toContain("docker1");
    expect(rows[0]?.text()).toContain("No heartbeat for 12 minutes");
    expect(rows[0]?.classes()).toContain("bg-down-tint");
    expect(rows[2]?.text()).toContain("nas");
    expect(rows[2]?.text()).toContain("21 days");
  });

  it("switches to tiles where the declaration allows", async () => {
    const table = await show(galleryPanel("hosts"));
    await table.get('[aria-label="Tile layout"]').trigger("click");
    expect(table.find("table").exists()).toBe(false);
    expect(table.text()).toContain("docker1");
  });

  it("names what's missing when empty", async () => {
    const table = await show(galleryPanel("empty-example"), answering([]));
    expect(table.text()).toContain("No containers yet.");
  });
});

describe("stat", () => {
  it("shows a problem in its status color with the state in words and the reason", async () => {
    const stat = await show(galleryPanel("var-disk"));
    expect(stat.get(".text-metric").classes()).toContain("text-critical");
    expect(stat.text()).toContain("93%Critical/var 93% full");
  });

  it("shows a healthy value plainly", async () => {
    const stat = await show(
      galleryPanel("var-disk"),
      answering({ ratio: 0.2, state: "healthy", reason: "fine" }),
    );
    expect(stat.get(".text-metric").classes()).toContain("text-text");
    expect(stat.text()).toBe("Disk /var20%");
  });

  it("shows a metric's latest average in the series' unit", async () => {
    const stat = await show(
      galleryPanel("uptime"),
      answeringSeries([
        {
          name: "core.uptime_seconds",
          labels: {},
          points: [[firstPointTime, 172_800, 172_800, 172_800]],
        },
      ]),
    );
    expect(stat.text()).toBe("Uptime2 days");
  });

  it("is empty without a value", async () => {
    expect((await show(galleryPanel("agent-version"), answering({}))).text()).toBe(
      "Agent versionNo value yet.",
    );
  });
});

describe("chart", () => {
  it("names its series from the declaration and labels thresholds", async () => {
    const chart = await show(galleryPanel("network"));
    expect(chart.text()).toContain("Receive");
    expect(chart.text()).toContain("Transmit");
    expect(chart.find('[data-axis="zero"]').exists()).toBe(true);
  });

  it("names categories by a label and keeps five, the rest as Other", async () => {
    const chart = await show(galleryPanel("disks"));
    const labels: string[] = [];
    for (const label of chart.findAll('[data-margin-label^="line-"]')) labels.push(label.text());
    expect(labels).toHaveLength(6);
    expect(labels).toContain("/var");
    expect(labels).toContain("Other (sum)");
    expect(labels).not.toContain("/boot");
  });

  it("is empty without points", async () => {
    const chart = await show(galleryPanel("cpu"), answeringSeries([]));
    expect(chart.text()).toBe("CPUNo data in this range yet.");
  });
});

describe("form", () => {
  const echo = {
    kind: "capability",
    module: "diagnostics",
    capability: "echo",
    machine: { value: "nas" },
  } as const;

  it("starts from the schema's defaults and validates inline", async () => {
    const form = await show(galleryPanel("connection-check"));
    const port = form.findAll<HTMLInputElement>('input[type="text"]')[1];
    if (port === undefined) throw new Error("no port field");
    expect(port.element.value).toBe("22");
    expect(form.get<HTMLSelectElement>("select").element.value).toBe("TCP");
    await port.setValue("70000");
    expect(form.text()).toContain("Enter a whole number from 1 to 65535.");
    expect(port.attributes("aria-invalid")).toBe("true");
  });

  it("says why it can't be sent when the declaration gives it nowhere to send", async () => {
    const form = await show(galleryPanel("connection-check"));
    const submit = form.get('button[type="submit"]');
    expect(submit.text()).toBe("Run check");
    expect(submit.attributes("aria-disabled")).toBe("true");
    expect(form.text()).toContain("This form has nowhere to send its values.");
  });

  it("sends its values to the capability it's bound to and shows the result", async () => {
    const panel: Panel = { ...galleryPanel("connection-check"), binding: echo };
    const runCapability = vi.fn(() => Promise.resolve({ reachable: true }));
    const form = await show(panel, testSources({ runCapability }));
    // A form bound to a capability doesn't run it on load.
    expect(runCapability).not.toHaveBeenCalled();
    await form.get('input[type="text"]').setValue("nas");
    await form.findAll('input[type="text"]')[1]?.setValue("7475");
    await form.get("select").setValue("UDP");
    await form.get("form").trigger("submit");
    await flushPromises();
    expect(runCapability).toHaveBeenCalledWith({
      panelId: "connection-check",
      module: "diagnostics",
      capability: "echo",
      machineId: "nas",
      input: { host: "nas", port: 7475, protocol: "UDP", verbose: false },
    });
    expect(form.get("pre").text()).toContain('"reachable": true');
  });

  it("doesn't send invalid values, and focuses the first problem", async () => {
    const runCapability = vi.fn(() => Promise.resolve({}));
    const panel: Panel = {
      ...galleryPanel("connection-check"),
      binding: echo,
      options: {
        schema: {
          type: "object",
          properties: { name: { type: "string", title: "Name" } },
          required: ["name"],
        },
      },
    };
    const form = await show(panel, testSources({ runCapability }));
    await form.get("form").trigger("submit");
    await flushPromises();
    expect(runCapability).not.toHaveBeenCalled();
    expect(form.text()).toContain("Enter a value.");
    expect(document.activeElement).toBe(form.get('input[type="text"]').element);
  });

  // Quality review Q7: a failure that isn't the hub's answer is a bug, for the console.
  it("logs a run failure that isn't the hub's answer", async () => {
    const logged = vi.spyOn(console, "error").mockReturnValue(undefined);
    const bug = new TypeError("undefined is not a function");
    const panel: Panel = { ...galleryPanel("connection-check"), binding: echo };
    const form = await show(panel, testSources({ runCapability: () => Promise.reject(bug) }));
    await form.get("form").trigger("submit");
    await flushPromises();
    expect(form.get('[role="alert"]').text()).toContain("Something went wrong running it.");
    expect(logged).toHaveBeenCalledWith(bug);
  });

  it("says why a run failed", async () => {
    const panel: Panel = {
      ...galleryPanel("connection-check"),
      binding: echo,
      options: { schema: { type: "object", properties: {} } },
    };
    const form = await show(
      panel,
      testSources({
        runCapability: () => Promise.reject(new PanelLoadError("The agent is offline.")),
      }),
    );
    await form.get("form").trigger("submit");
    await flushPromises();
    expect(form.get('[role="alert"]').text()).toContain("The agent is offline.");
  });
});

describe("banner", () => {
  it("shows the problem tinted by its severity, with its fix action as an internal link", async () => {
    const banner = await show(galleryPanel("problem-banner"));
    expect(banner.html()).toContain("bg-critical-tint");
    await banner.get("button").trigger("click");
    await flushPromises();
    expect(banner.text()).toBe("elsewhere");
  });

  it("is quiet when there's nothing wrong", async () => {
    expect((await show(galleryPanel("problem-banner"), answering({}))).text()).toBe("");
  });

  it("is a Warning when the data names no severity it knows", async () => {
    const banner = await show(
      galleryPanel("problem-banner"),
      answering({ message: "Odd.", severity: "dire" }),
    );
    expect(banner.html()).toContain("bg-warning-tint");
  });
});

describe("code", () => {
  it("shows the text read-only in mono, with a copy button", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    const code = await show(galleryPanel("bundle"));
    expect(code.get("pre").classes()).toContain("font-mono");
    await code.get('[aria-label="Copy Install bundle"]').trigger("click");
    await flushPromises();
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("ELOHIM-BUNDLE-1"));
    expect(code.text()).toContain("Copied.");
  });

  it("says so when the browser won't copy", async () => {
    vi.stubGlobal("navigator", {
      clipboard: { writeText: () => Promise.reject(new Error("denied")) },
    });
    const code = await show(galleryPanel("bundle"));
    await code.get('[aria-label="Copy Install bundle"]').trigger("click");
    await flushPromises();
    expect(code.text()).toContain("Couldn't copy: select the text and copy it instead.");
  });

  it("is empty without text", async () => {
    expect((await show(galleryPanel("bundle"), answering({ bundle: "" }))).text()).toBe(
      "Install bundleNothing to show yet.",
    );
  });
});

describe("header action", () => {
  it("links to its page", async () => {
    const action = await show(galleryPanel("open-hosts"));
    await action.get("button").trigger("click");
    await flushPromises();
    expect(action.text()).toBe("elsewhere");
  });

  it("runs its capability, disabled with a reason while running and saying why a run failed", async () => {
    let finish: (reason: unknown) => void = () => undefined;
    const runCapability = vi.fn(
      () =>
        new Promise((_, reject) => {
          finish = reject;
        }),
    );
    const panel: Panel = {
      id: "restart",
      type: "headerAction",
      title: "Restart agent",
      layout: { span: 12 },
      binding: {
        kind: "capability",
        module: "diagnostics",
        capability: "echo",
        machine: { value: "nas" },
      },
    };
    const action = await show(panel, testSources({ runCapability }));
    await action.get("button").trigger("click");
    expect(action.get("button").attributes("aria-disabled")).toBe("true");
    expect(action.text()).toContain("Running…");
    finish(new PanelLoadError("The agent is offline."));
    await flushPromises();
    expect(action.get('[role="alert"]').text()).toBe(
      "Couldn't run Restart agent. The agent is offline.",
    );
    expect(action.get("button").attributes("aria-disabled")).toBeUndefined();
  });

  // Quality review Q7.
  it("logs a run failure that isn't the hub's answer", async () => {
    const logged = vi.spyOn(console, "error").mockReturnValue(undefined);
    const bug = new TypeError("undefined is not a function");
    const panel: Panel = {
      id: "restart",
      type: "headerAction",
      title: "Restart agent",
      layout: { span: 12 },
      binding: {
        kind: "capability",
        module: "diagnostics",
        capability: "echo",
        machine: { value: "nas" },
      },
    };
    const action = await show(panel, testSources({ runCapability: () => Promise.reject(bug) }));
    await action.get("button").trigger("click");
    await flushPromises();
    expect(action.get('[role="alert"]').text()).toBe(
      "Couldn't run Restart agent. Something went wrong running it.",
    );
    expect(logged).toHaveBeenCalledWith(bug);
  });

  it("is disabled with the reason its data gives", async () => {
    const panel: Panel = {
      id: "update",
      type: "headerAction",
      title: "Update agent",
      layout: { span: 12 },
      binding: { kind: "api", operation: "getVersion" },
      options: { action: { label: "Update", to: "/settings" }, disabledReasonPointer: "/upToDate" },
    };
    const action = await show(panel, answering({ upToDate: "Already on the latest version." }));
    expect(action.get("button").attributes("aria-disabled")).toBe("true");
    expect(action.text()).toContain("Already on the latest version.");
  });

  it("is disabled, not broken, when its data fails to load", async () => {
    const panel: Panel = {
      id: "update",
      type: "headerAction",
      title: "Update agent",
      layout: { span: 12 },
      binding: { kind: "api", operation: "getVersion" },
      options: { action: { label: "Update", to: "/settings" } },
    };
    const action = await show(
      panel,
      testSources({
        fetchOperation: () => Promise.reject(new PanelLoadError("The hub answered 503 Busy.")),
      }),
    );
    expect(action.get("button").attributes("aria-disabled")).toBe("true");
    expect(action.text()).toContain(
      "Couldn't check whether this applies. The hub answered 503 Busy.",
    );
  });
});

describe("host tiles", () => {
  it("puts problem hosts first, tinted, with their state in words and a link", async () => {
    const tiles = await show(galleryPanel("host-tiles"));
    const items = tiles.findAll("li");
    expect(items[0]?.text()).toContain("docker1");
    expect(items[0]?.text()).toContain("Down");
    expect(items[0]?.classes()).toContain("bg-down-tint");
    expect(items[0]?.get("a").attributes("href")).toBe("/fixtures/object/example-05");
  });

  it("shows meters grey until a threshold, then in the status color with words", async () => {
    const tiles = await show(galleryPanel("host-tiles"));
    const nas = tiles.findAll("li")[1];
    const meters = nas?.findAll('[role="meter"]') ?? [];
    expect(meters).toHaveLength(3);
    expect(nas?.text()).toContain("DiskCritical93%");
    expect(nas?.html()).toContain("bg-critical");
    expect(nas?.text()).toContain("Hottest 48 °C");
    expect(nas?.text()).toContain("↑ Update available");
  });

  it("says when there are no hosts", async () => {
    expect((await show(galleryPanel("host-tiles"), answering([]))).text()).toBe(
      "HostsNo hosts yet.",
    );
  });
});

describe("needs attention", () => {
  it("lists problems worst first, tinted, with each host's chip linked", async () => {
    const list = await show(galleryPanel("needs-attention"));
    const items = list.findAll("li");
    const order: string[] = [];
    for (const item of items) order.push(item.text().split(" ")[0] ?? "");
    expect(order[0]).toMatch(/^Down/);
    expect(order[2]).toMatch(/^Warning/);
    expect(items[1]?.classes()).toContain("bg-critical-tint");
    expect(items[1]?.get("a").attributes("href")).toBe("/fixtures/object/example-03");
  });

  it("drops items that aren't problems", async () => {
    const list = await show(
      galleryPanel("needs-attention"),
      answering([{ severity: "healthy", reason: "fine", host: "nas" }]),
    );
    expect(list.text()).toBe("Needs attentionNothing needs attention.");
  });
});

describe("hot spots", () => {
  it("shows each hottest value with its host", async () => {
    const spots = await show(galleryPanel("hot-spots"));
    expect(spots.text()).toContain("Busiest CPU87%■docker1");
    expect(spots.text()).toContain("Hottest sensor71 °C■nas");
  });

  it("says which spot has no data, and is empty with none", async () => {
    const partial = await show(
      galleryPanel("hot-spots"),
      answering({ cpu: { value: 0.5, host: "nas" } }),
    );
    expect(partial.text()).toContain("Fullest diskNo data yet");
    partial.unmount();
    wrapper = undefined;
    expect((await show(galleryPanel("hot-spots"), answering({}))).text()).toBe(
      "Hot spotsNothing to show yet.",
    );
  });
});

describe("grouped temperatures", () => {
  it("draws the hottest sensor per group, and each sensor on request", async () => {
    const temperatures = await show(galleryPanel("temperatures"));
    const charts = temperatures.findAll('[role="group"]');
    expect(charts).toHaveLength(5);
    const toggle = temperatures.get("[aria-expanded]");
    expect(toggle.attributes("aria-expanded")).toBe("false");
    const sensors = temperatures.get(`#${CSS.escape(toggle.attributes("aria-controls") ?? "")}`);
    expect((sensors.element as HTMLElement).style.display).toBe("none");
    await toggle.trigger("click");
    expect(toggle.attributes("aria-expanded")).toBe("true");
    expect((sensors.element as HTMLElement).style.display).toBe("");
    expect(sensors.text()).toContain("Core 1");
  });

  // m1/host-screens AC-9: summing temperatures means nothing.
  it("draws the highest of the sensors past the fifth as Other", async () => {
    const sensors: MetricsSeries[] = [];
    for (let core = 0; core < 7; core += 1) {
      const temperature = 70 - core * 5;
      sensors.push({
        name: "core.temperature_celsius",
        labels: { sensor: `Core ${String(core)}`, group: "cpu" },
        points: [[firstPointTime, temperature, temperature, temperature]],
      });
    }
    const temperatures = await show(galleryPanel("temperatures"), answeringSeries(sensors));
    expect(temperatures.text()).toContain("Other (highest): latest 45 °C");
  });

  it("is empty without sensors", async () => {
    expect((await show(galleryPanel("temperatures"), answeringSeries([]))).text()).toBe(
      "Temperatures No temperature sensors reported yet.",
    );
  });
});
