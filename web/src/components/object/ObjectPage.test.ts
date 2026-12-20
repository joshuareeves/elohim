import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";
import { defineComponent, h, ref } from "vue";
import { createMemoryHistory, createRouter, RouterView } from "vue-router";

import type { Section } from "../shell/SectionList.vue";
import StateLabel from "../shared/StateLabel.vue";
import ObjectHeader from "./ObjectHeader.vue";
import ObjectPage from "./ObjectPage.vue";

const Breadcrumbs = [
  { label: "Fixtures" },
  { label: "List", to: "/fixtures/list" },
  { label: "example-01" },
];

const Mounted: VueWrapper[] = [];

// The page must be a routed component for its leave guard to register, so the
// test routes to a small wrapper whose `dirty` the test controls.
async function mountPage(initial: {
  dirty: boolean;
  saveBlockedReason?: string;
  state?: "down" | "healthy";
  sections?: Section[];
}) {
  const dirty = ref(initial.dirty);
  const events = { saves: 0, discards: 0 };
  const Page = defineComponent({
    render: () =>
      h(
        ObjectPage,
        {
          title: "example-01",
          breadcrumbs: Breadcrumbs,
          dirty: dirty.value,
          saveBlockedReason: initial.saveBlockedReason,
          sections: initial.sections,
          onSave: () => (events.saves += 1),
          onDiscard: () => (events.discards += 1),
        },
        {
          header: () =>
            h(
              ObjectHeader,
              { title: "example-01", icon: "host" },
              {
                state: () => h(StateLabel, { state: initial.state ?? "healthy" }),
                facts: () => "Server · Uptime 3 days",
                actions: () => h("button", "Restart"),
              },
            ),
          banners: () => h("p", "Banner here"),
          default: ({ currentSection }: { currentSection: string }) =>
            h("p", `Content ${currentSection}`),
        },
      ),
  });
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: "/fixtures/object/example-01", component: Page },
      { path: "/hosts", component: { render: () => h("p", "Hosts") } },
      { path: "/fixtures/list", component: { render: () => h("p", "List") } },
    ],
  });
  await router.push("/fixtures/object/example-01");
  const wrapper = mount(
    { render: () => h(RouterView) },
    { global: { plugins: [router] }, attachTo: document.body },
  );
  Mounted.push(wrapper);
  await flushPromises();
  return { wrapper, router, dirty, events };
}

async function settle() {
  await flushPromises();
  await Promise.resolve();
  await flushPromises();
}

function dialogButton(label: string): HTMLButtonElement {
  for (const candidate of document.body.querySelectorAll("[role=alertdialog] button"))
    if (candidate.textContent.trim() === label) return candidate as HTMLButtonElement;

  throw new Error(`no dialog button "${label}"`);
}

afterEach(() => {
  for (const wrapper of Mounted) wrapper.unmount();
  Mounted.length = 0;
  document.body.innerHTML = "";
});

describe("ObjectPage", () => {
  // AC-5: header with icon, name, state, key facts, actions; breadcrumbs; banners above.
  it("shows the header, breadcrumbs, banners and content", async () => {
    const { wrapper } = await mountPage({ dirty: false, state: "down" });

    expect(wrapper.get("h1").text()).toBe("example-01");
    expect(wrapper.get("header").text()).toContain("Down");
    expect(wrapper.get("header").text()).toContain("Server · Uptime 3 days");
    expect(wrapper.get("header").text()).toContain("Restart");
    expect(wrapper.find("header svg").exists()).toBe(true);
    expect(wrapper.get("nav[aria-label=Breadcrumb]").text()).toContain("List");
    expect(wrapper.text()).toContain("Banner here");
    expect(wrapper.text()).toContain("Content");
  });

  // AC-5: an object with sub-pages gets the section list, and the content sees the current section.
  it("shows a section list when given sections, and passes the current one to the content", async () => {
    const { wrapper, router } = await mountPage({
      dirty: false,
      sections: [
        { id: "overview", label: "Overview" },
        { id: "disks", label: "Disks" },
      ],
    });
    expect(wrapper.get("nav[aria-label=Sections]").text()).toContain("Disks");
    expect(wrapper.text()).toContain("Content overview");

    await router.push("/fixtures/object/example-01?section=disks");
    await flushPromises();
    expect(wrapper.text()).toContain("Content disks");
  });

  it("has no section list without sections", async () => {
    const { wrapper } = await mountPage({ dirty: false });

    expect(wrapper.find("nav[aria-label=Sections]").exists()).toBe(false);
  });

  // AC-5: the sticky Save/Discard bar appears once something changes.
  it("shows no Save bar until something changes", async () => {
    const { wrapper, dirty, events } = await mountPage({ dirty: false });
    expect(wrapper.find("section[aria-label='Unsaved changes']").exists()).toBe(false);

    dirty.value = true;
    await flushPromises();
    const bar = wrapper.get("section[aria-label='Unsaved changes']");
    expect(bar.classes()).toContain("sticky");
    await bar.findAll("button")[1]?.trigger("click");
    await bar.findAll("button")[0]?.trigger("click");
    expect(events.saves).toBe(1);
    expect(events.discards).toBe(1);
  });

  // AC-5: validation errors block Save, with the reason.
  it("disables Save with the reason while the edit is invalid", async () => {
    const { wrapper, events } = await mountPage({
      dirty: true,
      saveBlockedReason: "Fix the highlighted fields first.",
    });
    const save = wrapper.get("section[aria-label='Unsaved changes']").findAll("button")[1];

    await save?.trigger("click");
    expect(events.saves).toBe(0);
    expect(save?.attributes("aria-disabled")).toBe("true");
    // The reason sits beside the button, so it describes the button without becoming its name.
    expect(save?.text()).toBe("Save");
    const reason = wrapper.get(`[id="${save?.attributes("aria-describedby") ?? ""}"]`);
    expect(reason.text()).toBe("Fix the highlighted fields first.");
  });

  // AC-5: a prompt before leaving with unsaved changes.
  it("lets you leave without asking when nothing changed", async () => {
    const { router } = await mountPage({ dirty: false });
    await router.push("/hosts");
    await settle();

    expect(router.currentRoute.value.path).toBe("/hosts");
    expect(document.body.querySelector("[role=alertdialog]")).toBeNull();
  });

  it("asks before leaving with unsaved changes, and stays when you keep editing", async () => {
    const { router } = await mountPage({ dirty: true });
    void router.push("/hosts");
    await settle();

    expect(document.body.querySelector("[role=alertdialog]")?.textContent).toContain(
      "Leave without saving?",
    );
    dialogButton("Keep editing").click();
    await settle();
    expect(router.currentRoute.value.path).toBe("/fixtures/object/example-01");
    expect(document.body.querySelector("[role=alertdialog]")).toBeNull();
  });

  it("leaves once you confirm discarding", async () => {
    const { router } = await mountPage({ dirty: true });
    void router.push("/hosts");
    await settle();
    dialogButton("Discard changes and leave").click();
    await settle();

    expect(router.currentRoute.value.path).toBe("/hosts");
  });

  it("asks the browser to warn before the tab closes, only with unsaved changes", async () => {
    const { dirty } = await mountPage({ dirty: true });
    const unsaved = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(unsaved);
    expect(unsaved.defaultPrevented).toBe(true);

    dirty.value = false;
    await flushPromises();
    const clean = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(clean);
    expect(clean.defaultPrevented).toBe(false);
  });
});
