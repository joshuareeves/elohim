package hubrelease

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

const (
	testBuildVersion   = "v0.3.0"
	testReleaseVersion = "0.3.0"
	manifestPath       = "/releases/v0.3.0/manifest.json"
	signaturePath      = "/releases/v0.3.0/manifest.json.minisig"
)

// testCaller is whose requests change the settings in these tests.
var testCaller = audit.Caller{UserID: "mapleid", Username: "maple", SessionID: "maplesessionid", SourceIP: "192.0.2.7"}

var testFetchTime = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)

// servedFile is what the distribution point answers for one path.
type servedFile struct {
	status int
	body   []byte
	// streamed sends the body without a Content-Length.
	streamed bool
}

// distributionPoint is a loopback HTTPS server standing in for the release
// files URL. Paths it has no file for answer 404.
type distributionPoint struct {
	server *httptest.Server
	mutex  sync.Mutex // guards files, handlers and requested
	files  map[string]servedFile
	// handlers answer their path in place of a file.
	handlers  map[string]http.HandlerFunc
	requested []string
}

func newDistributionPoint(test *testing.T) *distributionPoint {
	test.Helper()
	point := &distributionPoint{files: map[string]servedFile{}, handlers: map[string]http.HandlerFunc{}}
	point.server = httptest.NewTLSServer(http.HandlerFunc(point.serve))
	test.Cleanup(point.server.Close)
	return point
}

func (point *distributionPoint) serve(writer http.ResponseWriter, request *http.Request) {
	point.mutex.Lock()
	point.requested = append(point.requested, request.URL.Path)
	file, found := point.files[request.URL.Path]
	handler, handled := point.handlers[request.URL.Path]
	point.mutex.Unlock()
	if handled {
		handler(writer, request)
		return
	}
	if !found {
		http.NotFound(writer, request)
		return
	}
	if !file.streamed {
		writer.Header().Set("Content-Length", fmt.Sprint(len(file.body)))
	}
	writer.WriteHeader(file.status)
	_, _ = writer.Write(file.body) // the test sees a failed write as a failed fetch
}

// publish serves manifestFile and its signature file under /releases/v0.3.0/.
func (point *distributionPoint) publish(manifestFile, signatureFile []byte) {
	point.mutex.Lock()
	defer point.mutex.Unlock()
	point.files[manifestPath] = servedFile{status: http.StatusOK, body: manifestFile}
	point.files[signaturePath] = servedFile{status: http.StatusOK, body: signatureFile}
}

func (point *distributionPoint) serveFile(path string, file servedFile) {
	point.mutex.Lock()
	defer point.mutex.Unlock()
	point.files[path] = file
}

func (point *distributionPoint) handle(path string, handler http.HandlerFunc) {
	point.mutex.Lock()
	defer point.mutex.Unlock()
	point.handlers[path] = handler
}

func (point *distributionPoint) requests() []string {
	point.mutex.Lock()
	defer point.mutex.Unlock()
	return append([]string{}, point.requested...)
}

// releaseFilesURL is the setting that points at the published files.
func (point *distributionPoint) releaseFilesURL() string {
	return point.server.URL + "/releases"
}

// lockedBuffer collects log output written from the fetcher's goroutine
// while the test reads it.
type lockedBuffer struct {
	mutex   sync.Mutex // guards written
	written bytes.Buffer
}

func (buffer *lockedBuffer) Write(data []byte) (int, error) {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.Write(data)
}

func (buffer *lockedBuffer) String() string {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.String()
}

// harness is a fetcher over migrated databases in a fresh directory, with
// the settings it reads and the distribution point it fetches from.
type harness struct {
	fetcher      *Fetcher
	point        *distributionPoint
	signer       releasetest.Signer
	settings     *settings.Store
	mainDatabase *sql.DB
	auditLog     *audit.Log
	logs         *lockedBuffer
	directory    string
}

// newHarness returns a fetcher for buildVersion that trusts a test signer's
// key and fetches through the distribution point's client, with backoff
// short enough for tests.
func newHarness(test *testing.T, buildVersion string) *harness {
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
	testHarness := &harness{
		point: newDistributionPoint(test), signer: releasetest.NewSigner(test),
		mainDatabase: mainDatabase, auditLog: audit.New(auditDatabase), logs: &lockedBuffer{}, directory: directory,
	}
	testHarness.fetcher = testHarness.newFetcher(test, buildVersion, []release.TrustedKey{testHarness.signer.TrustedKey(test)})
	return testHarness
}

