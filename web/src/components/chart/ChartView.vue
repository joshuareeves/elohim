<script setup lang="ts">
import { scaleLinear, scaleTime } from "d3-scale";
import { area, line } from "d3-shape";
import {
  computed,
  onBeforeUnmount,
  onMounted,
  ref,
  shallowRef,
  useId,
  useTemplateRef,
  watchEffect,
} from "vue";

import type { Unit } from "../../api/screen.gen";
import { formatAxisValue, formatValue } from "../../screens/values";
import { StateWords } from "../shared/healthState";
import { ChartColorClasses, ThresholdClasses } from "./chartColors";
import {
  type ChartColor,
  type ChartLine,
  type ChartPoint,
  type ChartThreshold,
  spreadLabels,
} from "./chartModel";
import {
  axisValue,
  describeLines,
  fullName,
  momentAfterKey,
  pointAt,
  readingSteps,
  dayFormat,
  timeFormatOf,
  timeSpanOf,
  unbrokenRuns,
  valueExtent,
} from "./chartReading";
import { type Crosshair, useChartSection } from "./chartSection";
import { fittedLabel, type LabelParts, labelWidth } from "./labelText";
import { valueAxis } from "./valueAxis";

/**
 * Draws prepared chart lines (see `prepareChart`) with D3's scales and
 * shapes, in Vue's SVG: each line's average over its min/max band, the band
 * behind it, both broken where data is missing; parts of a whole as stacked
 * areas; thresholds dashed in their status color; a direct label at the end
 * of every line; and, at the pointer or with the arrow keys, each line's
 * value at that moment in tabular numbers. Colors come only from the tokens.
 * `label` names the chart for assistive technology. In a section
 * (`provideChartSection`) the chart has the section's time axis, and shows
 * its values at the moment read on any of the section's charts. Its plot gets
 * the width that its labels leave, and is as wide as those of the section's
 * other charts of the same width, so that they line up below each other.
 * `shareUnit` is the unit of the amounts behind ratios (`ChartPoint.share`),
 * which the readout then shows too. `isCompact` draws one line small, without axis
 * steps and labels, for beside what says the rest; `highest` is a value that
 * the axis always reaches, so that several such charts compare.
 */
const properties = defineProps<{
  lines: ChartLine[];
  unit: Unit;
  thresholds: ChartThreshold[];
  label: string;
  shareUnit?: Unit;
  isCompact?: boolean;
  highest?: number;
}>();

const CompactMargin = { top: 4, right: 4, bottom: 4, left: 4 };
/** The margin left of a plot unless its axis labels need more, so that it doesn't move with every step of a live axis. */
const UsualLeftMargin = 56;
/** Between the plot and what's beside it. */
const LabelDistance = 8;
/** A line's swatch, with the gap to its name. */
const SwatchWidth = 14;
/** The labels right of a plot take at most this much, and at most this part of the chart. The names in them are cut to fit. */
const MaximumLabelRoom = 200;
const MaximumLabelShare = 0.36;
/** The plot's height, which grows for more lines' labels than fit beside it (mirrored detail). */
const MinimumInnerHeight = 164;
const CompactInnerHeight = 32;
/** The narrowest a full chart is drawn: its margins and a little of the plot. */
const MinimumWidth = 200;
/** How far apart the time axis' labels are at least: the widest of each kind and a gap, at 12px text. */
const TimeLabelWidths = { time: 48, day: 80, dayAndTime: 120 };
/** How far apart the end labels stay, at 12px text. */
const LabelGap = 16;
/** Bands stay clearly visible behind their line (docs/research/downsampling). */
const BandOpacity = 0.3;
/** The layers of a stack fade with their line's grey, so that each fill is clearly apart from the next and the card. */
const LayerOpacities = new Map<ChartColor, number>([
  ["text", 0.6],
  ["text-2", 0.4],
  ["text-secondary", 0.28],
]);
/** A lone point between two gaps is a dot this large, a little wider than the line. */
const LonePointRadius = 2;

