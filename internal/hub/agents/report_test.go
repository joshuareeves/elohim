package agents

import (
	"context"
	"database/sql"
	"runtime"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/agent"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/version"
)

// validReport returns a report the hub accepts, with every field filled.
func validReport() *agentprotocol.ConnectionReport {
	return &agentprotocol.ConnectionReport{
		AgentVersion: "v0.3.0", Os: "linux", OsVersion: "13", OsId: "debian", Architecture: "arm64", Hostname: "nas",
		HardwareModel: "Raspberry Pi 5 Model B Rev 1.0", CpuModel: "Cortex-A76", CpuCoreCount: 4,
	}
}

// AC-15: the hub rejects a report with an over-long field, invalid UTF-8 or
// a control character, and (settled) one with a format character, a line or
// paragraph separator or the replacement character, with whitespace at
// either end, without a required field, with an OS or architecture that isn't a short lower-case token,
// with a core count out of range, or with no report at all. The rejection
// names the field and a fixed reason.
func TestCheckReportRejects(test *testing.T) {
	cases := map[string]struct {
		change func(report *agentprotocol.ConnectionReport)
		want   reportRejection
	}{
		"no version":      {func(report *agentprotocol.ConnectionReport) { report.AgentVersion = "" }, reportRejection{reportFieldRequired, "agent_version"}},
		"no OS":           {func(report *agentprotocol.ConnectionReport) { report.Os = "" }, reportRejection{reportFieldRequired, "os"}},
		"no architecture": {func(report *agentprotocol.ConnectionReport) { report.Architecture = "" }, reportRejection{reportFieldRequired, "architecture"}},
		"no hostname":     {func(report *agentprotocol.ConnectionReport) { report.Hostname = "" }, reportRejection{reportFieldRequired, "hostname"}},
		"a version over 256 bytes": {
			func(report *agentprotocol.ConnectionReport) { report.AgentVersion = strings.Repeat("v", 257) },
			reportRejection{reportFieldTooLong, "agent_version"},
		},
		"an OS version over 256 bytes": {
			func(report *agentprotocol.ConnectionReport) { report.OsVersion = strings.Repeat("1", 257) },
			reportRejection{reportFieldTooLong, "os_version"},
		},
		"an OS ID over 256 bytes": {
			func(report *agentprotocol.ConnectionReport) { report.OsId = strings.Repeat("d", 257) },
			reportRejection{reportFieldTooLong, "os_id"},
		},
		"a hostname over 253 bytes": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = strings.Repeat("h", 254) },
			reportRejection{reportFieldTooLong, "hostname"},
		},
		"a hardware model over 256 bytes in fewer characters": {
			func(report *agentprotocol.ConnectionReport) { report.HardwareModel = strings.Repeat("é", 129) },
			reportRejection{reportFieldTooLong, "hardware_model"},
		},
		"a CPU model over 256 bytes": {
			func(report *agentprotocol.ConnectionReport) { report.CpuModel = strings.Repeat("c", 257) },
			reportRejection{reportFieldTooLong, "cpu_model"},
		},
		"an OS over 32 bytes": {
			func(report *agentprotocol.ConnectionReport) { report.Os = strings.Repeat("o", 33) },
			reportRejection{reportFieldTooLong, "os"},
		},
		"an architecture over 32 bytes": {
			func(report *agentprotocol.ConnectionReport) { report.Architecture = strings.Repeat("a", 33) },
			reportRejection{reportFieldTooLong, "architecture"},
		},
		"invalid UTF-8 in the hostname": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = "nas\xff" },
			reportRejection{reportFieldInvalidEncoding, "hostname"},
		},
		"a truncated character in the CPU model": {
			func(report *agentprotocol.ConnectionReport) { report.CpuModel = "Core\xc3" },
			reportRejection{reportFieldInvalidEncoding, "cpu_model"},
		},
		"invalid UTF-8 in the OS": {
			func(report *agentprotocol.ConnectionReport) { report.Os = "linux\xff" },
			reportRejection{reportFieldInvalidEncoding, "os"},
		},
		"a NUL in the version": {
			func(report *agentprotocol.ConnectionReport) { report.AgentVersion = "v0.3.0\x00" },
			reportRejection{reportFieldForbiddenCharacter, "agent_version"},
		},
		"a line feed in the hostname": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = "nas\nINFO forged" },
			reportRejection{reportFieldForbiddenCharacter, "hostname"},
		},
		"an escape sequence in the hardware model": {
			func(report *agentprotocol.ConnectionReport) { report.HardwareModel = "\x1b[2JPi" },
			reportRejection{reportFieldForbiddenCharacter, "hardware_model"},
		},
		"a C1 control in the OS version": {
			func(report *agentprotocol.ConnectionReport) { report.OsVersion = "13\u0085" },
			reportRejection{reportFieldForbiddenCharacter, "os_version"},
		},
		"a right-to-left override in the CPU model": {
			func(report *agentprotocol.ConnectionReport) { report.CpuModel = "Core\u202e" },
			reportRejection{reportFieldForbiddenCharacter, "cpu_model"},
		},
		"a line separator in the OS ID": {
			func(report *agentprotocol.ConnectionReport) { report.OsId = "deb\u2028ian" },
			reportRejection{reportFieldForbiddenCharacter, "os_id"},
		},
		"a paragraph separator in the hostname": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = "nas\u2029" },
			reportRejection{reportFieldForbiddenCharacter, "hostname"},
		},
		"the replacement character in the hostname": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = "nas\ufffd" },
			reportRejection{reportFieldForbiddenCharacter, "hostname"},
		},
		"a tab in the architecture": {
			func(report *agentprotocol.ConnectionReport) { report.Architecture = "arm64\t" },
			reportRejection{reportFieldForbiddenCharacter, "architecture"},
		},
		// Settled in review: no whitespace at either end, so none alone.
		"a version with a leading space": {
			func(report *agentprotocol.ConnectionReport) { report.AgentVersion = " v0.3.0" },
			reportRejection{reportFieldSurroundingWhitespace, "agent_version"},
		},
		"a hostname with a trailing space": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = "nas " },
			reportRejection{reportFieldSurroundingWhitespace, "hostname"},
		},
		"a whitespace-only hostname": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = "   " },
			reportRejection{reportFieldSurroundingWhitespace, "hostname"},
		},
		"a whitespace-only version": {
			func(report *agentprotocol.ConnectionReport) { report.AgentVersion = " " },
			reportRejection{reportFieldSurroundingWhitespace, "agent_version"},
		},
		"a no-break space alone as the hostname": {
			func(report *agentprotocol.ConnectionReport) { report.Hostname = "\u00a0" },
			reportRejection{reportFieldSurroundingWhitespace, "hostname"},
		},
		"an ideographic space alone as the version": {
			func(report *agentprotocol.ConnectionReport) { report.AgentVersion = "\u3000" },
			reportRejection{reportFieldSurroundingWhitespace, "agent_version"},
		},
		"a hardware model ending in a no-break space": {
			func(report *agentprotocol.ConnectionReport) { report.HardwareModel = "Pi\u00a0" },
			reportRejection{reportFieldSurroundingWhitespace, "hardware_model"},
		},
		"a CPU model starting with an ideographic space": {
			func(report *agentprotocol.ConnectionReport) { report.CpuModel = "\u3000Core" },
			reportRejection{reportFieldSurroundingWhitespace, "cpu_model"},
		},
		"a whitespace-only optional field": {
			func(report *agentprotocol.ConnectionReport) { report.OsVersion = " " },
			reportRejection{reportFieldSurroundingWhitespace, "os_version"},
		},
		"an OS ID with a trailing en space": {
			func(report *agentprotocol.ConnectionReport) { report.OsId = "debian\u2002" },
			reportRejection{reportFieldSurroundingWhitespace, "os_id"},
		},
		"an upper-case OS":                {func(report *agentprotocol.ConnectionReport) { report.Os = "Linux" }, reportRejection{reportFieldNotAToken, "os"}},
		"an OS with a space":              {func(report *agentprotocol.ConnectionReport) { report.Os = "linux " }, reportRejection{reportFieldNotAToken, "os"}},
		"an OS with a non-ASCII letter":   {func(report *agentprotocol.ConnectionReport) { report.Os = "linüx" }, reportRejection{reportFieldNotAToken, "os"}},
		"an architecture with a hyphen":   {func(report *agentprotocol.ConnectionReport) { report.Architecture = "x86-64" }, reportRejection{reportFieldNotAToken, "architecture"}},
		"an architecture with a slash":    {func(report *agentprotocol.ConnectionReport) { report.Architecture = "arm/v7" }, reportRejection{reportFieldNotAToken, "architecture"}},
		"an architecture with underscore": {func(report *agentprotocol.ConnectionReport) { report.Architecture = "x86_64" }, reportRejection{reportFieldNotAToken, "architecture"}},
		"a core count over 4096": {
			func(report *agentprotocol.ConnectionReport) { report.CpuCoreCount = 4097 },
			reportRejection{reportCoreCountOutOfRange, "cpu_core_count"},
		},
		"the largest core count a message can hold": {
			func(report *agentprotocol.ConnectionReport) { report.CpuCoreCount = 1<<32 - 1 },
			reportRejection{reportCoreCountOutOfRange, "cpu_core_count"},
		},
	}
	for name, reportCase := range cases {
		report := validReport()
		reportCase.change(report)
		acceptedReport, rejection := checkReport(report)
		if rejection == nil || *rejection != reportCase.want {
			test.Errorf("%s: rejection %+v, want %+v", name, rejection, reportCase.want)
		}
		if acceptedReport != (machines.AgentReport{}) {
			test.Errorf("%s: a rejected report still returned %+v", name, acceptedReport)
		}
	}
	if _, rejection := checkReport(nil); rejection == nil || *rejection != (reportRejection{reportMissing, "connection_report"}) {
		test.Errorf("no report: rejection %+v, want missing", rejection)
	}
}

