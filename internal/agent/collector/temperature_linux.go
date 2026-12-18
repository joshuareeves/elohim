package collector

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

const (
	chipsPath = "sys/class/hwmon"
	zonesPath = "sys/class/thermal"
)

// Readings outside this range, in degrees Celsius, come from inputs with
// nothing connected or from broken firmware.
const (
	minimumReadingCelsius = -40
	maximumReadingCelsius = 125
)

// maximumThresholdCelsius is the highest threshold taken as one, in degrees
// Celsius; the lowest is just above 0. Chips show others, such as 0, 127 or
// 255, for a threshold that isn't set.
const maximumThresholdCelsius = 120

var (
	inputPattern    = regexp.MustCompile(`^temp([0-9]+)_input$`)
	zonePattern     = regexp.MustCompile(`^thermal_zone([0-9]+)$`)
	tripTypePattern = regexp.MustCompile(`^trip_point_[0-9]+_type$`)
	// The label of an Intel processor's package sensor. Older kernels call it
	// physical.
	packageSensorPattern = regexp.MustCompile(`^coretemp_(package|physical)_id_[0-9]+$`)
)

// chip is a device with temperature sensors, as hwmon shows it.
type chip struct {
	// name is the chip's name as the kernel gives it.
	name string
	// directory holds its files, whose names files has.
	directory string
	files     map[string]struct{}
	// inputs are the numbers in its temp<n>_input files, ascending.
	inputs []int
}

// zone is a thermal zone: a temperature the kernel acts on.
type zone struct {
	number    int
	kind      string
	directory string
}

// temperatureSamples returns the reading of every sensor, and its thresholds
// where it has them. It looks for the sensors anew each time, since they
// come and go with their devices.
func (reader *coreReader) temperatureSamples(ctx context.Context) []*agentprotocol.MetricSample {
	chips := reader.readChips()
	zones := reader.readZones()
	zonesByChip := map[string][]zone{}
	for _, zone := range zones {
		// The kernel shows most zones as a chip too, one for all zones of a
		// type, named after it with underscores for hyphens
		// (drivers/thermal/thermal_hwmon.c).
		chipName := strings.ReplaceAll(zone.kind, "-", "_")
		zonesByChip[chipName] = append(zonesByChip[chipName], zone)
	}

	var samples []*agentprotocol.MetricSample
	names := newSensorNames()
	// The zones that repeat a chip's sensors, by their type with underscores
	// for hyphens.
	mirroredKinds := map[string]struct{}{}
	for _, chip := range chips {
		mirroredZones := zonesByChip[chip.name]
		for inputIndex, input := range chip.inputs {
			// A sensor gets its name before it's read, so that one that fails
			// for a while doesn't change the names of those after it.
			label := reader.chipSensorLabel(chip, input)
			sensor := names.next(label)
			mirroredKinds[chip.name] = struct{}{}
			if packageSensorPattern.MatchString(label) {
				// This zone reads the same register, although the kernel
				// doesn't show it as a chip.
				mirroredKinds["x86_pkg_temp"] = struct{}{}
			}
			if ctx.Err() != nil {
				return nil
			}
			reading, isPlausible := reader.readTemperature(path.Join(chip.directory, fmt.Sprintf("temp%d_input", input)))
			if !isPlausible {
				continue
			}
			high := reader.chipThreshold(chip, fmt.Sprintf("temp%d_max", input))
			critical := reader.chipThreshold(chip, fmt.Sprintf("temp%d_crit", input))
			// The zones of a type are its chip's inputs in the same order.
			if len(mirroredZones) == len(chip.inputs) && (high == 0 || critical == 0) {
				zoneHigh, zoneCritical := reader.zoneThresholds(mirroredZones[inputIndex])
				high, critical = cmp.Or(high, zoneHigh), cmp.Or(critical, zoneCritical)
			}
			samples = append(samples, sensorSamples(sensor, reading, high, critical)...)
		}
	}

	for _, zone := range zones {
		if _, isMirrored := mirroredKinds[strings.ReplaceAll(zone.kind, "-", "_")]; isMirrored {
			continue
		}
		sensor := names.next(cmp.Or(sensorLabel(zone.kind), path.Base(zone.directory)))
		if ctx.Err() != nil {
			return nil
		}
		reading, isPlausible := reader.readTemperature(path.Join(zone.directory, "temp"))
		if !isPlausible {
			continue
		}
		high, critical := reader.zoneThresholds(zone)
		samples = append(samples, sensorSamples(sensor, reading, high, critical)...)
	}
	return samples
}

