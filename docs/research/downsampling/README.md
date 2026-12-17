# Downsampling spike: report

Throwaway spike for [m1/metrics-store](../../specs/m1/metrics-store.md#downsampling-spike). The code was a one-off Go program (standard library only, fixed random seed, so a re-run gives identical charts) that is not merged; it lives only in the history of branch `m1/downsampling-spike`. This report and the charts are the output. **You pick from the charts; the recommendation at the end is only a suggestion.**

## Summary

The question: when the dashboard asks for a long time range, the store has far more data than the chart has pixels (7 days is 10,080 one-minute buckets; the chart is 300 or 1,000 points wide). How should it thin the data down?

| # | Candidate | What it is |
|---|---|---|
| 1 | **Bucket merging** (the provisional choice) | Cut the range into at most `points` slices. Each slice keeps its min, its max, and its average (weighted by how many samples it holds). |
| 2 | **LTTB on the average** | "Largest Triangle Three Buckets": picks `points` of the existing points that keep the line's overall shape. One line, no min or max. |
| 3 | **LTTB line + min/max band** | The LTTB line from candidate 2, plus the min/max band from candidate 1 drawn behind it. |

How the data was built: five synthetic series, 30 days at 15 s (172,800 samples each), fed through the same store logic the spec describes (raw tier, 1-minute and 10-minute rollups updated per sample with min/max/sum/count, retention applied at the end, and every sample inserted twice to prove duplicates change nothing). Each view uses the finest tier that covers it: 1 hour and 24 hours read raw, 7 days reads the 1-minute tier, 30 days reads the 10-minute tier. "Now" is the end of the generated data.

The two numbers, for each series and view:

- **Spikes seen:** a "spike" is a run of raw samples at or above a per-series threshold (spiky 50%, bursty 40 MB/s, noisy 10%, steps 9 GiB; the smooth series has no spike, so it is n/a). A spike is **seen** if what the chart draws reaches the threshold there: for candidates 1 and 3 the top of the band, for candidate 2 the line.
- **Deviation:** how far the candidate's **line** is from the raw line, averaged over every raw sample in the view, as a percentage of that series' full 30-day range (so 1% on a 0 to 98% series is about one percentage point). Lower is closer to raw.

### Results across all four views

The totals add the four views together, so a spike that is inside the 24-hour, 7-day and 30-day windows is counted in each. No series had a spike in the last hour, so the 1-hour view contributes no spikes. It is the same for all three candidates because there are only 240 raw points and the chart allows 300. Deviation is the average of the four views.

**300 points**

| Series | Raw spikes | 1. Merge: seen | 2. LTTB: seen | 3. LTTB+band: seen | 1. deviation | 2. deviation | 3. deviation |
|---|---|---|---|---|---|---|---|
| smooth | n/a | n/a | n/a | n/a | 0.76% | 0.71% | 0.71% |
| noisy | 289 | 289 of 289 | 3 of 289 | 289 of 289 | 8.68% | 10.42% | 10.42% |
| spiky | 165 | 165 of 165 | 12 of 165 | 165 of 165 | 0.77% | 1.85% | 1.85% |
| steps | 12 | 12 of 12 | 12 of 12 | 12 of 12 | 0.54% | 0.34% | 0.34% |
| bursty | 552 | 552 of 552 | 163 of 552 | 552 of 552 | 2.07% | 4.30% | 4.30% |

**1,000 points**

| Series | Raw spikes | 1. Merge: seen | 2. LTTB: seen | 3. LTTB+band: seen | 1. deviation | 2. deviation | 3. deviation |
|---|---|---|---|---|---|---|---|
| smooth | n/a | n/a | n/a | n/a | 0.51% | 0.54% | 0.54% |
| noisy | 289 | 289 of 289 | 4 of 289 | 289 of 289 | 8.48% | 9.07% | 9.07% |
| spiky | 165 | 165 of 165 | 10 of 165 | 165 of 165 | 0.76% | 0.99% | 0.99% |
| steps | 12 | 12 of 12 | 12 of 12 | 12 of 12 | 0.26% | 0.17% | 0.17% |
| bursty | 552 | 552 of 552 | 145 of 552 | 552 of 552 | 1.46% | 1.43% | 1.43% |

<details><summary>Every series, view and width</summary>

| Series | View | Points | Tier | Raw spikes | 1 merge: visible / deviation | 2 LTTB: visible / deviation | 3 LTTB+band: visible / deviation |
|---|---|---|---|---|---|---|---|
| smooth | 1h | 300 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| smooth | 1h | 1000 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| smooth | 24h | 300 | raw | 0 | 0 / 0.68% | 0 / 0.98% | 0 / 0.98% |
| smooth | 24h | 1000 | raw | 0 | 0 / 0.64% | 0 / 0.72% | 0 / 0.72% |
| smooth | 7d | 300 | 1 min | 0 | 0 / 0.70% | 0 / 0.86% | 0 / 0.86% |
| smooth | 7d | 1000 | 1 min | 0 | 0 / 0.69% | 0 / 0.75% | 0 / 0.75% |
| smooth | 30d | 300 | 10 min | 0 | 0 / 1.67% | 0 / 1.01% | 0 / 1.01% |
| smooth | 30d | 1000 | 10 min | 0 | 0 / 0.71% | 0 / 0.69% | 0 / 0.69% |
| noisy | 1h | 300 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| noisy | 1h | 1000 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| noisy | 24h | 300 | raw | 8 | 8 / 11.46% | 3 / 16.28% | 8 / 16.28% |
| noisy | 24h | 1000 | raw | 8 | 8 / 10.73% | 4 / 11.95% | 8 / 11.95% |
| noisy | 7d | 300 | 1 min | 49 | 49 / 11.64% | 0 / 13.62% | 49 / 13.62% |
| noisy | 7d | 1000 | 1 min | 49 | 49 / 11.57% | 0 / 12.68% | 49 / 12.68% |
| noisy | 30d | 300 | 10 min | 232 | 232 / 11.63% | 0 / 11.78% | 232 / 11.78% |
| noisy | 30d | 1000 | 10 min | 232 | 232 / 11.62% | 0 / 11.66% | 232 / 11.66% |
| spiky | 1h | 300 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| spiky | 1h | 1000 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| spiky | 24h | 300 | raw | 5 | 5 / 1.07% | 5 / 1.95% | 5 / 1.95% |
| spiky | 24h | 1000 | raw | 5 | 5 / 0.98% | 5 / 1.07% | 5 / 1.07% |
| spiky | 7d | 300 | 1 min | 36 | 36 / 1.04% | 7 / 3.81% | 36 / 3.81% |
| spiky | 7d | 1000 | 1 min | 36 | 36 / 1.08% | 5 / 1.74% | 36 / 1.74% |
| spiky | 30d | 300 | 10 min | 124 | 124 / 0.97% | 0 / 1.62% | 124 / 1.62% |
| spiky | 30d | 1000 | 10 min | 124 | 124 / 0.98% | 0 / 1.18% | 124 / 1.18% |
| steps | 1h | 300 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| steps | 1h | 1000 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| steps | 24h | 300 | raw | 0 | 0 / 0.18% | 0 / 0.23% | 0 / 0.23% |
| steps | 24h | 1000 | raw | 0 | 0 / 0.14% | 0 / 0.15% | 0 / 0.15% |
| steps | 7d | 300 | 1 min | 4 | 4 / 0.50% | 4 / 0.32% | 4 / 0.32% |
| steps | 7d | 1000 | 1 min | 4 | 4 / 0.25% | 4 / 0.20% | 4 / 0.20% |
| steps | 30d | 300 | 10 min | 8 | 8 / 1.48% | 8 / 0.81% | 8 / 0.81% |
| steps | 30d | 1000 | 10 min | 8 | 8 / 0.63% | 8 / 0.34% | 8 / 0.34% |
| bursty | 1h | 300 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| bursty | 1h | 1000 | raw | 0 | 0 / 0.00% | 0 / 0.00% | 0 / 0.00% |
| bursty | 24h | 300 | raw | 22 | 22 / 1.56% | 18 / 1.04% | 22 / 1.04% |
| bursty | 24h | 1000 | raw | 22 | 22 / 0.72% | 20 / 0.52% | 22 / 0.52% |
| bursty | 7d | 300 | 1 min | 117 | 117 / 3.08% | 52 / 5.07% | 117 / 5.07% |
| bursty | 7d | 1000 | 1 min | 117 | 117 / 1.88% | 65 / 1.57% | 117 / 1.57% |
| bursty | 30d | 300 | 10 min | 413 | 413 / 3.65% | 93 / 11.09% | 413 / 11.09% |
| bursty | 30d | 1000 | 10 min | 413 | 413 / 3.23% | 60 / 3.62% | 413 / 3.62% |

</details>

### What stands out

- **Candidate 2 loses spikes, badly, on long views.** On the spiky series at 30 days it shows 0 of 124 spikes (at both widths), and at 7 days 7 of 36 (300 points). Bursty at 30 days: 93 of 413. The 10-minute average of a 30-second spike is only about 4 points above the base, and LTTB then has no reason to keep that point. This is exactly the case the spec's reasoning predicted.
- **Candidates 1 and 3 never lose a spike.** The max is carried through every rollup and merge, so this is true by construction, not by luck. Candidate 3 shows exactly the same spikes as 1 because it borrows candidate 1's band.
- **LTTB's line is not meaningfully closer to the raw line.** Deviation is similar for all three, sometimes lower for LTTB (steps, and smooth at 30 days), often higher (spiky 7 days at 300 points: 3.8% against 1.0%; bursty 30 days at 300 points: 11.1% against 3.7%). Candidates 2 and 3 share the same line, so their deviation is identical.
- **Noisy data is the big one for deviation, whichever line you draw.** About 9 to 10% averaged over the views, up to 16% in a single view, for all three. A line cannot follow noise that thin, so the band is what shows the true range there.
- **At 1,000 points everything gets closer together,** but candidate 2 still misses most spikes at 30 days.
- **The 24-hour view is not downsampled much:** 5,760 raw samples to 300 points is about 20 samples per point, so even there candidate 2 drops some bursts (18 of 22 bursty, 3 of 8 noisy excursions at 300 points).

## Charts

Each chart stacks four panels on the same time axis and the same vertical scale: the raw data (ground truth, dark), then candidates 1 (blue), 2 (red) and 3 (green). A light band behind a line is min/max. The dashed red horizontal line is the spike threshold. Each candidate's heading carries its two numbers for that view. For the 7-day and 30-day views, the raw panel is drawn as a per-pixel min/max trace (about 1,800 columns) rather than all 40,000 or 170,000 points, which looks the same at this width. The 300-point charts are shown; the 1,000-point ones are in the fold under each group.

### Smooth: diurnal temperature

**1h, 300 points**

![Smooth: diurnal temperature, 1h, 300 points](smooth-1h-300.svg)

**24h, 300 points**

![Smooth: diurnal temperature, 24h, 300 points](smooth-24h-300.svg)

**7d, 300 points**

![Smooth: diurnal temperature, 7d, 300 points](smooth-7d-300.svg)

**30d, 300 points**

![Smooth: diurnal temperature, 30d, 300 points](smooth-30d-300.svg)

*What to look for:* A slow daily wave with a little sensor noise. Every candidate should look the same as the raw line; this is the control. Look for any visible difference between the three at all (there is almost none).

<details><summary>Same series at 1,000 points</summary>

![Smooth: diurnal temperature, 1h, 1000 points](smooth-1h-1000.svg)

![Smooth: diurnal temperature, 24h, 1000 points](smooth-24h-1000.svg)

![Smooth: diurnal temperature, 7d, 1000 points](smooth-7d-1000.svg)

![Smooth: diurnal temperature, 30d, 1000 points](smooth-30d-1000.svg)

</details>

### Noisy: CPU at idle

**1h, 300 points**

![Noisy: CPU at idle, 1h, 300 points](noisy-1h-300.svg)

**24h, 300 points**

![Noisy: CPU at idle, 24h, 300 points](noisy-24h-300.svg)

**7d, 300 points**

![Noisy: CPU at idle, 7d, 300 points](noisy-7d-300.svg)

**30d, 300 points**

![Noisy: CPU at idle, 30d, 300 points](noisy-30d-300.svg)

*What to look for:* Idle CPU jittering between about 0 and 15%. Look at how thick the blue/green band is compared with the raw trace, and whether the red line (LTTB) hugs the middle or jumps to extremes.

<details><summary>Same series at 1,000 points</summary>

![Noisy: CPU at idle, 1h, 1000 points](noisy-1h-1000.svg)

![Noisy: CPU at idle, 24h, 1000 points](noisy-24h-1000.svg)

![Noisy: CPU at idle, 7d, 1000 points](noisy-7d-1000.svg)

![Noisy: CPU at idle, 30d, 1000 points](noisy-30d-1000.svg)

</details>

### Spiky: rare 30-second spikes on a low base

**1h, 300 points**

![Spiky: rare 30-second spikes on a low base, 1h, 300 points](spiky-1h-300.svg)

**24h, 300 points**

![Spiky: rare 30-second spikes on a low base, 24h, 300 points](spiky-24h-300.svg)

**7d, 300 points**

![Spiky: rare 30-second spikes on a low base, 7d, 300 points](spiky-7d-300.svg)

**30d, 300 points**

![Spiky: rare 30-second spikes on a low base, 30d, 300 points](spiky-30d-300.svg)

*What to look for:* The case the spec was written for. Look at the 7-day and 30-day charts: the raw panel has tall spikes, and ask which panels still show them. In the red-line-only candidate they shrink or vanish.

<details><summary>Same series at 1,000 points</summary>

![Spiky: rare 30-second spikes on a low base, 1h, 1000 points](spiky-1h-1000.svg)

![Spiky: rare 30-second spikes on a low base, 24h, 1000 points](spiky-24h-1000.svg)

![Spiky: rare 30-second spikes on a low base, 7d, 1000 points](spiky-7d-1000.svg)

![Spiky: rare 30-second spikes on a low base, 30d, 1000 points](spiky-30d-1000.svg)

</details>

### Steps: memory after a process starts

**1h, 300 points**

![Steps: memory after a process starts, 1h, 300 points](steps-1h-300.svg)

**24h, 300 points**

![Steps: memory after a process starts, 24h, 300 points](steps-24h-300.svg)

**7d, 300 points**

![Steps: memory after a process starts, 7d, 300 points](steps-7d-300.svg)

**30d, 300 points**

![Steps: memory after a process starts, 30d, 300 points](steps-30d-300.svg)

*What to look for:* Sudden level changes that then hold. Look at how sharp each candidate keeps the corner of a step (LTTB can keep the corner sharper than an average).

<details><summary>Same series at 1,000 points</summary>

![Steps: memory after a process starts, 1h, 1000 points](steps-1h-1000.svg)

![Steps: memory after a process starts, 24h, 1000 points](steps-24h-1000.svg)

![Steps: memory after a process starts, 7d, 1000 points](steps-7d-1000.svg)

![Steps: memory after a process starts, 30d, 1000 points](steps-30d-1000.svg)

</details>

### Bursty: network transfers

**1h, 300 points**

![Bursty: network transfers, 1h, 300 points](bursty-1h-300.svg)

**24h, 300 points**

![Bursty: network transfers, 24h, 300 points](bursty-24h-300.svg)

**7d, 300 points**

![Bursty: network transfers, 7d, 300 points](bursty-7d-300.svg)

**30d, 300 points**

![Bursty: network transfers, 30d, 300 points](bursty-30d-300.svg)

*What to look for:* Quiet most of the time, with transfers of anything from 15 seconds to 20 minutes. Look at the 30-day charts: how many bursts are visible, and how tall.

<details><summary>Same series at 1,000 points</summary>

![Bursty: network transfers, 1h, 1000 points](bursty-1h-1000.svg)

![Bursty: network transfers, 24h, 1000 points](bursty-24h-1000.svg)

![Bursty: network transfers, 7d, 1000 points](bursty-7d-1000.svg)

![Bursty: network transfers, 30d, 1000 points](bursty-30d-1000.svg)

</details>

## What each candidate has to draw and what the query returns

| Candidate | The chart draws | Query returns |
|---|---|---|
| 1. Bucket merging | A line (average) **plus** a light min/max band, from the same points. A line-only chart can ignore min and max but then loses the spike protection. | One list, at most `points` entries: `[time, avg, min, max]`. This is what AC 11 already says. |
| 2. LTTB on average | A line only. | One list, at most `points` entries: `[time, value]`. No min/max, so a series needs no band code, but a spike can disappear. |
| 3. LTTB line + band | A line **plus** a band. The two are drawn on different time grids. | Two lists: the line `[time, value]` and the band `[time, min, max]`. The chart has to draw both and line them up. Both have at most `points` entries. |

Other differences. Candidate 1 is the simplest to build: the merge code already exists for the query, and nothing more is needed. Candidates 2 and 3 add an LTTB implementation (about 40 lines) and, for 3, a second response list and a second code path in the chart. Candidate 3's only gain over candidate 1 is the LTTB line, which on these series is sometimes a little closer to raw (steps) and sometimes further (spiky, bursty); check the charts and judge whether that matters.

## Recommendation (the choice is yours)

**Recommend candidate 1, bucket merging: it is the only one-list option that never hides a spike, and candidate 3's sharper line does not improve the deviation enough to justify a second list and a second drawing path.**