// AC-15: a report within the rules is accepted as it is: at every limit,
// with the optional fields empty and the core count unknown, and with text
// beyond ASCII.
func TestCheckReportAccepts(test *testing.T) {
	fullReport, rejection := checkReport(validReport())
	wantFull := machines.AgentReport{
		Version: "v0.3.0", OS: "linux", OSVersion: "13", OSID: "debian", Architecture: "arm64", Hostname: "nas",
		HardwareModel: "Raspberry Pi 5 Model B Rev 1.0", CPUModel: "Cortex-A76", CPUCoreCount: 4,
	}
	if rejection != nil || fullReport != wantFull {
		test.Errorf("a full report: %+v, rejection %+v, want %+v", fullReport, rejection, wantFull)
	}

	sparseReport, rejection := checkReport(&agentprotocol.ConnectionReport{AgentVersion: "dev", Os: "windows", Architecture: "amd64", Hostname: "vm"})
	if rejection != nil || sparseReport != (machines.AgentReport{Version: "dev", OS: "windows", Architecture: "amd64", Hostname: "vm"}) {
		test.Errorf("a sparse report: %+v, rejection %+v", sparseReport, rejection)
	}

	reportAtTheLimits := &agentprotocol.ConnectionReport{
		AgentVersion: strings.Repeat("v", 256), Os: strings.Repeat("o", 32), OsVersion: strings.Repeat("é", 128), OsId: strings.Repeat("d", 256),
		Architecture: "mips64p32le", Hostname: strings.Repeat("h", 253), HardwareModel: "Dell Inc. OptiPlex 7090 (日本) 🙂",
		CpuModel: "11th Gen Intel(R) Core(TM) i5-11500 @\u00a02.70GHz", CpuCoreCount: 4096,
	}
	if _, rejection := checkReport(reportAtTheLimits); rejection != nil {
		test.Errorf("a report at every limit is rejected: %+v", rejection)
	}
	oneCoreReport := validReport()
	oneCoreReport.CpuCoreCount = 1
	if acceptedReport, rejection := checkReport(oneCoreReport); rejection != nil || acceptedReport.CPUCoreCount != 1 {
		test.Errorf("one core: %+v, rejection %+v", acceptedReport, rejection)
	}
}

