package agentprotocol

import (
	"math"
	"regexp"

	"elohim/sdk"
)

// Limits on metric samples, kept by the agent before it sends and enforced
// by the hub on every batch. Within this major version of the protocol they
// may only be loosened: older agents keep to the older ones. Those on a
// sample's name and labels are the module contract's (sdk), so a module
// that keeps to the SDK's limits keeps to these.
const (
	// MaximumNamespaceBytes is the longest MetricSample.namespace may be.
	MaximumNamespaceBytes = 32
	// MaximumMetricNameBytes is the longest MetricSample.name may be.
	MaximumMetricNameBytes = sdk.MaximumSampleNameSize
	// MaximumLabelsPerSeries is how many labels a MetricSample may have.
	MaximumLabelsPerSeries = sdk.MaximumSampleLabels
	// MaximumLabelNameBytes is the longest name of a label.
	MaximumLabelNameBytes = sdk.MaximumLabelNameSize
	// MaximumLabelValueBytes is the longest value of a label, in bytes of
	// UTF-8. The shortest is one byte.
	MaximumLabelValueBytes = sdk.MaximumLabelValueSize
	// MaximumSamplesPerBatch is how many samples a MetricBatch may hold. It
	// must hold at least one. A batch must also fit
	// MaximumMetricBatchBytes.
	MaximumSamplesPerBatch = 2000
	// MaximumSeriesPerAgent is how many distinct series an agent may have:
	// the agent counts those of one collection, the hub those it stores
	// samples of. Unlike the other limits it never rejects a batch, since a
	// batch's content alone doesn't decide it; samples of a series beyond it
	// are dropped.
	MaximumSeriesPerAgent = 500
)

var (
	namespacePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// namePattern is the form of metric names and label names.
	namePattern = regexp.MustCompile(sdk.SampleNamePattern)
)

// SampleRejectionReason is the fixed code of why CheckMetricSample refuses a
// sample. It never holds any part of the sample, so it can be logged.
type SampleRejectionReason string

const (
	// SampleNamespaceTooLong is a namespace over MaximumNamespaceBytes.
	SampleNamespaceTooLong SampleRejectionReason = "namespaceTooLong"
	// SampleNamespaceInvalid is a namespace, possibly empty, that doesn't
	// match [a-z][a-z0-9_]*.
	SampleNamespaceInvalid SampleRejectionReason = "namespaceInvalid"
	// SampleNameTooLong is a metric name over MaximumMetricNameBytes.
	SampleNameTooLong SampleRejectionReason = "nameTooLong"
	// SampleNameInvalid is a metric name, possibly empty, that doesn't match
	// [a-z_][a-z0-9_]*.
	SampleNameInvalid SampleRejectionReason = "nameInvalid"
	// SampleTooManyLabels is more than MaximumLabelsPerSeries labels.
	SampleTooManyLabels SampleRejectionReason = "tooManyLabels"
	// SampleLabelNameTooLong is a label name over MaximumLabelNameBytes.
	SampleLabelNameTooLong SampleRejectionReason = "labelNameTooLong"
	// SampleLabelNameInvalid is a label name, possibly empty, that doesn't
	// match [a-z_][a-z0-9_]*.
	SampleLabelNameInvalid SampleRejectionReason = "labelNameInvalid"
	// SampleLabelValueEmpty is a label with no value.
	SampleLabelValueEmpty SampleRejectionReason = "labelValueEmpty"
	// SampleLabelValueTooLong is a label value over MaximumLabelValueBytes.
	SampleLabelValueTooLong SampleRejectionReason = "labelValueTooLong"
	// SampleLabelValueForbiddenCharacter is a label value holding a character
	// IsForbiddenTextCharacter refuses, or invalid UTF-8.
	SampleLabelValueForbiddenCharacter SampleRejectionReason = "labelValueForbiddenCharacter"
	// SampleValueNotFinite is a value that is NaN or an infinity.
	SampleValueNotFinite SampleRejectionReason = "valueNotFinite"
)

// CheckMetricSample returns why sample breaks the protocol's limits on a
// sample, or "" if it keeps to them. It is the one definition of what a
// sample may hold: the agent calls it before a sample enters a batch, and
// the hub, to which every sample is untrusted, on each one it receives. If
// the two differed, the hub would reject whole batches.
//
// The timestamp isn't checked: whether it is recent enough depends on when
// it is asked, and the hub drops such a sample without rejecting its batch.
// Of a sample with several labels at fault any one's reason is returned.
func CheckMetricSample(sample *MetricSample) SampleRejectionReason {
	// Each length before its pattern: it bounds the work of the match.
	if len(sample.GetNamespace()) > MaximumNamespaceBytes {
		return SampleNamespaceTooLong
	}
	if !namespacePattern.MatchString(sample.GetNamespace()) {
		return SampleNamespaceInvalid
	}
	if len(sample.GetName()) > MaximumMetricNameBytes {
		return SampleNameTooLong
	}
	if !namePattern.MatchString(sample.GetName()) {
		return SampleNameInvalid
	}
	if len(sample.GetLabels()) > MaximumLabelsPerSeries {
		return SampleTooManyLabels
	}
	for name, value := range sample.GetLabels() {
		if rejection := checkLabel(name, value); rejection != "" {
			return rejection
		}
	}
	if math.IsNaN(sample.GetValue()) || math.IsInf(sample.GetValue(), 0) {
		return SampleValueNotFinite
	}
	return ""
}

// checkLabel returns why a label breaks the limits, or "" if it keeps to
// them.
func checkLabel(name, value string) SampleRejectionReason {
	if len(name) > MaximumLabelNameBytes {
		return SampleLabelNameTooLong
	}
	if !namePattern.MatchString(name) {
		return SampleLabelNameInvalid
	}
	if value == "" {
		return SampleLabelValueEmpty
	}
	if len(value) > MaximumLabelValueBytes {
		return SampleLabelValueTooLong
	}
	for _, character := range value {
		if IsForbiddenTextCharacter(character) {
			return SampleLabelValueForbiddenCharacter
		}
	}
	return ""
}
