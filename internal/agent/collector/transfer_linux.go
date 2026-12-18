package collector

import (
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

const (
	disksPath      = "sys/block"
	interfacesPath = "sys/class/net"
	// diskSectorBytes is the unit of a disk's statistics, whatever the
	// disk's own sector size (Documentation/block/stat.rst).
	diskSectorBytes = 512
)

// bootPartitionPattern matches the names of an eMMC's boot partitions, which
// the kernel shows as disks of their own.
var bootPartitionPattern = regexp.MustCompile(`^mmcblk[0-9]+boot[0-9]+$`)

// transferredBytes is how much a device has moved since it appeared: read and
// written by a disk, received and transmitted by an interface.
type transferredBytes struct {
	inbound, outbound uint64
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
// elapsedSeconds earlier, has too. A counter that went backwards, because
// the device was reset or replaced, drops only its own rate. A clock that was
// set back, or didn't move, drops them all.
func (series transferSeries) rates(previous, current map[string]transferredBytes, elapsedSeconds float64) []*agentprotocol.MetricSample {
	if elapsedSeconds <= 0 {
		return nil
	}
	samples := make([]*agentprotocol.MetricSample, 0, 2*len(current))
	for _, device := range slices.Sorted(maps.Keys(current)) {
		before, wasPresent := previous[device]
		if !wasPresent {
			continue
		}
		after := current[device]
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

func (reader *coreReader) diskTransferSamples(elapsedSeconds float64) []*agentprotocol.MetricSample {
	previous := reader.previousDisks
	reader.previousDisks = map[string]transferredBytes{}
	for _, entry := range reader.requiredEntries(disksPath) {
		if !reader.isPhysicalDisk(entry.Name()) {
			continue
		}
		if transferred, found := reader.readDiskTransfer(entry.Name()); found {
			reader.previousDisks[entry.Name()] = transferred
		}
	}
	return diskTransferSeries.rates(previous, reader.previousDisks, elapsedSeconds)
}

// isPhysicalDisk reports whether an entry of /sys/block is a whole disk,
// rather than a device made from others (device-mapper, md, loop, a ZFS
// volume), which has no hardware device behind it.
func (reader *coreReader) isPhysicalDisk(disk string) bool {
	if bootPartitionPattern.MatchString(disk) || !reader.exists(path.Join(disksPath, disk, "device")) {
		return false
	}
	// One path to an NVMe disk that can have several, beside the disk itself
	// (Documentation/ABI/stable/sysfs-block): the same bytes again.
	if hidden, _ := reader.optionalText(path.Join(disksPath, disk, "hidden")); hidden == "1" {
		return false
	}
	// The SCSI device types of optical drives: write-once and CD-ROM.
	deviceType, _ := reader.optionalText(path.Join(disksPath, disk, "device/type"))
	return deviceType != "4" && deviceType != "5"
}

func (reader *coreReader) readDiskTransfer(disk string) (transferred transferredBytes, found bool) {
	statisticsPath := path.Join(disksPath, disk, "stat")
	text, found := reader.optionalText(statisticsPath)
	if !found {
		return transferredBytes{}, false
	}
	fields := strings.Fields(text)
	if len(fields) < 7 {
		reader.failures.report(statisticsPath, errMalformed)
		return transferredBytes{}, false
	}
	// The third field is the sectors read, the seventh the sectors written.
	sectorsRead, readParseError := strconv.ParseUint(fields[2], 10, 64)
	sectorsWritten, writtenParseError := strconv.ParseUint(fields[6], 10, 64)
	if readParseError != nil || writtenParseError != nil {
		reader.failures.report(statisticsPath, errMalformed)
		return transferredBytes{}, false
	}
	return transferredBytes{inbound: sectorsRead * diskSectorBytes, outbound: sectorsWritten * diskSectorBytes}, true
}

func (reader *coreReader) interfaceTransferSamples(elapsedSeconds float64) []*agentprotocol.MetricSample {
	previous := reader.previousInterfaces
	reader.previousInterfaces = map[string]transferredBytes{}
	for _, entry := range reader.requiredEntries(interfacesPath) {
		// Each interface is a link to its device. The bonding driver adds a
		// plain file, bonding_masters.
		isInterface := entry.Type()&fs.ModeSymlink != 0
		if !isInterface || !reader.isHostInterface(entry.Name()) {
			continue
		}
		received, hasReceived := reader.optionalCounter(path.Join(interfacesPath, entry.Name(), "statistics/rx_bytes"))
		transmitted, hasTransmitted := reader.optionalCounter(path.Join(interfacesPath, entry.Name(), "statistics/tx_bytes"))
		if hasReceived && hasTransmitted {
			reader.previousInterfaces[entry.Name()] = transferredBytes{inbound: received, outbound: transmitted}
		}
	}
	return interfaceTransferSeries.rates(previous, reader.previousInterfaces, elapsedSeconds)
}

// isHostInterface reports whether an interface carries the machine's own
// traffic: hardware, a bond or a VLAN. All others are left out: loopback,
// bridges, containers' interfaces and tunnels.
func (reader *coreReader) isHostInterface(name string) bool {
	if strings.HasPrefix(name, "veth") {
		return false
	}
	if reader.exists(path.Join(interfacesPath, name, "device")) {
		return true
	}
	properties, _ := reader.optionalText(path.Join(interfacesPath, name, "uevent"))
	for property := range strings.SplitSeq(properties, "\n") {
		if property == "DEVTYPE=bond" || property == "DEVTYPE=vlan" {
			return true
		}
	}
	return false
}
