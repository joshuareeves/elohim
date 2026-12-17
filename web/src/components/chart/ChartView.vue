<script setup lang="ts">
import { bisector } from "d3-array";
import { scaleLinear, scaleTime } from "d3-scale";
import { area, line } from "d3-shape";
import { computed, onBeforeUnmount, onMounted, ref, useId, useTemplateRef } from "vue";

import type { Threshold, Unit } from "../../api/screen.gen";
import { formatValue } from "../../screens/values";
import { StateWords } from "../shared/healthState";
import { ChartColorClasses, ThresholdClasses } from "./chartColors";
import { type ChartLine, type ChartPoint, spreadLabels } from "./chartModel";

/**
 * Draws prepared chart lines (see `prepareChart`) with D3's scales and
 * shapes, in Vue's SVG: each line's average over its min/max band, the band
 * behind it; thresholds dashed in their status color; a direct label at the
 * end of every line; and, at the pointer or with the arrow keys, each line's
 * value at that moment in tabular numbers. Colors come only from the tokens.
 * `label` names the chart for assistive technology.
 */
const properties = defineProps<{
  lines: ChartLine[];
  unit: Unit;
  thresholds: Threshold[];
  label: string;
}>();

const Height = 200;
const Margin = { top: 12, right: 128, bottom: 24, left: 56 };
const InnerHeight = Height - Margin.top - Margin.bottom;
/** How far apart the end labels stay, at 12px text. */
const LabelGap = 16;
/** Margin labels longer than this are cut, so they fit the right margin. */
const MaximumLabelLength = 16;
/** Bands stay clearly visible behind their line (docs/research/downsampling). */
const BandOpacity = 0.3;

const container = useTemplateRef<HTMLElement>("container");
const width = ref(640);
let resizeObserver: ResizeObserver | undefined;
onMounted(() => {
  resizeObserver = new ResizeObserver((entries) => {
    for (const entry of entries) width.value = Math.max(240, entry.contentRect.width);
  });
  if (container.value) resizeObserver.observe(container.value);
});
onBeforeUnmount(() => {
  resizeObserver?.disconnect();
});

const innerWidth = computed(() => width.value - Margin.left - Margin.right);

/** +1 above the axis, −1 for the mirrored line of a pair. */
function direction(chartLine: ChartLine): number {
  return chartLine.mirrored ? -1 : 1;
}

const isMirrored = computed(() => {
  for (const chartLine of properties.lines) if (chartLine.mirrored) return true;

  return false;
});

const timeExtent = computed<[number, number]>(() => {
  let earliest = Infinity;
  let latest = -Infinity;
  for (const chartLine of properties.lines) {
    for (const point of chartLine.points) {
      earliest = Math.min(earliest, point.time);
      latest = Math.max(latest, point.time);
    }
  }
  return earliest <= latest ? [earliest, latest] : [0, 1];
});

const timeScale = computed(() => scaleTime().domain(timeExtent.value).range([0, innerWidth.value]));

const valueScale = computed(() => {
  // Zero is always on the axis, so a quiet series doesn't look busy.
  let lowest = 0;
  let highest = 0;
  for (const chartLine of properties.lines) {
    const sign = direction(chartLine);
    for (const point of chartLine.points) {
      lowest = Math.min(lowest, sign * point.minimum, sign * point.maximum);
      highest = Math.max(highest, sign * point.minimum, sign * point.maximum);
    }
  }
  for (const threshold of properties.thresholds) highest = Math.max(highest, threshold.value);
  if (lowest === highest) highest = lowest + 1;
  return scaleLinear().domain([lowest, highest]).nice(4).range([InnerHeight, 0]);
});

const valueTicks = computed(() => {
  const ticks: { y: number; text: string }[] = [];
  for (const tick of valueScale.value.ticks(4))
    ticks.push({ y: valueScale.value(tick), text: formatValue(Math.abs(tick), properties.unit) });

  return ticks;
});

const spansDays = computed(() => timeExtent.value[1] - timeExtent.value[0] > 86_400_000);
/** One format for the axis and the readout: 24-hour time, with the day when the range spans days. */
const timeFormat = computed(
  () =>
    new Intl.DateTimeFormat("en-GB", {
      ...(spansDays.value ? { weekday: "short", day: "numeric", month: "short" } : {}),
      hour: "2-digit",
      minute: "2-digit",
    }),
);

