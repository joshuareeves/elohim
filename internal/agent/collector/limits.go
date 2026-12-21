package collector

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

const (
	// maximumLoggedSeries is how many dropped series are remembered, so that
	// each is logged once. Past it, further ones are dropped without a log
	// line: names that keep changing can fill neither the memory nor the log.
	maximumLoggedSeries = 1000
	// maximumLoggedTextBytes is how much of a text that others can choose is
	// logged, such as a series' labels, which can be far longer than the
	// protocol allows.
	maximumLoggedTextBytes = 512
	// maximumListedSeries is how many of the series dropped together, over
	// the limit on their number, the log line about them lists.
	maximumListedSeries = 10
)

// sampleLimits is the stage between the collectors and the agent's buffer:
// it drops the samples the hub would refuse or not store. It isn't safe for
// concurrent use.
type sampleLimits struct {
	logger *slog.Logger
	// loggedSeries holds a hash of each series whose drop was logged.
	loggedSeries map[[sha256.Size]byte]struct{}
}

func newSampleLimits(logger *slog.Logger) *sampleLimits {
	return &sampleLimits{logger: logger, loggedSeries: map[[sha256.Size]byte]struct{}{}}
}

// apply returns the samples of one collection that fit the limits: each
// sample the protocol's on a sample, and all together the number of series an
// agent may have. Call it with the samples of every namespace at once, at
// most one per series.
//
// Where there are too many series, core's come first and the other
// namespaces' follow in alphabetical order. Within a namespace the order
// given decides, so put first what matters most, in the same order each time.
// Each dropped series is logged once. It reorders samples.
//
// overLimit counts, by namespace, the series this collection lost to the
// limit on their number, so the module host can report a module's.
func (limits *sampleLimits) apply(samples []*agentprotocol.MetricSample) (kept []*agentprotocol.MetricSample, overLimit map[string]int) {
	slices.SortStableFunc(samples, func(first, second *agentprotocol.MetricSample) int {
		return cmp.Or(
			cmp.Compare(namespaceRank(first.GetNamespace()), namespaceRank(second.GetNamespace())),
			cmp.Compare(first.GetNamespace(), second.GetNamespace()),
		)
	})
	kept = make([]*agentprotocol.MetricSample, 0, min(len(samples), agentprotocol.MaximumSeriesPerAgent))
	overLimit = map[string]int{}
	newlyDroppedCount := 0
	var listedSeries []string
	for _, sample := range samples {
		if rejection := agentprotocol.CheckMetricSample(sample); rejection != "" {
			if series := seriesText(sample); limits.isFirstDrop(series) {
				limits.logger.Warn("dropping a metric series that doesn't fit the protocol's limits",
					"series", shortened(series), "reason", rejection)
			}
			continue
		}
		if len(kept) < agentprotocol.MaximumSeriesPerAgent {
			kept = append(kept, sample)
			continue
		}
		overLimit[sample.GetNamespace()]++
		series := seriesText(sample)
		if !limits.isFirstDrop(series) {
			continue
		}
		newlyDroppedCount++
		if len(listedSeries) < maximumListedSeries {
			listedSeries = append(listedSeries, shortened(series))
		}
	}
	if newlyDroppedCount > 0 {
		limits.logger.Warn("dropping metric series over the number an agent may have",
			"limit", agentprotocol.MaximumSeriesPerAgent, "newlyDropped", newlyDroppedCount, "firstOfThem", listedSeries)
	}
	return kept, overLimit
}

// isFirstDrop reports whether the drop of series is to be logged: it wasn't
// before, and there is room to remember that it was.
func (limits *sampleLimits) isFirstDrop(series string) bool {
	key := sha256.Sum256([]byte(series))
	if _, isLogged := limits.loggedSeries[key]; isLogged || len(limits.loggedSeries) >= maximumLoggedSeries {
		return false
	}
	limits.loggedSeries[key] = struct{}{}
	if len(limits.loggedSeries) == maximumLoggedSeries {
		limits.logger.Warn("too many different metric series were dropped: further ones aren't logged", "logged", maximumLoggedSeries)
	}
	return true
}

// namespaceRank puts core before every module.
func namespaceRank(namespace string) int {
	if namespace == metrics.CoreNamespace {
		return 0
	}
	return 1
}

// seriesText returns sample's series as namespace.name{label="value"}, the
// same for the same series. It is plain ASCII without control characters,
// whatever the names and values hold.
func seriesText(sample *agentprotocol.MetricSample) string {
	labels := make([]string, 0, len(sample.GetLabels()))
	for name, value := range sample.GetLabels() {
		labels = append(labels, fmt.Sprintf("%s=%s", escaped(name), strconv.QuoteToASCII(value)))
	}
	slices.Sort(labels)
	return fmt.Sprintf("%s.%s{%s}", escaped(sample.GetNamespace()), escaped(sample.GetName()), strings.Join(labels, ","))
}

// escaped returns text with everything but printable ASCII escaped.
func escaped(text string) string {
	quoted := strconv.QuoteToASCII(text)
	return quoted[1 : len(quoted)-1]
}

// shortened returns the part of text, which must be ASCII, that is logged.
func shortened(text string) string {
	if len(text) <= maximumLoggedTextBytes {
		return text
	}
	return fmt.Sprintf("%s...", text[:maximumLoggedTextBytes])
}
