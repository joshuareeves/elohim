package agents

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/status"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/version"
)

// reportCallTimeout is how long the agent has to answer the one request for
// its connection report.
const reportCallTimeout = 10 * time.Second

// reportRejectionReason is the fixed code, in the log, of why the hub
// dropped an agent's connection report.
type reportRejectionReason string

const (
	// reportMissing is a response with no report message in it.
	reportMissing reportRejectionReason = "missing"
	// reportFieldRequired is an empty field that every report must fill.
	reportFieldRequired reportRejectionReason = "required"
	// reportFieldTooLong is a text field over its limit in bytes.
	reportFieldTooLong reportRejectionReason = "tooLong"
	// reportFieldInvalidEncoding is a text field that isn't valid UTF-8.
	reportFieldInvalidEncoding reportRejectionReason = "invalidUTF8"
	// reportFieldForbiddenCharacter is a text field holding a character
	// agentprotocol.IsForbiddenTextCharacter refuses.
	reportFieldForbiddenCharacter reportRejectionReason = "forbiddenCharacter"
	// reportFieldSurroundingWhitespace is a text field that starts or ends
	// with whitespace, which includes one that is nothing else.
	reportFieldSurroundingWhitespace reportRejectionReason = "surroundingWhitespace"
	// reportFieldNotAToken is an OS or architecture that isn't lower-case
	// ASCII letters and digits only.
	reportFieldNotAToken reportRejectionReason = "notAToken"
	// reportCoreCountOutOfRange is a core count that is neither 0 nor
	// within the protocol's range.
	reportCoreCountOutOfRange reportRejectionReason = "outOfRange"
)

// reportRejection is why a connection report was dropped: a fixed reason
// and the protocol's name of the field at fault. It never holds any part of
// what the agent sent.
type reportRejection struct {
	reason reportRejectionReason
	field  string
}

// reportTextRule is how one text field of a connection report is checked.
type reportTextRule struct {
	// field is the field's name in the protocol.
	field        string
	value        string
	maximumBytes int
	isRequired   bool
	// isToken says the field must be lower-case ASCII letters and digits
	// only, as Go's GOOS and GOARCH values are.
	isToken bool
}

// check returns why the field is refused, or nil if it is acceptable.
func (rule reportTextRule) check() *reportRejection {
	// Length first: it bounds the work of the checks after it.
	if len(rule.value) > rule.maximumBytes {
		return &reportRejection{reason: reportFieldTooLong, field: rule.field}
	}
	if !utf8.ValidString(rule.value) {
		return &reportRejection{reason: reportFieldInvalidEncoding, field: rule.field}
	}
	for _, character := range rule.value {
		if agentprotocol.IsForbiddenTextCharacter(character) {
			return &reportRejection{reason: reportFieldForbiddenCharacter, field: rule.field}
		}
		isLowerCaseLetter := character >= 'a' && character <= 'z'
		isDigit := character >= '0' && character <= '9'
		if rule.isToken && !isLowerCaseLetter && !isDigit {
			return &reportRejection{reason: reportFieldNotAToken, field: rule.field}
		}
	}
	firstCharacter, _ := utf8.DecodeRuneInString(rule.value)
	lastCharacter, _ := utf8.DecodeLastRuneInString(rule.value)
	// Of an empty value both are U+FFFD, which isn't whitespace.
	if unicode.IsSpace(firstCharacter) || unicode.IsSpace(lastCharacter) {
		return &reportRejection{reason: reportFieldSurroundingWhitespace, field: rule.field}
	}
	if rule.isRequired && rule.value == "" {
		return &reportRejection{reason: reportFieldRequired, field: rule.field}
	}
	return nil
}

// checkReport is the hub's whole validation of an agent's connection
// report, which is untrusted in every field. It returns the report as the
// registry lists it, or the first reason it is refused: a report is
// accepted whole or not at all.
//
// The agent's version, OS, architecture and hostname are required. OS and
// architecture are short tokens of lower-case ASCII letters and digits;
// every other string is text for display only, in valid UTF-8 with no
// forbidden character and no whitespace at either end, within the
// protocol's limits in bytes. The core
// count is 0, for unknown, or within the protocol's range. report is nil
// when the agent's response held none.
func checkReport(report *agentprotocol.ConnectionReport) (machines.AgentReport, *reportRejection) {
	if report == nil {
		return machines.AgentReport{}, &reportRejection{reason: reportMissing, field: "connection_report"}
	}
	rules := [...]reportTextRule{
		{field: "agent_version", value: report.GetAgentVersion(), maximumBytes: agentprotocol.MaximumReportStringBytes, isRequired: true},
		{field: "os", value: report.GetOs(), maximumBytes: agentprotocol.MaximumReportTokenBytes, isRequired: true, isToken: true},
		{field: "os_version", value: report.GetOsVersion(), maximumBytes: agentprotocol.MaximumReportStringBytes},
		{field: "os_id", value: report.GetOsId(), maximumBytes: agentprotocol.MaximumReportStringBytes},
		{
			field: "architecture", value: report.GetArchitecture(), maximumBytes: agentprotocol.MaximumReportTokenBytes,
			isRequired: true, isToken: true,
		},
		{field: "hostname", value: report.GetHostname(), maximumBytes: agentprotocol.MaximumReportHostnameBytes, isRequired: true},
		{field: "hardware_model", value: report.GetHardwareModel(), maximumBytes: agentprotocol.MaximumReportStringBytes},
		{field: "cpu_model", value: report.GetCpuModel(), maximumBytes: agentprotocol.MaximumReportStringBytes},
	}
	for _, rule := range rules {
		if rejection := rule.check(); rejection != nil {
			return machines.AgentReport{}, rejection
		}
	}
	coreCount := report.GetCpuCoreCount()
	if coreCount != 0 && (coreCount < agentprotocol.MinimumReportCPUCoreCount || coreCount > agentprotocol.MaximumReportCPUCoreCount) {
		return machines.AgentReport{}, &reportRejection{reason: reportCoreCountOutOfRange, field: "cpu_core_count"}
	}
	return machines.AgentReport{
		Version: report.GetAgentVersion(), OS: report.GetOs(), OSVersion: report.GetOsVersion(), OSID: report.GetOsId(),
		Architecture: report.GetArchitecture(), Hostname: report.GetHostname(), HardwareModel: report.GetHardwareModel(),
		CPUModel: report.GetCpuModel(), CPUCoreCount: int(coreCount),
	}, nil
}

