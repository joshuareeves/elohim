package collector

import (
	"maps"
	"slices"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// transferredBytes is how much a device has moved since it appeared: read and
// written by a disk, received and transmitted by an interface.
type transferredBytes struct {
	inbound, outbound uint64
	// device says which device was counted, where the system can give its
	// name to another one between two collections. Empty if that isn't known.
	device string
}

// transferSeries are the two series made from transferredBytes.
type transferSeries struct {
	labelName                 string
	inboundName, outboundName string
}

var (
	diskTransferSeries = transferSeries{
		labelName: "device", inboundName: metrics.DiskReadBytesPerSecond, outboundName: metrics.DiskWriteBytesPerSecond,
	}
	interfaceTransferSeries = transferSeries{
		labelName: "interface", inboundName: metrics.NetworkReceiveBytesPerSecond, outboundName: metrics.NetworkTransmitBytesPerSecond,
	}
)

// rates returns the samples of each device of current that previous, read
// elapsedSeconds earlier, has too, under the same name. A counter that went backwards, because
// the device was reset or replaced, drops only its own rate. A clock that was
// set back, or didn't move, drops them all.
func (series transferSeries) rates(previous, current map[string]transferredBytes, elapsedSeconds float64) []*agentprotocol.MetricSample {
	if elapsedSeconds <= 0 {
		return nil
	}
	samples := make([]*agentprotocol.MetricSample, 0, 2*len(current))
	for _, device := range slices.Sorted(maps.Keys(current)) {
		before, wasPresent := previous[device]
		after := current[device]
		if !wasPresent || before.device != after.device {
			continue
		}
		if after.inbound >= before.inbound {
			rate := float64(after.inbound-before.inbound) / elapsedSeconds
			samples = append(samples, labeledCoreSample(series.inboundName, series.labelName, device, rate))
		}
		if after.outbound >= before.outbound {
			rate := float64(after.outbound-before.outbound) / elapsedSeconds
			samples = append(samples, labeledCoreSample(series.outboundName, series.labelName, device, rate))
		}
	}
	return samples
}