// newFetcher returns another fetcher over the harness's databases, as a
// restarted hub would have, with a settings store of its own.
func (harness *harness) newFetcher(test *testing.T, buildVersion string, trustedKeys []release.TrustedKey) *Fetcher {
	test.Helper()
	fetchSettingsChanged := make(chan struct{}, 1)
	harness.settings = settings.NewStore(harness.mainDatabase, harness.auditLog, settings.Addresses{}, fetchSettingsChanged)
	fetcher := New(Config{
		MainDatabase: harness.mainDatabase, AuditLog: harness.auditLog, Settings: harness.settings,
		FetchSettingsChanged: fetchSettingsChanged, BuildVersion: buildVersion, TrustedKeys: trustedKeys,
		HTTPClient: harness.point.server.Client(), Now: func() time.Time { return testFetchTime },
		Logger: slog.New(slog.NewJSONHandler(harness.logs, nil)),
	})
	fetcher.initialBackoff = time.Millisecond
	fetcher.maximumBackoff = 5 * time.Millisecond
	return fetcher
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

// publishGenuine publishes a manifest of the hub's release signed by the
// trusted key, and returns it.
func (harness *harness) publishGenuine(test *testing.T) []byte {
	test.Helper()
	manifestFile := releasetest.Manifest(test, testReleaseVersion)
	harness.point.publish(manifestFile, harness.signer.Sign(manifestFile))
	return manifestFile
}

func (harness *harness) setReleaseFilesURL(test *testing.T, releaseFilesURL string) {
	test.Helper()
	_, updateError := harness.settings.Update(context.Background(), settings.Update{
		ReleaseFilesURL: &settings.Change{Value: releaseFilesURL},
	}, nil, testCaller)
	if updateError != nil {
		test.Fatal(updateError)
	}
}

// setReleaseFilesURLQuietly changes the setting through a store that doesn't
// signal the fetcher, so only its next attempt sees the change.
func (harness *harness) setReleaseFilesURLQuietly(test *testing.T, releaseFilesURL string) {
	test.Helper()
	quietSettings := settings.NewStore(harness.mainDatabase, harness.auditLog, settings.Addresses{}, nil)
	_, updateError := quietSettings.Update(context.Background(), settings.Update{
		ReleaseFilesURL: &settings.Change{Value: releaseFilesURL},
	}, nil, testCaller)
	if updateError != nil {
		test.Fatal(updateError)
	}
}

func (harness *harness) loadStored(test *testing.T) {
	test.Helper()
	if loadError := harness.fetcher.LoadStored(context.Background()); loadError != nil {
		test.Fatal(loadError)
	}
}

// runToCompletion runs the fetcher until Run returns, failing the test if
// it hasn't within 10 seconds.
func (harness *harness) runToCompletion(test *testing.T) {
	test.Helper()
	runContext, cancelRun := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelRun()
	harness.fetcher.Run(runContext)
	if runContext.Err() != nil {
		test.Fatalf("Run didn't finish: status %+v, logs:\n%s", harness.fetcher.Status(), harness.logs.String())
	}
}

// startRun runs the fetcher in the background; the returned function stops
// it and reports whether Run returned within a second.
func (harness *harness) startRun() func() bool {
	runContext, cancelRun := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		harness.fetcher.Run(runContext)
	}()
	return func() bool {
		cancelRun()
		select {
		case <-stopped:
			return true
		case <-time.After(time.Second):
			return false
		}
	}
}

// waitForStatus waits up to 10 seconds for the fetcher's status to be want.
func (harness *harness) waitForStatus(test *testing.T, want State, wantReason Reason) {
	test.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if status := harness.fetcher.Status(); status.State == want && status.Reason == wantReason {
			return
		}
		time.Sleep(time.Millisecond)
	}
	test.Fatalf("status %+v, want %s %s; logs:\n%s", harness.fetcher.Status(), want, wantReason, harness.logs.String())
}

func (harness *harness) checkFailed(test *testing.T, wantReason Reason) {
	test.Helper()
	status := harness.fetcher.Status()
	if status.State != StateFailed || status.Reason != wantReason || status.Verified != nil {
		test.Errorf("status %+v, want failed with %s", status, wantReason)
	}
}

func (harness *harness) storedVersions(test *testing.T) []string {
	test.Helper()
	rows, queryError := harness.mainDatabase.QueryContext(context.Background(), "SELECT version FROM releases ORDER BY version")
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	versions := []string{}
	for rows.Next() {
		var storedVersion string
		if scanError := rows.Scan(&storedVersion); scanError != nil {
			test.Fatal(scanError)
		}
		versions = append(versions, storedVersion)
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return versions
}

func (harness *harness) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := harness.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	releaseRecords := []audit.Record{}
	for _, record := range records {
		if record.TargetType == "release" {
			releaseRecords = append(releaseRecords, record)
		}
	}
	return releaseRecords
}

