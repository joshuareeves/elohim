import type { ProblemState } from "../shared/healthState";
import type { ChartColor } from "./chartModel";

/** The classes that draw one chart color: a line, a band or dot, and a legend swatch. */
export interface ChartColorClasses {
  stroke: string;
  fill: string;
  background: string;
}

// Tailwind generates only classes it finds spelled out, so every color's
// classes are written in full. Each resolves to its token's custom property.
/** The classes per series color; colors come only from the tokens. */
export const chartColorClasses: Record<ChartColor, ChartColorClasses> = {
  text: { stroke: "stroke-text", fill: "fill-text", background: "bg-text" },
  "text-2": { stroke: "stroke-text-2", fill: "fill-text-2", background: "bg-text-2" },
  "text-secondary": {
    stroke: "stroke-text-secondary",
    fill: "fill-text-secondary",
    background: "bg-text-secondary",
  },

  "identity-aqua": {
    stroke: "stroke-identity-aqua",
    fill: "fill-identity-aqua",
    background: "bg-identity-aqua",
  },
  "identity-violet": {
    stroke: "stroke-identity-violet",
    fill: "fill-identity-violet",
    background: "bg-identity-violet",
  },
  "identity-pink": {
    stroke: "stroke-identity-pink",
    fill: "fill-identity-pink",
    background: "bg-identity-pink",
  },
  "identity-teal": {
    stroke: "stroke-identity-teal",
    fill: "fill-identity-teal",
    background: "bg-identity-teal",
  },
  "identity-orchid": {
    stroke: "stroke-identity-orchid",
    fill: "fill-identity-orchid",
    background: "bg-identity-orchid",
  },
  "identity-mint": {
    stroke: "stroke-identity-mint",
    fill: "fill-identity-mint",
    background: "bg-identity-mint",
  },
  "identity-magenta": {
    stroke: "stroke-identity-magenta",
    fill: "fill-identity-magenta",
    background: "bg-identity-magenta",
  },
  "identity-periwinkle": {
    stroke: "stroke-identity-periwinkle",
    fill: "fill-identity-periwinkle",
    background: "bg-identity-periwinkle",
  },
  "dusty-oxblood": {
    stroke: "stroke-dusty-oxblood",
    fill: "fill-dusty-oxblood",
    background: "bg-dusty-oxblood",
  },
  "dusty-mesa": {
    stroke: "stroke-dusty-mesa",
    fill: "fill-dusty-mesa",
    background: "bg-dusty-mesa",
  },
  "dusty-lavender": {
    stroke: "stroke-dusty-lavender",
    fill: "fill-dusty-lavender",
    background: "bg-dusty-lavender",
  },
  "dusty-sandstone": {
    stroke: "stroke-dusty-sandstone",
    fill: "fill-dusty-sandstone",
    background: "bg-dusty-sandstone",
  },
  "dusty-scrub": {
    stroke: "stroke-dusty-scrub",
    fill: "fill-dusty-scrub",
    background: "bg-dusty-scrub",
  },
};

/** A threshold line's stroke and its label's text: the status solid (style guide §2). */
export const thresholdClasses: Record<ProblemState, { stroke: string; text: string }> = {
  down: { stroke: "stroke-down", text: "fill-down" },
  critical: { stroke: "stroke-critical", text: "fill-critical" },
  warning: { stroke: "stroke-warning", text: "fill-warning" },
};
