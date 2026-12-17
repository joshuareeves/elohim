import { afterEach, describe, expect, it } from "vitest";
import { type VueWrapper, mount } from "@vue/test-utils";
import { nextTick } from "vue";

import ConfirmDialog from "./ConfirmDialog.vue";

let mounted: VueWrapper | undefined;

function mountDialog(open: boolean) {
  mounted = mount(ConfirmDialog, {
    props: {
      open,
      title: "Delete host?",
      description: "This cannot be undone.",
      confirmLabel: "Delete host",
      destructive: true,
    },
    attachTo: document.body,
  });
  return mounted;
}

function button(label: string): HTMLButtonElement {
  for (const candidate of document.body.querySelectorAll("button"))
    if (candidate.textContent.trim() === label) return candidate;

  throw new Error(`no button "${label}"`);
}

async function settle() {
  await nextTick();
  await Promise.resolve();
  await nextTick();
}

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

// AC-5: confirmation dialogs.
describe("ConfirmDialog", () => {
  it("shows nothing while closed", () => {
    mountDialog(false);

    expect(document.body.querySelector("[role=alertdialog]")).toBeNull();
  });

  it("names the action it confirms and is labelled by its title", async () => {
    mountDialog(true);
    await settle();
    const dialog = document.body.querySelector("[role=alertdialog]");

    expect(dialog?.textContent).toContain("Delete host?");
    expect(dialog?.textContent).toContain("This cannot be undone.");
    expect(button("Delete host").className).toContain("text-down");
  });

  it("emits confirm, and not cancel, when confirmed", async () => {
    const dialog = mountDialog(true);
    await settle();
    button("Delete host").click();
    await settle();

    expect(dialog.emitted("confirm")).toHaveLength(1);
    expect(dialog.emitted("cancel")).toBeUndefined();
  });

  it("emits cancel from Cancel", async () => {
    const dialog = mountDialog(true);
    await settle();
    button("Cancel").click();
    await settle();

    expect(dialog.emitted("cancel")).toHaveLength(1);
    expect(dialog.emitted("confirm")).toBeUndefined();
  });
});