const timeTicks = computed(() => {
  const scale = timeScale.value;
  // Wider labels when they carry the day, so fewer of them.
  const spacing = spansDays.value ? 160 : 120;
  const count = Math.max(2, Math.floor(innerWidth.value / spacing));
  const ticks: { x: number; text: string }[] = [];
  for (const tick of scale.ticks(count))
    ticks.push({ x: scale(tick), text: timeFormat.value.format(tick) });
  return ticks;
});

/** What's drawn for each line: its band and line paths, and the classes of its color. */
const drawn = computed(() => {
  const toX = timeScale.value;
  const toY = valueScale.value;
  const shapes = [];
  for (const chartLine of properties.lines) {
    const sign = direction(chartLine);
    const averageLine = line<ChartPoint>()
      .x((point) => toX(point.time))
      .y((point) => toY(sign * point.average));
    const band = area<ChartPoint>()
      .x((point) => toX(point.time))
      .y0((point) => toY(sign * point.minimum))
      .y1((point) => toY(sign * point.maximum));
    shapes.push({
      key: chartLine.key,
      classes: ChartColorClasses[chartLine.color],
      bandPath: band(chartLine.points) ?? "",
      linePath: averageLine(chartLine.points) ?? "",
    });
  }
  return shapes;
});

function shortened(name: string, length = MaximumLabelLength): string {
  return name.length > length ? `${name.slice(0, length - 1)}…` : name;
}

/**
 * A threshold's margin label: its name, cut so the whole fits the margin,
 * and its value, which is never cut.
 */
function thresholdText(threshold: Threshold): string {
  const value = formatValue(threshold.value, properties.unit);
  const name = threshold.label ?? StateWords[threshold.severity];
  return `${shortened(name, Math.max(4, MaximumLabelLength - value.length - 1))} ${value}`;
}

const thresholdLines = computed(() => {
  const drawnThresholds = [];
  for (const threshold of properties.thresholds) {
    drawnThresholds.push({
      key: `threshold-${threshold.severity}-${String(threshold.value)}`,
      y: valueScale.value(threshold.value),
      classes: ThresholdClasses[threshold.severity],
      text: thresholdText(threshold),
    });
  }
  return drawnThresholds;
});

/**
 * The labels right of the plot: a direct label at the end of each line (a
 * swatch in its color and its name), and each threshold's name and value in
 * its status color, all spread apart so none overlap where lines end close
 * together or near a threshold.
 */
const marginLabels = computed(() => {
  const labels: {
    key: string;
    text: string;
    swatchClass?: string;
    textClass: string;
    y: number;
  }[] = [];
  for (const chartLine of properties.lines) {
    const last = chartLine.points[chartLine.points.length - 1];
    if (last === undefined) continue;
    labels.push({
      key: `line-${chartLine.key}`,
      text: shortened(chartLine.name),
      swatchClass: ChartColorClasses[chartLine.color].fill,
      textClass: "fill-text-2",
      y: valueScale.value(direction(chartLine) * last.average),
    });
  }
  for (const threshold of thresholdLines.value) {
    labels.push({
      key: threshold.key,
      text: threshold.text,
      textClass: threshold.classes.text,
      y: threshold.y,
    });
  }

  const positions: number[] = [];
  for (const label of labels) positions.push(label.y);
  const spread = spreadLabels(positions, LabelGap, 0, InnerHeight);
  for (const [labelIndex, label] of labels.entries()) label.y = spread[labelIndex] ?? label.y;
  return labels;
});

/**
 * A value label at the peak of each line that reaches the lowest threshold:
 * lines keep their color past a threshold, so the label and the dashed line
 * show the breach (style guide, Meters and charts).
 */
