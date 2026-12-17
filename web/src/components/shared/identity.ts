/**
 * The identity palette (style guide §2, Identity palette): the eight pastels
 * a host can carry on its reference chips, in default order. The names are
 * data (the API says a host's chip is "teal"); the colors are the
 * `identity-*` tokens.
 */
export const identityColors = [
  "aqua",
  "violet",
  "pink",
  "teal",
  "orchid",
  "mint",
  "magenta",
  "periwinkle",
] as const;

/** One of the identity palette's names. */
export type IdentityColor = (typeof identityColors)[number];

const knownIdentityColors = new Set<string>(identityColors);

/** A field as an identity color name, if it names one exactly; host colors come from the API, so anything else reads as none. */
export function asIdentityColor(value: unknown): IdentityColor | undefined {
  return typeof value === "string" && knownIdentityColors.has(value)
    ? (value as IdentityColor)
    : undefined;
}

/** Text color per identity color, for the ■ of a reference chip. */
export const identityTextClass: Record<IdentityColor, string> = {
  aqua: "text-identity-aqua",
  violet: "text-identity-violet",
  pink: "text-identity-pink",
  teal: "text-identity-teal",
  orchid: "text-identity-orchid",
  mint: "text-identity-mint",
  magenta: "text-identity-magenta",
  periwinkle: "text-identity-periwinkle",
};
