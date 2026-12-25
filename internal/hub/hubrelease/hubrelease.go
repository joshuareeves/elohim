// Package hubrelease gets the hub the signed manifest of its own release
// (spec m1/release-manifest): it fetches it from the distribution point,
// verifies it, stores it in elohim.db and reports the outcome. Hub code that
// needs the release's artifacts (install bundles, agent updates) gets them
// from Fetcher.Status and nowhere else.
package hubrelease

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/distribution"
	"elohim/internal/shared/release"
	"elohim/internal/shared/version"
)

const (
	// initialBackoff and maximumBackoff bound the wait between attempts,
	// which doubles after each failure.
	initialBackoff = 10 * time.Second
	maximumBackoff = time.Hour
	// backoffJitter spreads each wait by up to 20% either way, so hubs
	// restarted together don't retry in step.
	backoffJitter = 0.2
	// fileTimeout bounds fetching one file, from connecting to the last byte.
	fileTimeout = 30 * time.Second
)

// State is whether the hub has a verified manifest of its release.
type State string

const (
	// StateNone is no verified manifest and no failure: a development
	// build, no release files URL, or the first fetch still under way, which
	// is also the first with a changed URL or changed redirect servers.
	StateNone State = "none"
	// StateVerified is a verified manifest of the hub's own release.
	StateVerified State = "verified"
	// StateFailed is the last attempt to get one having failed.
	StateFailed State = "failed"
)

// Reason says why the hub has no verified manifest, with the API's values.
// It's a fixed code, never error text: the distribution point is untrusted,
// and detailed network errors in the API would make the hub a prober of
// internal hosts.
type Reason string

const (
	// ReasonDevelopmentBuild is a build without a release version, which
	// never fetches (StateNone).
	ReasonDevelopmentBuild Reason = "developmentBuild"
	// ReasonNotConfigured is a release files URL setting without a value or a
	// default (StateNone).
	ReasonNotConfigured Reason = "notConfigured"
	// ReasonNotFound is a 404 for the manifest or its signature.
	ReasonNotFound Reason = "notFound"
	// ReasonUnreachable is a transport error, a timeout, more than 10
	// redirects or an HTTP status other than 200 and 404.
	ReasonUnreachable Reason = "unreachable"
	// ReasonRedirectRefused is a redirect to a server that isn't allowed, or
	// not over HTTPS (distribution.RedirectRefusedError).
	ReasonRedirectRefused Reason = "redirectRefused"
	// ReasonTooLarge is a file over its size cap.
	ReasonTooLarge Reason = "tooLarge"
	// ReasonSignature is a signature that doesn't verify against the trusted
	// keys, a malformed signature file, or no trusted key at all.
	ReasonSignature Reason = "signature"
	// ReasonVersionMismatch is a genuine manifest of another release.
	ReasonVersionMismatch Reason = "versionMismatch"
	// ReasonParse is a genuine manifest that doesn't parse.
	ReasonParse Reason = "parse"
)

// verificationFailures are the reasons that are audited: the fetched files
// were rejected, rather than not fetched.
var verificationFailures = map[Reason]struct{}{
	ReasonTooLarge: {}, ReasonSignature: {}, ReasonVersionMismatch: {}, ReasonParse: {},
}

// Verified is the hub's verified release. Its fields are shared between
// callers and must not be modified.
type Verified struct {
	// Manifest is the parsed manifest; its Version is the hub's own.
	Manifest release.Manifest
	// ManifestFile and SignatureFile are the files as fetched, which agents
	// verify again before installing an update.
	ManifestFile  []byte
	SignatureFile []byte
	// KeyID is the signing key's minisign key ID.
	KeyID string
	// FetchedAt is when the manifest was fetched from the distribution point.
	FetchedAt time.Time
}

// Status is the outcome so far. Reason is empty when State is
// StateVerified, and for StateNone while a first fetch is under way.
// Verified is set only when State is StateVerified.
type Status struct {
	State    State
	Reason   Reason
	Verified *Verified
}

// VerifiedVersion returns the version of the verified release, without a "v",
// or "" if there is none: what the machines' agents are compared with.
func (status Status) VerifiedVersion() string {
	if status.Verified == nil {
		return ""
	}
	return status.Verified.Manifest.Version
}