const container = useTemplateRef<HTMLElement>("container");
const width = ref(640);
/** Whether the chart has been measured, and isn't hidden. */
const isPlaced = ref(false);
let resizeObserver: ResizeObserver | undefined;
onMounted(() => {
  resizeObserver = new ResizeObserver((entries) => {
    const minimum = properties.isCompact ? 0 : MinimumWidth;
    for (const { contentRect } of entries) {
      width.value = Math.max(minimum, contentRect.width);
      isPlaced.value = contentRect.width > 0;
    }
  });
  if (container.value) resizeObserver.observe(container.value);
});
onBeforeUnmount(() => {
  resizeObserver?.disconnect();
});

const DayMilliseconds = 86_400_000;
const section = useChartSection();
const timeSpan = computed(() => section?.timeSpan.value ?? timeSpanOf(properties.lines));
const daysShown = computed(() => (timeSpan.value.to - timeSpan.value.from) / DayMilliseconds);
const spansDays = computed(() => daysShown.value > 1);

/** How wide a label right of the plot may be, its swatch included. */
const labelRoom = computed(() => Math.min(MaximumLabelRoom, width.value * MaximumLabelShare));

/** The margins that this chart's own labels need. */
const neededMargins = computed(() => {
  let left = UsualLeftMargin;
  for (const { text } of valueTicks.value) left = Math.max(left, labelWidth(text) + LabelDistance);
  // Half of the last label of the time axis sticks out of the plot.
  let right = (spansDays.value ? TimeLabelWidths.dayAndTime : TimeLabelWidths.time) / 2;
  for (const { text, swatchClass } of marginLabels.value) {
    const swatchWidth = swatchClass === undefined ? 0 : SwatchWidth;
    right = Math.max(right, LabelDistance + swatchWidth + labelWidth(text));
  }
  return { left: Math.ceil(left), right: Math.ceil(right) };
});

const chartId = useId();
watchEffect(() => {
  if (!isPlaced.value || properties.isCompact) section?.margins.delete(chartId);
  else section?.margins.set(chartId, { width: Math.round(width.value), ...neededMargins.value });
});
onBeforeUnmount(() => {
  section?.margins.delete(chartId);
});

const margin = computed(() => {
  if (properties.isCompact) return CompactMargin;
  let { left, right } = neededMargins.value;
  for (const other of section?.margins.values() ?? []) {
    if (other.width !== Math.round(width.value)) continue;
    left = Math.max(left, other.left);
    right = Math.max(right, other.right);
  }
  return { top: 12, right, bottom: 24, left };
});

const innerWidth = computed(() =>
  Math.max(0, width.value - margin.value.left - margin.value.right),
);
// Not for thresholds: how many there are is up to the agent (a sensor's
// limits), while the lines are at most twelve.
const innerHeight = computed(() =>
  properties.isCompact
    ? CompactInnerHeight
    : Math.max(MinimumInnerHeight, (properties.lines.length - 1) * LabelGap),
);

const isMirrored = computed(() => {
  for (const chartLine of properties.lines) if (chartLine.mirrored) return true;

  return false;
});

const timeScale = computed(() =>
  scaleTime().domain([timeSpan.value.from, timeSpan.value.to]).range([0, innerWidth.value]),
);

const axis = computed(() =>
  valueAxis(
    valueExtent(properties.lines, properties.thresholds, properties.highest),
    properties.unit,
  ),
);
const valueScale = computed(() =>
  scaleLinear().domain(axis.value.domain).range([innerHeight.value, 0]),
);

const valueTicks = computed(() => {
  const ticks: { y: number; text: string }[] = [];
  for (const tick of axis.value.ticks) {
    ticks.push({
      y: valueScale.value(tick),
      text: formatAxisValue(Math.abs(tick), properties.unit),
    });
  }

  return ticks;
});

/** One format for the axis and the readout, with the day when the range spans days. */
const timeFormat = computed(() => timeFormatOf(spansDays.value));

