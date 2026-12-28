package machines

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it.

const testSourceIP = "192.0.2.7"

// testCaller is whose requests these tests carry out.
var testCaller = audit.Caller{UserID: "mapleid", Username: "maple", SessionID: "maplesessionid", SourceIP: testSourceIP}

// callerFrom is testCaller at another address.
func callerFrom(sourceIP string) audit.Caller {
	caller := testCaller
	caller.SourceIP = sourceIP
	return caller
}

// testClock is a clock the test moves by hand.
type testClock struct {
	current time.Time
}

func (clock *testClock) now() time.Time { return clock.current }

func (clock *testClock) advance(duration time.Duration) { clock.current = clock.current.Add(duration) }

// fakeDialer stands in for the hub's dialer: it records the machines the
// registry woke, in order, and reports the connection statuses a test set.
type fakeDialer struct {
	mainDatabase    *sql.DB
	wokenMachineIDs []string
	// onWake, if set, runs at each wake-up.
	onWake func()
	// connections are the statuses of the machines, each seen where the
	// machine is registered now unless dialedAt says otherwise.
	connections map[string]ConnectionStatus
	// dialedAt has the machines that were dialed somewhere else.
	dialedAt map[string]netip.AddrPort
	orders   sentOrders
	// metricCounts and metricTimes are what it says of the machines' metrics.
	metricCounts map[string]MetricCounts
	metricTimes  map[string]MetricTimes
	// beforeSnapshot and afterSnapshot, if set, run each time the statuses
	// are asked for, just before and just after they are taken: what the
	// hub does meanwhile.
	beforeSnapshot func()
	afterSnapshot  func()
}

func (dialer *fakeDialer) Wake(machineID string) {
	dialer.wokenMachineIDs = append(dialer.wokenMachineIDs, machineID)
	if dialer.onWake != nil {
		dialer.onWake()
	}
}

func (dialer *fakeDialer) SendUpdate(machineID string, order UpdateOrder) {
	dialer.orders.add(machineID, order)
}

func (dialer *fakeDialer) MetricCounts() map[string]MetricCounts { return dialer.metricCounts }

func (dialer *fakeDialer) MetricTimes() map[string]MetricTimes { return dialer.metricTimes }

func (dialer *fakeDialer) Connections() map[string]Connection {
	if dialer.beforeSnapshot != nil {
		dialer.beforeSnapshot()
	}
	snapshot := make(map[string]Connection, len(dialer.connections))
	for machineID, status := range dialer.connections {
		connection := Connection{Status: status}
		if dialedAt, isElsewhere := dialer.dialedAt[machineID]; isElsewhere {
			connection.Address, connection.Port = dialedAt.Addr().String(), int(dialedAt.Port())
		} else {
			scanError := dialer.mainDatabase.QueryRowContext(context.Background(), "SELECT address, port FROM machines WHERE id = ?", machineID).
				Scan(&connection.Address, &connection.Port)
			if scanError != nil {
				panic(scanError)
			}
		}
		snapshot[machineID] = connection
	}
	if dialer.afterSnapshot != nil {
		dialer.afterSnapshot()
	}
	return snapshot
}

// testRegistry is a registry over a migrated elohim.db and audit.db in a
// fresh directory, with its clock and its dialer.
type testRegistry struct {
	*Registry
	clock         *testClock
	dialer        *fakeDialer
	metricsStore  *fakeMetricsStore
	mainDatabase  *sql.DB
	auditDatabase *sql.DB
	auditLog      *audit.Log
}

func newTestRegistry(test *testing.T) testRegistry {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	logger := slog.New(slog.DiscardHandler)
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), logger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	clock := &testClock{current: time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)}
	auditLog := audit.New(auditDatabase)
	dialer := &fakeDialer{
		mainDatabase: mainDatabase, connections: map[string]ConnectionStatus{}, metricTimes: map[string]MetricTimes{},
	}
	metricsStore := &fakeMetricsStore{}
	return testRegistry{
		Registry: NewRegistry(mainDatabase, auditLog, clock.now, dialer, metricsStore, logger), clock: clock, dialer: dialer, metricsStore: metricsStore,
		mainDatabase: mainDatabase, auditDatabase: auditDatabase, auditLog: auditLog,
	}
}

func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	// A test may have closed the pool itself; closing twice is harmless.
	test.Cleanup(func() { _ = pool.Close() })
	return pool
}

func (registry testRegistry) mustRegister(test *testing.T, address string, port int, displayName string) IssuedToken {
	test.Helper()
	issued, registerError := registry.Register(context.Background(), Registration{Address: address, Port: port, DisplayName: displayName, Platform: PlatformDocker}, testCaller)
	if registerError != nil {
		test.Fatalf("Register(%q, %d, %q): %v", address, port, displayName, registerError)
	}
	return issued
}

func (registry testRegistry) mustList(test *testing.T) []Machine {
	test.Helper()
	listed, listError := registry.List(context.Background(), "")
	if listError != nil {
		test.Fatal(listError)
	}
	return listed
}

func (registry testRegistry) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := registry.auditLog.Read(context.Background(), 0, 100)
	if readError != nil {
		test.Fatal(readError)
	}
	return records
}

// storedToken reads the token columns of a machine's row.
func (registry testRegistry) storedToken(test *testing.T, machineID string) (tokenHash []byte, expiresAt int64, usedAt sql.NullInt64) {
	test.Helper()
	scanError := registry.mainDatabase.QueryRowContext(context.Background(),
		"SELECT token_hash, token_expires_at, token_used_at FROM machines WHERE id = ?", machineID).
		Scan(&tokenHash, &expiresAt, &usedAt)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return tokenHash, expiresAt, usedAt
}

func (registry testRegistry) execute(test *testing.T, statement string, arguments ...any) {
	test.Helper()
	if _, executeError := registry.mainDatabase.ExecContext(context.Background(), statement, arguments...); executeError != nil {
		test.Fatal(executeError)
	}
}

// AC-4: a hostname is stored lower-cased and an IP in canonical, unmapped
// form; single labels and loopback are allowed.
func TestRegisterStoresTheNormalizedAddress(test *testing.T) {
	cases := map[string]string{
		"NAS.Example.COM":            "nas.example.com",
		"pi4":                        "pi4",
		"xn--mnchen-3ya.example":     "xn--mnchen-3ya.example",
		"3com.example":               "3com.example",
		"a-1.b2":                     "a-1.b2",
		"nas.0xg":                    "nas.0xg",
		"x0x10.example":              "x0x10.example",
		"192.168.1.20":               "192.168.1.20",
		"127.0.0.1":                  "127.0.0.1",
		"::1":                        "::1",
		"::ffff:192.168.1.21":        "192.168.1.21",
		"2001:DB8:0:0:0:0:0:1":       "2001:db8::1",
		"FE80::1":                    "fe80::1",
		strings.Repeat("a", 63):      strings.Repeat("a", 63),
		hostnameOfLength(253):        hostnameOfLength(253),
		"0:0:0:0:0:ffff:10.0.0.9":    "10.0.0.9",
		"2001:db8::192.168.1.22":     "2001:db8::c0a8:116",
		"Host-With-Hyphens.internal": "host-with-hyphens.internal",
	}
	for address, wantStored := range cases {
		test.Run(address, func(test *testing.T) {
			registry := newTestRegistry(test)
			registry.mustRegister(test, address, 7475, "Machine")
			if listed := registry.mustList(test); len(listed) != 1 || listed[0].Address != wantStored {
				test.Errorf("listed %+v, want one machine at %q", listed, wantStored)
			}
		})
	}
}

