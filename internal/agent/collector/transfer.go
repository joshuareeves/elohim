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
	// countedOnAnotherDevice is set for a device whose traffic also shows on
	// another one, such as a bond or a VLAN: it keeps its series, but isn't
	// in the total. Disks and Windows adapters leave it unset: they count.
	countedOnAnotherDevice bool
}

// transferSeries are the series made from transferredBytes: the pair of rates
// of each device, and the pair of totals over the devices.
type transferSeries struct {
	labelName                 string
	inboundName, outboundName string
	// inboundTotalName and outboundTotalName are the series of the sums.
	inboundTotalName, outboundTotalName string
}

var (
	diskTransferSeries = transferSeries{
		labelName: "device", inboundName: metrics.DiskReadBytesPerSecond, outboundName: metrics.DiskWriteBytesPerSecond,
		inboundTotalName: metrics.DiskReadTotalBytesPerSecond, outboundTotalName: metrics.DiskWriteTotalBytesPerSecond,
	}
	interfaceTransferSeries = transferSeries{
		labelName: "interface", inboundName: metrics.NetworkReceiveBytesPerSecond, outboundName: metrics.NetworkTransmitBytesPerSecond,
		inboundTotalName: metrics.NetworkReceiveTotalBytesPerSecond, outboundTotalName: metrics.NetworkTransmitTotalBytesPerSecond,
	}
)

// rates returns the samples of each device of current that previous, read
// elapsedSeconds earlier, has too, under the same name, then the two totals.
// A counter that went backwards, because the device was reset or replaced,
// drops only its own rate. A clock that was set back, or didn't move, drops
// them all.
//
// A total is the sum of the rates of the devices that count, in one
// direction: a device without a rate adds nothing, and without any rate
// there is no total. It is made here, before the limits stage drops a series
// for its label, so that such a device still counts.
func (series transferSeries) rates(previous, current map[string]transferredBytes, elapsedSeconds float64) []*agentprotocol.MetricSample {
	if elapsedSeconds <= 0 {
		return nil
	}
	samples := make([]*agentprotocol.MetricSample, 0, 2*len(current)+2)
	var inboundTotal, outboundTotal float64
	hasInboundTotal, hasOutboundTotal := false, false
	for _, device := range slices.Sorted(maps.Keys(current)) {
		before, wasPresent := previous[device]
		after := current[device]
		if !wasPresent || before.device != after.device {
			continue
		}
		if after.inbound >= before.inbound {
			rate := float64(after.inbound-before.inbound) / elapsedSeconds
			samples = append(samples, labeledCoreSample(series.inboundName, series.labelName, device, rate))
			if !after.countedOnAnotherDevice {
				inboundTotal += rate
				hasInboundTotal = true
			}
		}
		if after.outbound >= before.outbound {
			rate := float64(after.outbound-before.outbound) / elapsedSeconds
			samples = append(samples, labeledCoreSample(series.outboundName, series.labelName, device, rate))
			if !after.countedOnAnotherDevice {
				outboundTotal += rate
				hasOutboundTotal = true
			}
		}
	}
	if hasInboundTotal {
		samples = append(samples, coreSample(series.inboundTotalName, inboundTotal))
	}
	if hasOutboundTotal {
		samples = append(samples, coreSample(series.outboundTotalName, outboundTotal))
	}
	return samples
}
