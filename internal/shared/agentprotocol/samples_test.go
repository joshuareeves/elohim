package agentprotocol_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

// Tests for spec m1/metrics-collection; AC numbers refer to it.

// typicalBatch returns a batch of sampleCount samples as a core collector
// with many series would send them.
func typicalBatch(sampleCount int) *agentprotocol.MetricBatch {
	samples := make([]*agentprotocol.MetricSample, 0, sampleCount)
	for sampleIndex := range sampleCount {
		samples = append(samples, &agentprotocol.MetricSample{
			Namespace: "core", Name: "network_transmit_bytes_per_second",
			Labels:                    map[string]string{"interface": fmt.Sprintf("enp%ds0", sampleIndex)},
			TimestampUnixMilliseconds: 1_797_552_000_000, Value: 1234.5678,
		})
	}
	return &agentprotocol.MetricBatch{BatchNumber: 1, Samples: samples}
}

// batchOfBytes returns a batch whose encoding is exactly encodedBytes long.
func batchOfBytes(test *testing.T, encodedBytes int) *agentprotocol.MetricBatch {
	test.Helper()
	batch := typicalBatch(1)
	// First a name that makes the batch a little too long, then shorter by
	// the excess. The lengths of the encoded lengths don't change between the
	// two.
	batch.Samples[0].Name = strings.Repeat("a", encodedBytes)
	excessBytes := proto.Size(batch) - encodedBytes
	batch.Samples[0].Name = strings.Repeat("a", encodedBytes-excessBytes)
	if size := proto.Size(batch); size != encodedBytes {
		test.Fatalf("the batch is %d bytes, want %d", size, encodedBytes)
	}
	return batch
}

// receiveBatch opens StreamMetrics on an agent that serves batch, and
// acknowledges the batch if it arrives. It returns the first error of the
// stream, nil once the agent has ended it after the acknowledgement.
func receiveBatch(
	test *testing.T, batch *agentprotocol.MetricBatch, serverOptions []grpc.ServerOption, dialOptions []grpc.DialOption,
	callOptions ...grpc.CallOption,
) (*agentprotocol.MetricBatch, error) {
	test.Helper()
	hub := agentprotocol.NewAgentClient(connectToStub(test, &stubAgent{batch: batch}, serverOptions, dialOptions))
	streamContext, endStream := context.WithCancel(context.Background())
	defer endStream()
	stream, openError := hub.StreamMetrics(streamContext, callOptions...)
	if openError != nil {
		return nil, openError
	}
	received, receiveError := stream.Recv()
	if receiveError != nil {
		return nil, receiveError
	}
	sendError := stream.Send(&agentprotocol.BatchAcknowledgement{
		BatchNumber: received.GetBatchNumber(), Result: agentprotocol.BatchResult_BATCH_RESULT_ACCEPTED,
	})
	if sendError != nil {
		return received, sendError
	}
	if _, endError := stream.Recv(); !errors.Is(endError, io.EOF) {
		return received, fmt.Errorf("after the acknowledgement: %w", endError)
	}
	return received, nil
}

// AC-1, AC-2: a batch of the most samples allowed, each with a typical name
// and label, gets from the agent to the hub whole and is acknowledged, with
// both sides' size limits on. It is larger than any other message may be.
func TestBatchOfTheMostSamplesArrivesWhole(test *testing.T) {
	batch := typicalBatch(agentprotocol.MaximumSamplesPerBatch)
	for _, sample := range batch.GetSamples() {
		if rejection := agentprotocol.CheckMetricSample(sample); rejection != "" {
			test.Fatalf("a typical sample is refused: %s", rejection)
		}
	}
	if size := proto.Size(batch); size <= agentprotocol.MaximumMessageBytes {
		test.Fatalf("the batch is only %d bytes, which shows nothing about its own limit", size)
	}
	received, streamError := receiveBatch(test, batch, agentprotocol.AgentServerOptions(), agentprotocol.HubDialOptions())
	if streamError != nil {
		test.Fatal(streamError)
	}
	if !proto.Equal(received, batch) {
		test.Error("the batch arrived changed")
	}
}

