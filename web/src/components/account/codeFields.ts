import type { AccountField } from "./AccountForm.vue";

/** The field for a code from an authenticator app. `hint` says which entry of the app has it. */
export function authenticatorCodeField(hint: string): AccountField<"code"> {
  return {
    name: "code",
    label: "Code",
    autocomplete: "one-time-code",
    inputMode: "numeric",
    hint,
    emptyError: "Enter the code from your authenticator app.",
  };
}

/** The code without the spaces that an app shows in it, or that came along as it was pasted: the hub takes none. */
export function withoutSpaces(typedCode: string): string {
  return typedCode.replaceAll(/\s/g, "");
}