// hostnameOfLength returns a valid hostname of exactly length characters.
func hostnameOfLength(length int) string {
	var hostname strings.Builder
	for hostname.Len()+64 <= length {
		hostname.WriteString(strings.Repeat("a", 63))
		hostname.WriteString(".")
	}
	hostname.WriteString(strings.Repeat("b", length-hostname.Len()))
	return hostname.String()
}

// AC-4: input that breaks the address, port or display-name rules is refused
// with the fields at fault, and nothing is stored or audited.
func TestRegisterRejectsInvalidInput(test *testing.T) {
	valid := Registration{Address: "nas.example.com", Port: 7475, DisplayName: "NAS", Platform: PlatformDocker}
	withAddress := func(address string) Registration {
		registration := valid
		registration.Address = address
		return registration
	}
	withPort := func(port int) Registration {
		registration := valid
		registration.Port = port
		return registration
	}
	withDisplayName := func(displayName string) Registration {
		registration := valid
		registration.DisplayName = displayName
		return registration
	}
	cases := map[string]struct {
		registration Registration
		wantFields   []Field
	}{
		"empty address":              {withAddress(""), []Field{FieldAddress}},
		"trailing dot":               {withAddress("nas.example.com."), []Field{FieldAddress}},
		"empty label":                {withAddress("nas..example.com"), []Field{FieldAddress}},
		"leading dot":                {withAddress(".example.com"), []Field{FieldAddress}},
		"underscore":                 {withAddress("my_nas.example.com"), []Field{FieldAddress}},
		"space":                      {withAddress("nas example"), []Field{FieldAddress}},
		"surrounding space":          {withAddress(" nas.example.com"), []Field{FieldAddress}},
		"leading hyphen":             {withAddress("-nas.example.com"), []Field{FieldAddress}},
		"trailing hyphen":            {withAddress("nas-.example.com"), []Field{FieldAddress}},
		"unicode, not Punycode":      {withAddress("münchen.example"), []Field{FieldAddress}},
		"label of 64":                {withAddress(strings.Repeat("a", 64) + ".example"), []Field{FieldAddress}},
		"hostname of 254":            {withAddress(hostnameOfLength(254)), []Field{FieldAddress}},
		"with a port":                {withAddress("nas.example.com:7475"), []Field{FieldAddress}},
		"with a path":                {withAddress("nas.example.com/x"), []Field{FieldAddress}},
		"a URL":                      {withAddress("https://nas.example.com"), []Field{FieldAddress}},
		"bracketed IPv6":             {withAddress("[::1]"), []Field{FieldAddress}},
		"IPv6 with a zone":           {withAddress("fe80::1%eth0"), []Field{FieldAddress}},
		"mapped IPv4 with a zone":    {withAddress("::ffff:10.0.0.1%eth0"), []Field{FieldAddress}},
		"unspecified IPv4":           {withAddress("0.0.0.0"), []Field{FieldAddress}},
		"unspecified IPv6":           {withAddress("::"), []Field{FieldAddress}},
		"mapped unspecified":         {withAddress("::ffff:0.0.0.0"), []Field{FieldAddress}},
		"multicast IPv4":             {withAddress("224.0.0.1"), []Field{FieldAddress}},
		"multicast IPv6":             {withAddress("ff02::1"), []Field{FieldAddress}},
		"short IPv4 form":            {withAddress("127.1"), []Field{FieldAddress}},
		"IPv4 with a leading zero":   {withAddress("010.0.0.1"), []Field{FieldAddress}},
		"IPv4 out of range":          {withAddress("256.1.1.1"), []Field{FieldAddress}},
		"a bare number":              {withAddress("2130706433"), []Field{FieldAddress}},
		"name ending in a number":    {withAddress("nas.example.123"), []Field{FieldAddress}},
		"five numeric labels":        {withAddress("1.2.3.4.5"), []Field{FieldAddress}},
		"a bare hex number":          {withAddress("0x7f000001"), []Field{FieldAddress}},
		"hex zero":                   {withAddress("0x0"), []Field{FieldAddress}},
		"name ending in hex":         {withAddress("nas.0x10"), []Field{FieldAddress}},
		"name ending in upper hex":   {withAddress("NAS.0X1F"), []Field{FieldAddress}},
		"name ending in bare 0x":     {withAddress("nas.0x"), []Field{FieldAddress}},
		"control character":          {withAddress("nas\n.example"), []Field{FieldAddress}},
		"port 0":                     {withPort(0), []Field{FieldPort}},
		"negative port":              {withPort(-1), []Field{FieldPort}},
		"port 65536":                 {withPort(65536), []Field{FieldPort}},
		"empty display name":         {withDisplayName(""), []Field{FieldDisplayName}},
		"display name of 65":         {withDisplayName(strings.Repeat("é", 65)), []Field{FieldDisplayName}},
		"leading space":              {withDisplayName(" NAS"), []Field{FieldDisplayName}},
		"trailing space":             {withDisplayName("NAS "), []Field{FieldDisplayName}},
		"trailing no-break space":    {withDisplayName("NAS\u00a0"), []Field{FieldDisplayName}},
		"only a space":               {withDisplayName(" "), []Field{FieldDisplayName}},
		"newline":                    {withDisplayName("NAS\nrack 2"), []Field{FieldDisplayName}},
		"tab":                        {withDisplayName("NAS\track"), []Field{FieldDisplayName}},
		"NUL":                        {withDisplayName("NA\x00S"), []Field{FieldDisplayName}},
		"delete character":           {withDisplayName("NA\x7fS"), []Field{FieldDisplayName}},
		"C1 control":                 {withDisplayName("NA\u0085S"), []Field{FieldDisplayName}},
		"right-to-left override":     {withDisplayName("NAS\u202egnp.exe"), []Field{FieldDisplayName}},
		"zero-width space":           {withDisplayName("NA\u200bS"), []Field{FieldDisplayName}},
		"line separator":             {withDisplayName("NAS\u2028rack 2"), []Field{FieldDisplayName}},
		"paragraph separator":        {withDisplayName("NAS\u2029rack 2"), []Field{FieldDisplayName}},
		"replacement character":      {withDisplayName("NAS\ufffd"), []Field{FieldDisplayName}},
		"byte order mark":            {withDisplayName("\ufeffNAS"), []Field{FieldDisplayName}},
		"invalid UTF-8":              {withDisplayName("NAS\xff"), []Field{FieldDisplayName}},
		"everything wrong, in order": {Registration{Address: "", Port: 0, DisplayName: "", Platform: ""}, []Field{FieldAddress, FieldPort, FieldDisplayName, FieldPlatform}},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			registry := newTestRegistry(test)
			_, registerError := registry.Register(context.Background(), testCase.registration, testCaller)

			invalid, isInvalid := errors.AsType[*InvalidInputError](registerError)
			if !isInvalid {
				test.Fatalf("Register returned %v, want an *InvalidInputError", registerError)
			}
			gotFields := make([]Field, 0, len(invalid.Fields))
			for _, field := range invalid.Fields {
				gotFields = append(gotFields, field.Field)
				if field.Detail == "" {
					test.Errorf("field %s has no detail", field.Field)
				}
			}
			if !equalFields(gotFields, testCase.wantFields) {
				test.Errorf("invalid fields %v, want %v", gotFields, testCase.wantFields)
			}
			if listed := registry.mustList(test); len(listed) != 0 {
				test.Errorf("a refused registration stored %+v", listed)
			}
			if records := registry.auditRecords(test); len(records) != 0 {
				test.Errorf("a refused registration was audited: %+v", records)
			}
		})
	}
}

