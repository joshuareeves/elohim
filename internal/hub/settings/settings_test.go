package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

const testSourceIP = "192.0.2.7"

// testCaller is whose requests these tests carry out.
var testCaller = audit.Caller{UserID: "mapleid", Username: "maple", SessionID: "maplesessionid", SourceIP: testSourceIP}

// testStore is a store over a migrated elohim.db and audit.db in a fresh
// directory, with the channel it signals.
type testStore struct {
	*Store
	auditLog             *audit.Log
	fetchSettingsChanged chan struct{}
}

func newTestStore(test *testing.T) testStore {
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
	auditLog := audit.New(auditDatabase)
	fetchSettingsChanged := make(chan struct{}, 1)
	return testStore{
		Store: NewStore(mainDatabase, auditLog, Addresses{}, fetchSettingsChanged), auditLog: auditLog, fetchSettingsChanged: fetchSettingsChanged,
	}
}

func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Errorf("closing %s: %v", path, closeError)
		}
	})
	return pool
}

func (store testStore) mustGet(test *testing.T) Values {
	test.Helper()
	values, getError := store.Get(context.Background())
	if getError != nil {
		test.Fatal(getError)
	}
	return values
}

func (store testStore) mustUpdate(test *testing.T, update Update) Values {
	test.Helper()
	values, updateError := store.Update(context.Background(), update, nil, testCaller)
	if updateError != nil {
		test.Fatal(updateError)
	}
	return values
}

func (store testStore) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := store.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	return records
}

// signalled reports whether the store signalled a change of what the release
// fetcher reads, consuming the signal.
func (store testStore) signalled() bool {
	select {
	case <-store.fetchSettingsChanged:
		return true
	default:
		return false
	}
}

// Spec m1/module-sdk, AC-13: an update without the modules to disable can do
// anything but turn developer mode off, which is refused before anything of the
// update is stored or audited.
func TestDeveloperModeIsNotTurnedOffWithoutItsModules(test *testing.T) {
	store := newTestStore(test)
	// Off already, so nothing is to be disabled.
	store.mustUpdate(test, Update{DeveloperMode: new(false)})
	store.mustUpdate(test, Update{DeveloperMode: new(true)})
	before := store.mustUpdate(test, Update{HubAddress: set("192.0.2.1")})
	auditedBefore := len(store.auditRecords(test))

	_, updateError := store.Update(context.Background(), Update{DeveloperMode: new(false), HubAddress: set("192.0.2.2")}, nil, testCaller)
	if updateError == nil {
		test.Error("developer mode was turned off without its modules, want an error")
	}
	if after := store.mustGet(test); !reflect.DeepEqual(after, before) {
		test.Errorf("settings %+v after the refused update, want %+v", after, before)
	}
	if audited := len(store.auditRecords(test)); audited != auditedBefore {
		test.Errorf("%d audit entries after the refused update, want %d", audited, auditedBefore)
	}
}

func set(value string) *Change { return &Change{Value: value} }