// AC-8, AC-9, AC-10, AC-11: the hub fetches its own version's manifest and
// signature from under the release files URL, verifies and stores them,
// reports them through Current, and audits the import.
func TestFetchesVerifiesAndStoresItsOwnRelease(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	manifestFile := testHarness.publishGenuine(test)
	// A trailing slash in the request is stripped by the setting.
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL()+"/")
	testHarness.loadStored(test)
	testHarness.runToCompletion(test)

	if requests := testHarness.point.requests(); strings.Join(requests, " ") != manifestPath+" "+signaturePath {
		test.Errorf("requested %v, want the manifest and then its signature", requests)
	}
	status := testHarness.fetcher.Status()
	if status.State != StateVerified || status.Reason != "" || status.Verified == nil {
		test.Fatalf("status %+v, want verified with no reason", status)
	}
	current := *status.Verified
	trustedKeyID := testHarness.signer.TrustedKey(test).KeyID
	if current.Manifest.Version != testReleaseVersion || !bytes.Equal(current.ManifestFile, manifestFile) ||
		current.KeyID != trustedKeyID || !current.FetchedAt.Equal(testFetchTime) || len(current.Manifest.Artifacts) != 5 {
		test.Errorf("current release %+v, want version %s signed by %s, fetched at %v", current, testReleaseVersion, trustedKeyID, testFetchTime)
	}
	if stored := testHarness.storedVersions(test); strings.Join(stored, " ") != testReleaseVersion {
		test.Errorf("stored versions %v, want %s", stored, testReleaseVersion)
	}

	records := testHarness.auditRecords(test)
	if len(records) != 1 {
		test.Fatalf("release audit entries %+v, want one import", records)
	}
	imported := records[0]
	if imported.Action != "release.imported" || imported.ActorType != audit.ActorSystem || imported.Result != audit.ResultSuccess ||
		imported.TargetID != testReleaseVersion || imported.Details["version"] != testReleaseVersion || imported.Details["keyId"] != trustedKeyID {
		test.Errorf("audit entry %+v, want release.imported of %s with key ID %s", imported, testReleaseVersion, trustedKeyID)
	}
}

// AC-8: a build with no release version never fetches, and says why.
func TestDevelopmentBuildDoesNotFetch(test *testing.T) {
	for _, buildVersion := range []string{"dev", "v0.3", "0.3.0"} {
		testHarness := newHarness(test, buildVersion)
		testHarness.publishGenuine(test)
		testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
		testHarness.loadStored(test)
		testHarness.runToCompletion(test)

		if requests := testHarness.point.requests(); len(requests) != 0 {
			test.Errorf("%s: requested %v, want nothing", buildVersion, requests)
		}
		if status := testHarness.fetcher.Status(); status.State != StateNone || status.Reason != ReasonDevelopmentBuild {
			test.Errorf("%s: status %+v, want none with developmentBuild", buildVersion, status)
		}
	}
}

// AC-8: with no release files URL there's nothing to fetch, which the
// status says; the fetcher waits and stops cleanly when the hub does.
func TestNotConfiguredWaitsAndStopsOnShutdown(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.loadStored(test)
	if status := testHarness.fetcher.Status(); status.State != StateNone || status.Reason != "" {
		test.Errorf("status before the first attempt %+v, want none with no reason", status)
	}
	stop := testHarness.startRun()
	testHarness.waitForStatus(test, StateNone, ReasonNotConfigured)
	if !stop() {
		test.Error("Run didn't return within a second of being cancelled")
	}
	if requests := testHarness.point.requests(); len(requests) != 0 {
		test.Errorf("requested %v, want nothing", requests)
	}
}

// AC-8: the fetcher stops cleanly on shutdown in the middle of a fetch too.
func TestStopsOnShutdownDuringAFetch(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	requestArrived := make(chan struct{})
	testHarness.point.handle(manifestPath, func(_ http.ResponseWriter, request *http.Request) {
		close(requestArrived)
		<-request.Context().Done()
	})
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
	testHarness.loadStored(test)
	stop := testHarness.startRun()
	<-requestArrived
	if !stop() {
		test.Error("Run didn't return within a second of being cancelled")
	}
	if status := testHarness.fetcher.Status(); status.State != StateNone {
		test.Errorf("status %+v after an interrupted fetch, want none: shutting down isn't a failure", status)
	}
}

// AC-8: until it has a verified manifest the fetcher retries, reading the
// release files URL afresh on each attempt. The URL is changed through a
// store that doesn't signal the fetcher, so only the retries can see it.
func TestRetriesReadingTheSettingEachAttempt(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.setReleaseFilesURLQuietly(test, testHarness.point.server.URL+"/elsewhere")
	testHarness.loadStored(test)
	stop := testHarness.startRun()
	defer stop()

	testHarness.waitForStatus(test, StateFailed, ReasonNotFound)
	testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
	waitForRequest(test, testHarness.point, manifestPath)
	testHarness.checkFailed(test, ReasonNotFound)
	testHarness.publishGenuine(test)
	testHarness.waitForStatus(test, StateVerified, "")
}

