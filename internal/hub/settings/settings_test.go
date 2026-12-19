package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

const testSourceIP = "192.0.2.7"

// testStore is a store over a migrated elohim.db and audit.db in a fresh
// directory, with the channel it signals.
type testStore struct {
	*Store
	auditLog               *audit.Log
	releaseFilesURLChanged chan struct{}
}

func newTestStore(test *testing.T) testStore {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	logger := slog.New(slog.DiscardHandler)
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), filepath.Join(directory, "snapshots"), logger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	auditLog := audit.New(auditDatabase)
	releaseFilesURLChanged := make(chan struct{}, 1)
	return testStore{
		Store: NewStore(mainDatabase, auditLog, releaseFilesURLChanged), auditLog: auditLog, releaseFilesURLChanged: releaseFilesURLChanged,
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
	values, updateError := store.Update(context.Background(), update, testSourceIP)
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

// signalled reports whether the store signalled a release files URL change,
// consuming the signal.
func (store testStore) signalled() bool {
	select {
	case <-store.releaseFilesURLChanged:
		return true
	default:
		return false
	}
}

func set(value string) *Change { return &Change{Value: value} }

// AC-7: a valid release files URL is accepted, in stored form, which never
// ends in a slash.
func TestReleaseFilesURLAcceptsHTTPSURLs(test *testing.T) {
	for _, accepted := range []struct{ input, stored string }{
		{"https://github.com/owner/elohim/releases/download", "https://github.com/owner/elohim/releases/download"},
		{"https://github.com/owner/elohim/releases/download/", "https://github.com/owner/elohim/releases/download"},
		{"https://example.com/releases//", "https://example.com/releases"},
		{"https://example.com///", "https://example.com"},
		{"https://releases.lab.internal", "https://releases.lab.internal"},
		{"https://127.0.0.1:8443/releases", "https://127.0.0.1:8443/releases"},
		{"https://[::1]/releases", "https://[::1]/releases"},
		{"https://example.com/A-Za.z_0~9", "https://example.com/A-Za.z_0~9"},
		{"https://my_registry:8443/releases", "https://my_registry:8443/releases"},
		{"https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/")), "https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/"))},
	} {
		normalized, detail := normalizeReleaseFilesURL(accepted.input)
		if detail != "" || normalized != accepted.stored {
			test.Errorf("%q gives %q with detail %q, want %q", accepted.input, normalized, detail, accepted.stored)
		}
	}
}

// AC-7: anything but an HTTPS URL with a host and no user info, query or
// fragment is refused.
func TestReleaseFilesURLRefusesOtherValues(test *testing.T) {
	for _, refused := range []string{
		"",
		"http://example.com/releases",
		"HTTPS://example.com/releases",
		"ftp://example.com/releases",
		"example.com/releases",
		"https://",
		"https:///releases",
		"https://user:password@example.com/releases",
		"https://user@example.com/releases",
		"https://example.com/releases?tag=1",
		"https://example.com/releases?",
		"https://example.com/releases#top",
		"https://example.com/releases#",
		"https://example.com/a b",
		"https://example.com/a\tb",
		"https://example.com/é",
		"https://example.com:port/releases",
		"https://example.com/%zz",
		"https://[:::]/releases",
		"https://example.com/" + strings.Repeat("a", 2049-len("https://example.com/")),
	} {
		if _, detail := normalizeReleaseFilesURL(refused); detail == "" {
			test.Errorf("%q was accepted", refused)
		}
	}
}

// Spec m1/install-bundles, AC-4: a release files URL can't hold a character
// that means something to a shell or to PowerShell, in its host or its path:
// install scripts have it in their text.
func TestReleaseFilesURLRefusesCharactersOfScripts(test *testing.T) {
	for _, character := range "%$`'\"\\(){}<>&|;,!*+=@^[] \t\n\r" {
		for _, refused := range []string{
			fmt.Sprintf("https://example.com/a%cb", character),
			fmt.Sprintf("https://exam%cple.com/a", character),
		} {
			if _, detail := normalizeReleaseFilesURL(refused); detail == "" {
				test.Errorf("%q was accepted", refused)
			}
		}
	}
}