const timeTicks = computed(() => {
  const scale = timeScale.value;
  // Wider labels when they carry the day, so fewer of them.
  const spacing = spansDays.value ? 160 : 120;
  const count = Math.max(2, Math.floor(innerWidth.value / spacing));
  const moments = scale.ticks(count);
  let isAtMidnights = spansDays.value;
  for (const moment of moments)
    if (moment.getHours() !== 0 || moment.getMinutes() !== 0) isAtMidnights = false;

  let format = timeFormat.value;
  let minimumDistance = spansDays.value ? TimeLabelWidths.dayAndTime : TimeLabelWidths.time;
  if (isAtMidnights) {
    format = dayFormat;
    minimumDistance = TimeLabelWidths.day;
  }

  // D3 takes the count as a hint, so where its labels would overlap only some of them stay.
  const ticks: { x: number; text: string }[] = [];
  let nextFree = -Infinity;
  for (const moment of moments) {
    // The labels name minutes, so one half past would repeat the one before it.
    if (moment.getSeconds() !== 0) continue;
    const x = scale(moment);
    if (x < nextFree) continue;
    ticks.push({ x, text: format.format(moment) });
    nextFree = x + minimumDistance;
  }
  return ticks;
});

/**
 * What's drawn for each line: an area (its band, or its layer of a stack)
 * and a line, both broken where data is missing, a dot for each lone point,
 * and the classes of its color.
 */
const drawn = computed(() => {
  const toX = timeScale.value;
  const toY = valueScale.value;
  const shapes = [];
  for (const chartLine of properties.lines) {
    const sign = chartLine.mirrored ? -1 : 1;
    const averageLine = line<ChartPoint>()
      .x((point) => toX(point.time))
      .y((point) => toY(axisValue(chartLine, point)));
    const filledArea = area<ChartPoint>().x((point) => toX(point.time));
    if (chartLine.stacked) {
      filledArea
        .y0((point) => toY(point.base ?? 0))
        .y1((point) => toY(axisValue(chartLine, point)));
    } else
      filledArea.y0((point) => toY(sign * point.minimum)).y1((point) => toY(sign * point.maximum));

    const areaPaths: string[] = [];
    const linePaths: string[] = [];
    const lonePoints: { time: number; x: number; y: number }[] = [];
    for (const run of unbrokenRuns(chartLine.points)) {
      const [first] = run;
      if (run.length === 1 && first !== undefined) {
        lonePoints.push({
          time: first.time,
          x: toX(first.time),
          y: toY(axisValue(chartLine, first)),
        });
        continue;
      }
      areaPaths.push(filledArea(run) ?? "");
      linePaths.push(averageLine(run) ?? "");
    }
    shapes.push({
      key: chartLine.key,
      classes: ChartColorClasses[chartLine.color],
      stacked: chartLine.stacked,
      areaOpacity: chartLine.stacked
        ? (LayerOpacities.get(chartLine.color) ?? BandOpacity)
        : BandOpacity,
      areaPath: areaPaths.join(""),
      linePath: linePaths.join(""),
      lonePoints,
    });
  }
  return shapes;
});

/**
 * What's above and below the axis, where the end labels name something else
 * (an interface on both sides).
 */
const sideNames = computed(() => {
  const names: { key: string; y: number; text: string }[] = [];
  for (const mirrored of [false, true]) {
    for (const chartLine of properties.lines) {
      if (chartLine.mirrored !== mirrored || chartLine.sideName === undefined) continue;
      names.push({
        key: mirrored ? "below" : "above",
        y: mirrored ? innerHeight.value - 6 : 12,
        text: chartLine.sideName,
      });
      break;
    }
  }
  return names;
});

/**
 * A threshold's margin label: its name and value, and whose it is if that
 * isn't the whole chart, as the first of them and how many more. The value is
 * never cut.
 */
function thresholdLabel(threshold: ChartThreshold): LabelParts {
  const name = threshold.label ?? StateWords[threshold.severity];
  const value = formatValue(threshold.value, properties.unit);
  const [firstSource, ...otherSources] = threshold.sources ?? [];
  if (firstSource === undefined) return { name, after: ` ${value}` };
  const others = otherSources.length === 0 ? "" : ` +${String(otherSources.length)}`;
  return { before: `${name} ${value} (`, name: firstSource, after: `${others})` };
}