// waitForRequest waits up to 10 seconds for a request for path.
func waitForRequest(test *testing.T, point *distributionPoint, path string) {
	test.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, requested := range point.requests() {
			if requested == path {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	test.Fatalf("no request for %s within 10s", path)
}

// AC-8: a release files URL set while the fetcher waits starts an attempt at
// once, instead of after the backoff.
func TestASettingsChangeWakesTheFetcher(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.fetcher.initialBackoff = time.Hour
	testHarness.fetcher.maximumBackoff = time.Hour
	testHarness.publishGenuine(test)
	testHarness.loadStored(test)
	stop := testHarness.startRun()
	defer stop()

	testHarness.waitForStatus(test, StateNone, ReasonNotConfigured)
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
	testHarness.waitForStatus(test, StateVerified, "")
}

// AC-8: each wait Run chooses after a failure doubles from 10 seconds to the
// one-hour cap, spread by up to 20% either way, and a change of the release
// files URL ends the wait and starts the backoff over.
func TestRunBacksOffAndStartsOverAfterASettingsChange(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.fetcher.initialBackoff = initialBackoff
	testHarness.fetcher.maximumBackoff = maximumBackoff
	// The first immediateWaits waits end at once; later ones last an hour,
	// until the settings change or the test ends them.
	const immediateWaits = 13
	waits := make(chan time.Duration, immediateWaits+3)
	startedWaits := 0 // used only by Run's goroutine
	testHarness.fetcher.startWait = func(delay time.Duration) *time.Timer {
		waits <- delay
		startedWaits++
		if startedWaits <= immediateWaits {
			return time.NewTimer(0)
		}
		return time.NewTimer(time.Hour)
	}
	// Nothing is published there, so every attempt fails.
	testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
	testHarness.loadStored(test)
	stop := testHarness.startRun()
	defer stop()

	checkWait := func(wait, nominal time.Duration) {
		test.Helper()
		if wait < nominal*8/10 || wait > nominal*12/10 {
			test.Errorf("waited %v, want %v give or take 20%%", wait, nominal)
		}
	}
	nominal := 10 * time.Second
	isJittered := false
	for range immediateWaits + 1 {
		wait := nextWait(test, waits)
		checkWait(wait, nominal)
		isJittered = isJittered || wait != nominal
		nominal = min(2*nominal, time.Hour)
	}
	if !isJittered {
		test.Error("every wait was exactly its nominal length, with no jitter")
	}

	// Waiting an hour now: a new release files URL ends it at once.
	testHarness.setReleaseFilesURL(test, testHarness.point.server.URL+"/elsewhere")
	checkWait(nextWait(test, waits), 10*time.Second)
}

// m1/settings-screens, AC-4: once a changed release files URL is stored, the
// status says that a fetch is under way, not what became of the old URL.
func TestAChangedURLDropsTheOutcomeOfTheOldOne(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.fetcher.initialBackoff = time.Hour
	testHarness.fetcher.maximumBackoff = time.Hour
	// Nothing is published at the first URL; the second doesn't answer.
	asked := make(chan struct{})
	releaseAnswer := make(chan struct{})
	testHarness.point.handle("/slow/v0.3.0/manifest.json", func(writer http.ResponseWriter, request *http.Request) {
		close(asked)
		<-releaseAnswer
		http.NotFound(writer, request)
	})
	testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
	testHarness.loadStored(test)
	stop := testHarness.startRun()
	defer stop()
	testHarness.waitForStatus(test, StateFailed, ReasonNotFound)

	testHarness.setReleaseFilesURL(test, testHarness.point.server.URL+"/slow")
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		test.Fatal("the new URL wasn't asked within 10s")
	}
	if status := testHarness.fetcher.Status(); status != (Status{State: StateNone}) {
		test.Errorf("status %+v while the new URL is being asked, want none without a reason", status)
	}
	close(releaseAnswer)
	testHarness.waitForStatus(test, StateFailed, ReasonNotFound)
}

// m1/settings-screens, AC-4: the answer to the change itself can be read before
// Run gets to it, as while it still waits for the old URL's server.
func TestAChangeThatRunHasNotGotToYetCountsAlready(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.fetcher.setStatus(Status{State: StateFailed, Reason: ReasonUnreachable})
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
	if status := testHarness.fetcher.Status(); status != (Status{State: StateNone}) {
		test.Errorf("status %+v right after the change, want none without a reason", status)
	}

	// What never fetches again keeps what it says.
	verified := Status{State: StateVerified, Verified: &Verified{}}
	testHarness.fetcher.setStatus(verified)
	if status := testHarness.fetcher.Status(); status != verified {
		test.Errorf("status %+v of a verified release after the change, want it kept", status)
	}
	developmentHarness := newHarness(test, "dev")
	developmentHarness.loadStored(test)
	developmentHarness.setReleaseFilesURL(test, developmentHarness.point.releaseFilesURL())
	developmentHarness.waitForStatus(test, StateNone, ReasonDevelopmentBuild)
}

// nextWait returns the next wait Run started, failing the test if none
// starts within 10 seconds.
func nextWait(test *testing.T, waits <-chan time.Duration) time.Duration {
	test.Helper()
	select {
	case wait := <-waits:
		return wait
	case <-time.After(10 * time.Second):
		test.Fatal("Run started no wait within 10s")
		return 0
	}
}

// AC-8: the wait doubles from 10 seconds to an hour, spread by up to 20%.
func TestBackoffDoublesFromTenSecondsToAnHourWithJitter(test *testing.T) {
	waits := []time.Duration{initialBackoff}
	for len(waits) < 12 {
		waits = append(waits, nextBackoff(waits[len(waits)-1], maximumBackoff))
	}
	want := []time.Duration{
		10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 320 * time.Second,
		640 * time.Second, 1280 * time.Second, 2560 * time.Second, time.Hour, time.Hour, time.Hour,
	}
	if fmt.Sprint(waits) != fmt.Sprint(want) {
		test.Errorf("waits %v, want %v", waits, want)
	}

	lowest, highest := time.Duration(1<<62), time.Duration(0)
	for range 2000 {
		wait := jittered(time.Hour)
		lowest, highest = min(lowest, wait), max(highest, wait)
	}
	if lowest < 48*time.Minute || highest > 72*time.Minute {
		test.Errorf("jittered waits for an hour range from %v to %v, want within 48 and 72 minutes", lowest, highest)
	}
	if highest-lowest < 20*time.Minute {
		test.Errorf("jittered waits for an hour range only from %v to %v, want them spread", lowest, highest)
	}
}

// AC-8: a redirect is followed only to HTTPS, at most ten times.
func TestRedirectsMustBeHTTPSAndFew(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.publishGenuine(test)
	testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
	plainServer := httptest.NewServer(http.NotFoundHandler())
	defer plainServer.Close()

	testHarness.point.handle(manifestPath, func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, plainServer.URL+manifestPath, http.StatusFound)
	})
	testHarness.fetcher.attempt(context.Background())
	testHarness.checkFailed(test, ReasonRedirectRefused)

	// A chain of redirectCount redirects ends at the real file.
	redirectTo := func(redirectCount int) {
		for step := range redirectCount {
			testHarness.point.handle(fmt.Sprintf("/hop/%d", step), func(writer http.ResponseWriter, request *http.Request) {
				target := fmt.Sprintf("/hop/%d", step+1)
				if step+1 == redirectCount {
					target = "/releases/v0.3.0/real-manifest.json"
				}
				http.Redirect(writer, request, target, http.StatusFound)
			})
		}
		testHarness.point.handle(manifestPath, func(writer http.ResponseWriter, request *http.Request) {
			http.Redirect(writer, request, "/hop/0", http.StatusFound)
		})
	}
	testHarness.point.serveFile("/releases/v0.3.0/real-manifest.json", servedFile{status: http.StatusOK, body: releasetest.Manifest(test, testReleaseVersion)})
	testHarness.point.serveFile(signaturePath, servedFile{status: http.StatusOK, body: testHarness.signer.Sign(releasetest.Manifest(test, testReleaseVersion))})

	// The manifest's own path redirects once, then each hop once more: 11.
	redirectTo(10)
	testHarness.fetcher.attempt(context.Background())
	testHarness.checkFailed(test, ReasonUnreachable)

	redirectTo(9)
	if !testHarness.fetcher.attempt(context.Background()) {
		test.Errorf("ten HTTPS redirects weren't followed: status %+v", testHarness.fetcher.Status())
	}
}

