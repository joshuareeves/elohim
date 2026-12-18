package collector

import (
	"context"
	"log/slog"
	"time"

	"elohim/internal/shared/agentprotocol"
)

// coreReader reads nothing yet: Windows' collector is a task of its own
// (spec m1/metrics-collection, AC 8).
type coreReader struct{}

func newCoreReader(string, *slog.Logger) *coreReader {
	return &coreReader{}
}

func (*coreReader) read(context.Context, time.Time) []*agentprotocol.MetricSample {
	return nil
}
