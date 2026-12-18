package collector

import (
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// coreSample returns a sample of a core series without labels.
func coreSample(name string, value float64) *agentprotocol.MetricSample {
	return &agentprotocol.MetricSample{Namespace: metrics.CoreNamespace, Name: name, Value: value}
}

// labeledCoreSample returns a sample of a core series with one label.
func labeledCoreSample(name, labelName, labelValue string, value float64) *agentprotocol.MetricSample {
	sample := coreSample(name, value)
	sample.Labels = map[string]string{labelName: labelValue}
	return sample
}