// Spec m1/install-bundles, AC-4, and m2/release-workflow, AC-11: a stored release
// files URL that today's rules refuse counts as nothing entered, for readers and in
// an update's result. It stays stored until it's cleared or replaced, which is
// audited with what was stored, also if the value in effect stays the same. Only a
// change of that one signals the fetcher.
func TestAStoredReleaseFilesURLOutsideTheRulesIsMissing(test *testing.T) {
	const refusedURL = "https://example.com/$(reboot)"
	const newURL = "https://example.com/releases"
	for name, testCase := range map[string]struct {
		defaults   Addresses
		change     *Change
		wantURL    string
		wantStored string
		wantSignal bool
	}{
		"cleared without a default":          {Addresses{}, &Change{ClearsValue: true}, "", "", false},
		"cleared with a default":             {olderAddresses, &Change{ClearsValue: true}, olderAddresses.ReleaseFilesURL, "", false},
		"replaced by the default":            {olderAddresses, set(olderAddresses.ReleaseFilesURL), olderAddresses.ReleaseFilesURL, "", false},
		"replaced by another, no default":    {Addresses{}, set(newURL), newURL, newURL, true},
		"replaced by another than a default": {olderAddresses, set(newURL), newURL, newURL, true},
	} {
		test.Run(name, func(test *testing.T) {
			store := newTestStore(test).withDefaults(testCase.defaults)
			if _, storeError := store.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET release_files_url = ?", refusedURL); storeError != nil {
				test.Fatal(storeError)
			}
			if inEffect := store.mustGet(test).ReleaseFilesURL; inEffect != testCase.defaults.ReleaseFilesURL {
				test.Errorf("Get returned the release files URL %q, want the default %q", inEffect, testCase.defaults.ReleaseFilesURL)
			}
			if updated := store.mustUpdate(test, Update{HubAddress: set("192.0.2.10")}); updated.ReleaseFilesURL != testCase.defaults.ReleaseFilesURL {
				test.Errorf("Update returned the release files URL %q, want the default %q", updated.ReleaseFilesURL, testCase.defaults.ReleaseFilesURL)
			}
			if stored := store.storedAddresses(test).ReleaseFilesURL; stored != refusedURL {
				test.Errorf("after a change of the hub address %q is stored, want it left as it was", stored)
			}

			if updated := store.mustUpdate(test, Update{ReleaseFilesURL: testCase.change}); updated.ReleaseFilesURL != testCase.wantURL {
				test.Errorf("Update returned the release files URL %q, want %q", updated.ReleaseFilesURL, testCase.wantURL)
			}
			if stored := store.storedAddresses(test).ReleaseFilesURL; stored != testCase.wantStored {
				test.Errorf("%q is stored, want %q", stored, testCase.wantStored)
			}
			if hasSignalled := store.signalled(); hasSignalled != testCase.wantSignal {
				test.Errorf("signalled %t, want %t", hasSignalled, testCase.wantSignal)
			}
			records := store.auditRecords(test)
			if len(records) != 2 || records[1].TargetID != "releaseFilesUrl" || records[1].Details["old"] != refusedURL ||
				records[1].Details["new"] != nullUnlessSet(testCase.wantURL) {
				test.Errorf("audited %+v, want the hub address and then the release files URL, from the refused one to %q", records, testCase.wantURL)
			}
		})
	}
}

// Spec m1/install-bundles, AC-1: the hub address is one IP address, stored in
// canonical form.
func TestHubAddressRules(test *testing.T) {
	for input, wantStored := range map[string]string{
		"192.168.1.10":         "192.168.1.10",
		"127.0.0.1":            "127.0.0.1",
		"::1":                  "::1",
		"2001:DB8:0:0:0:0:0:1": "2001:db8::1",
		"fe80::1":              "fe80::1",
		"::ffff:192.168.1.10":  "192.168.1.10",
	} {
		if normalized, detail := normalizeHubAddress(input); detail != "" || normalized != wantStored {
			test.Errorf("%q gives %q with detail %q, want %q", input, normalized, detail, wantStored)
		}
	}
	for _, refused := range []string{
		"", "hub.example.com", "localhost", "192.168.1", "192.168.1.010", "192.168.1.10:8080", "[::1]", "192.168.1.0/24", " 192.168.1.10",
		"192.168.1.10,192.168.1.11", "0.0.0.0", "::", "::ffff:0.0.0.0", "224.0.0.1", "ff02::1", "fe80::1%eth0", "::ffff:192.168.1.10%eth0",
	} {
		if _, detail := normalizeHubAddress(refused); detail != hubAddressDetail {
			test.Errorf("%q gives detail %q, want it refused", refused, detail)
		}
	}
}

// Spec m1/install-bundles, AC-1: the hub address is stored, cleared and
// audited like the other settings, and an invalid one changes nothing.
func TestUpdateStoresAndAuditsTheHubAddress(test *testing.T) {
	store := newTestStore(test)
	want := DefaultValues()
	want.HubAddress = "2001:db8::1"
	if updated := store.mustUpdate(test, Update{HubAddress: set("2001:DB8::1")}); !reflect.DeepEqual(updated, want) || !reflect.DeepEqual(store.mustGet(test), want) {
		test.Errorf("Update returned %+v and Get %+v, want %+v", updated, store.mustGet(test), want)
	}
	_, updateError := store.Update(context.Background(), Update{HubAddress: set("hub.example.com")}, nil, testCaller)
	invalid, isInvalid := errors.AsType[*InvalidUpdateError](updateError)
	if !isInvalid || len(invalid.Fields) != 1 || invalid.Fields[0].Name != NameHubAddress || !reflect.DeepEqual(store.mustGet(test), want) {
		test.Errorf("Update to a name returned %v and left %+v, want the hub address refused and unchanged", updateError, store.mustGet(test))
	}
	if cleared := store.mustUpdate(test, Update{HubAddress: &Change{ClearsValue: true}}); !reflect.DeepEqual(cleared, DefaultValues()) {
		test.Errorf("after a clear, Update returned %+v, want no hub address", cleared)
	}

	records := store.auditRecords(test)
	if len(records) != 2 {
		test.Fatalf("%d audit entries, want 2", len(records))
	}
	for recordIndex, wantDetails := range []map[string]any{{"old": nil, "new": "2001:db8::1"}, {"old": "2001:db8::1", "new": nil}} {
		record := records[recordIndex]
		if record.Action != "setting.changed" || record.TargetID != "hubAddress" || !reflect.DeepEqual(record.Details, wantDetails) {
			test.Errorf("audit entry %d is %+v, want setting.changed on hubAddress with %v", recordIndex, record, wantDetails)
		}
	}
}

