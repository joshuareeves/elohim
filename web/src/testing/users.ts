import { type Ref, shallowRef } from "vue";

import { signedInUserKey } from "../session/permissions";
import type { SignedInUser } from "../session/session";

/** An Admin, whom `createSessionHub`'s hub signs in, at setup too. */
export const Maple: SignedInUser = {
  id: "mapleid",
  username: "maple",
  role: "admin",
  permissions: ["read", "ownAccount", "operateMachines", "manageMachines", "manageHub"],
};
/** Somebody who can operate machines, but manage neither them nor the hub. */
export const Alder: SignedInUser = {
  id: "alderid",
  username: "alder",
  role: "operator",
  permissions: ["read", "ownAccount", "operateMachines"],
};
/** Somebody who can only look, also for a test in which another user takes the browser over. */
export const Birch: SignedInUser = {
  id: "birchid",
  username: "birch",
  role: "viewer",
  permissions: ["read", "ownAccount"],
};

/**
 * What a mount's `global.provide` needs for components that ask who is signed in:
 * an Admin, unless the test gives somebody else, whom it can change while the
 * component shows, as the hub's next answer does.
 */
export function provideSignedInUser(user: Ref<SignedInUser> = shallowRef(Maple)) {
  return { [signedInUserKey as symbol]: user };
}