// AC-2: both sides have the same limit on an encoded batch, 1 MiB. A batch
// of exactly that size passes both; one a byte larger is refused by the agent
// when the hub has no limit, and by the hub when the agent has none, also
// when the call site asks for more.
func TestBatchSizeLimitIsTheSameOnBothSides(test *testing.T) {
	if agentprotocol.MaximumMetricBatchBytes != 1<<20 {
		test.Errorf("the limit is %d bytes, want 1 MiB", agentprotocol.MaximumMetricBatchBytes)
	}
	largestBatch := batchOfBytes(test, agentprotocol.MaximumMetricBatchBytes)
	if _, streamError := receiveBatch(test, largestBatch, agentprotocol.AgentServerOptions(), agentprotocol.HubDialOptions()); streamError != nil {
		test.Errorf("a batch of exactly the limit: %.200v, want it delivered", streamError)
	}

	oversizedBatch := batchOfBytes(test, agentprotocol.MaximumMetricBatchBytes+1)
	raisedReceiveLimit := grpc.MaxCallRecvMsgSize(16 * agentprotocol.MaximumMetricBatchBytes)
	_, sendError := receiveBatch(test, oversizedBatch, agentprotocol.AgentServerOptions(), nil, raisedReceiveLimit)
	wantCode(test, sendError, codes.ResourceExhausted)
	_, receiveError := receiveBatch(test, oversizedBatch, nil, agentprotocol.HubDialOptions(), raisedReceiveLimit)
	wantCode(test, receiveError, codes.ResourceExhausted)
}

// AC-2: the limits are the spec's. Raising one is allowed within this
// protocol version, lowering one isn't, since older agents keep to these.
func TestSampleLimitsAreTheSpecifications(test *testing.T) {
	limits := map[string]struct{ got, want int }{
		"namespace bytes":   {agentprotocol.MaximumNamespaceBytes, 32},
		"metric name bytes": {agentprotocol.MaximumMetricNameBytes, 128},
		"label name bytes":  {agentprotocol.MaximumLabelNameBytes, 64},
		"labels per series": {agentprotocol.MaximumLabelsPerSeries, 8},
		"label value bytes": {agentprotocol.MaximumLabelValueBytes, 256},
		"series per agent":  {agentprotocol.MaximumSeriesPerAgent, 500},
		"samples per batch": {agentprotocol.MaximumSamplesPerBatch, 2000},
	}
	for name, limit := range limits {
		if limit.got != limit.want {
			test.Errorf("%s: the limit is %d, want %d", name, limit.got, limit.want)
		}
	}
}

// labelsOf returns labelCount valid labels.
func labelsOf(labelCount int) map[string]string {
	labels := make(map[string]string, labelCount)
	for labelIndex := range labelCount {
		labels[fmt.Sprintf("label_%d", labelIndex)] = "value"
	}
	return labels
}