// redirectingNetwork is a network whose servers are told apart by name, without
// listening anywhere. Every request is recorded by its server.
type redirectingNetwork struct {
	// handlers answer the requests for the URLs they are under.
	handlers map[string]http.Handler

	mutex     sync.Mutex // guards requested
	requested []string
}

func (network *redirectingNetwork) RoundTrip(request *http.Request) (*http.Response, error) {
	network.mutex.Lock()
	network.requested = append(network.requested, request.URL.Host)
	network.mutex.Unlock()
	handler := network.handlers[request.URL.String()]
	if handler == nil {
		// Without the URL, for the tests of what is logged.
		return nil, errors.New("the test has nothing there")
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Result(), nil
}

func (network *redirectingNetwork) requests() []string {
	network.mutex.Lock()
	defer network.mutex.Unlock()
	return slices.Clone(network.requested)
}

func fileHandler(content []byte) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write(content) // into memory, which doesn't fail
	})
}

// newRedirectHarness returns a fetcher whose release files URL is as GitHub's,
// on a network where the manifest is redirected to each of targets in turn and
// is at the last one. The signature isn't redirected.
func newRedirectHarness(test *testing.T, targets ...string) (*harness, *redirectingNetwork) {
	test.Helper()
	const releaseFilesURL = "https://github.com/owner/elohim/releases/download"
	testHarness := newHarness(test, testBuildVersion)
	manifestFile := releasetest.Manifest(test, testReleaseVersion)
	network := &redirectingNetwork{handlers: map[string]http.Handler{
		fmt.Sprintf("%s/v0.3.0/manifest.json.minisig", releaseFilesURL): fileHandler(testHarness.signer.Sign(manifestFile)),
	}}
	address := fmt.Sprintf("%s/v0.3.0/manifest.json", releaseFilesURL)
	for _, target := range targets {
		network.handlers[address] = http.RedirectHandler(target, http.StatusFound)
		address = target
	}
	network.handlers[address] = fileHandler(manifestFile)
	testHarness.fetcher.client = &http.Client{Transport: network}
	testHarness.setReleaseFilesURLQuietly(test, releaseFilesURL)
	return testHarness, network
}

func (harness *harness) setRedirectServers(test *testing.T, servers ...string) {
	test.Helper()
	_, updateError := harness.settings.Update(context.Background(), settings.Update{
		ReleaseRedirectServers: &settings.ServersChange{Servers: servers},
	}, nil, testCaller)
	if updateError != nil {
		test.Fatal(updateError)
	}
}

// Spec m1/agent-update, AC-13: with the default settings the hub follows
// GitHub's redirect to where it keeps release files, with all of its query.
func TestRedirectToGitHubsFilesIsFollowed(test *testing.T) {
	testHarness, network := newRedirectHarness(test, "https://release-assets.githubusercontent.com/production/1?sig=a%2Fb&se=2026")
	if !testHarness.fetcher.attempt(context.Background()) {
		test.Fatalf("no release: status %+v, logs:\n%s", testHarness.fetcher.Status(), testHarness.logs.String())
	}
	want := []string{"github.com", "release-assets.githubusercontent.com", "github.com"}
	if requested := network.requests(); !slices.Equal(requested, want) {
		test.Errorf("requested %q, want %q", requested, want)
	}
}

