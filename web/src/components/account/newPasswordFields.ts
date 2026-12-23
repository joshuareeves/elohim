import { newPasswordError, newPasswordHint } from "../../session/newPassword";
import type { AccountField } from "./AccountForm.vue";

/** The fields of an `AccountForm` that has the user choose a new password. */
export const newPasswordFields: readonly AccountField<"newPassword" | "repeatPassword">[] = [
  {
    name: "newPassword",
    label: "New password",
    type: "password",
    autocomplete: "new-password",
    hint: newPasswordHint,
    emptyError: "Enter a new password.",
    check: newPasswordError,
  },
  {
    name: "repeatPassword",
    label: "Repeat password",
    type: "password",
    autocomplete: "new-password",
    emptyError: "Enter the new password again.",
    check: (repeatedPassword, { newPassword }) =>
      repeatedPassword === newPassword ? undefined : "This isn't the same password.",
  },
];