// optionalReportColumns reads the machine's optional report columns, which
// are NULL for what the agent didn't report.
func (hub *testHub) optionalReportColumns(test *testing.T, machineID string) (osVersion, osID, hardwareModel, cpuModel sql.NullString, coreCount sql.NullInt64) {
	test.Helper()
	scanError := hub.mainDatabase.QueryRowContext(context.Background(), `
		SELECT agent_os_version, agent_os_id, agent_hardware_model, agent_cpu_model, agent_cpu_core_count
		FROM machines WHERE id = ?`, machineID).Scan(&osVersion, &osID, &hardwareModel, &cpuModel, &coreCount)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return osVersion, osID, hardwareModel, cpuModel, coreCount
}

// wantOnlySetupAuditEntries fails the test if the audit log holds anything
// but the hub's keys being created and machines being registered and
// enrolled: a report, a machine coming up or going down writes no entry.
func (hub *testHub) wantOnlySetupAuditEntries(test *testing.T) {
	test.Helper()
	setupActions := map[string]struct{}{
		"master_key.generated": {}, "agent_ca.created": {}, "hub_identity.created": {},
		"machine.registered": {}, "agent_certificate.issued": {},
	}
	records, readError := hub.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	for _, record := range records {
		if _, isSetup := setupActions[record.Action]; !isSetup {
			test.Errorf("audit entry %s written, want none for a report or for a machine coming up or going down", record.Action)
		}
	}
}