// Spec m1/agent-update, AC-13: a redirect to any other server is refused
// before a request is sent there, and the log names the server but nothing
// else of the URL.
func TestRedirectToAnUnknownServerIsRefused(test *testing.T) {
	const listedURL = "https://assets.example.com/file"
	for name, testCase := range map[string]struct {
		targets      []string
		wantRequests []string
		wantRefused  string
	}{
		"another host": {[]string{"https://nas.example.com/secret"}, []string{"github.com"}, "nas.example.com"},
		"another port": {[]string{"https://assets.example.com:8443/secret"}, []string{"github.com"}, "assets.example.com:8443"},
		"another port of the release server": {
			[]string{"https://github.com:8443/secret"}, []string{"github.com"}, "github.com:8443",
		},
		"a name that begins like a listed one": {
			[]string{"https://assets.example.com.evil.example/secret"}, []string{"github.com"}, "assets.example.com.evil.example",
		},
		"a name that ends like a listed one": {
			[]string{"https://evil-assets.example.com/secret"}, []string{"github.com"}, "evil-assets.example.com",
		},
		"a second redirect that leaves the list": {
			[]string{listedURL, "https://nas.example.com/secret"}, []string{"github.com", "assets.example.com"}, "nas.example.com",
		},
		// Its first letter is an İ, which is an i in lower case.
		"a name that only looks like the release server": {
			[]string{"https://g%C4%B0thub.com/secret"}, []string{"github.com"}, `g\\u0130thub.com`,
		},
		"a listed server without HTTPS": {[]string{"http://assets.example.com/secret"}, []string{"github.com"}, "assets.example.com"},
		"the default, which was replaced": {
			[]string{"https://release-assets.githubusercontent.com/secret"}, []string{"github.com"}, "release-assets.githubusercontent.com",
		},
	} {
		test.Run(name, func(test *testing.T) {
			testHarness, network := newRedirectHarness(test, testCase.targets...)
			testHarness.setRedirectServers(test, "assets.example.com")
			// Run takes the signal before it tries again.
			<-testHarness.fetcher.fetchSettingsChanged
			testHarness.fetcher.attempt(context.Background())
			testHarness.checkFailed(test, ReasonRedirectRefused)
			if requested := network.requests(); !slices.Equal(requested, testCase.wantRequests) {
				test.Errorf("requested %q, want only %q", requested, testCase.wantRequests)
			}
			logged := testHarness.logs.String()
			if !strings.Contains(logged, fmt.Sprintf(`\"%s\"`, testCase.wantRefused)) || strings.Contains(logged, "secret") {
				test.Errorf("the log has %s, want %s named and nothing else of the URL", logged, testCase.wantRefused)
			}
		})
	}
}

// Spec m1/agent-update, AC-13: a fetch that fails after an allowed redirect is
// logged with the server and why, but not with the rest of the URL.
func TestAFailureAfterARedirectIsLoggedWithoutTheURL(test *testing.T) {
	const redirectedURL = "https://release-assets.githubusercontent.com/secret?sig=secret"
	for name, testCase := range map[string]struct {
		// handler is what the redirect leads to; nil breaks the connection.
		handler http.Handler
		wantLog string
	}{
		"a broken connection":   {nil, "the test has nothing there"},
		"the eleventh redirect": {http.RedirectHandler(redirectedURL, http.StatusFound), "stopped after 10 redirects"},
		"a URL that doesn't parse": {http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Location", "https://release-assets.githubusercontent.com/%zz?sig=secret")
			writer.WriteHeader(http.StatusFound)
		}), "doesn't parse"},
	} {
		test.Run(name, func(test *testing.T) {
			testHarness, network := newRedirectHarness(test, redirectedURL)
			network.handlers[redirectedURL] = testCase.handler
			testHarness.fetcher.attempt(context.Background())
			testHarness.checkFailed(test, ReasonUnreachable)
			logged := testHarness.logs.String()
			if !strings.Contains(logged, testCase.wantLog) || !strings.Contains(logged, "release-assets.githubusercontent.com") ||
				strings.Contains(logged, "secret") {
				test.Errorf("the log has %s, want the server and %q, and nothing else of the URL", logged, testCase.wantLog)
			}
		})
	}
}

// Spec m1/agent-update, AC-13: a change of the redirect servers has a fetcher
// that waits after a refused redirect try again at once, with the new list.
func TestARedirectServerChangeWakesTheFetcher(test *testing.T) {
	testHarness, _ := newRedirectHarness(test, "https://assets.example.com/file")
	testHarness.fetcher.initialBackoff = time.Hour
	testHarness.fetcher.maximumBackoff = time.Hour
	stop := testHarness.startRun()
	defer stop()

	testHarness.waitForStatus(test, StateFailed, ReasonRedirectRefused)
	testHarness.setRedirectServers(test, "assets.example.com")
	testHarness.waitForStatus(test, StateVerified, "")
}

