package collector

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// temperatureMachine returns a machine whose only files are its sensors.
func temperatureMachine(test *testing.T) *testMachine {
	test.Helper()
	return emptyMachine(test, test.TempDir())
}

// addChip adds an hwmon chip: hwmon<number>, belonging to the device at
// address, with files by name.
func (machine *testMachine) addChip(number int, address string, files map[string]string) {
	machine.test.Helper()
	directory := fmt.Sprintf("sys/devices/%s/hwmon/hwmon%d", address, number)
	for file, content := range files {
		machine.write(fmt.Sprintf("%s/%s", directory, file), content+"\n")
	}
	machine.link(fmt.Sprintf("sys/class/hwmon/hwmon%d", number), strings.Replace(directory, "sys/", "../../", 1))
}

// addZone adds a thermal zone with files by name.
func (machine *testMachine) addZone(number int, files map[string]string) {
	machine.test.Helper()
	for file, content := range files {
		machine.write(fmt.Sprintf("sys/class/thermal/thermal_zone%d/%s", number, file), content+"\n")
	}
}

// wantNoSensorLogs fails the test if a sensor was logged. That these machines
// lack every other file is.
func (machine *testMachine) wantNoSensorLogs() {
	machine.test.Helper()
	for _, folder := range []string{"/hwmon", "/thermal"} {
		if strings.Contains(machine.logs.String(), folder) {
			machine.test.Errorf("logged something about a sensor:\n%s", machine.logs)
		}
	}
}

func celsius(sensor string) string { return fmt.Sprintf("core.temperature_celsius{sensor=%q}", sensor) }
func high(sensor string) string {
	return fmt.Sprintf("core.temperature_high_celsius{sensor=%q}", sensor)
}
func critical(sensor string) string {
	return fmt.Sprintf("core.temperature_critical_celsius{sensor=%q}", sensor)
}

// AC-7: sensors that appear or disappear while the agent runs are picked up
// by the next collection.
func TestSensorsAppearAndDisappear(test *testing.T) {
	machine := temperatureMachine(test)
	wantValues(test, machine.collect(), map[string]float64{})

	machine.addChip(0, "a", map[string]string{"name": "coretemp", "temp2_input": "40000", "temp2_label": "Core 5"})
	machine.addZone(0, map[string]string{"type": "soc-thermal", "temp": "50000"})
	wantValues(test, machine.collectAfter(15*time.Second), map[string]float64{celsius("coretemp_core_5"): 40, celsius("soc_thermal"): 50})

	machine.addChip(1, "b", map[string]string{"name": "nvme", "temp1_input": "30000", "temp1_label": "Composite"})
	machine.remove("sys/class/thermal/thermal_zone0")
	machine.remove("sys/class/hwmon/hwmon0")
	wantValues(test, machine.collectAfter(15*time.Second), map[string]float64{celsius("nvme_composite"): 30})
}

// AC-7: labels are stable: duplicates are numbered in the order of their
// devices' addresses and then of the chip's inputs, whatever order the
// drivers were loaded in, and one that fails for a while doesn't renumber the
// others.
func TestDuplicateSensorsAreNumberedByDevice(test *testing.T) {
	machine := temperatureMachine(test)
	machine.addChip(0, "pci0000:00/0000:02:00.0", map[string]string{"name": "nvme", "temp1_input": "32000", "temp1_label": "Composite"})
	machine.addChip(10, "pci0000:00/0000:01:00.0", map[string]string{
		"name": "nvme", "temp1_input": "31000", "temp1_label": "Composite", "temp2_input": "21000", "temp10_input": "22000",
	})
	machine.addChip(2, "pci0000:00/0000:03:00.0", map[string]string{"name": "nvme", "temp1_input": "33000", "temp1_label": "Composite"})
	want := map[string]float64{
		celsius("nvme_composite"): 31, celsius("nvme_composite_2"): 32, celsius("nvme_composite_3"): 33,
		celsius("nvme_temp2"): 21, celsius("nvme_temp10"): 22,
	}
	wantValues(test, machine.collect(), want)

	machine.makeUnreadable("sys/class/hwmon/hwmon10/temp1_input")
	delete(want, celsius("nvme_composite"))
	wantValues(test, machine.collectAfter(15*time.Second), want)
}

// AC-7: no two sensors get the same label, also where one's own name looks
// like another's number.
func TestSensorNamesAreUnique(test *testing.T) {
	names := newSensorNames()
	for _, step := range []struct{ label, want string }{
		{"fan", "fan"}, {"fan_2", "fan_2"}, {"fan", "fan_3"}, {"fan_2", "fan_2_2"}, {"fan", "fan_4"},
	} {
		if got := names.next(step.label); got != step.want {
			test.Errorf("%s became %s, want %s", step.label, got, step.want)
		}
	}
}

