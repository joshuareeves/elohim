package collector

import (
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"

	"elohim/internal/shared/agentprotocol"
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
		if !isInterface {
			continue
		}
		isHost, hasHardware := reader.isHostInterface(entry.Name())
		if !isHost {
			continue
		}
		received, hasReceived := reader.optionalCounter(path.Join(interfacesPath, entry.Name(), "statistics/rx_bytes"))
		transmitted, hasTransmitted := reader.optionalCounter(path.Join(interfacesPath, entry.Name(), "statistics/tx_bytes"))
		if hasReceived && hasTransmitted {
			// A bond's or VLAN's traffic is also its hardware's.
			reader.previousInterfaces[entry.Name()] = transferredBytes{inbound: received, outbound: transmitted, countedOnAnotherDevice: !hasHardware}
		}
	}
	return interfaceTransferSeries.rates(previous, reader.previousInterfaces, elapsedSeconds)
}

// isHostInterface reports whether an interface carries the machine's own
// traffic: hardware, a bond or a VLAN. All others are left out: loopback,
// bridges, containers' interfaces and tunnels. hasHardware says that it is
// hardware, which has a device entry, and not a bond or a VLAN.
func (reader *coreReader) isHostInterface(name string) (isHost, hasHardware bool) {
	if strings.HasPrefix(name, "veth") {
		return false, false
	}
	if reader.exists(path.Join(interfacesPath, name, "device")) {
		return true, true
	}
	properties, _ := reader.optionalText(path.Join(interfacesPath, name, "uevent"))
	for property := range strings.SplitSeq(properties, "\n") {
		if property == "DEVTYPE=bond" || property == "DEVTYPE=vlan" {
			return true, false
		}
	}
	return false, false
}