// AC-15: after connecting, the real agent reports its version, OS,
// architecture and its machine's details, and the hub stores them on the
// record of the machine it dialed, where the list shows them. What the
// agent sanitised passes the hub's rules; empty optional fields and an
// unknown core count are stored as NULL. Nothing is audited.
func TestHubStoresTheReportOfAConnectedAgent(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	want := machines.AgentReport{
		Version: version.String(), OS: runtime.GOOS, OSVersion: "13", OSID: "debian", Architecture: runtime.GOARCH,
		Hostname: "test-machine", HardwareModel: "Raspberry Pi 5 Model B Rev 1.0", CPUModel: "Cortex-A76", CPUCoreCount: 4,
	}
	if listedMachine := hub.listed(test, enrolled.machineID); listedMachine.Agent == nil || *listedMachine.Agent != want {
		test.Errorf("the listed report is %+v, want %+v", listedMachine.Agent, want)
	}

	// A machine that says little about itself, and some of it unprintable.
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	serveAgentReporting(test, stateDirectory, listener, agent.MachineDetails{
		Hostname: " vm\x00\u202e-7\n", OSVersion: "\x1b \t", HardwareModel: strings.Repeat("\u200b", 400), CPUCoreCount: 100000,
	})
	hub.eventually(test, "the second machine is up", func() bool { return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionUp })
	wantSparse := machines.AgentReport{Version: version.String(), OS: runtime.GOOS, Architecture: runtime.GOARCH, Hostname: "vm-7"}
	if listedMachine := hub.listed(test, issued.MachineID); listedMachine.Agent == nil || *listedMachine.Agent != wantSparse {
		test.Errorf("the sparse machine's listed report is %+v, want %+v", listedMachine.Agent, wantSparse)
	}
	osVersion, osID, hardwareModel, cpuModel, coreCount := hub.optionalReportColumns(test, issued.MachineID)
	if osVersion.Valid || osID.Valid || hardwareModel.Valid || cpuModel.Valid || coreCount.Valid {
		test.Errorf("empty optional fields aren't stored as NULL: %+v %+v %+v %+v %+v", osVersion, osID, hardwareModel, cpuModel, coreCount)
	}
	// The first machine's report is its own still.
	if listedMachine := hub.listed(test, enrolled.machineID); listedMachine.Agent == nil || *listedMachine.Agent != want {
		test.Errorf("the first machine's report became %+v", listedMachine.Agent)
	}
	if hub.loggedFor(issued.MachineID, "the agent's connection report was rejected") {
		test.Error("the hub rejected a report the real agent sanitised")
	}
	hub.wantOnlySetupAuditEntries(test)
}