// Config is what a Fetcher needs.
type Config struct {
	// MainDatabase is the migrated elohim.db, where verified manifests are
	// stored.
	MainDatabase *sql.DB
	AuditLog     *audit.Log
	// Settings is read on every attempt for the release files URL and the
	// redirect servers.
	Settings *settings.Store
	// FetchSettingsChanged wakes a waiting fetcher at once and resets its
	// backoff: the channel settings.NewStore signals. It needs a buffer
	// of one: from a signal that waits there, Status knows of a change that Run
	// hasn't got to yet, and without a buffer none ever waits.
	FetchSettingsChanged <-chan struct{}
	// BuildVersion is the hub's version (version.String()); one without a
	// release version (version.Release) never fetches.
	BuildVersion string
	// TrustedKeys are the release keys (release.EmbeddedTrustedKeys).
	TrustedKeys []release.TrustedKey
	// HTTPClient fetches the files: &http.Client{} uses the system's roots
	// and proxy variables. Each attempt uses a copy with a redirect policy of
	// its own (distribution.RedirectPolicy), whatever CheckRedirect this one
	// has.
	HTTPClient *http.Client
	// Now is the clock fetch times are recorded by: time.Now outside tests.
	Now    func() time.Time
	Logger *slog.Logger
}

// Fetcher gets and keeps the hub's verified release. Call LoadStored once
// before serving, then Run in the background; Status is safe to call
// concurrently from any goroutine at any time.
type Fetcher struct {
	mainDatabase         *sql.DB
	auditLog             *audit.Log
	settings             *settings.Store
	fetchSettingsChanged <-chan struct{}
	// buildVersion is the hub's version as given; releaseVersion is its
	// release version, "" for a build without one.
	buildVersion   string
	releaseVersion string
	trustedKeys    []release.TrustedKey
	client         *http.Client
	now            func() time.Time
	logger         *slog.Logger
	// The waits, which tests shorten.
	initialBackoff time.Duration
	maximumBackoff time.Duration
	fileTimeout    time.Duration
	// startWait starts the wait between attempts: time.NewTimer, which
	// tests replace to see each wait Run chooses and to end it at once.
	startWait func(delay time.Duration) *time.Timer

	// lastAuditedFailure is the last verification failure audited, so a
	// failure that repeats is audited once. Only LoadStored and then Run's
	// goroutine use it, one after the other, so it needs no lock.
	lastAuditedFailure auditedFailure

	mutex  sync.Mutex // guards status
	status Status
}

// auditedFailure identifies a verification failure for deduplication: its
// reason, and whether it was the stored copy that failed.
type auditedFailure struct {
	reason Reason
	stored bool
}

// New returns a fetcher for config. It does nothing until LoadStored and
// Run are called.
func New(config Config) *Fetcher {
	// Release's only error is ErrNoReleaseVersion, which comes with "": a
	// build that never fetches.
	releaseVersion, _ := version.Release(config.BuildVersion)
	return &Fetcher{
		mainDatabase: config.MainDatabase, auditLog: config.AuditLog, settings: config.Settings,
		fetchSettingsChanged: config.FetchSettingsChanged, buildVersion: config.BuildVersion, releaseVersion: releaseVersion,
		trustedKeys: config.TrustedKeys, client: config.HTTPClient, now: config.Now, logger: config.Logger,
		initialBackoff: initialBackoff, maximumBackoff: maximumBackoff, fileTimeout: fileTimeout, startWait: time.NewTimer,
		status: Status{State: StateNone},
	}
}

// BuildVersion returns the hub version the fetcher was given
// (Config.BuildVersion), whose release it gets: report it beside Status.
func (fetcher *Fetcher) BuildVersion() string {
	return fetcher.buildVersion
}

// Status returns the outcome so far, all at one moment. It's the one way hub
// code gets the release it installs and updates agents to (Verified, nil if
// there is none): take that and the reason for having none from the same
// Status, since the next one may already differ.
//
// From the moment a change of the fetch settings is stored, the outcome of the
// earlier ones is no longer reported: a fetch with the new ones is under way
// then, also while Run hasn't got to it. The one exception is the instant
// between Run taking the signal and dropping that outcome, when it's still
// reported: harmless, since the next call says otherwise.
func (fetcher *Fetcher) Status() Status {
	fetcher.mutex.Lock()
	defer fetcher.mutex.Unlock()
	// Only a fetcher that still fetches takes the signals from the channel.
	isFetching := fetcher.releaseVersion != "" && fetcher.status.Verified == nil
	if isFetching && len(fetcher.fetchSettingsChanged) > 0 {
		return Status{State: StateNone}
	}
	return fetcher.status
}