// AC-7: settings start empty, are stored in normalised form, and a clear
// removes a value.
func TestUpdateStoresAndClearsSettings(test *testing.T) {
	store := newTestStore(test)
	if values := store.mustGet(test); !reflect.DeepEqual(values, DefaultValues()) {
		test.Fatalf("new settings %+v, want %+v", values, DefaultValues())
	}

	updated := store.mustUpdate(test, Update{
		ReleaseFilesURL:      set("https://github.com/owner/elohim/releases/download/"),
		AgentImageRepository: set("ghcr.io/owner/elohim-agent"),
	})
	want := DefaultValues()
	want.ReleaseFilesURL = "https://github.com/owner/elohim/releases/download"
	want.AgentImageRepository = "ghcr.io/owner/elohim-agent"
	if !reflect.DeepEqual(updated, want) || !reflect.DeepEqual(store.mustGet(test), want) {
		test.Errorf("Update returned %+v and Get %+v, want %+v", updated, store.mustGet(test), want)
	}

	// A nil field is left as it is.
	cleared := store.mustUpdate(test, Update{AgentImageRepository: &Change{ClearsValue: true}})
	want.AgentImageRepository = ""
	if !reflect.DeepEqual(cleared, want) || !reflect.DeepEqual(store.mustGet(test), want) {
		test.Errorf("after a clear, Update returned %+v and Get %+v, want %+v", cleared, store.mustGet(test), want)
	}
}

// AC-7: an update with any invalid value changes nothing, and names each
// invalid field in order.
func TestUpdateWithAnInvalidValueChangesNothing(test *testing.T) {
	store := newTestStore(test)
	before := store.mustUpdate(test, Update{ReleaseFilesURL: set("https://example.com/releases")})
	<-store.fetchSettingsChanged

	_, updateError := store.Update(context.Background(), Update{
		ReleaseFilesURL:      set("http://example.com/other"),
		AgentImageRepository: set("owner/elohim-agent:latest"),
	}, nil, testCaller)
	invalid, isInvalid := errors.AsType[*InvalidUpdateError](updateError)
	if !isInvalid {
		test.Fatalf("Update returned %v, want an *InvalidUpdateError", updateError)
	}
	names := make([]Name, 0, len(invalid.Fields))
	for _, field := range invalid.Fields {
		names = append(names, field.Name)
		if field.Detail == "" || strings.Contains(field.Detail, "example.com") {
			test.Errorf("%s detail %q, want one that doesn't quote the input", field.Name, field.Detail)
		}
	}
	if !reflect.DeepEqual(names, []Name{NameReleaseFilesURL, NameAgentImageRepository}) {
		test.Errorf("invalid fields %v, want both, in order", names)
	}

	// One valid and one invalid value: the valid one isn't applied either.
	_, mixedError := store.Update(context.Background(), Update{
		ReleaseFilesURL:      set("https://example.com/other"),
		AgentImageRepository: set("not a repository"),
	}, nil, testCaller)
	if _, isInvalid := errors.AsType[*InvalidUpdateError](mixedError); !isInvalid {
		test.Fatalf("Update returned %v, want an *InvalidUpdateError", mixedError)
	}
	if after := store.mustGet(test); !reflect.DeepEqual(after, before) {
		test.Errorf("settings %+v after invalid updates, want them unchanged at %+v", after, before)
	}
	if store.signalled() {
		test.Error("an invalid update signalled a release files URL change")
	}
	if records := store.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the first, valid update's", len(records))
	}
}

