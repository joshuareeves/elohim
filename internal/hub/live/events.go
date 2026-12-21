package live

// Publisher is where the parts of the hub publish what changes: the hub's
// Channel outside tests. Publish is Channel.Publish.
type Publisher interface {
	Publish(topic Topic, data any) error
}

// MaximumSamplesPerEvent is how many samples one metricSamples event may
// carry. A publisher with more of them at once splits them over several.
const MaximumSamplesPerEvent = 256

// ChangeData is the data of machineState and fleet events: none, so they
// encode as an empty object. They only say that something changed, and the
// page reads what over the REST API.
type ChangeData struct{}

// MetricSamplesData is the data of metricSamples events: 1 to
// MaximumSamplesPerEvent samples of the topic's series.
type MetricSamplesData struct {
	Samples []MetricSample `json:"samples"`
}

// MetricSample is one sample in a MetricSamplesData.
type MetricSample struct {
	// Labels is empty for a series without labels, and never nil: that would
	// encode as null, which the schema doesn't allow.
	Labels map[string]string `json:"labels"`
	// Time is when it was taken, in Unix milliseconds by the machine's clock.
	Time  int64   `json:"time"`
	Value float64 `json:"value"`
}

// ModuleEventData is the data of moduleEvents events: one event a module
// emitted, kept by the hub.
type ModuleEventData struct {
	Module string `json:"module"`
	Event  string `json:"event"`
	// Time is when it happened, in Unix milliseconds: for a machine's
	// module, when the hub received it.
	Time    int64  `json:"time"`
	Summary string `json:"summary"`
}