func (fetcher *Fetcher) setStatus(status Status) {
	fetcher.mutex.Lock()
	defer fetcher.mutex.Unlock()
	fetcher.status = status
}

// LoadStored verifies the stored copy of the hub's release, if there is one,
// as if it had just been fetched: that makes it current without fetching.
// Call it once, before serving. A copy that fails verification is audited
// (marked as stored) and left for Run to replace; re-verifying a good one
// writes no audit entry. A development build is marked as such and loads
// nothing. It returns an error only if the database or the audit log fails.
func (fetcher *Fetcher) LoadStored(ctx context.Context) error {
	if fetcher.releaseVersion == "" {
		fetcher.setStatus(Status{State: StateNone, Reason: ReasonDevelopmentBuild})
		return nil
	}
	var manifestFile, signatureFile []byte
	var fetchedAt int64
	scanError := fetcher.mainDatabase.QueryRowContext(ctx,
		"SELECT manifest, signature, fetched_at FROM releases WHERE version = ?", fetcher.releaseVersion).
		Scan(&manifestFile, &signatureFile, &fetchedAt)
	if errors.Is(scanError, sql.ErrNoRows) {
		return nil
	}
	if scanError != nil {
		return fmt.Errorf("loading the stored release manifest: %w", scanError)
	}
	verified, reason, verifyError := fetcher.verify(manifestFile, signatureFile)
	if verifyError != nil {
		return fetcher.fail(ctx, reason, verifyError, true)
	}
	verified.FetchedAt = time.UnixMilli(fetchedAt)
	fetcher.setStatus(Status{State: StateVerified, Verified: &verified})
	fetcher.logger.Info("loaded the stored release manifest", "version", fetcher.releaseVersion, "keyId", verified.KeyID)
	return nil
}

// Run fetches the hub's release manifest until one verifies and is stored,
// then returns; it returns at once for a development build or when
// LoadStored already found a verified copy, and when ctx is cancelled.
//
// Each attempt reads the settings afresh. After a failure it waits,
// starting at 10 seconds and doubling to an hour, with jitter; a signal on
// FetchSettingsChanged ends the wait at once, starts the backoff over and
// drops the outcome so far.
// Failures are logged, never returned: the fetcher keeps trying.
func (fetcher *Fetcher) Run(ctx context.Context) {
	if fetcher.releaseVersion == "" {
		return
	}
	if fetcher.Status().Verified != nil {
		return
	}
	backoff := fetcher.initialBackoff
	for {
		if fetcher.attempt(ctx) {
			return
		}
		wait := fetcher.startWait(jittered(backoff))
		select {
		case <-ctx.Done():
			wait.Stop()
			return
		case <-fetcher.fetchSettingsChanged:
			wait.Stop()
			backoff = fetcher.initialBackoff
			// The outcome so far is that of other settings.
			fetcher.setStatus(Status{State: StateNone})
		case <-wait.C:
			backoff = nextBackoff(backoff, fetcher.maximumBackoff)
		}
	}
}

// nextBackoff doubles backoff, up to maximum.
func nextBackoff(backoff, maximum time.Duration) time.Duration {
	return min(2*backoff, maximum)
}

// jittered returns delay spread uniformly by up to backoffJitter either way.
// The randomness isn't security-relevant; crypto/rand is used because it
// needs no seeding and no exception from the linters.
func jittered(delay time.Duration) time.Duration {
	var randomBytes [8]byte
	// crypto/rand.Read never returns an error: it crashes the program
	// instead (Go 1.24 and later).
	_, _ = rand.Read(randomBytes[:])
	// The top 53 bits make a float64 in [0, 1) with every value equally
	// likely.
	fraction := float64(binary.LittleEndian.Uint64(randomBytes[:])>>11) / (1 << 53)
	return time.Duration(float64(delay) * (1 - backoffJitter + 2*backoffJitter*fraction))
}