func equalFields(got, want []Field) bool {
	if len(got) != len(want) {
		return false
	}
	for fieldIndex, field := range got {
		if field != want[fieldIndex] {
			return false
		}
	}
	return true
}

// AC-4: display names at the limits are accepted, with any printable Unicode.
func TestRegisterAcceptsDisplayNamesWithinTheRules(test *testing.T) {
	registry := newTestRegistry(test)
	displayNames := []string{"N", strings.Repeat("é", 64), "Büro NAS (rack 2)", "書斎のサーバー", "pi 4 🍓"}
	for nameIndex, displayName := range displayNames {
		registry.mustRegister(test, "host.example", 7000+nameIndex, displayName)
	}
	if listed := registry.mustList(test); len(listed) != len(displayNames) {
		test.Errorf("%d machines listed, want %d", len(listed), len(displayNames))
	}
}

// AC-4: the same address and port can't be registered twice, however the
// address is spelled; another port, or the same display name, is fine.
func TestRegisterRefusesASecondMachineAtTheSameAddressAndPort(test *testing.T) {
	registry := newTestRegistry(test)
	registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	registry.mustRegister(test, "10.0.0.5", 7475, "Pi")
	recordsBefore := len(registry.auditRecords(test))

	for _, address := range []string{"nas.example.com", "NAS.Example.Com", "10.0.0.5", "::ffff:10.0.0.5"} {
		_, registerError := registry.Register(context.Background(), Registration{Address: address, Port: 7475, DisplayName: "Other", Platform: PlatformDocker}, testCaller)
		if !errors.Is(registerError, ErrAddressTaken) {
			test.Errorf("Register(%q) a second time returned %v, want ErrAddressTaken", address, registerError)
		}
	}
	if listed := registry.mustList(test); len(listed) != 2 {
		test.Errorf("%d machines after refused registrations, want 2", len(listed))
	}
	if recordsAfter := len(registry.auditRecords(test)); recordsAfter != recordsBefore {
		test.Errorf("refused registrations added %d audit entries", recordsAfter-recordsBefore)
	}

	registry.mustRegister(test, "nas.example.com", 7476, "NAS")
	if listed := registry.mustList(test); len(listed) != 3 {
		test.Errorf("%d machines, want 3: another port and a repeated display name are allowed", len(listed))
	}
}

// AC-4: the lowest and highest ports are accepted.
func TestRegisterAcceptsThePortLimits(test *testing.T) {
	registry := newTestRegistry(test)
	registry.mustRegister(test, "nas.example.com", 1, "lowest port")
	registry.mustRegister(test, "nas.example.com", 65535, "highest port")
	listed := registry.mustList(test)
	if len(listed) != 2 || listed[0].Port != 65535 || listed[1].Port != 1 {
		test.Errorf("listed %+v, want ports 65535 and 1", listed)
	}
}