const peakLabels = computed(() => {
  let lowestThreshold = Infinity;
  for (const threshold of properties.thresholds)
    lowestThreshold = Math.min(lowestThreshold, threshold.value);

  const peaks: { key: string; x: number; y: number; text: string }[] = [];
  for (const chartLine of properties.lines) {
    if (chartLine.mirrored) continue;
    let peak: ChartPoint | undefined;
    for (const point of chartLine.points)
      if (peak === undefined || point.maximum > peak.maximum) peak = point;

    if (peak === undefined || peak.maximum < lowestThreshold) continue;
    peaks.push({
      key: chartLine.key,
      x: timeScale.value(peak.time),
      y: valueScale.value(peak.maximum),
      text: formatValue(peak.maximum, properties.unit),
    });
  }
  return peaks;
});

// Every time any line has a point at, in order: the steps the readout moves through.
const times = computed(() => {
  const unique = new Set<number>();
  for (const chartLine of properties.lines)
    for (const point of chartLine.points) unique.add(point.time);

  const sorted = [...unique];
  sorted.sort((first, second) => first - second);
  return sorted;
});

const hoveredIndex = ref<number>();
const byTime = bisector<ChartPoint, number>((point) => point.time);
const byNumber = bisector<number, number>((time) => time);

function hoverAt(event: PointerEvent) {
  const bounds = (event.currentTarget as SVGElement).getBoundingClientRect();
  const time = timeScale.value.invert(event.clientX - bounds.left).getTime();
  hoveredIndex.value = byNumber.center(times.value, time);
}

function step(event: KeyboardEvent) {
  const last = times.value.length - 1;
  if (last < 0) return;
  const current = hoveredIndex.value ?? last;
  if (event.key === "ArrowLeft") hoveredIndex.value = Math.max(0, current - 1);
  else if (event.key === "ArrowRight") hoveredIndex.value = Math.min(last, current + 1);
  else if (event.key === "Home") hoveredIndex.value = 0;
  else if (event.key === "End") hoveredIndex.value = last;
  else if (event.key === "Escape") hoveredIndex.value = undefined;
  else return;
  event.preventDefault();
}

const hoveredTime = computed(() =>
  hoveredIndex.value === undefined ? undefined : times.value[hoveredIndex.value],
);

/** Each line's point nearest the hovered moment, for the crosshair dots and the readout. */
const readout = computed(() => {
  const time = hoveredTime.value;
  if (time === undefined) return undefined;
  const rows = [];
  for (const chartLine of properties.lines) {
    const point = chartLine.points[byTime.center(chartLine.points, time)];
    if (point === undefined) continue;
    rows.push({
      key: chartLine.key,
      name: chartLine.name,
      classes: ChartColorClasses[chartLine.color],
      y: valueScale.value(direction(chartLine) * point.average),
      value: formatValue(point.average, properties.unit),
      range:
        point.minimum === point.maximum
          ? ""
          : `${formatValue(point.minimum, properties.unit)}–${formatValue(point.maximum, properties.unit)}`,
    });
  }
  const x = timeScale.value(time);
  return {
    x,
    time: timeFormat.value.format(time),
    rows,
    // The readout sits right of the crosshair, or left of it past the middle.
    onLeft: x > innerWidth.value / 2,
  };
});

const readoutPosition = computed(() => {
  if (readout.value === undefined) return {};
  const x = Margin.left + readout.value.x;
  return readout.value.onLeft
    ? { right: `${String(width.value - x + 12)}px`, top: `${String(Margin.top)}px` }
    : { left: `${String(x + 12)}px`, top: `${String(Margin.top)}px` };
});

/** The latest value of each line, said in words for assistive technology. */
const summary = computed(() => {
  const parts: string[] = [];
  for (const chartLine of properties.lines) {
    const last = chartLine.points[chartLine.points.length - 1];
    if (last !== undefined)
      parts.push(`${chartLine.name} ${formatValue(last.average, properties.unit)}`);
  }
  return parts.length === 0 ? "No values." : `Latest: ${parts.join(", ")}.`;
});

const instructionsId = useId();
</script>

