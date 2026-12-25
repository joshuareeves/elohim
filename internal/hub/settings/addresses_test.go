package settings

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
)

// Tests for spec m2/release-workflow, AC-11: the addresses that a release build has
// as defaults. AC numbers refer to it.

// olderAddresses, newerAddresses and newestAddresses are the defaults of three
// versions of the hub, one after the other. enteredAddresses are none's.
var (
	olderAddresses = Addresses{
		ReleaseFilesURL: "https://older.example.com/releases", AgentImageRepository: "older.example.com/elohim-agent",
	}
	newerAddresses = Addresses{
		ReleaseFilesURL: "https://newer.example.com/releases", AgentImageRepository: "newer.example.com/elohim-agent",
	}
	newestAddresses = Addresses{
		ReleaseFilesURL: "https://newest.example.com/releases", AgentImageRepository: "newest.example.com/elohim-agent",
	}
	enteredAddresses = Addresses{
		ReleaseFilesURL: "https://entered.example.com/releases", AgentImageRepository: "entered.example.com/elohim-agent",
	}
)

// enter is the update that an admin makes by entering both addresses.
func enter(addresses Addresses) Update {
	return Update{ReleaseFilesURL: set(addresses.ReleaseFilesURL), AgentImageRepository: set(addresses.AgentImageRepository)}
}

// clearAddresses is the update that an admin makes by emptying both fields.
var clearAddresses = Update{ReleaseFilesURL: &Change{ClearsValue: true}, AgentImageRepository: &Change{ClearsValue: true}}

// withDefaults returns the store as a version of the hub with other defaults opens
// it, over the same databases.
func (store testStore) withDefaults(defaultAddresses Addresses) testStore {
	store.Store = NewStore(store.mainDatabase, store.auditLog, defaultAddresses, store.fetchSettingsChanged)
	return store
}

// storedAddresses returns what the database has, empty for NULL.
func (store testStore) storedAddresses(test *testing.T) Addresses {
	test.Helper()
	var releaseFilesURL, agentImageRepository sql.NullString
	scanError := store.mainDatabase.QueryRowContext(context.Background(), "SELECT release_files_url, agent_image_repository FROM settings").
		Scan(&releaseFilesURL, &agentImageRepository)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return Addresses{ReleaseFilesURL: releaseFilesURL.String, AgentImageRepository: agentImageRepository.String}
}

// checkAddresses fails the test unless the store has these addresses in effect, and
// these stored.
func (store testStore) checkAddresses(test *testing.T, wantInEffect, wantStored Addresses) {
	test.Helper()
	values := store.mustGet(test)
	if inEffect := (Addresses{values.ReleaseFilesURL, values.AgentImageRepository}); inEffect != wantInEffect {
		test.Errorf("Get returned %+v, want %+v", inEffect, wantInEffect)
	}
	if stored := store.storedAddresses(test); stored != wantStored {
		test.Errorf("%+v is stored, want %+v", stored, wantStored)
	}
}

// checkNothingReported fails the test unless the audit log still has wantCount
// entries, and the fetcher got no signal.
func (store testStore) checkNothingReported(test *testing.T, wantCount int) {
	test.Helper()
	if count := len(store.auditRecords(test)); count != wantCount {
		test.Errorf("%d audit entries, want still %d", count, wantCount)
	}
	if store.signalled() {
		test.Error("the fetcher got a signal, want none")
	}
}

// AC-11: a hub on which nobody entered the addresses has the defaults of its version,
// also after another setting was saved.
func TestAddressesFollowTheDefaultsOfEachVersion(test *testing.T) {
	store := newTestStore(test).withDefaults(olderAddresses)
	store.checkAddresses(test, olderAddresses, Addresses{})
	updated := store.mustUpdate(test, Update{HubAddress: set("192.0.2.10")})
	if inEffect := (Addresses{updated.ReleaseFilesURL, updated.AgentImageRepository}); inEffect != olderAddresses {
		test.Errorf("Update returned %+v, want the defaults", inEffect)
	}
	store.checkNothingReported(test, 1) // the hub address

	store.withDefaults(newerAddresses).checkAddresses(test, newerAddresses, Addresses{})
	store.withDefaults(Addresses{}).checkAddresses(test, Addresses{}, Addresses{})
}

// AC-11: entering the default is no change, and doesn't keep it when a later version
// has another.
func TestEnteringTheDefaultAddressesStoresNothing(test *testing.T) {
	store := newTestStore(test).withDefaults(olderAddresses)
	store.mustUpdate(test, Update{
		// Its stored form is the default.
		ReleaseFilesURL:      set(olderAddresses.ReleaseFilesURL + "/"),
		AgentImageRepository: set(olderAddresses.AgentImageRepository),
	})
	store.checkNothingReported(test, 0)
	store.withDefaults(newerAddresses).checkAddresses(test, newerAddresses, Addresses{})
}