// reportSecret is text in a fake agent's answer that must never reach the
// hub's log.
const reportSecret = "SENTINEL-FROM-THE-AGENT"

// AC-15 (settled: a rejected or failed report): a report the hub refuses,
// or a report call that fails, is dropped whole. What was stored before
// stays, the connection is kept, and heartbeats make the machine up. The
// log has one warning per connection, with a fixed reason and the field's
// name or the gRPC code, and nothing the agent sent.
func TestRejectedOrFailedReportIsDroppedAndTheMachineIsStillUp(test *testing.T) {
	cases := map[string]struct {
		report      func() (*agentprotocol.GetConnectionReportResponse, error)
		wantMessage string
		wantInLine  []string
	}{
		"one field with a control character, the others valid": {
			report: func() (*agentprotocol.GetConnectionReportResponse, error) {
				report := validReport()
				report.Hostname = "other-host"
				report.HardwareModel = reportSecret + "\x1b[2J"
				return &agentprotocol.GetConnectionReportResponse{ConnectionReport: report}, nil
			},
			wantMessage: "the agent's connection report was rejected",
			wantInLine:  []string{`"reason":"forbiddenCharacter"`, `"field":"hardware_model"`},
		},
		"an over-long field": {
			report: func() (*agentprotocol.GetConnectionReportResponse, error) {
				report := validReport()
				report.CpuModel = strings.Repeat(reportSecret, 20)
				return &agentprotocol.GetConnectionReportResponse{ConnectionReport: report}, nil
			},
			wantMessage: "the agent's connection report was rejected",
			wantInLine:  []string{`"reason":"tooLong"`, `"field":"cpu_model"`},
		},
		"invalid UTF-8": {
			report: func() (*agentprotocol.GetConnectionReportResponse, error) {
				report := validReport()
				report.OsId = reportSecret + "\xff"
				return &agentprotocol.GetConnectionReportResponse{ConnectionReport: report}, nil
			},
			// Protobuf refuses to encode or decode a string field that isn't
			// UTF-8, so the call fails before the hub's own check, which
			// TestCheckReportRejects covers.
			wantMessage: "asking the agent for its connection report failed",
			wantInLine:  []string{`"code":"Internal"`},
		},
		"no report in the response": {
			report: func() (*agentprotocol.GetConnectionReportResponse, error) {
				return &agentprotocol.GetConnectionReportResponse{}, nil
			},
			wantMessage: "the agent's connection report was rejected",
			wantInLine:  []string{`"reason":"missing"`, `"field":"connection_report"`},
		},
		"a failed call": {
			report: func() (*agentprotocol.GetConnectionReportResponse, error) {
				return nil, status.Error(codes.FailedPrecondition, reportSecret)
			},
			wantMessage: "asking the agent for its connection report failed",
			wantInLine:  []string{`"code":"FailedPrecondition"`},
		},
	}
	for name, reportCase := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			enrolled := hub.enrollRealAgent(test)
			storedReport := hub.listed(test, enrolled.machineID).Agent
			if storedReport == nil {
				test.Fatal("the real agent's report wasn't stored")
			}

			answers := &heartbeatAnswers{}
			fake := hub.takeOver(test, enrolled)
			fake.report = reportCase.report
			fake.heartbeat = answers.answer
			listener, _ := listenOn(test, enrolled.port)
			serveFakeAgent(test, fake, listener)
			hub.eventually(test, "the machine is up on the connection whose report was dropped", func() bool {
				return answers.count.Load() >= 1 && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
			})
			hub.heartbeats.tick(test)
			hub.eventually(test, "a second heartbeat is answered", func() bool { return answers.count.Load() >= 2 })

			if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
				test.Errorf("state = %s, want up", state)
			}
			if reportAfter := hub.listed(test, enrolled.machineID).Agent; reportAfter == nil || *reportAfter != *storedReport {
				test.Errorf("the stored report became %+v, want it unchanged: %+v", reportAfter, storedReport)
			}
			if reportCallCount := fake.callCount(agentprotocol.Agent_GetConnectionReport_FullMethodName); reportCallCount != 1 {
				test.Errorf("the hub asked for the report %d times on one connection, want once", reportCallCount)
			}
			if warningCount := hub.loggedTimes(enrolled.machineID, reportCase.wantMessage); warningCount != 1 {
				test.Errorf("%d warnings %q, want one", warningCount, reportCase.wantMessage)
			}
			for _, fragment := range reportCase.wantInLine {
				if !hub.loggedWith(enrolled.machineID, reportCase.wantMessage, fragment) {
					test.Errorf("the warning lacks %s; the log:\n%s", fragment, hub.logTail())
				}
			}
			if strings.Contains(hub.logs.String(), reportSecret) {
				test.Errorf("the hub's log holds text from the agent:\n%s", hub.logTail())
			}
			if strings.Contains(hub.wholeAuditLog(test), reportSecret) {
				test.Error("the audit log holds text from the agent")
			}
		})
	}
}