<template>
  <div
    ref="container"
    class="relative"
    role="group"
    :aria-label="label"
    :aria-describedby="instructionsId"
    tabindex="0"
    @keydown="step"
    @blur="hoveredIndex = undefined"
  >
    <p :id="instructionsId" class="sr-only">
      {{ summary }} Use the left and right arrow keys to read the values at each moment.
    </p>
    <svg :width="width" :height="Height" aria-hidden="true" class="block overflow-visible">
      <g :transform="`translate(${Margin.left},${Margin.top})`">
        <g class="text-secondary">
          <g v-for="tick in valueTicks" :key="`y${tick.y}`">
            <line :x1="0" :x2="innerWidth" :y1="tick.y" :y2="tick.y" class="stroke-divider" />
            <text :x="-8" :y="tick.y" dy="0.32em" text-anchor="end" class="fill-text-secondary">
              {{ tick.text }}
            </text>
          </g>
          <text
            v-for="tick in timeTicks"
            :key="`x${tick.x}`"
            :x="tick.x"
            :y="InnerHeight + 18"
            text-anchor="middle"
            class="fill-text-secondary"
          >
            {{ tick.text }}
          </text>
        </g>
        <line
          v-if="isMirrored"
          :x1="0"
          :x2="innerWidth"
          :y1="valueScale(0)"
          :y2="valueScale(0)"
          class="stroke-border-strong"
          data-axis="zero"
        />

        <g v-for="shape in drawn" :key="shape.key" :data-series="shape.key">
          <path
            :d="shape.bandPath"
            :class="shape.classes.fill"
            :fill-opacity="BandOpacity"
            data-band
          />
          <path
            :d="shape.linePath"
            fill="none"
            :class="shape.classes.stroke"
            stroke-width="1.75"
            stroke-linejoin="round"
            data-line
          />
        </g>

        <g v-for="threshold in thresholdLines" :key="threshold.key" data-threshold>
          <line
            :x1="0"
            :x2="innerWidth"
            :y1="threshold.y"
            :y2="threshold.y"
            :class="threshold.classes.stroke"
            stroke-dasharray="4 4"
            stroke-width="1.5"
          />
        </g>

        <text
          v-for="peak in peakLabels"
          :key="`peak-${peak.key}`"
          :x="peak.x"
          :y="peak.y - 6"
          text-anchor="middle"
          class="text-secondary fill-text"
          data-peak
        >
          {{ peak.text }}
        </text>

        <g
          v-for="marginLabel in marginLabels"
          :key="marginLabel.key"
          :transform="`translate(${innerWidth + 8},${marginLabel.y})`"
          :data-margin-label="marginLabel.key"
        >
          <circle
            v-if="marginLabel.swatchClass"
            cx="4"
            cy="0"
            r="4"
            :class="marginLabel.swatchClass"
          />
          <text
            :x="marginLabel.swatchClass ? 14 : 0"
            dy="0.32em"
            class="text-secondary"
            :class="marginLabel.textClass"
          >
            {{ marginLabel.text }}
          </text>
        </g>

        <g v-if="readout">
          <line
            :x1="readout.x"
            :x2="readout.x"
            :y1="0"
            :y2="InnerHeight"
            class="stroke-border-strong"
          />
          <circle
            v-for="row in readout.rows"
            :key="`dot-${row.key}`"
            :cx="readout.x"
            :cy="row.y"
            r="3"
            :class="row.classes.fill"
          />
        </g>
        <rect
          :width="innerWidth"
          :height="InnerHeight"
          fill="none"
          pointer-events="all"
          @pointermove="hoverAt"
          @pointerleave="hoveredIndex = undefined"
        />
      </g>
    </svg>
    <div
      v-if="readout"
      class="pointer-events-none absolute z-10 flex flex-col gap-1 rounded-card border border-border bg-card px-3 py-2 text-secondary tabular-nums shadow-floating"
      :style="readoutPosition"
      aria-live="polite"
      data-readout
    >
      <p class="text-text-secondary">{{ readout.time }}</p>
      <p v-for="row in readout.rows" :key="row.key" class="flex items-center gap-2 text-text-2">
        <span class="size-2 shrink-0 rounded-full" :class="row.classes.background" />
        <span>{{ row.name }}</span>
        <span class="ml-auto pl-3 font-medium text-text">{{ row.value }}</span>
        <span v-if="row.range" class="text-text-secondary">{{ row.range }}</span>
      </p>
    </div>
  </div>
</template>