// AC-8, AC-11: a file over its size cap is refused, whether or not its
// length is declared, and audited as a verification failure.
func TestFilesOverTheirSizeCapsAreRefused(test *testing.T) {
	oversizedManifest := bytes.Repeat([]byte(" "), release.MaximumManifestSize+1)
	oversizedSignature := bytes.Repeat([]byte(" "), release.MaximumSignatureSize+1)
	for _, oversized := range []struct {
		name string
		path string
		file servedFile
	}{
		{"declared manifest", manifestPath, servedFile{status: http.StatusOK, body: oversizedManifest}},
		{"streamed manifest", manifestPath, servedFile{status: http.StatusOK, body: oversizedManifest, streamed: true}},
		{"declared signature", signaturePath, servedFile{status: http.StatusOK, body: oversizedSignature}},
		{"streamed signature", signaturePath, servedFile{status: http.StatusOK, body: oversizedSignature, streamed: true}},
	} {
		testHarness := newHarness(test, testBuildVersion)
		testHarness.publishGenuine(test)
		testHarness.point.serveFile(oversized.path, oversized.file)
		testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
		testHarness.fetcher.attempt(context.Background())

		testHarness.checkFailed(test, ReasonTooLarge)
		records := testHarness.auditRecords(test)
		if len(records) != 1 || records[0].Details["reason"] != string(ReasonTooLarge) {
			test.Errorf("%s: audit entries %+v, want one tooLarge failure", oversized.name, records)
		}
	}
}

// AC-8: a file that doesn't arrive within the timeout is a network error.
func TestASlowFileTimesOut(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.fetcher.fileTimeout = 50 * time.Millisecond
	testHarness.point.handle(manifestPath, func(_ http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
		// Returning would answer with an empty 200, which the client can still read while it hangs up.
		panic(http.ErrAbortHandler)
	})
	testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
	started := time.Now()
	testHarness.fetcher.attempt(context.Background())
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		test.Errorf("the attempt took %v, want it cut off by the 50ms timeout", elapsed)
	}
	testHarness.checkFailed(test, ReasonUnreachable)
}

// AC-9, AC-11: files that are fetched but don't verify, aren't the hub's
// release or don't parse are never stored, and each failure is audited with
// its reason, never with error text.
func TestRejectedManifestsAreNotStored(test *testing.T) {
	otherSigner := releasetest.NewSigner(test)
	genuine := releasetest.Manifest(test, testReleaseVersion)
	otherVersion := releasetest.Manifest(test, "0.2.0")
	unparseable := []byte(`{"formatVersion": 1, "version": "0.3.0", "artifacts": []}`)
	for _, rejected := range []struct {
		name            string
		manifestFile    []byte
		signatureFile   func(signer releasetest.Signer) []byte
		hasNoTrustedKey bool
		want            Reason
	}{
		{"signed by an untrusted key", genuine, func(releasetest.Signer) []byte { return otherSigner.Sign(genuine) }, false, ReasonSignature},
		{"a changed manifest", append(append([]byte{}, genuine...), ' '), func(signer releasetest.Signer) []byte { return signer.Sign(genuine) }, false, ReasonSignature},
		{"a malformed signature", genuine, func(releasetest.Signer) []byte { return []byte("not a signature\n") }, false, ReasonSignature},
		{"a build with no trusted key", genuine, func(signer releasetest.Signer) []byte { return signer.Sign(genuine) }, true, ReasonSignature},
		{"another release", otherVersion, func(signer releasetest.Signer) []byte { return signer.Sign(otherVersion) }, false, ReasonVersionMismatch},
		{"a manifest that doesn't parse", unparseable, func(signer releasetest.Signer) []byte { return signer.Sign(unparseable) }, false, ReasonParse},
	} {
		testHarness := newHarness(test, testBuildVersion)
		if rejected.hasNoTrustedKey {
			testHarness.fetcher = testHarness.newFetcher(test, testBuildVersion, nil)
		}
		testHarness.point.publish(rejected.manifestFile, rejected.signatureFile(testHarness.signer))
		testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
		if testHarness.fetcher.attempt(context.Background()) {
			test.Errorf("%s: the attempt succeeded", rejected.name)
			continue
		}

		testHarness.checkFailed(test, rejected.want)
		if stored := testHarness.storedVersions(test); len(stored) != 0 {
			test.Errorf("%s: stored %v, want nothing", rejected.name, stored)
		}
		records := testHarness.auditRecords(test)
		if len(records) != 1 {
			test.Errorf("%s: audit entries %+v, want one", rejected.name, records)
			continue
		}
		failed := records[0]
		wantDetails := fmt.Sprint(map[string]any{"version": testReleaseVersion, "reason": string(rejected.want), "stored": false})
		if failed.Action != "release.verification_failed" || failed.Result != audit.ResultFailure ||
			failed.ActorType != audit.ActorSystem || fmt.Sprint(failed.Details) != wantDetails {
			test.Errorf("%s: audit entry %+v, want release.verification_failed with exactly %s", rejected.name, failed, wantDetails)
		}
	}
}