// AC-11: what an admin enters replaces the default in every version, and clearing it
// brings the default back. Both are audited with the values in effect, and signalled.
func TestEnteredAddressesReplaceTheDefaultsUntilTheyAreCleared(test *testing.T) {
	store := newTestStore(test).withDefaults(olderAddresses)
	store.mustUpdate(test, enter(enteredAddresses))
	if !store.signalled() {
		test.Error("replacing the default release files URL didn't signal")
	}
	store = store.withDefaults(newerAddresses)
	store.checkAddresses(test, enteredAddresses, enteredAddresses)
	store.mustUpdate(test, clearAddresses)
	if !store.signalled() {
		test.Error("bringing the default release files URL back didn't signal")
	}
	store.checkAddresses(test, newerAddresses, Addresses{})

	records := store.auditRecords(test)
	details := make([]map[string]any, 0, len(records))
	for _, record := range records {
		details = append(details, record.Details)
	}
	wantDetails := []map[string]any{
		{"old": olderAddresses.ReleaseFilesURL, "new": enteredAddresses.ReleaseFilesURL},
		{"old": olderAddresses.AgentImageRepository, "new": enteredAddresses.AgentImageRepository},
		{"old": enteredAddresses.ReleaseFilesURL, "new": newerAddresses.ReleaseFilesURL},
		{"old": enteredAddresses.AgentImageRepository, "new": newerAddresses.AgentImageRepository},
	}
	if !reflect.DeepEqual(details, wantDetails) {
		test.Errorf("audited %v, want %v", details, wantDetails)
	}
}

// AC-11: entered addresses that have become a version's defaults stay stored while
// other settings are saved. Clearing them then changes nothing in effect, so it's
// neither audited nor signalled, but the hub follows the defaults of later versions.
func TestClearingAddressesThatBecameTheDefaultsFollowsLaterOnes(test *testing.T) {
	store := newTestStore(test)
	store.mustUpdate(test, enter(newerAddresses))
	store.signalled()
	store = store.withDefaults(newerAddresses)
	store.mustUpdate(test, Update{HubAddress: set("192.0.2.10")})
	store.checkAddresses(test, newerAddresses, newerAddresses)
	auditedBefore := len(store.auditRecords(test))

	store.mustUpdate(test, clearAddresses)
	store.checkNothingReported(test, auditedBefore)
	store.checkAddresses(test, newerAddresses, Addresses{})
	store.withDefaults(newestAddresses).checkAddresses(test, newestAddresses, Addresses{})
}

// AC-11: a release has both addresses, in stored form, or neither. An error names the
// one that is missing or refused. A build without a release version never has any.
func TestDefaultAddressesAreThoseOfAReleaseBuild(test *testing.T) {
	const releaseBuild = "v0.1.0-alpha.1"
	unusable := Addresses{ReleaseFilesURL: "http://example.com", AgentImageRepository: "elohim-agent:latest"}
	for name, testCase := range map[string]struct {
		buildVersion string
		builtIn      Addresses
		want         Addresses
		wantError    string
	}{
		"both": {releaseBuild, olderAddresses, olderAddresses, ""},
		"a URL with a slash at its end": {
			releaseBuild, Addresses{olderAddresses.ReleaseFilesURL + "/", olderAddresses.AgentImageRepository}, olderAddresses, "",
		},
		"neither":        {releaseBuild, Addresses{}, Addresses{}, ""},
		"only the URL":   {releaseBuild, Addresses{ReleaseFilesURL: olderAddresses.ReleaseFilesURL}, Addresses{}, "without an agent image repository"},
		"only the image": {releaseBuild, Addresses{AgentImageRepository: olderAddresses.AgentImageRepository}, Addresses{}, "without a release files URL"},
		"a refused URL": {
			releaseBuild, Addresses{unusable.ReleaseFilesURL, olderAddresses.AgentImageRepository}, Addresses{},
			`the release files URL that this hub was built with, "http://example.com", isn't valid`,
		},
		"a refused image": {
			releaseBuild, Addresses{olderAddresses.ReleaseFilesURL, unusable.AgentImageRepository}, Addresses{},
			`the agent image repository that this hub was built with, "elohim-agent:latest", isn't valid`,
		},
		"a build from source":                  {"dev", olderAddresses, Addresses{}, ""},
		"a build from source, with wrong ones": {"dev", unusable, Addresses{}, ""},
	} {
		defaults, addressesError := DefaultAddresses(testCase.buildVersion, testCase.builtIn)
		if defaults != testCase.want {
			test.Errorf("%s: the defaults are %+v, want %+v", name, defaults, testCase.want)
		}
		if (addressesError != nil) != (testCase.wantError != "") || (addressesError != nil && !strings.Contains(addressesError.Error(), testCase.wantError)) {
			test.Errorf("%s: the error is %v, want one with %q", name, addressesError, testCase.wantError)
		}
	}
}
