import { shallowRef } from "vue";

/** The size of a chart's labels (the `text-secondary` token), in pixels. */
const LabelFontSize = 12;
/** A character's width where nothing can measure it, as in the unit tests. */
const EstimatedCharacterWidth = 6.5;
/** No label has room for more than this of a name, and names from agents can be far longer. */
const MaximumNameLength = 200;

const graphemes = new Intl.Segmenter(undefined, { granularity: "grapheme" });

// jsdom has no fonts, and no canvas either.
const DocumentFonts = (document as Partial<Pick<Document, "fonts">>).fonts;

function newMeasuringContext(): CanvasRenderingContext2D | null {
  return DocumentFonts === undefined ? null : document.createElement("canvas").getContext("2d");
}

// A new one whenever fonts have arrived, so that a computed measures its text again.
const measuringContext = shallowRef(newMeasuringContext());
DocumentFonts?.addEventListener("loadingdone", () => {
  measuringContext.value = newMeasuringContext();
});

/** Measures how wide chart labels are drawn, in pixels. It reads the app's font once, for all that it measures. */
function newLabelMeasurer(): (text: string) => number {
  const context = measuringContext.value;
  if (context === null) return (text) => text.length * EstimatedCharacterWidth;
  context.font = `${String(LabelFontSize)}px ${getComputedStyle(document.body).fontFamily}`;
  return (text) => context.measureText(text).width;
}

/** How wide a chart's label is drawn, in pixels. In a computed it's measured again once the app's font is there. */
export function labelWidth(text: string): number {
  return newLabelMeasurer()(text);
}

/** A label of which only the middle may be cut, such as a name before a value. */
export interface LabelParts {
  before?: string;
  name: string;
  after?: string;
}

/** The label as it fits in `maximumWidth` pixels, its name cut with an ellipsis if it must be. What's around the name is never cut. */
export function fittedLabel(
  { before = "", name, after = "" }: LabelParts,
  maximumWidth: number,
): string {
  const widthOf = newLabelMeasurer();
  const whole = `${before}${name}${after}`;
  if (name.length <= MaximumNameLength && widthOf(whole) <= maximumWidth) return whole;
  const characters: string[] = [];
  for (const { segment } of graphemes.segment(name.slice(0, MaximumNameLength)))
    characters.push(segment);

  const cutAfter = (count: number) =>
    `${before}${characters.slice(0, count).join("").trimEnd()}…${after}`;
  // The most characters that fit are between these two. One stays, even if there's no room for it.
  let lowest = Math.min(1, characters.length - 1);
  let highest = characters.length - 1;
  while (lowest < highest) {
    const middle = Math.ceil((lowest + highest) / 2);
    if (widthOf(cutAfter(middle)) <= maximumWidth) lowest = middle;
    else highest = middle - 1;
  }
  return cutAfter(lowest);
}