var (
	machineIDForm = regexp.MustCompile(`^[a-z2-7]{26}$`)
	tokenForm     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// AC-4, AC-5: registration returns a machine ID and a token of 32 random
// bytes as 64 hex characters, valid 15 minutes; only its SHA-256 is stored.
func TestRegisterIssuesATokenStoredOnlyAsItsHash(test *testing.T) {
	registry := newTestRegistry(test)
	first := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	second := registry.mustRegister(test, "pi.example.com", 7475, "Pi")

	for _, issued := range []IssuedToken{first, second} {
		if !machineIDForm.MatchString(issued.MachineID) {
			test.Errorf("machine ID %q isn't a lower-cased rand.Text", issued.MachineID)
		}
		if !tokenForm.MatchString(issued.Token) {
			test.Errorf("the token isn't 64 lower-case hex characters (length %d)", len(issued.Token))
		}
		if wantExpiry := registry.clock.current.Add(15 * time.Minute); !issued.ExpiresAt.Equal(wantExpiry) {
			test.Errorf("token expires at %v, want %v (15 minutes after issue)", issued.ExpiresAt, wantExpiry)
		}
		rawToken, decodeError := hex.DecodeString(issued.Token)
		if decodeError != nil {
			test.Fatal(decodeError)
		}
		wantHash := sha256.Sum256(rawToken)
		tokenHash, expiresAt, usedAt := registry.storedToken(test, issued.MachineID)
		if !bytes.Equal(tokenHash, wantHash[:]) {
			test.Errorf("stored hash %x, want the SHA-256 of the token's raw bytes %x", tokenHash, wantHash)
		}
		if expiresAt != issued.ExpiresAt.UnixMilli() || usedAt.Valid {
			test.Errorf("stored expiry %d (used %v), want %d and unused", expiresAt, usedAt, issued.ExpiresAt.UnixMilli())
		}
		registry.checkTokenIsNowhereInTheMainDatabase(test, issued.Token)
	}
	if first.Token == second.Token || first.MachineID == second.MachineID {
		test.Error("two registrations got the same token or machine ID")
	}
}

// checkTokenIsNowhereInTheMainDatabase fails if any column of the machines
// table holds the token, as text or as its raw bytes.
func (registry testRegistry) checkTokenIsNowhereInTheMainDatabase(test *testing.T, token string) {
	test.Helper()
	rawToken, decodeError := hex.DecodeString(token)
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	rows, queryError := registry.mainDatabase.QueryContext(context.Background(), "SELECT * FROM machines")
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	columns, columnsError := rows.Columns()
	if columnsError != nil {
		test.Fatal(columnsError)
	}
	for rows.Next() {
		values := make([]sql.RawBytes, len(columns))
		targets := make([]any, len(columns))
		for columnIndex := range values {
			targets[columnIndex] = &values[columnIndex]
		}
		if scanError := rows.Scan(targets...); scanError != nil {
			test.Fatal(scanError)
		}
		for columnIndex, value := range values {
			if bytes.Contains(value, []byte(token)) || bytes.Contains(value, rawToken) {
				test.Errorf("column %s holds the token", columns[columnIndex])
			}
		}
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
}

// AC-5: a new token replaces the old one, whether that was unused, expired
// or used, and changes nothing else about the machine.
func TestIssueTokenReplacesTheOldToken(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	other := registry.mustRegister(test, "pi.example.com", 7475, "Pi")
	otherHashBefore, _, _ := registry.storedToken(test, other.MachineID)

	previous := registered
	steps := []struct {
		name    string
		prepare func()
	}{
		{"while awaiting enrollment", func() { registry.clock.advance(time.Minute) }},
		{"after the token expired", func() { registry.clock.advance(16 * time.Minute) }},
		{"after the token was used", func() {
			registry.execute(test, "UPDATE machines SET token_used_at = ? WHERE id = ?", registry.clock.current.UnixMilli(), registered.MachineID)
		}},
	}
	for _, step := range steps {
		name := step.name
		step.prepare()
		issued, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller)
		if issueError != nil {
			test.Fatalf("%s: IssueToken: %v", name, issueError)
		}
		if issued.MachineID != registered.MachineID || !tokenForm.MatchString(issued.Token) || issued.Token == previous.Token {
			test.Errorf("%s: issued machine %q with a token that is malformed or the old one", name, issued.MachineID)
		}
		if wantExpiry := registry.clock.current.Add(15 * time.Minute); !issued.ExpiresAt.Equal(wantExpiry) {
			test.Errorf("%s: token expires at %v, want %v", name, issued.ExpiresAt, wantExpiry)
		}
		rawToken, decodeError := hex.DecodeString(issued.Token)
		if decodeError != nil {
			test.Fatal(decodeError)
		}
		wantHash := sha256.Sum256(rawToken)
		tokenHash, expiresAt, usedAt := registry.storedToken(test, registered.MachineID)
		if !bytes.Equal(tokenHash, wantHash[:]) || expiresAt != issued.ExpiresAt.UnixMilli() || usedAt.Valid {
			test.Errorf("%s: stored hash %x, expiry %d, used %v; want the new token's hash and expiry, unused", name, tokenHash, expiresAt, usedAt)
		}
		registry.checkTokenIsNowhereInTheMainDatabase(test, issued.Token)
		previous = issued
	}

	listed := registry.mustList(test)
	if len(listed) != 2 || listed[0].DisplayName != "NAS" || listed[0].Address != "nas.example.com" || listed[0].Port != 7475 {
		test.Errorf("listed %+v, want the machine otherwise unchanged", listed)
	}
	if otherHashAfter, _, _ := registry.storedToken(test, other.MachineID); !bytes.Equal(otherHashAfter, otherHashBefore) {
		test.Error("issuing a token for one machine changed another's")
	}
}

// AC-5: an ID no machine has, in any form, is ErrNotFound and isn't audited.
func TestIssueTokenForAnUnknownMachine(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	hashBefore, _, _ := registry.storedToken(test, registered.MachineID)

	unknownIDs := []string{
		strings.Repeat("a", 26), "", "nas", strings.ToUpper(registered.MachineID), registered.MachineID + "a", "' OR 1=1 --", strings.Repeat("a", 5000),
	}
	for _, unknownID := range unknownIDs {
		if _, issueError := registry.IssueToken(context.Background(), unknownID, PlatformDocker, testCaller); !errors.Is(issueError, ErrNotFound) {
			test.Errorf("IssueToken(%.40q) returned %v, want ErrNotFound", unknownID, issueError)
		}
	}
	if hashAfter, _, _ := registry.storedToken(test, registered.MachineID); !bytes.Equal(hashAfter, hashBefore) {
		test.Error("a token issue for an unknown ID changed a machine's token")
	}
	if records := registry.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the registration's", len(records))
	}
}

// AC-6: a machine awaits enrollment until its token expires, then shows
// token expired until a new token is issued. The state is computed from the
// clock at each List, not stored.
func TestListComputesTheStateFromTheTokenExpiry(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	checkState := func(when string, wantState State) {
		test.Helper()
		listed := registry.mustList(test)
		if len(listed) != 1 || listed[0].State != wantState {
			test.Errorf("%s: listed %+v, want state %s", when, listed, wantState)
		}
	}

	checkState("at registration", StateAwaitingEnrollment)
	registry.clock.advance(15*time.Minute - time.Millisecond)
	checkState("a millisecond before expiry", StateAwaitingEnrollment)
	registry.clock.advance(time.Millisecond)
	checkState("at expiry", StateTokenExpired)
	registry.clock.advance(24 * time.Hour)
	checkState("a day later", StateTokenExpired)

	if _, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller); issueError != nil {
		test.Fatal(issueError)
	}
	checkState("after a new token", StateAwaitingEnrollment)
	if listed := registry.mustList(test); !listed[0].TokenExpiresAt.Equal(registry.clock.current.Add(15 * time.Minute)) {
		test.Errorf("listed token expiry %v, want the new token's", listed[0].TokenExpiresAt)
	}
}

// AC-6: the list is ordered by display name without regard to case, then by
// ID, and is empty, not nil, with no machines.
func TestListOrdersByDisplayNameThenID(test *testing.T) {
	registry := newTestRegistry(test)
	if listed := registry.mustList(test); listed == nil || len(listed) != 0 {
		test.Errorf("List with no machines returned %#v, want an empty, non-nil slice", listed)
	}

	for nameIndex, displayName := range []string{"zeta", "Alpha", "beta", "ALPHA", "Émile", "alpha", "Beta"} {
		registry.mustRegister(test, "host.example", 7000+nameIndex, displayName)
	}
	listed := registry.mustList(test)
	gotNames := make([]string, 0, len(listed))
	for _, machine := range listed {
		gotNames = append(gotNames, strings.ToLower(machine.DisplayName))
	}
	if got, want := strings.Join(gotNames, ","), "alpha,alpha,alpha,beta,beta,zeta,émile"; got != want {
		test.Errorf("order %s, want %s", got, want)
	}
	for machineIndex := 1; machineIndex < len(listed); machineIndex++ {
		previous, current := listed[machineIndex-1], listed[machineIndex]
		if strings.EqualFold(previous.DisplayName, current.DisplayName) && previous.ID >= current.ID {
			test.Errorf("%q (%s) is listed before %q (%s): equal names must be ordered by ID",
				previous.DisplayName, previous.ID, current.DisplayName, current.ID)
		}
	}
}