// sensorSamples returns the samples of one sensor. A threshold of 0 is one
// the sensor doesn't have.
func sensorSamples(sensor string, reading, high, critical float64) []*agentprotocol.MetricSample {
	samples := []*agentprotocol.MetricSample{labeledCoreSample(metrics.TemperatureCelsius, "sensor", sensor, reading)}
	if high != 0 {
		samples = append(samples, labeledCoreSample(metrics.TemperatureHighCelsius, "sensor", sensor, high))
	}
	if critical != 0 {
		samples = append(samples, labeledCoreSample(metrics.TemperatureCriticalCelsius, "sensor", sensor, critical))
	}
	return samples
}

// readChips returns the machine's hwmon chips in the order of their devices'
// addresses. The numbers of the hwmon folders follow the order the drivers
// were loaded in, which can change with every boot.
func (reader *coreReader) readChips() []chip {
	entries := reader.optionalEntries(chipsPath)
	chips := make([]chip, 0, len(entries))
	addresses := make(map[string]string, len(entries))
	for _, entry := range entries {
		classPath := path.Join(chipsPath, entry.Name())
		// Each entry links to its folder under the device it belongs to.
		address, linkError := fs.ReadLink(reader.hostFiles, classPath)
		if linkError != nil {
			reader.failures.report(classPath, linkError)
			continue
		}
		chip, found := reader.readChip(classPath)
		if !found {
			// Older drivers keep a chip's files in the device's own folder
			// (Documentation/hwmon/sysfs-interface.rst).
			chip, found = reader.readChip(path.Join(classPath, "device"))
		}
		if !found {
			continue
		}
		chips = append(chips, chip)
		addresses[chip.directory] = address
	}
	slices.SortFunc(chips, func(first, second chip) int {
		return cmp.Compare(addresses[first.directory], addresses[second.directory])
	})
	return chips
}

// readChip reads the chip whose files are in directory. It isn't found if the
// folder isn't there or holds no name.
func (reader *coreReader) readChip(directory string) (read chip, found bool) {
	name, found := reader.optionalText(path.Join(directory, "name"))
	if !found {
		return chip{}, false
	}
	entries := reader.optionalEntries(directory)
	read = chip{name: name, directory: directory, files: make(map[string]struct{}, len(entries))}
	for _, entry := range entries {
		read.files[entry.Name()] = struct{}{}
		match := inputPattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		input, parseError := strconv.Atoi(match[1])
		if parseError != nil {
			reader.failures.report(path.Join(directory, entry.Name()), errNotNumber)
			continue
		}
		read.inputs = append(read.inputs, input)
	}
	slices.Sort(read.inputs)
	return read, true
}

// chipSensorLabel returns the label of a chip's sensor: the names of both. One
// without a name has its number instead, or only the chip's name if the chip
// has no other, plausible or not.
func (reader *coreReader) chipSensorLabel(chip chip, input int) string {
	labelFile := fmt.Sprintf("temp%d_label", input)
	if _, hasLabel := chip.files[labelFile]; hasLabel {
		name, _ := reader.optionalText(path.Join(chip.directory, labelFile))
		if sensorLabel(name) != "" {
			return sensorLabel(chip.name, name)
		}
	}
	numbered := sensorLabel(chip.name, fmt.Sprintf("temp%d", input))
	if len(chip.inputs) == 1 {
		return cmp.Or(sensorLabel(chip.name), numbered)
	}
	return numbered
}

// chipThreshold returns the threshold in one of a chip's files, or 0 if it
// doesn't have that file.
func (reader *coreReader) chipThreshold(chip chip, file string) float64 {
	if _, exists := chip.files[file]; !exists {
		return 0
	}
	return reader.readThreshold(path.Join(chip.directory, file))
}

