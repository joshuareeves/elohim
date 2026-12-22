// As the hub has them (internal/hub/accounts/passwords.go), which also checks.
const MinimumLength = 15;
const MaximumLength = 128;

/** What a field for a new password says from the start. */
export const newPasswordHint = `${String(MinimumLength)} to ${String(MaximumLength)} characters.`;

/** Why a new password's length won't do, or undefined if it will. */
export function newPasswordError(password: string): string | undefined {
  // As the hub counts: characters of Unicode, an accented letter as one.
  const { length } = Array.from(password.normalize("NFC"));
  if (length < MinimumLength) return `Must be at least ${String(MinimumLength)} characters.`;
  if (length > MaximumLength) return `Must be at most ${String(MaximumLength)} characters.`;
  return undefined;
}