// AC-6: the agent's reported details and last seen are listed once stored
// (by later tasks; here by hand), and absent before.
func TestListCarriesTheAgentReportAndLastSeen(test *testing.T) {
	registry := newTestRegistry(test)
	full := registry.mustRegister(test, "nas.example.com", 7475, "a full report")
	sparse := registry.mustRegister(test, "vm.example.com", 7475, "b sparse report")
	registry.mustRegister(test, "pi.example.com", 7475, "c no report")

	lastSeen := registry.clock.current.Add(-time.Minute)
	registry.execute(test, `
		UPDATE machines SET last_seen_at = ?, agent_version = 'v0.1.0', agent_os = 'linux', agent_os_version = '13',
			agent_os_id = 'debian', agent_architecture = 'arm64', agent_hostname = 'nas', agent_hardware_model = 'Raspberry Pi 5',
			agent_cpu_model = 'Cortex-A76', agent_cpu_core_count = 4
		WHERE id = ?`, lastSeen.UnixMilli(), full.MachineID)
	registry.execute(test, `
		UPDATE machines SET agent_version = 'v0.1.0', agent_os = 'windows', agent_architecture = 'amd64', agent_hostname = 'vm'
		WHERE id = ?`, sparse.MachineID)

	listed := registry.mustList(test)
	if len(listed) != 3 {
		test.Fatalf("%d machines listed, want 3", len(listed))
	}
	wantFull := AgentReport{
		Version: "v0.1.0", OS: "linux", OSVersion: "13", OSID: "debian", Architecture: "arm64", Hostname: "nas",
		HardwareModel: "Raspberry Pi 5", CPUModel: "Cortex-A76", CPUCoreCount: 4,
	}
	if listed[0].Agent == nil || *listed[0].Agent != wantFull || listed[0].LastSeen == nil || !listed[0].LastSeen.Equal(lastSeen) {
		test.Errorf("full report listed as %+v (last seen %v), want %+v at %v", listed[0].Agent, listed[0].LastSeen, wantFull, lastSeen)
	}
	wantSparse := AgentReport{Version: "v0.1.0", OS: "windows", Architecture: "amd64", Hostname: "vm"}
	if listed[1].Agent == nil || *listed[1].Agent != wantSparse || listed[1].LastSeen != nil {
		test.Errorf("sparse report listed as %+v (last seen %v), want %+v and never seen", listed[1].Agent, listed[1].LastSeen, wantSparse)
	}
	if listed[2].Agent != nil || listed[2].LastSeen != nil {
		test.Errorf("a machine with no report listed with %+v, last seen %v", listed[2].Agent, listed[2].LastSeen)
	}
	// AC-2 of m1/host-screens: the icon follows the report over the platform,
	// which is docker for all three.
	for machineIndex, wantIcon := range []Icon{IconRaspberryPi, IconWindows, IconLinuxServer} {
		if listed[machineIndex].Icon != wantIcon {
			test.Errorf("%s is listed with the icon %s, want %s", listed[machineIndex].DisplayName, listed[machineIndex].Icon, wantIcon)
		}
	}
}

// AC-3 of m1/metrics-collection: a stored clock offset is listed as it is, and
// one of more than 30 seconds, either way, is flagged; exactly 30 isn't. A
// machine with none lists neither.
func TestListCarriesTheClockOffsetAndFlagsALargeOne(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	if listed := registry.mustList(test); listed[0].ClockOffsetMilliseconds != nil || listed[0].ClockSkewed {
		test.Errorf("listed %+v, want no offset and no flag before one is measured", listed[0])
	}
	wantSkewedByOffset := map[int64]bool{
		0: false, 30_000: false, -30_000: false, 30_001: true, -30_001: true, math.MaxInt64: true, math.MinInt64: true,
	}
	for offsetMilliseconds, wantSkewed := range wantSkewedByOffset {
		registry.execute(test, "UPDATE machines SET clock_offset_milliseconds = ? WHERE id = ?", offsetMilliseconds, registered.MachineID)
		listed := registry.mustList(test)[0]
		if listed.ClockOffsetMilliseconds == nil || *listed.ClockOffsetMilliseconds != offsetMilliseconds || listed.ClockSkewed != wantSkewed {
			test.Errorf("an offset of %d is listed as %v, skewed %v; want it as it is, skewed %v",
				offsetMilliseconds, listed.ClockOffsetMilliseconds, listed.ClockSkewed, wantSkewed)
		}
	}
}

// AC-7: registering a machine and issuing a token each write an audit entry
// with the anonymous actor, the machine as target, the source IP, and the
// address, port, platform and token expiry, and never the token or its hash.
func TestRegisterAndIssueTokenAreAudited(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "NAS.example.com", 7480, "Büro NAS")
	registry.clock.advance(time.Minute)
	reissuedWhileUsable, firstIssueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, callerFrom("2001:db8::7"))
	registry.clock.advance(time.Hour)
	reissuedAfterExpiry, secondIssueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller)
	registry.execute(test, "UPDATE machines SET token_used_at = ? WHERE id = ?", registry.clock.current.UnixMilli(), registered.MachineID)
	reissuedAfterUse, thirdIssueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller)
	if issueError := errors.Join(firstIssueError, secondIssueError, thirdIssueError); issueError != nil {
		test.Fatal(issueError)
	}

	records := registry.auditRecords(test)
	if len(records) != 4 {
		test.Fatalf("%d audit entries, want 4: %+v", len(records), records)
	}
	wanted := []struct {
		action        string
		sourceIP      string
		issued        IssuedToken
		replacedToken any
	}{
		{"machine.registered", testSourceIP, registered, nil},
		{"machine.token_issued", "2001:db8::7", reissuedWhileUsable, true},
		{"machine.token_issued", testSourceIP, reissuedAfterExpiry, false},
		{"machine.token_issued", testSourceIP, reissuedAfterUse, false},
	}
	for recordIndex, want := range wanted {
		record := records[recordIndex]
		wantEntry := audit.Entry{
			Action: want.action, TargetType: "machine", TargetID: registered.MachineID,
			TargetName: "Büro NAS", Result: audit.ResultSuccess,
		}.By(callerFrom(want.sourceIP))
		gotEntry := record.Entry
		gotEntry.Details = nil
		if !equalEntries(gotEntry, wantEntry) {
			test.Errorf("entry %d is %+v, want %+v", recordIndex, gotEntry, wantEntry)
		}
		wantDetails := map[string]any{
			"address": "nas.example.com", "port": float64(7480), "platform": "docker", "tokenExpiresAt": float64(want.issued.ExpiresAt.UnixMilli()),
		}
		if want.replacedToken != nil {
			wantDetails["replacedUsableToken"] = want.replacedToken
		} else {
			// Registered in no zone (m1/settings-screens).
			wantDetails["zone"] = nil
		}
		if len(record.Details) != len(wantDetails) {
			test.Errorf("entry %d details %v, want %v", recordIndex, record.Details, wantDetails)
		}
		for name, wantValue := range wantDetails {
			if record.Details[name] != wantValue {
				test.Errorf("entry %d detail %s is %v, want %v", recordIndex, name, record.Details[name], wantValue)
			}
		}
	}

	wholeLog := registry.wholeAuditLog(test)
	for _, issued := range []IssuedToken{registered, reissuedWhileUsable, reissuedAfterExpiry, reissuedAfterUse} {
		rawToken, decodeError := hex.DecodeString(issued.Token)
		if decodeError != nil {
			test.Fatal(decodeError)
		}
		tokenHash := sha256.Sum256(rawToken)
		if strings.Contains(wholeLog, issued.Token) || strings.Contains(wholeLog, hex.EncodeToString(tokenHash[:])) {
			test.Error("the audit log holds a token or its hash")
		}
	}
}

