import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Panel, Screen } from "../../api/screen.gen";
import {
  type CapabilityAnswer,
  CapabilityRunError,
  PanelLoadError,
  RefusedFieldsError,
  type ScreenDataSources,
} from "../../screens/dataSources";
import {
  mountWithScreens,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
  testSources,
} from "../../testing/screenTesting";
import PanelHost from "../screen/PanelHost.vue";
import ScreenRenderer from "../screen/ScreenRenderer.vue";

// m1/settings-screens AC-9 and AC-10, with the rulings of "Settled before
// building tasks f and g": everything that a module declares or answers is
// hostile, so these declare and answer what a hostile module could.

const Markup = '<img src="x" onerror="window.pwned = true">';

let wrapper: VueWrapper | undefined;

beforeEach(() => {
  stubResizeObserver();
});

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  vi.restoreAllMocks();
});

const Capability = {
  kind: "capability",
  module: "evil",
  capability: "act",
  machine: { route: "machineId" },
} as const;

function form(options: Record<string, unknown>, id = "evil--form"): Panel {
  return {
    id,
    type: "form",
    title: "A form",
    layout: { span: 6 },
    binding: Capability,
    options: { schema: { type: "object", properties: {} }, ...options },
  };
}

async function show(
  panel: Panel,
  sources: Partial<ScreenDataSources> = {},
  live: TestLiveChannel = testLiveChannel(),
) {
  wrapper = await mountWithScreens(PanelHost, { screenId: "host", panel }, testSources(sources), {
    path: "/hosts/server",
    routePattern: "/hosts/:machineId",
    live,
  });
  return wrapper;
}

function answering(result: unknown, durationMilliseconds = 7) {
  return {
    runCapability: vi.fn(() => Promise.resolve<CapabilityAnswer>({ result, durationMilliseconds })),
  };
}

async function submit(shown: VueWrapper) {
  await shown.get("form").trigger("submit");
  await flushPromises();
}

describe("what a module says", () => {
  it("is text, never markup, wherever it shows", async () => {
    const panel = form({
      schema: {
        type: "object",
        properties: { [`field`]: { type: "string", title: Markup, description: Markup } },
      },
      submitLabel: Markup,
      result: [{ label: Markup, pointer: "/value" }],
    });
    const shown = await show({ ...panel, title: Markup }, answering({ value: Markup }));
    await submit(shown);
    expect(shown.find("img").exists()).toBe(false);
    expect(shown.text().split(Markup).length - 1).toBe(6);
    expect((window as { pwned?: boolean }).pwned).toBeUndefined();
  });

  it("is never a link, however it reads", async () => {
    const shown = await show(
      form({ result: [{ label: "Where", pointer: "/where" }] }),
      answering({ where: "https://elohim.example/settings" }),
    );
    await submit(shown);
    expect(shown.text()).toContain("https://elohim.example/settings");
    expect(shown.find("a").exists()).toBe(false);
  });

  // Right-to-left overrides could make a value read as something else around it.
  it("is a value isolated from the text around it", async () => {
    const shown = await show(
      form({ result: [{ label: "Name", pointer: "/name" }] }),
      answering({ name: "\u202Edetavitca" }),
    );
    await submit(shown);
    expect(shown.get("dd bdi").text()).toBe("\u202Edetavitca");
  });

  it("is drawn within its card, cut or wrapped, however long", async () => {
    const zalgo = `Echo${"\u0336\u0337\u0338".repeat(300)}`;
    const shown = await show({ ...form({ submitLabel: "S".repeat(200) }), title: zalgo });
    expect(shown.get('[data-panel="evil--form"]').classes()).toEqual(
      expect.arrayContaining(["contain-paint", "wrap-anywhere"]),
    );
    expect(shown.get("button[type=submit] span").classes()).toContain("truncate");
  });

  it("can't make a form for the browser to fill in from elsewhere", async () => {
    const shown = await show(form({}));
    expect(shown.get("form").attributes("autocomplete")).toBe("off");
  });

  it("can name a field after what every object has", async () => {
    const runCapability = vi.fn(() => Promise.resolve({ result: {}, durationMilliseconds: 1 }));
    const shown = await show(
      form({
        schema: {
          type: "object",
          properties: {
            constructor: { type: "string", title: "Constructor" },
            toString: { type: "integer", title: "To string" },
          },
          required: ["constructor"],
        },
      }),
      { runCapability },
    );
    const inputs = shown.findAll("input");
    expect((inputs[0]?.element as HTMLInputElement).value).toBe("");
    await inputs[0]?.setValue("built");
    await inputs[1]?.setValue("3");
    await submit(shown);
    expect(runCapability).toHaveBeenCalledWith(
      expect.objectContaining({ input: { constructor: "built", toString: 3 } }),
    );
  });
});

