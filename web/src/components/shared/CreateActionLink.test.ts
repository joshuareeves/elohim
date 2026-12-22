import { flushPromises } from "@vue/test-utils";
import { afterEach, expect, it, vi } from "vitest";
import { defineComponent, h, shallowRef, watch } from "vue";

import { AddHostAction } from "../../hosts/addHost";
import { mountWithScreens, testSources } from "../../testing/screenTesting";
import { Birch, Maple } from "../../testing/users";
import CreateActionLink from "./CreateActionLink.vue";

// m2/accounts-and-sessions AC-12. src/App.roles.test.ts has the rest, on the pages.

afterEach(() => {
  document.body.innerHTML = "";
  vi.restoreAllMocks();
});

it("can go because of the same change as the permission, with the focus on it", async () => {
  const user = shallowRef(Maple);
  const isShown = shallowRef(true);
  // It comes after the link, so it takes the link out once that knows of the change.
  const neighbor = defineComponent(() => {
    watch(user, () => (isShown.value = false));
    return () => h("p");
  });
  const page = defineComponent(() => () => [
    isShown.value ? h(CreateActionLink, { action: AddHostAction }) : undefined,
    h(neighbor),
  ]);
  const wrapper = await mountWithScreens(page, {}, testSources({}), { user });
  wrapper.get("a").element.focus();
  const warn = vi.spyOn(console, "warn");
  user.value = Birch;
  // An error after the change would be a rejection that nobody handles, which fails the run.
  await flushPromises();
  expect(wrapper.find("a, button").exists()).toBe(false);
  expect(warn).not.toHaveBeenCalled();
  wrapper.unmount();
});
