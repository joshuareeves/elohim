import type { Threshold, Unit } from "../api/screen.gen";
import { chartPoints, type ChartSeries, type SeriesKind } from "../components/chart/chartModel";
import { IdentityColors } from "../components/shared/identity";
import type { MetricsPoint } from "../screens/metrics";
import { syntheticPoints } from "./metricSeries";

/** One chart on the chart fixture page: a rule of the style guide, and series that show it. */
export interface ChartRuleExample {
  id: string;
  title: string;
  kind: SeriesKind;
  unit: Unit;
  series: ChartSeries[];
  thresholds: Threshold[];
}

const PointCount = 120;
const StepMilliseconds = 30_000;

function drawable(points: MetricsPoint[]): ChartSeries["points"] {
  return chartPoints({ name: "core.example", labels: {}, points }, StepMilliseconds);
}

function syntheticSeries(
  key: string,
  name: string,
  base: number,
  seed: number,
  extra: Partial<ChartSeries> = {},
): ChartSeries {
  const points = syntheticPoints({
    count: PointCount,
    stepMilliseconds: StepMilliseconds,
    base,
    swing: base * 0.15,
    spread: base * 0.2,
    ceiling: extra.identity === undefined ? undefined : 1,
    seed,
  });
  return { key, name, points: drawable(points), ...extra };
}

function hosts(): ChartSeries[] {
  const names = ["docker1", "nas", "pihole", "router", "backup", "media", "build", "edge"];
  const series: ChartSeries[] = [];
  for (const [hostIndex, color] of IdentityColors.entries()) {
    series.push(
      syntheticSeries(color, names[hostIndex] ?? color, 0.08 + hostIndex * 0.1, 40 + hostIndex, {
        identity: color,
      }),
    );
  }

  return series;
}

function containers(): ChartSeries[] {
  const names = ["immich", "jellyfin", "postgres", "redis", "caddy", "grafana", "loki"];
  const series: ChartSeries[] = [];
  for (const [containerIndex, name] of names.entries())
    series.push(syntheticSeries(name, name, 0.6 - containerIndex * 0.08, 60 + containerIndex));

  return series;
}

/**
 * The chart fixture page's examples: one chart per rule of the style
 * guide's chart table, with made-up, fixed series.
 */
export const chartRuleExamples: ChartRuleExample[] = [
  {
    id: "single",
    title: "One series: light grey, with a threshold breached",
    kind: "single",
    unit: "ratio",
    series: [
      {
        key: "cpu",
        name: "CPU",
        points: drawable(
          syntheticPoints({
            count: PointCount,
            stepMilliseconds: StepMilliseconds,
            base: 0.3,
            swing: 0.1,
            spread: 0.2,
            ceiling: 1,
            spikes: new Map([[90, 0.96]]),
            seed: 30,
          }),
        ),
      },
    ],
    thresholds: [
      { value: 0.8, severity: "warning", label: "Warning" },
      { value: 0.9, severity: "critical", label: "Critical" },
    ],
  },
  {
    id: "pair",
    title: "A pair: one grey, mirrored around the axis",
    kind: "pair",
    unit: "bytesPerSecond",
    series: [
      syntheticSeries("read", "Read", 3_000_000, 31),
      syntheticSeries("write", "Write", 1_200_000, 32),
    ],
    thresholds: [],
  },
  {
    id: "parts",
    title: "Parts of a whole: grey shades, in order",
    kind: "partsOfWhole",
    unit: "bytes",
    series: [
      syntheticSeries("used", "Used", 9e9, 33),
      syntheticSeries("cached", "Cached", 5e9, 34),
      syntheticSeries("free", "Free", 2e9, 35),
    ],
    thresholds: [],
  },
  {
    id: "hosts",
    title: "Hosts: each in its identity color",
    kind: "hosts",
    unit: "ratio",
    series: hosts(),
    thresholds: [],
  },
  {
    id: "categories",
    title: "Categories: the dusty palette, at most five, the rest as Other",
    kind: "categories",
    unit: "ratio",
    series: containers(),
    thresholds: [],
  },
];