// AC-11: a verification failure is audited once until the outcome changes;
// network errors are logged and never audited.
func TestVerificationFailuresAreAuditedOncePerOutcome(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.setReleaseFilesURLQuietly(test, testHarness.point.releaseFilesURL())
	otherSigner := releasetest.NewSigner(test)
	genuine := releasetest.Manifest(test, testReleaseVersion)
	unparseable := []byte(`{}`)
	publishForged := func() { testHarness.point.publish(genuine, otherSigner.Sign(genuine)) }
	publishUnparseable := func() { testHarness.point.publish(unparseable, testHarness.signer.Sign(unparseable)) }
	withdraw := func() {
		testHarness.point.serveFile(manifestPath, servedFile{status: http.StatusNotFound})
	}
	serverError := func() {
		testHarness.point.serveFile(manifestPath, servedFile{status: http.StatusInternalServerError})
	}

	for _, step := range []func(){publishForged, publishForged, withdraw, serverError, publishForged, publishUnparseable, publishUnparseable, publishForged} {
		step()
		testHarness.fetcher.attempt(context.Background())
	}

	records := testHarness.auditRecords(test)
	reasons := make([]string, 0, len(records))
	for _, record := range records {
		reason, _ := record.Details["reason"].(string)
		reasons = append(reasons, reason)
	}
	if strings.Join(reasons, " ") != "signature parse signature" {
		test.Errorf("audited reasons %v, want signature, parse, signature", reasons)
	}
	logs := testHarness.logs.String()
	if !strings.Contains(logs, `"reason":"notFound"`) || !strings.Contains(logs, `"reason":"unreachable"`) {
		test.Errorf("the network errors weren't logged with their reasons; logs:\n%s", logs)
	}
}

// AC-9: on a later start the stored copy is verified again instead of
// fetching, and that writes no import entry.
func TestAStoredReleaseIsVerifiedInsteadOfFetched(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.publishGenuine(test)
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
	testHarness.loadStored(test)
	testHarness.runToCompletion(test)
	fetched := len(testHarness.point.requests())

	testHarness.fetcher = testHarness.newFetcher(test, testBuildVersion, []release.TrustedKey{testHarness.signer.TrustedKey(test)})
	testHarness.loadStored(test)
	testHarness.runToCompletion(test)

	if requests := testHarness.point.requests(); len(requests) != fetched {
		test.Errorf("requested %v after the restart, want nothing more", requests[fetched:])
	}
	current := testHarness.fetcher.Status().Verified
	if current == nil || current.Manifest.Version != testReleaseVersion || !current.FetchedAt.Equal(testFetchTime) {
		test.Errorf("current release %+v, want the stored %s with its fetch time", current, testReleaseVersion)
	}
	if records := testHarness.auditRecords(test); len(records) != 1 {
		test.Errorf("release audit entries %+v, want only the first import", records)
	}
}

// AC-9, AC-11: a stored copy that no longer verifies is audited as stored,
// and the release is fetched again and replaces it.
func TestAStoredReleaseThatFailsIsFetchedAgain(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.publishGenuine(test)
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
	testHarness.loadStored(test)
	testHarness.runToCompletion(test)
	_, tamperError := testHarness.mainDatabase.ExecContext(context.Background(),
		"UPDATE releases SET manifest = CAST(manifest || ' ' AS BLOB) WHERE version = ?", testReleaseVersion)
	if tamperError != nil {
		test.Fatal(tamperError)
	}

	testHarness.fetcher = testHarness.newFetcher(test, testBuildVersion, []release.TrustedKey{testHarness.signer.TrustedKey(test)})
	testHarness.loadStored(test)
	testHarness.checkFailed(test, ReasonSignature)
	testHarness.runToCompletion(test)

	current := testHarness.fetcher.Status().Verified
	if current == nil || !bytes.Equal(current.ManifestFile, releasetest.Manifest(test, testReleaseVersion)) {
		test.Fatalf("no verified release after fetching again; status %+v", testHarness.fetcher.Status())
	}
	reloaded := testHarness.newFetcher(test, testBuildVersion, []release.TrustedKey{testHarness.signer.TrustedKey(test)})
	if loadError := reloaded.LoadStored(context.Background()); loadError != nil {
		test.Fatal(loadError)
	}
	if reloaded.Status().Verified == nil {
		test.Error("the stored copy wasn't replaced by the fetched one")
	}

	records := testHarness.auditRecords(test)
	actions := make([]string, 0, len(records))
	for _, record := range records {
		actions = append(actions, fmt.Sprintf("%s(stored=%v)", record.Action, record.Details["stored"]))
	}
	want := "release.imported(stored=<nil>) release.verification_failed(stored=true) release.imported(stored=<nil>)"
	if strings.Join(actions, " ") != want {
		test.Errorf("release audit entries %v, want %s", actions, want)
	}
}

// AC-10: Current and Status are safe to call while the fetcher runs.
func TestStatusIsSafeDuringARun(test *testing.T) {
	testHarness := newHarness(test, testBuildVersion)
	testHarness.publishGenuine(test)
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
	testHarness.loadStored(test)
	stop := testHarness.startRun()
	defer stop()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		// Read concurrently with Run, for the race detector.
		status := testHarness.fetcher.Status()
		if status.Verified != nil {
			return
		}
		if status.State == StateFailed {
			test.Fatalf("status %+v, want the release verified", status)
		}
	}
	test.Fatal("no verified release within 10s")
}