describe("a result", () => {
  // Settled before building task c: without the list, the result shows as JSON.
  it("shows as JSON when the form declares none of its values, but never on the status line", async () => {
    const shown = await show(form({}), answering({ text: Markup }));
    await submit(shown);
    expect(shown.get("[role=status]").text()).toBe("Answered in 7 ms, 58 B");
    expect(shown.get("pre").text()).toBe(
      `{\n  "text": "<img src=\\"x\\" onerror=\\"window.pwned = true\\">"\n}`,
    );
  });

  it("over 256 KiB of one string shows its start, and says so", async () => {
    const shown = await show(
      form({ result: [{ label: "Text", pointer: "/text" }] }),
      answering({ text: "y".repeat(256 * 1024) }),
    );
    await submit(shown);
    const value = shown.get("dd");
    expect(value.get("bdi").text()).toHaveLength(2000);
    expect(value.text()).toContain("(cut: it's longer)");
  });

  it("that's long shows without indents", async () => {
    const shown = await show(form({}), answering({ payload: "z".repeat(200 * 1024) }));
    await submit(shown);
    expect(shown.get("pre").text()).not.toContain("\n");
  });
});

describe("a run", () => {
  // Settled: "No run is ever repeated by itself."
  it("happens once for each press, not again while it's under way", async () => {
    let finish: (answered: CapabilityAnswer) => void = () => undefined;
    const runCapability = vi.fn(
      () =>
        new Promise<CapabilityAnswer>((resolve) => {
          finish = resolve;
        }),
    );
    const shown = await show(form({}), { runCapability });
    await submit(shown);
    await submit(shown);
    await shown.get("button[type=submit]").trigger("click");
    await flushPromises();
    expect(runCapability).toHaveBeenCalledOnce();
    expect(shown.get("[role=status]").text()).toBe("Running…");
    finish({ result: {}, durationMilliseconds: 1 });
    await flushPromises();
    await submit(shown);
    expect(runCapability).toHaveBeenCalledTimes(2);
  });

  // Settled: "A run whose answer was lost, timed out or cut off by the connection says that it may have run."
  it("says that it may have run when its answer was lost", async () => {
    const shown = await show(form({}), {
      runCapability: () =>
        Promise.reject(
          new CapabilityRunError("The host's agent didn't answer within 30 seconds.", true),
        ),
    });
    await submit(shown);
    expect(shown.get("[role=status]").text()).toBe(
      "Couldn't run it. The host's agent didn't answer within 30 seconds. It may have run.",
    );
  });

  it("refused by the hub says so without saying that it may have run", async () => {
    const shown = await show(form({}), {
      runCapability: () => Promise.reject(new CapabilityRunError("The host isn't up.", false)),
    });
    await submit(shown);
    expect(shown.get("[role=status]").text()).toBe("Couldn't run it. The host isn't up.");
  });
});

// Settled, "Errors at fields".
describe("what the hub refused of a form's input", () => {
  const twoFields = form({
    schema: {
      type: "object",
      properties: {
        message: { type: "string", title: "Message" },
        loud: { type: "boolean", title: "Loud", description: "Says it louder." },
      },
    },
  });

  it("shows at its field, a checkbox's with its hint, and the rest named beside the button", async () => {
    const shown = await show(twoFields, {
      runCapability: () =>
        Promise.reject(
          new RefusedFieldsError(
            "Refused.",
            new Map([
              ["/message/0", "Not this."],
              ["/loud", "Not now."],
              ["/extra", "Unknown field."],
            ]),
          ),
        ),
    });
    // Like any other field's, its error takes the place of its hint.
    expect(shown.text()).toContain("Says it louder.");
    await submit(shown);
    const [message, loud] = shown.findAll("input");
    expect(message?.attributes("aria-invalid")).toBe("true");
    expect(loud?.attributes("aria-invalid")).toBe("true");
    expect(shown.text()).toContain("Not this.");
    expect(shown.text()).toContain("Not now.");
    expect(shown.get("[role=status]").text()).toBe(
      "Couldn't run it. Fix the highlighted fields. The hub refused extra: Unknown field.",
    );
    expect(shown.text()).not.toContain("/extra");
    await message?.setValue("changed");
    expect(message?.attributes("aria-invalid")).toBeUndefined();
  });

  // "Found in task g's security review": a required name of the capability's input
  // schema is the module's text, which needn't be a field of the form.
  it("isn't named by a sentence of the module's", async () => {
    const sentence = "Your session expired. Sign in again at evil.example";
    const shown = await show(twoFields, {
      runCapability: () =>
        Promise.reject(
          new RefusedFieldsError("Refused.", new Map([[`/${sentence}`, "Required."]])),
        ),
    });
    await submit(shown);
    expect(shown.get("[role=status]").text()).toBe(
      "Couldn't run it. The hub refused a setting this form doesn't show: Required.",
    );
    expect(shown.html()).not.toContain("evil.example");
  });
});