func equalEntries(got, want audit.Entry) bool {
	return got.ActorType == want.ActorType && got.ActorID == want.ActorID && got.ActorName == want.ActorName &&
		got.Action == want.Action && got.TargetType == want.TargetType && got.TargetID == want.TargetID &&
		got.TargetName == want.TargetName && got.Result == want.Result && got.SourceIP == want.SourceIP && got.SessionID == want.SessionID
}

// wholeAuditLog is every audit record, encoded as JSON, lower-cased.
func (registry testRegistry) wholeAuditLog(test *testing.T) string {
	test.Helper()
	encoded, encodeError := json.Marshal(registry.auditRecords(test))
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	return strings.ToLower(string(encoded))
}

// AC-7: a machine or token that can't be audited isn't stored.
func TestNothingIsStoredWithoutItsAuditEntry(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	hashBefore, expiresBefore, _ := registry.storedToken(test, registered.MachineID)
	if closeError := registry.auditDatabase.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	registry.clock.advance(time.Minute)

	_, registerError := registry.Register(context.Background(), Registration{Address: "pi.example.com", Port: 7475, DisplayName: "Pi", Platform: PlatformDocker}, testCaller)
	if registerError == nil || errors.Is(registerError, ErrAddressTaken) {
		test.Errorf("Register without an audit log returned %v, want the audit failure", registerError)
	}
	if listed := registry.mustList(test); len(listed) != 1 {
		test.Errorf("%d machines, want 1: the unaudited registration must not be stored", len(listed))
	}

	if _, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller); issueError == nil {
		test.Error("IssueToken without an audit log succeeded")
	}
	hashAfter, expiresAfter, _ := registry.storedToken(test, registered.MachineID)
	if !bytes.Equal(hashAfter, hashBefore) || expiresAfter != expiresBefore {
		test.Error("an unaudited token issue replaced the token")
	}
}

// AC-6, AC-13, AC-14 (settled: machine state is computed): the state of
// every combination of stored facts and connection status. An enrolled
// machine's token never counts; a machine without a certificate is judged
// by its token.
func TestStateOf(test *testing.T) {
	now := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	live := now.Add(time.Minute)
	expired := now
	cases := map[string]struct {
		stored facts
		want   State
	}{
		"no certificate, live token":                       {facts{tokenExpiresAt: live}, StateAwaitingEnrollment},
		"no certificate, expired token":                    {facts{tokenExpiresAt: expired}, StateTokenExpired},
		"no certificate, rejected token":                   {facts{tokenExpiresAt: live, tokenRejected: true}, StateTokenRejected},
		"no certificate, rejected and since expired token": {facts{tokenExpiresAt: expired, tokenRejected: true}, StateTokenRejected},
		"no certificate, live token, certificate rejected": {
			facts{tokenExpiresAt: live, connection: ConnectionCertificateRejected}, StateCertificateRejected,
		},
		// m1/agent-update AC-1: an incompatible agent shows on any machine
		// that is dialed, but an expired or rejected token is shown first.
		"no certificate, live token, incompatible": {
			facts{tokenExpiresAt: live, connection: ConnectionIncompatible}, StateIncompatible,
		},
		"no certificate, expired token, incompatible": {
			facts{tokenExpiresAt: expired, connection: ConnectionIncompatible}, StateTokenExpired,
		},
		"no certificate, rejected token, incompatible": {
			facts{tokenExpiresAt: live, tokenRejected: true, connection: ConnectionIncompatible}, StateTokenRejected,
		},
		"unseen certificate, expired token, incompatible": {
			facts{hasCertificate: true, tokenExpiresAt: expired, connection: ConnectionIncompatible}, StateIncompatible,
		},
		// Ruled: a certificate no agent has presented doesn't make a machine
		// enrolled. It is still dialed, so it awaits enrollment whatever its
		// token's expiry, until its token is rejected.
		"unseen certificate, expired token":  {facts{hasCertificate: true, tokenExpiresAt: expired}, StateAwaitingEnrollment},
		"unseen certificate, live token":     {facts{hasCertificate: true, tokenExpiresAt: live}, StateAwaitingEnrollment},
		"unseen certificate, rejected token": {facts{hasCertificate: true, tokenExpiresAt: expired, tokenRejected: true}, StateTokenRejected},
		"enrolled, not connected":            {facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired}, StateDown},
		"enrolled, not connected, new token out": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: live}, StateDown,
		},
		// AC-17 (settled: up is a third connection status): a connection
		// alone is still down; an answered heartbeat makes the machine up.
		"enrolled, connected, no heartbeat answered": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, connection: ConnectionEstablished}, StateDown,
		},
		"enrolled, heartbeats answered": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, connection: ConnectionUp}, StateUp,
		},
		"enrolled, heartbeats answered, new token out": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: live, connection: ConnectionUp}, StateUp,
		},
		"enrolled, heartbeats answered, a rejection stored": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, tokenRejected: true, connection: ConnectionUp}, StateUp,
		},
		"enrolled, certificate rejected": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, connection: ConnectionCertificateRejected},
			StateCertificateRejected,
		},
		"enrolled, certificate expired": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, connection: ConnectionCertificateExpired},
			StateCertificateExpired,
		},
		"enrolled, incompatible": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, connection: ConnectionIncompatible}, StateIncompatible,
		},
		"enrolled, incompatible, a rejection stored": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, tokenRejected: true, connection: ConnectionIncompatible},
			StateIncompatible,
		},
	}
	for name, stateCase := range cases {
		if got := stateOf(stateCase.stored, now); got != stateCase.want {
			test.Errorf("%s: state %s, want %s", name, got, stateCase.want)
		}
	}
}