// Spec m1/install-bundles, AC-4: a stored release files URL that today's
// rules refuse counts as no value, for readers and in an update's result, and
// clearing it is still audited with what was stored.
func TestAStoredReleaseFilesURLOutsideTheRulesIsMissing(test *testing.T) {
	const refusedURL = "https://example.com/$(reboot)"
	store := newTestStore(test)
	if _, storeError := store.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET release_files_url = ?", refusedURL); storeError != nil {
		test.Fatal(storeError)
	}
	if values := store.mustGet(test); values != DefaultValues() {
		test.Errorf("Get returned %+v, want no release files URL", values)
	}
	if updated := store.mustUpdate(test, Update{HubAddress: set("192.0.2.10")}); updated.ReleaseFilesURL != "" {
		test.Errorf("Update returned the release files URL %q, want none", updated.ReleaseFilesURL)
	}

	store.mustUpdate(test, Update{ReleaseFilesURL: &Change{ClearsValue: true}})
	records := store.auditRecords(test)
	if len(records) != 2 || records[1].TargetID != "releaseFilesUrl" || records[1].Details["old"] != refusedURL || records[1].Details["new"] != nil {
		test.Errorf("audited %+v, want the hub address and then the cleared release files URL", records)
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
	if updated := store.mustUpdate(test, Update{HubAddress: set("2001:DB8::1")}); updated != want || store.mustGet(test) != want {
		test.Errorf("Update returned %+v and Get %+v, want %+v", updated, store.mustGet(test), want)
	}
	_, updateError := store.Update(context.Background(), Update{HubAddress: set("hub.example.com")}, testSourceIP)
	invalid, isInvalid := errors.AsType[*InvalidUpdateError](updateError)
	if !isInvalid || len(invalid.Fields) != 1 || invalid.Fields[0].Name != NameHubAddress || store.mustGet(test) != want {
		test.Errorf("Update to a name returned %v and left %+v, want the hub address refused and unchanged", updateError, store.mustGet(test))
	}
	if cleared := store.mustUpdate(test, Update{HubAddress: &Change{ClearsValue: true}}); cleared != DefaultValues() {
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

// AC-7: an agent image repository needs an explicit registry host and a
// lower-case path, with no tag or digest.
func TestAgentImageRepositoryRules(test *testing.T) {
	for _, accepted := range []string{
		"ghcr.io/owner/elohim-agent",
		"localhost:5000/elohim-agent",
		"localhost/elohim-agent",
		"registry:5000/elohim-agent",
		"Registry.Lab.Internal/team/elohim_agent",
		"10.0.0.5:65535/a/b/c",
		"ghcr.io/owner/elohim__agent",
		"ghcr.io/owner/elohim---agent.v2",
		"ghcr.io/" + strings.Repeat("a", 255-len("ghcr.io/")),
	} {
		if detail := checkAgentImageRepository(accepted); detail != "" {
			test.Errorf("%q was refused: %s", accepted, detail)
		}
	}
	for _, refused := range []string{
		"",
		"elohim-agent",
		"owner/elohim-agent",
		"docker.io",
		"ghcr.io/",
		"ghcr.io/owner/elohim-agent:v0.3.0",
		"ghcr.io/owner/elohim-agent@sha256:" + strings.Repeat("a", 64),
		"ghcr.io/Owner/elohim-agent",
		"ghcr.io/owner//elohim-agent",
		"ghcr.io/owner/elohim-agent/",
		"ghcr.io/owner/-agent",
		"ghcr.io/owner/elohim___agent",
		"ghcr.io/owner/elohim..agent",
		"https://ghcr.io/owner/elohim-agent",
		"localhost:0/elohim-agent",
		"localhost:65536/elohim-agent",
		"-ghcr.io/owner/elohim-agent",
		"ghcr.io:/owner/elohim-agent",
		"ghcr.io/owner/elohim agent",
		"ghcr.io/" + strings.Repeat("a", 256-len("ghcr.io/")),
	} {
		if detail := checkAgentImageRepository(refused); detail == "" {
			test.Errorf("%q was accepted", refused)
		}
	}
}

// AC-7: settings start empty, are stored in normalised form, and a clear
// removes a value.
func TestUpdateStoresAndClearsSettings(test *testing.T) {
	store := newTestStore(test)
	if values := store.mustGet(test); values != DefaultValues() {
		test.Fatalf("new settings %+v, want %+v", values, DefaultValues())
	}

	updated := store.mustUpdate(test, Update{
		ReleaseFilesURL:      set("https://github.com/owner/elohim/releases/download/"),
		AgentImageRepository: set("ghcr.io/owner/elohim-agent"),
	})
	want := DefaultValues()
	want.ReleaseFilesURL = "https://github.com/owner/elohim/releases/download"
	want.AgentImageRepository = "ghcr.io/owner/elohim-agent"
	if updated != want || store.mustGet(test) != want {
		test.Errorf("Update returned %+v and Get %+v, want %+v", updated, store.mustGet(test), want)
	}

	// A nil field is left as it is.
	cleared := store.mustUpdate(test, Update{AgentImageRepository: &Change{ClearsValue: true}})
	want.AgentImageRepository = ""
	if cleared != want || store.mustGet(test) != want {
		test.Errorf("after a clear, Update returned %+v and Get %+v, want %+v", cleared, store.mustGet(test), want)
	}
}

// AC-7: an update with any invalid value changes nothing, and names each
// invalid field in order.
func TestUpdateWithAnInvalidValueChangesNothing(test *testing.T) {
	store := newTestStore(test)
	before := store.mustUpdate(test, Update{ReleaseFilesURL: set("https://example.com/releases")})
	<-store.releaseFilesURLChanged

	_, updateError := store.Update(context.Background(), Update{
		ReleaseFilesURL:      set("http://example.com/other"),
		AgentImageRepository: set("owner/elohim-agent:latest"),
	}, testSourceIP)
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
	}, testSourceIP)
	if _, isInvalid := errors.AsType[*InvalidUpdateError](mixedError); !isInvalid {
		test.Fatalf("Update returned %v, want an *InvalidUpdateError", mixedError)
	}
	if after := store.mustGet(test); after != before {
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
		if record.Action != "setting.changed" || record.ActorType != audit.ActorAnonymous || record.SourceIP != testSourceIP ||
			record.TargetType != "setting" || record.Result != audit.ResultSuccess {
			test.Errorf("audit record %+v, want setting.changed by an anonymous caller from %s", record, testSourceIP)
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