// AC-7: labels hold only a-z, 0-9 and _, whatever the chip and sensor are
// called.
func TestSensorLabel(test *testing.T) {
	cases := map[string][]string{
		"coretemp_core_5":        {"coretemp", "Core 5"},
		"coretemp_package_id_0":  {"coretemp", "Package id 0"},
		"r8169_0_500_00_temp1":   {"r8169_0_500:00", "temp1"},
		"a_b":                    {"-- A --", "\tB\x00\u202e"},
		"temp1":                  {"温度", "temp1"},
		"":                       {"\xff", "!"},
		"nct6791_peci_agent_0_c": {"nct6791", "PECI Agent 0 (°C)"},
	}
	for want, parts := range cases {
		if got := sensorLabel(parts...); got != want {
			test.Errorf("%q became %q, want %q", parts, got, want)
		}
	}
}

// AC-7 (settled: implausible values): a reading outside -40 to 125 °C isn't
// sent, nor are its thresholds. A threshold that isn't above 0 and at most
// 120 °C isn't either.
func TestImplausibleTemperaturesAreNotSent(test *testing.T) {
	for reading, isSent := range map[string]bool{
		"-40000": true, "-40001": false, "-128000": false, "-263200": false, "0": true,
		"125000": true, "125001": false, "127000": false, "127500": false, "65261850": false,
	} {
		machine := temperatureMachine(test)
		machine.addChip(0, "a", map[string]string{"name": "chip", "temp1_input": reading, "temp1_max": "80000"})
		if _, found := machine.collect()[celsius("chip")]; found != isSent {
			test.Errorf("a reading of %s: sent is %v, want %v", reading, found, isSent)
		}
		if _, found := machine.collect()[high("chip")]; found != isSent {
			test.Errorf("the threshold beside a reading of %s: sent is %v, want %v", reading, found, isSent)
		}
		machine.wantNoSensorLogs()
	}
	for threshold, isSent := range map[string]bool{
		"-10000": false, "0": false, "1000": true, "120000": true, "120001": false, "127000": false, "255000": false, "65261850": false,
	} {
		machine := temperatureMachine(test)
		machine.addChip(0, "a", map[string]string{"name": "chip", "temp1_input": "30000", "temp1_max": threshold, "temp1_crit": threshold})
		values := machine.collect()
		_, hasHigh := values[high("chip")]
		_, hasCritical := values[critical("chip")]
		if hasHigh != isSent || hasCritical != isSent {
			test.Errorf("a threshold of %s: sent are high %v and critical %v, want %v", threshold, hasHigh, hasCritical, isSent)
		}
	}
}

// AC-7: a zone's thresholds are its trip points of the types hot and critical,
// the lowest of several. A zone that a chip mirrors adds no series, and only
// the thresholds the chip lacks.
func TestThermalZoneThresholds(test *testing.T) {
	trips := map[string]string{
		"temp": "45000", "trip_point_0_type": "passive", "trip_point_0_temp": "70000", "trip_point_1_type": "hot", "trip_point_1_temp": "95000",
		"trip_point_2_type": "critical", "trip_point_2_temp": "110000", "trip_point_3_type": "critical", "trip_point_3_temp": "105000",
		"trip_point_4_type": "critical", "trip_point_4_temp": "-274000", "trip_point_5_type": "active", "trip_point_5_temp": "60000",
	}
	trips["type"] = "cpu-thermal"
	machine := temperatureMachine(test)
	machine.addZone(3, trips)
	wantValues(test, machine.collect(), map[string]float64{celsius("cpu_thermal"): 45, high("cpu_thermal"): 95, critical("cpu_thermal"): 105})

	machine.addChip(0, "virtual/thermal/thermal_zone3", map[string]string{"name": "cpu_thermal", "temp1_input": "45000", "temp1_crit": "100000"})
	wantValues(test, machine.collect(), map[string]float64{
		celsius("cpu_thermal"): 45, high("cpu_thermal"): 95, critical("cpu_thermal"): 100,
	})

	// With fewer inputs than zones, it isn't known which is which.
	machine.addZone(4, trips)
	wantValues(test, machine.collect(), map[string]float64{celsius("cpu_thermal"): 45, critical("cpu_thermal"): 100})
	machine.wantNoSensorLogs()
}