/** All that a threshold's margin label stands for. */
function wholeThresholdLabel(threshold: ChartThreshold): string {
  const { before = "", name, after = "" } = thresholdLabel({ ...threshold, sources: undefined });
  const whole = `${before}${name}${after}`;
  return threshold.sources === undefined ? whole : `${whole} (${threshold.sources.join(", ")})`;
}

const thresholdLines = computed(() => {
  const drawnThresholds = [];
  for (const threshold of properties.thresholds) {
    drawnThresholds.push({
      key: `threshold-${threshold.severity}-${String(threshold.value)}`,
      y: valueScale.value(threshold.value),
      classes: ThresholdClasses[threshold.severity],
      text: fittedLabel(thresholdLabel(threshold), labelRoom.value - LabelDistance),
      wholeText: wholeThresholdLabel(threshold),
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
    /** What `text` is short for, if it was cut. */
    wholeText: string;
    swatchClass?: string;
    textClass: string;
    y: number;
  }[] = [];
  for (const chartLine of properties.lines) {
    const last = chartLine.points[chartLine.points.length - 1];
    if (last === undefined) continue;
    // A part's label sits in the middle of its layer.
    const end = axisValue(chartLine, last) - (chartLine.stacked ? last.average / 2 : 0);
    labels.push({
      key: `line-${chartLine.key}`,
      text: fittedLabel({ name: chartLine.name }, labelRoom.value - LabelDistance - SwatchWidth),
      wholeText: chartLine.name,
      swatchClass: ChartColorClasses[chartLine.color].fill,
      textClass: "fill-text-2",
      y: valueScale.value(end),
    });
  }
  // Only as many as fit beside the plot: more would spill over what's above
  // the chart. The rest keep their dashed line.
  const maximumCount = Math.floor(innerHeight.value / LabelGap) + 1;
  for (const threshold of thresholdLines.value.slice(
    0,
    Math.max(0, maximumCount - labels.length),
  )) {
    labels.push({
      key: threshold.key,
      text: threshold.text,
      wholeText: threshold.wholeText,
      textClass: threshold.classes.text,
      y: threshold.y,
    });
  }

  const positions: number[] = [];
  for (const label of labels) positions.push(label.y);
  const spread = spreadLabels(positions, LabelGap, 0, innerHeight.value);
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
    if (!chartLine.hasThresholds) continue;
    let peak: ChartPoint | undefined;
    for (const point of chartLine.points)
      if (peak === undefined || point.maximum > peak.maximum) peak = point;

    if (peak === undefined || peak.maximum < lowestThreshold) continue;
    peaks.push({
      key: chartLine.key,
      x: timeScale.value(peak.time),
      y: valueScale.value((peak.base ?? 0) + peak.maximum),
      text: formatValue(peak.maximum, properties.unit),
    });
  }
  return peaks;
});

// What the readout moves through; the moment itself is the section's, if
// there is one, so every chart in it shows the same.
const steps = computed(() => readingSteps(properties.lines));
const crosshair = section?.crosshair ?? shallowRef<Crosshair>();

function read(moment: number) {
  crosshair.value = { moment, chartId };
}

/** Clears the crosshair, unless it's read from another chart by now. */
function leave() {
  if (crosshair.value?.chartId === chartId) crosshair.value = undefined;
}
onBeforeUnmount(leave);

function hoverAt(event: PointerEvent) {
  const bounds = (event.currentTarget as SVGElement).getBoundingClientRect();
  const moment = timeScale.value.invert(event.clientX - bounds.left).getTime();
  // On the nearest point, or where the pointer is if there's none near.
  read(pointAt(steps.value, moment)?.time ?? moment);
}

function step(event: KeyboardEvent) {
  if (event.key === "Escape") crosshair.value = undefined;
  else {
    const moment = momentAfterKey(event.key, steps.value, crosshair.value?.moment);
    if (moment === undefined) return;
    read(moment);
  }
  event.preventDefault();
}

/** The crosshair's dots, and the readout's rows if it's this chart that is read. */
const reading = computed(() => {
  const moment = crosshair.value?.moment;
  if (moment === undefined || moment < timeSpan.value.from || moment > timeSpan.value.to)
    return undefined;

  const dots = [];
  const rows = [];
  for (const chartLine of properties.lines) {
    const classes = ChartColorClasses[chartLine.color];
    const row = { key: chartLine.key, name: fullName(chartLine), classes };
    const point = pointAt(chartLine.points, moment);
    if (point === undefined) {
      rows.push({ ...row, value: "no data", amount: "", range: "" });
      continue;
    }
    dots.push({ key: chartLine.key, classes, y: valueScale.value(axisValue(chartLine, point)) });
    // Mirrored detail has up to twelve rows: with ranges they wouldn't fit beside the crosshair.
    const hasRange = point.minimum !== point.maximum && chartLine.sideName === undefined;
    rows.push({
      ...row,
      value: formatValue(point.average, properties.unit),
      amount:
        point.share === undefined || properties.shareUnit === undefined
          ? ""
          : formatValue(point.share.amount, properties.shareUnit),
      range: hasRange
        ? `${formatValue(point.minimum, properties.unit)}–${formatValue(point.maximum, properties.unit)}`
        : "",
    });
  }
  const x = timeScale.value(moment);
  return {
    x,
    time: timeFormat.value.format(moment),
    dots,
    rows,
    isReadHere: crosshair.value?.chartId === chartId,
    // The readout sits on the side of the crosshair with more room, since its values don't wrap.
    isOnLeft: margin.value.left + x > width.value / 2,
  };
});

/** How far the readout stays from the edge of the chart on the crosshair's side, if there's room. */
const readoutDistance = computed(() => {
  if (reading.value === undefined) return "0px";
  const x = margin.value.left + reading.value.x;
  return `${String((reading.value.isOnLeft ? width.value - x : x) + 12)}px`;
});

const description = computed(() => {
  // A day's range begins and ends at the same time of day, so it says which day.
  const format = timeFormatOf(daysShown.value >= 1);
  return describeLines(
    properties.lines,
    timeSpan.value,
    (time) => format.format(time),
    (value) => formatValue(value, properties.unit),
  );
});

const descriptionId = useId();
</script>

<template>
  <div
    ref="container"
    class="relative"
    role="group"
    :aria-label="label"
    :aria-describedby="descriptionId"
    tabindex="0"
    @keydown="step"
    @blur="leave"
  >
    <p :id="descriptionId" class="sr-only">
      {{ description }} Use the left and right arrow keys to read the values at each moment.
    </p>
    <svg
      :width="width"
      :height="margin.top + innerHeight + margin.bottom"
      aria-hidden="true"
      class="block overflow-visible"
    >
      <g :transform="`translate(${margin.left},${margin.top})`">
        <!-- The ends of the value axis, which is all that a small chart has of it. -->
        <template v-if="isCompact">
          <line
            v-for="edge in [0, innerHeight]"
            :key="edge"
            :x1="0"
            :x2="innerWidth"
            :y1="edge"
            :y2="edge"
            class="stroke-divider"
          />
        </template>
        <g v-else class="text-secondary">
          <g v-for="tick in valueTicks" :key="`y${tick.y}`">
            <line :x1="0" :x2="innerWidth" :y1="tick.y" :y2="tick.y" class="stroke-divider" />
            <text
              :x="-LabelDistance"
              :y="tick.y"
              dy="0.32em"
              text-anchor="end"
              class="fill-text-secondary"
            >
              {{ tick.text }}
            </text>
          </g>
          <text
            v-for="tick in timeTicks"
            :key="`x${tick.x}`"
            :x="tick.x"
            :y="innerHeight + 18"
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
            :d="shape.areaPath"
            :class="shape.classes.fill"
            :fill-opacity="shape.areaOpacity"
            :data-band="shape.stacked ? undefined : ''"
            :data-layer="shape.stacked ? '' : undefined"
          />
          <path
            :d="shape.linePath"
            fill="none"
            :class="shape.classes.stroke"
            stroke-width="1.75"
            stroke-linejoin="round"
            data-line
          />
          <circle
            v-for="point in shape.lonePoints"
            :key="point.time"
            :cx="point.x"
            :cy="point.y"
            :r="LonePointRadius"
            :class="shape.classes.fill"
            data-lone-point
          />
        </g>

        <text
          v-for="sideName in sideNames"
          :key="sideName.key"
          :x="6"
          :y="sideName.y"
          class="fill-text-secondary stroke-card text-secondary"
          stroke-width="3"
          paint-order="stroke"
          data-side-name
        >
          {{ sideName.text }}
        </text>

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
          v-for="peak in isCompact ? [] : peakLabels"
          :key="`peak-${peak.key}`"
          :x="peak.x"
          :y="peak.y - 6"
          text-anchor="middle"
          class="fill-text stroke-card text-secondary"
          stroke-width="3"
          paint-order="stroke"
          data-peak
        >
          {{ peak.text }}
        </text>

        <g
          v-for="marginLabel in isCompact ? [] : marginLabels"
          :key="marginLabel.key"
          :transform="`translate(${innerWidth + LabelDistance},${marginLabel.y})`"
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
            :x="marginLabel.swatchClass ? SwatchWidth : 0"
            dy="0.32em"
            class="text-secondary"
            :class="marginLabel.textClass"
          >
            {{ marginLabel.text }}
            <title v-if="marginLabel.text !== marginLabel.wholeText">
              {{ marginLabel.wholeText }}
            </title>
          </text>
        </g>

        <g v-if="reading" data-crosshair>
          <line
            :x1="reading.x"
            :x2="reading.x"
            :y1="0"
            :y2="innerHeight"
            class="stroke-border-strong"
          />
          <circle
            v-for="dot in reading.dots"
            :key="`dot-${dot.key}`"
            :cx="reading.x"
            :cy="dot.y"
            r="3"
            :class="dot.classes.fill"
          />
        </g>
        <rect
          :width="innerWidth"
          :height="innerHeight"
          fill="none"
          pointer-events="all"
          @pointermove="hoverAt"
          @pointerleave="leave"
        />
      </g>
    </svg>
    <!-- As wide as the chart, so the readout stays within it: beside the crosshair where it
         fits, and over it where the chart is too narrow, since the space before it shrinks
         first. What doesn't fit beside a name then goes below it; a value never wraps or
         gets cut, and a name does only where it's wider than the readout. -->
    <div
      v-if="reading?.isReadHere"
      class="pointer-events-none absolute inset-x-0 z-10 flex"
      :class="[reading.isOnLeft ? 'flex-row-reverse' : '', isCompact ? 'bottom-full' : 'top-3']"
    >
      <span :style="{ flexBasis: readoutDistance }" />
      <div
        class="flex max-w-full shrink-0 rounded-card border border-border bg-card px-3 py-2 text-secondary tabular-nums shadow-floating"
        :class="isCompact ? 'flex-wrap items-center gap-x-3' : 'flex-col gap-1'"
        aria-live="polite"
        data-readout
      >
        <p class="whitespace-nowrap text-text-secondary">{{ reading.time }}</p>
        <p
          v-for="row in reading.rows"
          :key="row.key"
          class="flex flex-wrap items-center justify-end gap-x-2 text-text-2"
        >
          <template v-if="!isCompact">
            <span class="mr-auto flex max-w-menu min-w-0 items-center gap-2 pr-3">
              <span class="size-2 shrink-0 rounded-full" :class="row.classes.background" />
              <span class="truncate">{{ row.name }}</span>
            </span>
          </template>
          <span class="font-medium whitespace-nowrap text-text">{{ row.value }}</span>
          <span v-if="row.amount" class="whitespace-nowrap text-text-2">{{ row.amount }}</span>
          <span v-if="row.range" class="whitespace-nowrap text-text-secondary">{{
            row.range
          }}</span>
        </p>
      </div>
    </div>
  </div>
</template>