// AC-7: each changed setting is audited with its old and new values, as
// the anonymous caller from its source IP; an unchanged value isn't.
func TestUpdateAuditsEachChangedSetting(test *testing.T) {
	store := newTestStore(test)
	store.mustUpdate(test, Update{ReleaseFilesURL: set("https://example.com/releases")})
	store.mustUpdate(test, Update{
		// The stored form is unchanged, so this isn't a change.
		ReleaseFilesURL:      set("https://example.com/releases/"),
		AgentImageRepository: set("ghcr.io/owner/elohim-agent"),
	})
	store.mustUpdate(test, Update{ReleaseFilesURL: &Change{ClearsValue: true}, AgentImageRepository: set("ghcr.io/owner/elohim-agent")})
	// Clearing what has no value changes nothing.
	store.mustUpdate(test, Update{ReleaseFilesURL: &Change{ClearsValue: true}})

	type audited struct {
		target             string
		oldValue, newValue any
	}
	records := store.auditRecords(test)
	got := make([]audited, 0, len(records))
	for _, record := range records {
		if record.Action != "setting.changed" || record.ActorType != audit.ActorUser || record.ActorID != testCaller.UserID ||
			record.SessionID != testCaller.SessionID || record.SourceIP != testSourceIP ||
			record.TargetType != "setting" || record.Result != audit.ResultSuccess {
			test.Errorf("audit record %+v, want setting.changed by %+v", record, testCaller)
		}
		got = append(got, audited{target: record.TargetID, oldValue: record.Details["old"], newValue: record.Details["new"]})
	}
	want := []audited{
		{target: "releaseFilesUrl", oldValue: nil, newValue: "https://example.com/releases"},
		{target: "agentImageRepository", oldValue: nil, newValue: "ghcr.io/owner/elohim-agent"},
		{target: "releaseFilesUrl", oldValue: "https://example.com/releases", newValue: nil},
	}
	if !reflect.DeepEqual(got, want) {
		test.Errorf("audited %+v, want %+v", got, want)
	}
}

// AC-8: changing the release files URL signals the fetcher; changing only
// the agent image repository, or setting the URL it already has, doesn't.
func TestUpdateSignalsReleaseFilesURLChanges(test *testing.T) {
	store := newTestStore(test)
	store.mustUpdate(test, Update{ReleaseFilesURL: set("https://example.com/releases")})
	if !store.signalled() {
		test.Error("setting the release files URL didn't signal")
	}
	store.mustUpdate(test, Update{ReleaseFilesURL: set("https://example.com/releases")})
	store.mustUpdate(test, Update{AgentImageRepository: set("ghcr.io/owner/elohim-agent")})
	if store.signalled() {
		test.Error("an update that left the release files URL as it was signalled")
	}

	// Two changes before the fetcher reads leave one signal, and neither
	// update waits for the reader.
	store.mustUpdate(test, Update{ReleaseFilesURL: set("https://example.com/one")})
	store.mustUpdate(test, Update{ReleaseFilesURL: set("https://example.com/two")})
	if !store.signalled() || store.signalled() {
		test.Error("two changes didn't leave exactly one signal")
	}
}

func setServers(servers ...string) *ServersChange { return &ServersChange{Servers: servers} }