// AC-7 (settled: sensor names): a sensor without a name of its own is called
// after its chip and number, or only its chip if it's the chip's only one.
// What counts are the inputs the chip has, not those that have a reading now.
func TestUnnamedSensors(test *testing.T) {
	for _, step := range []struct {
		about string
		files map[string]string
		want  map[string]float64
	}{
		{"one", map[string]string{"name": "acpitz", "temp1_input": "30000"}, map[string]float64{celsius("acpitz"): 30}},
		{"one, whose label is empty", map[string]string{"name": "acpitz", "temp3_input": "30000", "temp3_label": ""}, map[string]float64{celsius("acpitz"): 30}},
		{"one with a name", map[string]string{"name": "nvme", "temp1_input": "30000", "temp1_label": "Composite"}, map[string]float64{celsius("nvme_composite"): 30}},
		{"one of a chip whose name has no usable characters", map[string]string{"name": "温度", "temp1_input": "30000"}, map[string]float64{celsius("temp1"): 30}},
		{
			"several", map[string]string{"name": "acpitz", "temp1_input": "30000", "temp2_input": "31000"},
			map[string]float64{celsius("acpitz_temp1"): 30, celsius("acpitz_temp2"): 31},
		},
		{
			"several, of which one has a name", map[string]string{"name": "k10temp", "temp1_input": "30000", "temp1_label": "Tctl", "temp3_input": "31000"},
			map[string]float64{celsius("k10temp_tctl"): 30, celsius("k10temp_temp3"): 31},
		},
		{
			"several, of which one has nothing connected", map[string]string{"name": "acpitz", "temp1_input": "-128000", "temp2_input": "31000"},
			map[string]float64{celsius("acpitz_temp2"): 31},
		},
	} {
		test.Run(step.about, func(test *testing.T) {
			machine := temperatureMachine(test)
			machine.addChip(0, "a", step.files)
			wantValues(test, machine.collect(), step.want)
		})
	}
}

// AC-7 (settled: temperatures): x86_pkg_temp reads the same as coretemp's
// package sensor, so it's a series only where that doesn't exist.
func TestProcessorPackageIsOneSeries(test *testing.T) {
	for _, step := range []struct {
		about string
		chip  map[string]string
		want  map[string]float64
	}{
		{
			"a package sensor", map[string]string{"name": "coretemp", "temp1_input": "52000", "temp1_label": "Package id 0"},
			map[string]float64{celsius("coretemp_package_id_0"): 52},
		},
		{
			"a package sensor of an older kernel", map[string]string{"name": "coretemp", "temp1_input": "52000", "temp1_label": "Physical id 0"},
			map[string]float64{celsius("coretemp_physical_id_0"): 52},
		},
		{"a package sensor without a plausible reading", map[string]string{"name": "coretemp", "temp1_input": "-128000", "temp1_label": "Package id 0"}, map[string]float64{}},
		{
			"coretemp with cores only", map[string]string{"name": "coretemp", "temp2_input": "50000", "temp2_label": "Core 0"},
			map[string]float64{celsius("coretemp_core_0"): 50, celsius("x86_pkg_temp"): 53},
		},
		{
			"another chip's package sensor", map[string]string{"name": "other", "temp1_input": "50000", "temp1_label": "Package id 0"},
			map[string]float64{celsius("other_package_id_0"): 50, celsius("x86_pkg_temp"): 53},
		},
	} {
		test.Run(step.about, func(test *testing.T) {
			machine := temperatureMachine(test)
			machine.addZone(0, map[string]string{"type": "x86_pkg_temp", "temp": "53000"})
			wantValues(test, machine.collect(), map[string]float64{celsius("x86_pkg_temp"): 53})
			machine.addChip(0, "a", step.chip)
			wantValues(test, machine.collectAfter(15*time.Second), step.want)
		})
	}
}

// AC-7: the chips of older drivers have their files in the device's folder.
func TestChipOfAnOlderDriver(test *testing.T) {
	machine := temperatureMachine(test)
	machine.write("sys/devices/platform/old.0/name", "old\n")
	machine.write("sys/devices/platform/old.0/temp1_input", "35000\n")
	machine.write("sys/devices/platform/old.0/hwmon/hwmon0/uevent", "")
	machine.link("sys/devices/platform/old.0/hwmon/hwmon0/device", "../../../old.0")
	machine.link("sys/class/hwmon/hwmon0", "../../devices/platform/old.0/hwmon/hwmon0")
	wantValues(test, machine.collect(), map[string]float64{celsius("old"): 35})
	machine.wantNoSensorLogs()
}