// fetchReport asks the agent, once on this connection, for its connection
// report, and stores it on the machine's record if every field is
// acceptable. A report that is refused, or a call or a write that fails, is
// dropped whole with one log line: what was stored before stays, and the
// connection goes on to its heartbeats either way. It returns the agent's
// version in an accepted report, stored or not, and otherwise "". A report from
// an address the machine has left counts for nothing.
//
// The log never holds anything the agent sent: a refusal is logged as its
// fixed reason and the field's name, a failed call as its gRPC code.
func (dialer *Dialer) fetchReport(ctx context.Context, client agentprotocol.AgentClient, machine machineFacts, logger *slog.Logger) (agentVersion string) {
	reportContext, cancelReport := context.WithTimeout(ctx, reportCallTimeout)
	defer cancelReport()
	response, callError := client.GetConnectionReport(reportContext, &agentprotocol.GetConnectionReportRequest{})
	if callError != nil {
		if ctx.Err() == nil {
			logger.Warn("asking the agent for its connection report failed", "code", status.Code(callError).String())
		}
		return ""
	}
	report, rejection := checkReport(response.GetConnectionReport())
	if rejection != nil {
		logger.Warn("the agent's connection report was rejected", "reason", string(rejection.reason), "field", rejection.field)
		return ""
	}
	// Keyed by the machine that was dialed: nothing in the report says
	// whose it is.
	storeError := dialer.storeFinding(ctx, machine, func(transaction *sql.Tx) error { return storeReport(ctx, transaction, machine.id, report) })
	if errors.Is(storeError, errAddressChanged) || ctx.Err() != nil {
		return ""
	}
	if storeError != nil {
		logger.Error("storing the agent's connection report failed", "error", storeError)
	}
	return report.Version
}

// storeReport replaces what is stored of the machine's agent's report, in
// one update. An optional field the agent left empty, and a core count of
// 0, are stored as NULL. If the agent runs the version that the machine's last
// update was to, it's no longer a failed one, however the agent got there.
func storeReport(ctx context.Context, transaction *sql.Tx, machineID string, report machines.AgentReport) error {
	// Not a release: the version of no update.
	releaseVersion, versionError := version.Release(report.Version)
	if versionError != nil {
		releaseVersion = ""
	}
	_, updateError := transaction.ExecContext(ctx, `
		UPDATE machines SET agent_version = ?, agent_os = ?, agent_os_version = ?, agent_os_id = ?, agent_architecture = ?,
			agent_hostname = ?, agent_hardware_model = ?, agent_cpu_model = ?, agent_cpu_core_count = ?,
			update_failure = CASE WHEN update_target_version = ? THEN NULL ELSE update_failure END
		WHERE id = ?`,
		report.Version, report.OS, nullIfEmpty(report.OSVersion), nullIfEmpty(report.OSID), report.Architecture,
		report.Hostname, nullIfEmpty(report.HardwareModel), nullIfEmpty(report.CPUModel),
		sql.NullInt64{Int64: int64(report.CPUCoreCount), Valid: report.CPUCoreCount != 0},
		releaseVersion, machineID)
	if updateError != nil {
		return fmt.Errorf("storing the connection report of machine %s: %w", machineID, updateError)
	}
	return nil
}

// nullIfEmpty returns text for storing, with "" as NULL.
func nullIfEmpty(text string) sql.NullString {
	return sql.NullString{String: text, Valid: text != ""}
}

// recordAnsweredHeartbeat stores when the machine's agent last answered a
// heartbeat and the clock offset measured from that answer, in one update:
// the stored offset is always the one measured at last seen. An offset of
// NULL, not measured, clears the one before. An agent that has answered isn't
// awaited since a restore any more (machines.AwaitAllAgents).
func recordAnsweredHeartbeat(
	ctx context.Context, transaction *sql.Tx, machineID string, answeredAt time.Time, clockOffset sql.NullInt64,
) error {
	_, updateError := transaction.ExecContext(ctx,
		"UPDATE machines SET last_seen_at = ?, clock_offset_milliseconds = ?, awaited_since_restore = 0 WHERE id = ?", answeredAt.UnixMilli(), clockOffset, machineID)
	if updateError != nil {
		return fmt.Errorf("recording when machine %s was last seen: %w", machineID, updateError)
	}
	return nil
}