// AC-2: a sample at every limit is accepted, whatever its timestamp, and one
// past any limit is refused with that limit's reason.
func TestCheckMetricSample(test *testing.T) {
	valid := func() *agentprotocol.MetricSample {
		return &agentprotocol.MetricSample{Namespace: "core", Name: "cpu_usage_ratio", Value: 0.5}
	}
	withLabel := func(name, value string) func(sample *agentprotocol.MetricSample) {
		return func(sample *agentprotocol.MetricSample) { sample.Labels = map[string]string{name: value} }
	}
	cases := map[string]struct {
		change func(sample *agentprotocol.MetricSample)
		want   agentprotocol.SampleRejectionReason
	}{
		"no labels":                {func(*agentprotocol.MetricSample) {}, ""},
		"longest namespace":        {func(sample *agentprotocol.MetricSample) { sample.Namespace = strings.Repeat("n", 32) }, ""},
		"namespace with digits":    {func(sample *agentprotocol.MetricSample) { sample.Namespace = "ups_2" }, ""},
		"longest name":             {func(sample *agentprotocol.MetricSample) { sample.Name = strings.Repeat("n", 128) }, ""},
		"name from an underscore":  {func(sample *agentprotocol.MetricSample) { sample.Name = "_n0" }, ""},
		"most labels":              {func(sample *agentprotocol.MetricSample) { sample.Labels = labelsOf(8) }, ""},
		"longest label name":       {withLabel(strings.Repeat("n", 64), "value"), ""},
		"label from an underscore": {withLabel("_core", "0"), ""},
		"longest label value":      {withLabel("mount", strings.Repeat("v", 256)), ""},
		"label value as a path":    {withLabel("mount", `/mnt/Büro Öffentlich/"a" {b}, C:\`), ""},
		"negative value":           {func(sample *agentprotocol.MetricSample) { sample.Value = -math.MaxFloat64 }, ""},
		"earliest timestamp":       {func(sample *agentprotocol.MetricSample) { sample.TimestampUnixMilliseconds = math.MinInt64 }, ""},
		"latest timestamp":         {func(sample *agentprotocol.MetricSample) { sample.TimestampUnixMilliseconds = math.MaxInt64 }, ""},

		"no namespace":              {func(sample *agentprotocol.MetricSample) { sample.Namespace = "" }, agentprotocol.SampleNamespaceInvalid},
		"namespace too long":        {func(sample *agentprotocol.MetricSample) { sample.Namespace = strings.Repeat("n", 33) }, agentprotocol.SampleNamespaceTooLong},
		"namespace from underscore": {func(sample *agentprotocol.MetricSample) { sample.Namespace = "_core" }, agentprotocol.SampleNamespaceInvalid},
		"namespace with a capital":  {func(sample *agentprotocol.MetricSample) { sample.Namespace = "Core" }, agentprotocol.SampleNamespaceInvalid},
		"namespace with a dot":      {func(sample *agentprotocol.MetricSample) { sample.Namespace = "core.cpu" }, agentprotocol.SampleNamespaceInvalid},
		"namespace and a line feed": {func(sample *agentprotocol.MetricSample) { sample.Namespace = "core\n" }, agentprotocol.SampleNamespaceInvalid},
		"no name":                   {func(sample *agentprotocol.MetricSample) { sample.Name = "" }, agentprotocol.SampleNameInvalid},
		"name too long":             {func(sample *agentprotocol.MetricSample) { sample.Name = strings.Repeat("n", 129) }, agentprotocol.SampleNameTooLong},
		"name from a digit":         {func(sample *agentprotocol.MetricSample) { sample.Name = "0n" }, agentprotocol.SampleNameInvalid},
		"name with a hyphen":        {func(sample *agentprotocol.MetricSample) { sample.Name = "cpu-usage" }, agentprotocol.SampleNameInvalid},
		"name and a line feed":      {func(sample *agentprotocol.MetricSample) { sample.Name = "cpu\n" }, agentprotocol.SampleNameInvalid},
		"too many labels":           {func(sample *agentprotocol.MetricSample) { sample.Labels = labelsOf(9) }, agentprotocol.SampleTooManyLabels},
		"no label name":             {withLabel("", "value"), agentprotocol.SampleLabelNameInvalid},
		"label name too long":       {withLabel(strings.Repeat("n", 65), "value"), agentprotocol.SampleLabelNameTooLong},
		"label name with a capital": {withLabel("Core", "0"), agentprotocol.SampleLabelNameInvalid},
		"no label value":            {withLabel("core", ""), agentprotocol.SampleLabelValueEmpty},
		"label value too long":      {withLabel("mount", strings.Repeat("v", 257)), agentprotocol.SampleLabelValueTooLong},
		"label value over in bytes": {withLabel("mount", strings.Repeat("é", 129)), agentprotocol.SampleLabelValueTooLong},
		"control character":         {withLabel("mount", "a\x1b[31m"), agentprotocol.SampleLabelValueForbiddenCharacter},
		"right-to-left override":    {withLabel("mount", "a\u202eb"), agentprotocol.SampleLabelValueForbiddenCharacter},
		"invalid UTF-8":             {withLabel("mount", "a\xff"), agentprotocol.SampleLabelValueForbiddenCharacter},
		"not a number":              {func(sample *agentprotocol.MetricSample) { sample.Value = math.NaN() }, agentprotocol.SampleValueNotFinite},
		"infinity":                  {func(sample *agentprotocol.MetricSample) { sample.Value = math.Inf(1) }, agentprotocol.SampleValueNotFinite},
		"negative infinity":         {func(sample *agentprotocol.MetricSample) { sample.Value = math.Inf(-1) }, agentprotocol.SampleValueNotFinite},
	}
	for name, sampleCase := range cases {
		sample := valid()
		sampleCase.change(sample)
		if got := agentprotocol.CheckMetricSample(sample); got != sampleCase.want {
			test.Errorf("%s: got %q, want %q", name, got, sampleCase.want)
		}
		// AC-4 of m1/module-sdk: the SDK's check of a module's sample, which
		// the conformance suite applies, agrees with this one on all but the
		// namespace and the time, which the agent stamps.
		if sample.GetNamespace() == valid().GetNamespace() {
			sdkError := sdk.CheckSample(sdk.Sample{Name: sample.GetName(), Labels: sample.GetLabels(), Value: sample.GetValue()})
			if (sdkError == nil) != (sampleCase.want == "") {
				test.Errorf("%s: sdk.CheckSample = %v, but CheckMetricSample = %q", name, sdkError, sampleCase.want)
			}
		}
	}
	// What a hostile batch can hold without any of its fields set.
	if got := agentprotocol.CheckMetricSample(&agentprotocol.MetricSample{}); got != agentprotocol.SampleNamespaceInvalid {
		test.Errorf("an empty sample: got %q, want %q", got, agentprotocol.SampleNamespaceInvalid)
	}
}

// AC-2: one label at fault among valid ones is enough to refuse the sample,
// whatever order the labels are looked at in.
func TestCheckMetricSampleLooksAtEveryLabel(test *testing.T) {
	labels := labelsOf(agentprotocol.MaximumLabelsPerSeries)
	labels["label_3"] = ""
	sample := &agentprotocol.MetricSample{Namespace: "core", Name: "cpu_usage_ratio", Labels: labels}
	if got := agentprotocol.CheckMetricSample(sample); got != agentprotocol.SampleLabelValueEmpty {
		test.Errorf("got %q, want %q", got, agentprotocol.SampleLabelValueEmpty)
	}
}