// readZones returns the machine's thermal zones in the order of their
// numbers. They have no device to order them by.
func (reader *coreReader) readZones() []zone {
	var zones []zone
	for _, entry := range reader.optionalEntries(zonesPath) {
		match := zonePattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		directory := path.Join(zonesPath, entry.Name())
		number, parseError := strconv.Atoi(match[1])
		if parseError != nil {
			reader.failures.report(directory, errNotNumber)
			continue
		}
		if kind, found := reader.optionalText(path.Join(directory, "type")); found {
			zones = append(zones, zone{number: number, kind: kind, directory: directory})
		}
	}
	slices.SortFunc(zones, func(first, second zone) int {
		return cmp.Compare(first.number, second.number)
	})
	return zones
}

// zoneThresholds returns a zone's lowest trip points of the types hot and
// critical, 0 for one it doesn't have. The others, passive and active, are
// where cooling starts.
func (reader *coreReader) zoneThresholds(zone zone) (high, critical float64) {
	lowest := map[string]float64{}
	for _, entry := range reader.optionalEntries(zone.directory) {
		if !tripTypePattern.MatchString(entry.Name()) {
			continue
		}
		tripType, _ := reader.optionalText(path.Join(zone.directory, entry.Name()))
		if tripType != "hot" && tripType != "critical" {
			continue
		}
		temperatureFile := fmt.Sprintf("%stemp", strings.TrimSuffix(entry.Name(), "type"))
		temperature := reader.readThreshold(path.Join(zone.directory, temperatureFile))
		if temperature != 0 && (lowest[tripType] == 0 || temperature < lowest[tripType]) {
			lowest[tripType] = temperature
		}
	}
	return lowest["hot"], lowest["critical"]
}

// readTemperature returns a sensor's reading in degrees Celsius, if it has a
// plausible one.
func (reader *coreReader) readTemperature(path string) (celsius float64, isPlausible bool) {
	celsius, found := reader.readCelsius(path)
	if !found || celsius < minimumReadingCelsius || celsius > maximumReadingCelsius {
		return 0, false
	}
	return celsius, true
}

// readThreshold returns a threshold in degrees Celsius, or 0 if it can't be
// read or isn't plausible.
func (reader *coreReader) readThreshold(path string) float64 {
	celsius, found := reader.readCelsius(path)
	if !found || celsius <= 0 || celsius > maximumThresholdCelsius {
		return 0
	}
	return celsius
}

// readCelsius reads a temperature, which the kernel gives in thousandths of a
// degree.
func (reader *coreReader) readCelsius(path string) (celsius float64, found bool) {
	text, found := reader.optionalText(path)
	if !found {
		return 0, false
	}
	thousandths, parseError := strconv.ParseInt(text, 10, 64)
	if parseError != nil {
		reader.failures.report(path, errNotNumber)
		return 0, false
	}
	return float64(thousandths) / 1000, true
}

// sensorLabel returns the parts of a sensor's name as one label of a-z, 0-9
// and _: "coretemp" and "Core 5" become coretemp_core_5.
func sensorLabel(parts ...string) string {
	var label strings.Builder
	isSeparated := false
	for _, character := range strings.ToLower(strings.Join(parts, "_")) {
		isKept := (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9')
		if !isKept {
			isSeparated = true
			continue
		}
		if isSeparated && label.Len() > 0 {
			label.WriteByte('_')
		}
		isSeparated = false
		label.WriteRune(character)
	}
	return label.String()
}

// sensorNames gives the sensors of one collection different labels.
type sensorNames struct {
	// taken are the labels given out.
	taken map[string]struct{}
	// counts is how many sensors asked for each label.
	counts map[string]int
}

func newSensorNames() *sensorNames {
	return &sensorNames{taken: map[string]struct{}{}, counts: map[string]int{}}
}

// next returns label for the first sensor that has it, and label with a
// number, from 2 on, for those after it.
func (names *sensorNames) next(label string) string {
	for {
		names.counts[label]++
		candidate := label
		if names.counts[label] > 1 {
			candidate = fmt.Sprintf("%s_%d", label, names.counts[label])
		}
		// A sensor can have a name that looks numbered.
		if _, isTaken := names.taken[candidate]; !isTaken {
			names.taken[candidate] = struct{}{}
			return candidate
		}
	}
}