// m1/host-screens task h ("The hub says what became of the token"): every
// combination of what is stored about a token. A rejection comes first, as in
// the state; a used token stays used once its time is over.
func TestTokenStateOf(test *testing.T) {
	now := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
	live, expired := now.Add(time.Millisecond), now
	cases := map[string]struct {
		stored facts
		want   TokenState
	}{
		"live":                    {facts{tokenExpiresAt: live}, TokenUsable},
		"at its expiry":           {facts{tokenExpiresAt: expired}, TokenExpired},
		"used":                    {facts{tokenExpiresAt: live, tokenUsed: true}, TokenUsed},
		"used, and since expired": {facts{tokenExpiresAt: expired, tokenUsed: true}, TokenUsed},
		"rejected":                {facts{tokenExpiresAt: live, tokenRejected: true}, TokenRejected},
		"rejected after its use":  {facts{tokenExpiresAt: live, tokenUsed: true, tokenRejected: true}, TokenRejected},
		"rejected, since expired": {facts{tokenExpiresAt: expired, tokenRejected: true}, TokenRejected},
		// On an enrolled machine that is up, which has no condition about it.
		"new and live on an enrolled machine": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: live, connection: ConnectionUp}, TokenUsable,
		},
		"new and expired on an enrolled machine": {
			facts{hasCertificate: true, certificatePresented: true, tokenExpiresAt: expired, connection: ConnectionUp}, TokenExpired,
		},
	}
	for name, tokenCase := range cases {
		if got := tokenCase.stored.tokenState(now); got != tokenCase.want {
			test.Errorf("%s: token state %s, want %s", name, got, tokenCase.want)
		}
	}
}

// m1/host-screens task h: List and Get carry the token's state as it is at the
// read, for a machine that waits for its agent and one that is up alike.
func TestListCarriesTheTokenState(test *testing.T) {
	registry := newTestRegistry(test)
	waitingID := registry.mustRegister(test, "new.example", 7475, "New").MachineID
	upID := registry.mustEnroll(test, "Up")
	checkTokenState := func(when, machineID string, want TokenState) {
		test.Helper()
		if machine := registry.machineNow(test, machineID); machine.TokenState != want {
			test.Errorf("%s: token state %s, want %s", when, machine.TokenState, want)
		}
		for _, listed := range registry.mustList(test) {
			if listed.ID == machineID && listed.TokenState != want {
				test.Errorf("%s: listed with token state %s, want %s", when, listed.TokenState, want)
			}
		}
	}

	checkTokenState("at registration", waitingID, TokenUsable)
	checkTokenState("enrolled", upID, TokenUsed)
	if _, issueError := registry.IssueToken(context.Background(), upID, PlatformLinux, testCaller); issueError != nil {
		test.Fatal(issueError)
	}
	checkTokenState("up, with a new token", upID, TokenUsable)
	registry.clock.advance(15 * time.Minute)
	checkTokenState("at expiry", waitingID, TokenExpired)
	checkTokenState("up, at the new token's expiry", upID, TokenExpired)
	registry.execute(test, "UPDATE machines SET token_rejected_at = 1 WHERE id = ?", waitingID)
	checkTokenState("rejected", waitingID, TokenRejected)
}

// AC-6, AC-13 (settled: machine state is computed): List decides the state
// from the machine's row, its current certificate and what the dialer last
// saw, and a new token clears a rejection.
func TestListComputesTheStateFromTheCertificateRejectionAndConnection(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	checkState := func(when string, wantState State) {
		test.Helper()
		if listed := registry.mustList(test); len(listed) != 1 || listed[0].State != wantState {
			test.Errorf("%s: listed %+v, want state %s", when, listed, wantState)
		}
	}

	registry.execute(test, "UPDATE machines SET token_rejected_at = 1 WHERE id = ?", registered.MachineID)
	checkState("with a stored rejection", StateTokenRejected)
	if _, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller); issueError != nil {
		test.Fatal(issueError)
	}
	checkState("after a new token", StateAwaitingEnrollment)

	// A certificate in another role isn't an enrollment.
	registry.execute(test, "INSERT INTO agent_cas (id, algorithm, certificate, created_at) VALUES ('ca', 'ed25519', x'00', '')")
	insertCertificate := `
		INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id)
		VALUES (?, ?, x'00', '', '', 0, 0, 'ca')`
	registry.execute(test, insertCertificate, registered.MachineID, "other")
	checkState("with a certificate that isn't current", StateAwaitingEnrollment)
	registry.execute(test, insertCertificate, registered.MachineID, "current")
	checkState("with a current certificate no agent has presented", StateAwaitingEnrollment)
	registry.execute(test, "UPDATE machines SET token_rejected_at = 1 WHERE id = ?", registered.MachineID)
	checkState("with an unpresented certificate and a rejected token", StateTokenRejected)
	registry.execute(test, "UPDATE machines SET token_rejected_at = NULL WHERE id = ?", registered.MachineID)
	registry.execute(test, "UPDATE agent_certificates SET first_presented_at = 1 WHERE role = 'current'")
	checkState("with a current certificate the agent has presented", StateDown)
	registry.clock.advance(24 * time.Hour)
	checkState("with a current certificate, long after the token expired", StateDown)
	registry.dialer.connections[registered.MachineID] = ConnectionCertificateRejected
	checkState("when the dialer saw another certificate", StateCertificateRejected)
	registry.dialer.connections[registered.MachineID] = ConnectionCertificateExpired
	checkState("when the dialer saw the certificate expired", StateCertificateExpired)
	registry.dialer.connections[registered.MachineID] = ConnectionEstablished
	checkState("when the dialer is connected", StateDown)
	// AC-17: up once the agent answers heartbeats.
	registry.dialer.connections[registered.MachineID] = ConnectionUp
	checkState("when the agent answers heartbeats", StateUp)
}

// presentCurrentCertificate stores a current certificate for the machine
// that its agent has presented: the machine is enrolled.
func (registry testRegistry) presentCurrentCertificate(test *testing.T, machineID string) {
	test.Helper()
	registry.execute(test, "INSERT OR IGNORE INTO agent_cas (id, algorithm, certificate, created_at) VALUES ('ca', 'ed25519', x'00', '')")
	registry.execute(test, `
		INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id, first_presented_at)
		VALUES (?, 'current', x'00', '', '', 0, 0, 'ca', 1)`, machineID)
}

// AC-17 (settled for the machine-list fix): a machine listed up always has
// its last seen. The fake dialer, when asked for its statuses, first records
// a last seen and turns the machine up, as the hub does for an answered
// heartbeat. Rows read before the statuses would miss that last seen and
// list the machine up and never seen.
func TestListNeverShowsAMachineUpWithoutItsLastSeen(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	registry.presentCurrentCertificate(test, registered.MachineID)
	answeredAt := registry.clock.current
	registry.dialer.beforeSnapshot = func() {
		registry.execute(test, "UPDATE machines SET last_seen_at = ? WHERE id = ?", answeredAt.UnixMilli(), registered.MachineID)
		registry.dialer.connections[registered.MachineID] = ConnectionUp
	}

	listed := registry.mustList(test)
	if len(listed) != 1 || listed[0].State != StateUp || listed[0].LastSeen == nil || !listed[0].LastSeen.Equal(answeredAt) {
		test.Errorf("listed %+v, want the machine up and last seen at %v", listed, answeredAt)
	}
}