// attempt tries once to fetch, verify and store the manifest, and reports
// whether the hub now has its verified release. The status records the
// outcome, except when the settings or the database can't be read or
// written, which is logged and leaves it as it was, or when ctx was
// cancelled part-way.
func (fetcher *Fetcher) attempt(ctx context.Context) bool {
	values, settingsError := fetcher.settings.Get(ctx)
	if settingsError != nil {
		if ctx.Err() == nil {
			fetcher.logger.Error("couldn't read the settings", "error", settingsError)
		}
		return false
	}
	if values.ReleaseFilesURL == "" {
		fetcher.setStatus(Status{State: StateNone, Reason: ReasonNotConfigured})
		return false
	}

	verified, reason, fetchError := fetcher.fetch(ctx, values)
	if ctx.Err() != nil {
		return false
	}
	if fetchError != nil {
		if auditError := fetcher.fail(ctx, reason, fetchError, false); auditError != nil {
			fetcher.logger.Error("couldn't audit a release verification failure", "error", auditError)
		}
		return false
	}
	if storeError := fetcher.store(ctx, verified); storeError != nil {
		if ctx.Err() == nil {
			fetcher.logger.Error("couldn't store the verified release manifest", "version", fetcher.releaseVersion, "error", storeError)
		}
		return false
	}
	fetcher.setStatus(Status{State: StateVerified, Verified: &verified})
	fetcher.logger.Info("imported the release manifest", "version", fetcher.releaseVersion, "keyId", verified.KeyID)
	return true
}

// fetch downloads the manifest and its signature for the hub's release from
// under the release files URL of values and verifies them. On failure it
// returns the reason to report and an error for the log.
func (fetcher *Fetcher) fetch(ctx context.Context, values settings.Values) (Verified, Reason, error) {
	client := *fetcher.client
	client.CheckRedirect = distribution.RedirectPolicy(values.ReleaseFilesURL, values.ReleaseRedirectServers)
	// The release version is semantic versioning, so it needs no escaping
	// in a path.
	folderURL := fmt.Sprintf("%s/v%s/", values.ReleaseFilesURL, fetcher.releaseVersion)
	manifestFile, manifestReason, manifestError := fetcher.download(ctx, &client, folderURL+"manifest.json", release.MaximumManifestSize)
	if manifestError != nil {
		return Verified{}, manifestReason, fmt.Errorf("fetching manifest.json: %w", manifestError)
	}
	signatureFile, signatureReason, signatureError := fetcher.download(ctx, &client, folderURL+"manifest.json.minisig", release.MaximumSignatureSize)
	if signatureError != nil {
		return Verified{}, signatureReason, fmt.Errorf("fetching manifest.json.minisig: %w", signatureError)
	}
	verified, verifyReason, verifyError := fetcher.verify(manifestFile, signatureFile)
	if verifyError != nil {
		return Verified{}, verifyReason, verifyError
	}
	verified.FetchedAt = fetcher.now()
	return verified, "", nil
}

// download fetches one file with a GET by client, within the file timeout,
// refusing a body over maximumSize.
func (fetcher *Fetcher) download(ctx context.Context, client *http.Client, fileURL string, maximumSize int) ([]byte, Reason, error) {
	timeoutContext, cancelTimeout := context.WithTimeout(ctx, fetcher.fileTimeout)
	defer cancelTimeout()
	request, requestError := http.NewRequestWithContext(timeoutContext, http.MethodGet, fileURL, nil)
	if requestError != nil {
		return nil, ReasonUnreachable, requestError
	}
	// The setting is validated as https://, but this is where the rule
	// matters, so it's checked here too.
	if request.URL.Scheme != "https" {
		return nil, ReasonUnreachable, errors.New("the release files URL isn't HTTPS")
	}
	response, getError := client.Do(request)
	if refused, isRefused := errors.AsType[*distribution.RedirectRefusedError](getError); isRefused {
		return nil, ReasonRedirectRefused, refused
	}
	if getError != nil {
		return nil, ReasonUnreachable, distribution.WithoutURL(getError)
	}
	defer func() {
		// Only read from: a failed close loses nothing.
		_ = response.Body.Close()
	}()
	switch {
	case response.StatusCode == http.StatusNotFound:
		return nil, ReasonNotFound, errors.New("the distribution point answered 404 Not Found")
	case response.StatusCode != http.StatusOK:
		return nil, ReasonUnreachable, fmt.Errorf("the distribution point answered HTTP %d", response.StatusCode)
	case response.ContentLength > int64(maximumSize):
		return nil, ReasonTooLarge, fmt.Errorf("the file is %d bytes, over its %d-byte limit", response.ContentLength, maximumSize)
	}
	body, readError := io.ReadAll(io.LimitReader(response.Body, int64(maximumSize)+1))
	if readError != nil {
		return nil, ReasonUnreachable, readError
	}
	if len(body) > maximumSize {
		return nil, ReasonTooLarge, fmt.Errorf("the file is over its %d-byte limit", maximumSize)
	}
	return body, "", nil
}