// AC-15 (settled: storing): each connection's valid report replaces the
// stored one whole, so a field the agent no longer reports is NULL again,
// and it is stored on the machine that was dialed whatever the report says.
func TestNextConnectionsReportReplacesTheStoredOne(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	otherMachine := hub.enrollRealAgent(test)
	otherReportBefore := hub.listed(test, otherMachine.machineID).Agent

	answers := &heartbeatAnswers{}
	fake := hub.takeOver(test, enrolled)
	fake.report = func() (*agentprotocol.GetConnectionReportResponse, error) {
		// It names the other machine's host; that selects nothing.
		return &agentprotocol.GetConnectionReportResponse{ConnectionReport: &agentprotocol.ConnectionReport{
			AgentVersion: "v9.9.9", Os: "windows", Architecture: "amd64", Hostname: otherMachine.machineID,
		}}, nil
	}
	fake.heartbeat = answers.answer
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, fake, listener)
	hub.eventually(test, "the machine is up on the new connection", func() bool {
		return answers.count.Load() >= 1 && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})

	want := machines.AgentReport{Version: "v9.9.9", OS: "windows", Architecture: "amd64", Hostname: otherMachine.machineID}
	if listedMachine := hub.listed(test, enrolled.machineID); listedMachine.Agent == nil || *listedMachine.Agent != want {
		test.Errorf("the listed report is %+v, want %+v", listedMachine.Agent, want)
	}
	osVersion, osID, hardwareModel, cpuModel, coreCount := hub.optionalReportColumns(test, enrolled.machineID)
	if osVersion.Valid || osID.Valid || hardwareModel.Valid || cpuModel.Valid || coreCount.Valid {
		test.Errorf("fields the new report left empty kept old values: %+v %+v %+v %+v %+v", osVersion, osID, hardwareModel, cpuModel, coreCount)
	}
	if otherReportAfter := hub.listed(test, otherMachine.machineID).Agent; otherReportAfter == nil || *otherReportAfter != *otherReportBefore {
		test.Errorf("the other machine's report became %+v, want %+v", otherReportAfter, otherReportBefore)
	}
}