// AC-17 (settled for the machine-list fix): a machine registered after the
// dialer's statuses were taken isn't in them, and is listed with no
// connection, even if the dialer has reached it since: its rows are listed,
// with the status from that one snapshot.
func TestListCountsAMachineMissingFromTheStatusesAsNotConnected(test *testing.T) {
	registry := newTestRegistry(test)
	registry.dialer.afterSnapshot = func() {
		registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
		registry.presentCurrentCertificate(test, registered.MachineID)
		registry.dialer.connections[registered.MachineID] = ConnectionUp
	}

	if listed := registry.mustList(test); len(listed) != 1 || listed[0].State != StateDown {
		test.Errorf("listed %+v, want the machine registered after the snapshot, down", listed)
	}
}

// AC-7 of m1/metrics-store: a machine of whose metrics everything was stored
// is listed with empty counts, not with none.
func TestListHasEmptyMetricCountsForAMachineWithoutAny(test *testing.T) {
	registry := newTestRegistry(test)
	registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	counts := registry.mustList(test)[0].MetricCounts
	if counts.RejectedBatches == nil || counts.DroppedSamples == nil || len(counts.RejectedBatches)+len(counts.DroppedSamples) != 0 {
		test.Errorf("metric counts %#v, want two empty maps", counts)
	}
}

// AC-12, AC-13 (settled: the dialer's wake-up): the registry wakes the
// dialer for a machine once it is registered and once it has a new token,
// after the commit, and not when nothing was stored.
func TestRegistryWakesTheDialerAfterACommit(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	if wokenMachineIDs := registry.dialer.wokenMachineIDs; len(wokenMachineIDs) != 1 || wokenMachineIDs[0] != registered.MachineID {
		test.Fatalf("woken after a registration: %v, want the new machine", wokenMachineIDs)
	}
	if _, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller); issueError != nil {
		test.Fatal(issueError)
	}
	if wokenMachineIDs := registry.dialer.wokenMachineIDs; len(wokenMachineIDs) != 2 || wokenMachineIDs[1] != registered.MachineID {
		test.Fatalf("woken after a new token: %v, want the machine again", wokenMachineIDs)
	}

	_, duplicateError := registry.Register(context.Background(), Registration{Address: "nas.example.com", Port: 7475, DisplayName: "NAS", Platform: PlatformDocker}, testCaller)
	_, unknownError := registry.IssueToken(context.Background(), strings.Repeat("a", 26), PlatformDocker, testCaller)
	if duplicateError == nil || unknownError == nil {
		test.Fatalf("a duplicate registration returned %v and a token for an unknown machine %v, want errors", duplicateError, unknownError)
	}
	if wokenMachineIDs := registry.dialer.wokenMachineIDs; len(wokenMachineIDs) != 2 {
		test.Errorf("woken after two refused requests: %v, want nothing more", wokenMachineIDs)
	}
}

// AC-13 (ruled: a superseded token isn't a rejection): issuing a token
// keeps the hash of the token it replaces, and only that one, so the dialer
// can tell an agent that still holds it.
func TestIssueTokenKeepsThePreviousTokensHash(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	previousHash := func() []byte {
		test.Helper()
		var hash []byte
		scanError := registry.mainDatabase.QueryRowContext(context.Background(),
			"SELECT previous_token_hash FROM machines WHERE id = ?", registered.MachineID).Scan(&hash)
		if scanError != nil {
			test.Fatal(scanError)
		}
		return hash
	}
	if hash := previousHash(); hash != nil {
		test.Errorf("previous token hash after registration = %x, want none", hash)
	}
	firstHash, _, _ := registry.storedToken(test, registered.MachineID)
	if _, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller); issueError != nil {
		test.Fatal(issueError)
	}
	if hash := previousHash(); !bytes.Equal(hash, firstHash) {
		test.Error("the first token's hash wasn't kept as the previous one")
	}
	secondHash, _, _ := registry.storedToken(test, registered.MachineID)
	if _, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformDocker, testCaller); issueError != nil {
		test.Fatal(issueError)
	}
	if hash := previousHash(); !bytes.Equal(hash, secondHash) {
		test.Error("the second token's hash didn't replace the first as the previous one")
	}
}

// Spec m1/install-bundles, AC-2: a machine keeps the platform its newest
// token was issued for, and one from before platforms were kept has none. A
// token comes with the port the machine is registered with, for its bundle.
func TestMachinesKeepThePlatformOfTheirNewestToken(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7480, "NAS")
	if listed := registry.mustList(test); listed[0].Platform != PlatformDocker || registered.Port != 7480 {
		test.Errorf("registered with port %d and listed %+v, want port 7480 and platform docker", registered.Port, listed[0])
	}

	registry.execute(test, "UPDATE machines SET platform = NULL")
	if listed := registry.mustList(test); listed[0].Platform != "" {
		test.Errorf("listed platform %q, want none", listed[0].Platform)
	}
	issued, issueError := registry.IssueToken(context.Background(), registered.MachineID, PlatformLinux, testCaller)
	if issueError != nil {
		test.Fatal(issueError)
	}
	if listed := registry.mustList(test); listed[0].Platform != PlatformLinux || issued.Port != 7480 {
		test.Errorf("issued with port %d and listed %+v, want port 7480 and platform linux", issued.Port, listed[0])
	}
}

// Spec m1/install-bundles, AC-2: a token for an unknown platform is refused,
// and the machine's token stays the one it had.
func TestIssueTokenRefusesAnUnknownPlatform(test *testing.T) {
	registry := newTestRegistry(test)
	registered := registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	hashBefore, _, _ := registry.storedToken(test, registered.MachineID)
	for _, platform := range []Platform{"", "Docker", "plan9"} {
		_, issueError := registry.IssueToken(context.Background(), registered.MachineID, platform, testCaller)
		invalid, isInvalid := errors.AsType[*InvalidInputError](issueError)
		if !isInvalid || len(invalid.Fields) != 1 || invalid.Fields[0].Field != FieldPlatform || invalid.Fields[0].Detail == "" {
			test.Errorf("IssueToken for platform %q returned %v, want an *InvalidInputError naming the platform", platform, issueError)
		}
	}
	if hashAfter, _, _ := registry.storedToken(test, registered.MachineID); !bytes.Equal(hashAfter, hashBefore) {
		test.Error("a refused request replaced the token")
	}
	if records := registry.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the registration's", len(records))
	}
}