// verify checks the files with the trusted keys and checks that the
// manifest is the hub's own release. On failure it returns the reason to
// report and an error for the log.
func (fetcher *Fetcher) verify(manifestFile, signatureFile []byte) (Verified, Reason, error) {
	manifest, keyID, verifyError := release.Verify(manifestFile, signatureFile, fetcher.trustedKeys)
	if verifyError != nil {
		return Verified{}, reasonOf(verifyError), fmt.Errorf("verifying the release manifest: %w", verifyError)
	}
	if manifest.Version != fetcher.releaseVersion {
		return Verified{}, ReasonVersionMismatch,
			fmt.Errorf("the release manifest is for release %s, not this hub's %s", manifest.Version, fetcher.releaseVersion)
	}
	return Verified{Manifest: manifest, ManifestFile: manifestFile, SignatureFile: signatureFile, KeyID: keyID}, "", nil
}

// reasonOf maps release.Verify's errors to a reason. Anything that isn't
// about size or the manifest's content is about the signature, including
// a build with no trusted key.
func reasonOf(verifyError error) Reason {
	switch {
	case errors.Is(verifyError, release.ErrManifestTooLarge), errors.Is(verifyError, release.ErrSignatureTooLarge):
		return ReasonTooLarge
	case errors.Is(verifyError, release.ErrManifestInvalid):
		return ReasonParse
	default:
		return ReasonSignature
	}
}

// fail records a failed attempt: the status, a log line, and, for a
// verification failure that isn't the one last audited, an audit entry. It
// returns an error only if the audit entry couldn't be written.
func (fetcher *Fetcher) fail(ctx context.Context, reason Reason, failure error, stored bool) error {
	fetcher.setStatus(Status{State: StateFailed, Reason: reason})
	fetcher.logger.Warn("no verified release manifest yet",
		"version", fetcher.releaseVersion, "reason", string(reason), "stored", stored, "error", failure)
	if _, isVerificationFailure := verificationFailures[reason]; !isVerificationFailure {
		return nil
	}
	failed := auditedFailure{reason: reason, stored: stored}
	if failed == fetcher.lastAuditedFailure {
		return nil
	}
	appendError := fetcher.auditLog.Append(ctx, audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     "release.verification_failed",
		TargetType: "release",
		TargetID:   fetcher.releaseVersion,
		TargetName: fetcher.releaseVersion,
		Result:     audit.ResultFailure,
		Details:    map[string]any{"version": fetcher.releaseVersion, "reason": string(reason), "stored": stored},
	})
	if appendError != nil {
		return appendError
	}
	fetcher.lastAuditedFailure = failed
	return nil
}

// store saves a verified release, replacing a stored copy of the same
// version that failed verification, with its import audit entry appended
// before the commit.
func (fetcher *Fetcher) store(ctx context.Context, verified Verified) error {
	return database.InTransaction(ctx, fetcher.mainDatabase, func(transaction *sql.Tx) error {
		_, insertError := transaction.ExecContext(ctx, `
			INSERT INTO releases (version, manifest, signature, key_id, fetched_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (version) DO UPDATE SET manifest = excluded.manifest, signature = excluded.signature,
				key_id = excluded.key_id, fetched_at = excluded.fetched_at`,
			fetcher.releaseVersion, verified.ManifestFile, verified.SignatureFile, verified.KeyID, verified.FetchedAt.UnixMilli())
		if insertError != nil {
			return fmt.Errorf("storing the release manifest: %w", insertError)
		}
		return fetcher.auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorSystem,
			Action:     "release.imported",
			TargetType: "release",
			TargetID:   fetcher.releaseVersion,
			TargetName: fetcher.releaseVersion,
			Result:     audit.ResultSuccess,
			Details:    map[string]any{"version": fetcher.releaseVersion, "keyId": verified.KeyID},
		})
	})
}