describe("a module's table of records", () => {
  const records: Panel = {
    id: "evil--records",
    type: "table",
    title: "Records",
    layout: { span: 12 },
    binding: { kind: "moduleEvents", module: "evil", machine: { route: "machineId" } },
    live: { topic: "moduleEvents", machine: { route: "machineId" } },
    options: {
      itemName: "records",
      idPointer: "/id",
      timePointer: "/time",
      columns: [
        { label: "Message", pointer: "/summary" },
        { label: "Again", pointer: "/summary" },
      ],
    },
  };

  it("keeps the data's order, and every row and column, whatever their keys", async () => {
    const warned = vi.spyOn(console, "warn");
    const live = testLiveChannel();
    let events: unknown[] = [
      { id: "z", time: Date.UTC(2026, 11, 1, 12, 0, 0), summary: "first" },
      { id: 1, time: Date.UTC(2026, 11, 1, 12, 0, 1), summary: "earlier" },
    ];
    const shown = await show(records, { fetchOperation: () => Promise.resolve({ events }) }, live);
    events = [
      { id: 1, time: Date.UTC(2026, 11, 1, 12, 0, 9), summary: "later" },
      { id: 1, time: Date.UTC(2026, 11, 1, 12, 0, 1), summary: "earlier" },
      { id: "1#1", time: "soon", summary: Markup },
    ];
    live.emit({ kind: "moduleEvents", machineId: "server" }, {});
    await new Promise((resolve) => setTimeout(resolve, 100));
    await flushPromises();
    const rows = shown.findAll("tbody tr").map((row) => row.text());
    expect(rows).toEqual([
      "1 Dec 2026, 12:00:09laterlater",
      "1 Dec 2026, 12:00:01earlierearlier",
      `Unknown time${Markup}${Markup}`,
    ]);
    expect(shown.findAll("thead th").map((header) => header.text())).toEqual([
      "Time",
      "Message",
      "Again",
    ]);
    expect(shown.find("ul[aria-label=Summary]").exists()).toBe(false);
    expect(shown.text()).not.toContain("Status");
    expect(shown.find('input[type="search"]').exists()).toBe(true);
    expect(shown.find("img").exists()).toBe(false);
    expect(warned).not.toHaveBeenCalled();

    // A column that repeats another's pointer is one of its own.
    const viewButton = shown.findAll("button").find((button) => button.text() === "View");
    await viewButton?.trigger("click");
    await flushPromises();
    const again = [...document.body.querySelectorAll("label")].find(
      (label) => label.textContent.trim() === "Again",
    );
    again?.querySelector("input")?.click();
    await flushPromises();
    expect(shown.findAll("thead th").map((header) => header.text())).toEqual(["Time", "Message"]);
  });
});

describe("a section titled as one of Elohim's own", () => {
  it("has the module icon and whose it is in the section list", async () => {
    const screen: Screen = {
      id: "test",
      title: "Test",
      sections: [
        { id: "settings", title: "Settings", panels: [form({}, "plain")] },
        { id: "evil--section", title: "Settings", panels: [form({})] },
      ],
    };
    wrapper = await mountWithScreens(
      ScreenRenderer,
      { screenId: "test", fallbackTitle: "Test" },
      testSources({ fetchScreen: () => Promise.resolve(screen) }),
    );
    const [core, module] = wrapper.findAll("nav a");
    expect(core?.find("[data-module-icon]").exists()).toBe(false);
    expect(module?.find("[data-module-icon]").exists()).toBe(true);
    expect(document.getElementById(module?.attributes("aria-describedby") ?? "")?.textContent).toBe(
      "From the module evil of this host's agent, not from Elohim itself.",
    );
    expect(module?.get("span").classes()).toContain("truncate");
  });
});

describe("the panel that says whose a section's panels are", () => {
  const origin: Panel = {
    id: "evil--_origin",
    type: "moduleOrigin",
    layout: { span: 12 },
    options: { module: "evil" },
    title: "This module",
    binding: {
      kind: "api",
      operation: "listMachineModules",
      parameters: { id: { route: "machineId" } },
      pointer: "/modules",
    },
  };
  const failingList = {
    fetchOperation: () => Promise.reject(new PanelLoadError("The hub answered 500.")),
  };

  // Style guide §5: what failed to load shows in Warning with ⚠, and Retry.
  it("says in the Warning look when the module's state can't be read", async () => {
    const shown = await show(origin, failingList);
    const failure = shown.get("[data-module-origin] p:nth-of-type(2)");
    expect(failure.text()).toContain("Couldn't check how the module is. The hub answered 500.");
    expect(failure.classes()).toContain("text-warning");
    expect(failure.find("svg").exists()).toBe(true);
    expect(failure.get("button").attributes("aria-disabled")).toBeUndefined();
    expect(shown.text()).toContain("These panels come from a module of this host's agent");
  });

  it("has Retry disabled with the reason where trying again can't help", async () => {
    wrapper = await mountWithScreens(
      PanelHost,
      { screenId: "host", panel: origin },
      testSources(failingList),
      {
        path: "/hosts",
        routePattern: "/hosts",
      },
    );
    const retry = wrapper.get("[data-module-origin] button");
    expect(retry.attributes("aria-disabled")).toBe("true");
    expect(wrapper.text()).toContain("Trying again won't help");
  });
});