// Spec m1/agent-update, AC-13: a list of redirect servers has at most 10
// entries, each of them a server; another one changes nothing.
//
// Also m2/accounts-and-sessions, AC-18: what's wrong is said by the number of
// the first wrong entry, which is never quoted.
func TestRedirectServerRules(test *testing.T) {
	store := newTestStore(test)
	tenServers := make([]string, 0, 10)
	for index := range 10 {
		tenServers = append(tenServers, fmt.Sprintf("assets%d.example.com", index))
	}
	if updated := store.mustUpdate(test, Update{ReleaseRedirectServers: setServers(tenServers...)}); !slices.Equal(updated.ReleaseRedirectServers, tenServers) {
		test.Errorf("10 servers are stored as %q, want them as they are", updated.ReleaseRedirectServers)
	}
	const tooManyDetail = "Must be a list of at most 10 servers."
	for name, testCase := range map[string]struct {
		refused    []string
		wantDetail string
	}{
		"11 servers":                     {append(slices.Clone(tenServers), "assets10.example.com"), tooManyDetail},
		"one that isn't a server":        {[]string{"assets.example.com", "*.example.com"}, "Entry 2 isn't a server."},
		"one with a path":                {[]string{"assets.example.com/releases"}, "Entry 1 isn't a server."},
		"an empty text":                  {[]string{""}, "Entry 1 isn't a server."},
		"more than 10 with repetitions":  {slices.Repeat([]string{"assets.example.com"}, 11), tooManyDetail},
		"a wrong one after a repetition": {[]string{"assets.example.com", "assets.example.com", "*.example.com", "a b"}, "Entry 3 isn't a server."},
	} {
		_, updateError := store.Update(context.Background(), Update{ReleaseRedirectServers: setServers(testCase.refused...)}, nil, testCaller)
		if names := invalidNames(test, updateError); !slices.Equal(names, []Name{NameReleaseRedirectServers}) {
			test.Errorf("%s: refused %v, want the redirect servers", name, names)
			continue
		}
		invalid, _ := errors.AsType[*InvalidUpdateError](updateError)
		if detail := invalid.Fields[0].Detail; !strings.HasPrefix(detail, testCase.wantDetail) || strings.Contains(detail, "assets") || strings.Contains(detail, "*") {
			test.Errorf("%s: the detail is %q, want it to begin with %q and to quote no entry", name, detail, testCase.wantDetail)
		}
	}
	if stored := store.mustGet(test).ReleaseRedirectServers; !slices.Equal(stored, tenServers) {
		test.Errorf("after refused changes the servers are %q, want them unchanged", stored)
	}
}

// Spec m1/agent-update, AC-13: a change of the redirect servers signals the
// fetcher and is stored, and what leaves them as they were does neither.
func TestUpdateSignalsRedirectServerChanges(test *testing.T) {
	store := newTestStore(test)
	for _, step := range []struct {
		name       string
		change     *ServersChange
		wantSignal bool
		// wantStored is the column's text, "" for NULL.
		wantStored string
	}{
		{"the default, cleared", &ServersChange{SetsDefault: true}, false, ""},
		{"another server", setServers("assets.example.com"), true, `["assets.example.com"]`},
		{"the same, spelled differently", setServers("ASSETS.example.com:443"), false, `["assets.example.com"]`},
		{"none", setServers(), true, "[]"},
		// So that this hub, too, gets the default of a later version.
		{"the default, written out", setServers(DefaultValues().ReleaseRedirectServers...), true, ""},
	} {
		store.mustUpdate(test, Update{ReleaseRedirectServers: step.change})
		if hasSignalled := store.signalled(); hasSignalled != step.wantSignal {
			test.Errorf("%s: signalled %t, want %t", step.name, hasSignalled, step.wantSignal)
		}
		var stored sql.NullString
		scanError := store.mainDatabase.QueryRowContext(context.Background(), "SELECT release_redirect_servers FROM settings").Scan(&stored)
		if scanError != nil {
			test.Fatal(scanError)
		}
		if stored.String != step.wantStored || stored.Valid != (step.wantStored != "") {
			test.Errorf("%s: stored %+v, want %q", step.name, stored, step.wantStored)
		}
	}
}

// Spec m2/backup, decision "The metric history": it's in a backup unless that was turned off, which is
// stored and audited like the other settings.
func TestTheMetricHistoryIsInABackupByDefault(test *testing.T) {
	store := newTestStore(test)
	if !DefaultValues().BackupIncludesMetricHistory || !store.mustGet(test).BackupIncludesMetricHistory {
		test.Error("the metric history isn't in a backup by default")
	}
	for _, isIncluded := range []bool{false, false, true} {
		want := DefaultValues()
		want.BackupIncludesMetricHistory = isIncluded
		if updated := store.mustUpdate(test, Update{BackupIncludesMetricHistory: new(isIncluded)}); !reflect.DeepEqual(updated, want) || !reflect.DeepEqual(store.mustGet(test), want) {
			test.Errorf("Update returned %+v and Get %+v, want %+v", updated, store.mustGet(test), want)
		}
	}
	records := store.auditRecords(test)
	if len(records) != 2 {
		test.Fatalf("%d audit entries, want one for each change", len(records))
	}
	for recordIndex, wantDetails := range []map[string]any{{"old": true, "new": false}, {"old": false, "new": true}} {
		record := records[recordIndex]
		if record.Action != "setting.changed" || record.TargetID != "backupIncludesMetricHistory" || !reflect.DeepEqual(record.Details, wantDetails) {
			test.Errorf("audit entry %d is %+v, want setting.changed on backupIncludesMetricHistory with %v", recordIndex, record, wantDetails)
		}
	}
}
