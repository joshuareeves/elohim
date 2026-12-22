import {
  computed,
  type ComputedRef,
  inject,
  type InjectionKey,
  type MaybeRefOrGetter,
  type Ref,
  toValue,
} from "vue";

import type { ChangeOperation } from "../screens/dataSources";
import { RoleNames } from "./attempts";
import type { SignedInUser } from "./session";

/** What the hub lets a user do, by their role. The UI asks for these, and names the role only in reasons. */
export type Permission = SignedInUser["permissions"][number];

/** Gives who is signed in, as the hub last said it, to every component below the one that provides it. */
export const signedInUserKey: InjectionKey<Readonly<Ref<SignedInUser>>> = Symbol("signedInUser");

/**
 * Why the user's role keeps them from what needs `permission`, as a sentence, or
 * undefined while it doesn't. It goes before any other reason of a control
 * (style guide §5), and follows the hub's answers to who is signed in. It only
 * saves the user a refusal: what counts is the hub's own check. Call it in a
 * component's setup.
 */
export function useRoleReason(
  permission: MaybeRefOrGetter<Permission>,
): ComputedRef<string | undefined> {
  const user = inject(signedInUserKey);
  if (user === undefined) throw new Error("nothing here says who is signed in");
  return computed(() => {
    const { role, permissions } = user.value;
    return permissions.includes(toValue(permission))
      ? undefined
      : `Your role, ${RoleNames[role]}, doesn't allow this.`;
  });
}

/** What storing a form needs, by the operation that stores it. A new PATCH in the API fails the build until it's here. */
const StoringPermissions: Record<ChangeOperation | "registerMachine" | "createZone", Permission> = {
  changeMachine: "manageMachines",
  registerMachine: "manageMachines",
  changeZone: "manageHub",
  createZone: "manageHub",
  updateSettings: "manageHub",
};

/** The permission that storing a form with `operation` needs. For an operation that isn't known, it's the Admin's. */
export function permissionToStore(operation: string | undefined): Permission {
  return operation !== undefined && Object.hasOwn(StoringPermissions, operation)
    ? StoringPermissions[operation as keyof typeof StoringPermissions]
    : "manageHub";
}
