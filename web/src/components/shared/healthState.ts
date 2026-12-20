/**
 * Health states, worst first (style guide §2). `informational` is neither
 * healthy nor a problem: a host that waits for its agent or is being updated.
 * `off` means deliberately off.
 */
export type HealthState = "down" | "critical" | "warning" | "informational" | "healthy" | "off";

/** The states that are problems: banners, tinted rows and tiles use these. */
export type ProblemState = "down" | "critical" | "warning";

/** The words that say each state: color is never the only signal. */
export const StateWords: Record<HealthState, string> = {
  down: "Down",
  critical: "Critical",
  warning: "Warning",
  informational: "In progress",
  healthy: "Healthy",
  off: "Deliberately off",
};

/** Sort position under "needs attention first": worst first, deliberately off last. */
export const AttentionRank: Record<HealthState, number> = {
  down: 0,
  critical: 1,
  warning: 2,
  informational: 3,
  healthy: 4,
  off: 5,
};

/** Text color per state: the status solid, grey for informational and deliberately off. */
export const StateTextClass: Record<HealthState, string> = {
  down: "text-down",
  critical: "text-critical",
  warning: "text-warning",
  informational: "text-text-secondary",
  healthy: "text-healthy",
  off: "text-text-secondary",
};

/**
 * Background and border per state. Problem states tint on every cell (style
 * guide §4); the others use the plain card, so only use it for tiles,
 * cards and banners (table rows use `isProblem` and divider lines).
 */
export const StateTintClass: Record<HealthState, string> = {
  down: "bg-down-tint border-down-border",
  critical: "bg-critical-tint border-critical-border",
  warning: "bg-warning-tint border-warning-border",
  informational: "bg-card border-border",
  healthy: "bg-card border-border",
  off: "bg-card border-border",
};

/** Whether a state is a problem (tinted, worded, explained, sorted first) rather than informational, healthy or deliberately off. */
export function isProblem(state: HealthState): state is ProblemState {
  return state === "down" || state === "critical" || state === "warning";
}
