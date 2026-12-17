package hubrelease

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	mutex  sync.Mutex // guards buffer
	buffer bytes.Buffer
}

func (locked *lockedBuffer) Write(data []byte) (int, error) {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.Write(data)
}

func (locked *lockedBuffer) String() string {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.String()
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
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), filepath.Join(directory, "snapshots"), logger)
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
func (testHarness *harness) newFetcher(test *testing.T, buildVersion string, trustedKeys []release.TrustedKey) *Fetcher {
	test.Helper()
	releaseFilesURLChanged := make(chan struct{}, 1)
	testHarness.settings = settings.NewStore(testHarness.mainDatabase, testHarness.auditLog, releaseFilesURLChanged)
	fetcher := New(Config{
		MainDatabase: testHarness.mainDatabase, AuditLog: testHarness.auditLog, Settings: testHarness.settings,
		ReleaseFilesURLChanged: releaseFilesURLChanged, BuildVersion: buildVersion, TrustedKeys: trustedKeys,
		HTTPClient: testHarness.point.server.Client(), Now: func() time.Time { return testFetchTime },
		Logger: slog.New(slog.NewJSONHandler(testHarness.logs, nil)),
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
func (testHarness *harness) publishGenuine(test *testing.T) []byte {
	test.Helper()
	manifestFile := releasetest.Manifest(test, testReleaseVersion)
	testHarness.point.publish(manifestFile, testHarness.signer.Sign(manifestFile))
	return manifestFile
}

func (testHarness *harness) setReleaseFilesURL(test *testing.T, releaseFilesURL string) {
	test.Helper()
	_, updateError := testHarness.settings.Update(context.Background(), settings.Update{
		ReleaseFilesURL: &settings.Change{Value: releaseFilesURL},
	}, "192.0.2.7")
	if updateError != nil {
		test.Fatal(updateError)
	}
}

// setReleaseFilesURLQuietly changes the setting through a store that doesn't
// signal the fetcher, so only its next attempt sees the change.
func (testHarness *harness) setReleaseFilesURLQuietly(test *testing.T, releaseFilesURL string) {
	test.Helper()
	quietSettings := settings.NewStore(testHarness.mainDatabase, testHarness.auditLog, nil)
	_, updateError := quietSettings.Update(context.Background(), settings.Update{
		ReleaseFilesURL: &settings.Change{Value: releaseFilesURL},
	}, "192.0.2.7")
	if updateError != nil {
		test.Fatal(updateError)
	}
}

func (testHarness *harness) loadStored(test *testing.T) {
	test.Helper()
	if loadError := testHarness.fetcher.LoadStored(context.Background()); loadError != nil {
		test.Fatal(loadError)
	}
}

// runToCompletion runs the fetcher until Run returns, failing the test if
// it hasn't within 10 seconds.
func (testHarness *harness) runToCompletion(test *testing.T) {
	test.Helper()
	runContext, cancelRun := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelRun()
	testHarness.fetcher.Run(runContext)
	if runContext.Err() != nil {
		test.Fatalf("Run didn't finish: status %+v, logs:\n%s", testHarness.fetcher.Status(), testHarness.logs.String())
	}
}

// startRun runs the fetcher in the background; the returned function stops
// it and reports whether Run returned within a second.
func (testHarness *harness) startRun() func() bool {
	runContext, cancelRun := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		testHarness.fetcher.Run(runContext)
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
func (testHarness *harness) waitForStatus(test *testing.T, want State, wantReason Reason) {
	test.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if status := testHarness.fetcher.Status(); status.State == want && status.Reason == wantReason {
			return
		}
		time.Sleep(time.Millisecond)
	}
	test.Fatalf("status %+v, want %s %s; logs:\n%s", testHarness.fetcher.Status(), want, wantReason, testHarness.logs.String())
}

func (testHarness *harness) checkFailed(test *testing.T, wantReason Reason) {
	test.Helper()
	status := testHarness.fetcher.Status()
	if status.State != StateFailed || status.Reason != wantReason || status.Verified != nil {
		test.Errorf("status %+v, want failed with %s", status, wantReason)
	}
	if _, found := testHarness.fetcher.Current(); found {
		test.Error("Current returned a release after a failure")
	}
}

func (testHarness *harness) storedVersions(test *testing.T) []string {
	test.Helper()
	rows, queryError := testHarness.mainDatabase.QueryContext(context.Background(), "SELECT version FROM releases ORDER BY version")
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

func (testHarness *harness) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := testHarness.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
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
	current, found := testHarness.fetcher.Current()
	if !found {
		test.Fatalf("no current release; status %+v", testHarness.fetcher.Status())
	}
	trustedKeyID := testHarness.signer.TrustedKey(test).KeyID
	if current.Manifest.Version != testReleaseVersion || !bytes.Equal(current.ManifestFile, manifestFile) ||
		current.KeyID != trustedKeyID || !current.FetchedAt.Equal(testFetchTime) || len(current.Manifest.Artifacts) != 5 {
		test.Errorf("current release %+v, want version %s signed by %s, fetched at %v", current, testReleaseVersion, trustedKeyID, testFetchTime)
	}
	if status := testHarness.fetcher.Status(); status.State != StateVerified || status.Reason != "" || status.Verified == nil {
		test.Errorf("status %+v, want verified with no reason", status)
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
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
	plainServer := httptest.NewServer(http.NotFoundHandler())
	defer plainServer.Close()

	testHarness.point.handle(manifestPath, func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, plainServer.URL+manifestPath, http.StatusFound)
	})
	testHarness.fetcher.attempt(context.Background())
	testHarness.checkFailed(test, ReasonUnreachable)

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
		testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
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
	})
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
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
		testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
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
	testHarness.setReleaseFilesURL(test, testHarness.point.releaseFilesURL())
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
	current, found := testHarness.fetcher.Current()
	if !found || current.Manifest.Version != testReleaseVersion || !current.FetchedAt.Equal(testFetchTime) {
		test.Errorf("current release %+v (found %t), want the stored %s with its fetch time", current, found, testReleaseVersion)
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

	current, found := testHarness.fetcher.Current()
	if !found || !bytes.Equal(current.ManifestFile, releasetest.Manifest(test, testReleaseVersion)) {
		test.Fatalf("no verified release after fetching again; status %+v", testHarness.fetcher.Status())
	}
	reloaded := testHarness.newFetcher(test, testBuildVersion, []release.TrustedKey{testHarness.signer.TrustedKey(test)})
	if loadError := reloaded.LoadStored(context.Background()); loadError != nil {
		test.Fatal(loadError)
	}
	if _, reloadedFound := reloaded.Current(); !reloadedFound {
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
		if _, found := testHarness.fetcher.Current(); found {
			return
		}
		// Read concurrently with Run, for the race detector.
		if status := testHarness.fetcher.Status(); status.State == StateFailed {
			test.Fatalf("status %+v, want the release verified", status)
		}
	}
	test.Fatal("no verified release within 10s")
}
