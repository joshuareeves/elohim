package hub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/agents"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/backupruns"
	"elohim/internal/hub/database"
	"elohim/internal/hub/history"
	"elohim/internal/hub/httpserver"
	"elohim/internal/hub/hubkeys"
	"elohim/internal/hub/hubrelease"
	"elohim/internal/hub/live"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/modules"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/screens"
	"elohim/internal/hub/settings"
	"elohim/internal/hub/vault"
	"elohim/internal/hub/zones"
	"elohim/internal/shared/release"
	"elohim/internal/shared/version"
	"elohim/web"
)

// drainTimeout is how long in-flight requests get to finish at shutdown.
const drainTimeout = 10 * time.Second

// mainDatabasePath is where the hub keeps elohim.db.
func mainDatabasePath(dataDirectory string) string {
	return filepath.Join(dataDirectory, "elohim.db")
}

// auditDatabasePath is where the hub keeps audit.db.
func auditDatabasePath(dataDirectory string) string {
	return filepath.Join(dataDirectory, "audit.db")
}

// metricsDatabasePath is where the hub keeps metrics.db.
func metricsDatabasePath(dataDirectory string) string {
	return filepath.Join(dataDirectory, "metrics.db")
}

// snapshotDirectory is where pre-migration snapshots of elohim.db go.
func snapshotDirectory(dataDirectory string) string {
	return filepath.Join(dataDirectory, "snapshots")
}

// Run runs the hub until ctx is cancelled (the caller cancels it on SIGTERM
// or SIGINT), then shuts down gracefully: it stops accepting connections,
// lets in-flight requests finish for up to drainTimeout, closes the live
// channel's connections (giving their peers up to drainTimeout to answer),
// and closes the main database, which checkpoints its
// WAL.
//
// Before anything else it checks the addresses of releases that it was built with
// (settings.DefaultAddresses). Then it checks its folders (openHubData), and
// creates the data directory if needed (owner-only; an existing one must already be).
// In its container it refuses to start unless its data and its master key are on volumes
// with a name or folders of the machine. It locks its data until it returns, and refuses to
// start if another hub has it. It then finishes a restore that was interrupted, or deletes what
// is left of it (restore.HubData), and only then looks at its databases and the master key file
// (checkStart). It deletes what interrupted backups left
// (backup.Folder), and opens and migrates elohim.db (database.MigrateMain),
// so nothing is served on a schema the hub doesn't know. It then opens audit.db
// (database.MigrateAudit) before anything is audited, completes a restore if this is the first
// start after one (completeRestore), opens the vault with
// the master key file, and loads the agent CA, the hub identity and the TLS
// certificate, creating whichever doesn't exist yet (first start) and
// replacing a TLS certificate that can't be used or runs out soon. It verifies the stored manifest
// of its release, if any, and then fetches it in the background until it has
// a verified one (hubrelease), stopping that before it returns. It dials
// the agents of the registered machines in the background too (agents),
// storing the metrics they stream, and closes those connections before it
// returns. What the live channel's clients follow is published from the
// background as well: new samples as they are stored (agents), and every few
// seconds which machines changed (machines.Registry.PublishChanges). Both end
// before the live channel closes. Once it listens, it records that its version works with the main
// database (database.RecordStart), and deletes what a restore before the last one
// replaced (restore.HubData.Confirm). While it serves, which it does over HTTPS
// only, it checks once a day whether its TLS certificate is due for replacement
// (servedCertificate). While there are no users it logs a new setup token at each
// start (accounts), once it listens. It opens metrics.db before dialing and deletes
// expired metric history in the background (history); when it stops, that ends
// after the agents' connections have closed, and metrics.db is closed last of the
// three.
//
// Once a restore from the page is ready, it does all of the above but for the lock and the folders'
// checks a second time, within the same process: it stops as at a shutdown, puts the restored data in
// the place of its own, and starts again. If that isn't possible, it starts again with the data that
// it had (hubProcess.putInPlace).
//
// It returns nil after a clean shutdown, including when ctx is cancelled
// during startup (logged as interrupted), and an error if the hub couldn't
// start or stopped unexpectedly.
func Run(ctx context.Context, config Config, logger *slog.Logger) error {
	trustedKeys, keysError := release.EmbeddedTrustedKeys()
	if keysError != nil {
		return fmt.Errorf("reading the trusted release keys: %w", keysError)
	}
	source := releaseSource{
		buildVersion: version.String(), builtInAddresses: settings.BuiltInAddresses(), trustedKeys: trustedKeys, httpClient: &http.Client{},
	}
	return run(ctx, config, logger, source, dailyCertificateSchedule(), web.BuiltUI(), newBackupFolder(config))
}

// newBackupFolder returns the folder of the hub's backups. It has to outlive every start of
// the hub within the process (backup.Folder), so Run makes it, and not run.
func newBackupFolder(config Config) *backup.Folder {
	return backup.NewFolder(backup.FolderConfig{
		Path: config.BackupDirectory, DataDirectory: config.DataDirectory,
		InContainer: config.InContainer, MountTable: config.MountTable, BlockDevices: config.BlockDevices,
	})
}

// releaseSource is what the hub's release fetcher works from: the build's
// version, the addresses of releases that it was linked with, unchecked, the
// release keys it trusts and the HTTP client it fetches with
// (http.DefaultTransport's: the system's roots and proxy variables). Run
// uses the build's own; tests pass theirs to run, since a test binary is a
// development build that never fetches.
type releaseSource struct {
	buildVersion     string
	builtInAddresses settings.Addresses
	trustedKeys      []release.TrustedKey
	httpClient       *http.Client
}

// errRequestsRunning is why a restore isn't carried out if a request still works with the databases.
var errRequestsRunning = errors.New("the hub was still working on a request when it stopped for the restore; try again")

// hubProcess is what stays the same when the hub starts again after a restore from the page.
type hubProcess struct {
	config            Config
	logger            *slog.Logger
	source            releaseSource
	defaultAddresses  settings.Addresses
	certificateChecks certificateSchedule
	uiFiles           fs.FS
	backupFolder      *backup.Folder
	// hubData has the lock on the hub's data, so no other hub can take it between two starts.
	hubData *restore.HubData
	volumes containerVolumes
}

// run is Run with the release source, the schedule of the TLS certificate's
// checks, the UI's files and the folder of the backups as parameters.
func run(
	ctx context.Context, config Config, logger *slog.Logger, source releaseSource, certificateChecks certificateSchedule, uiFiles fs.FS,
	backupFolder *backup.Folder,
) (runError error) {
	defaultAddresses, addressesError := settings.DefaultAddresses(source.buildVersion, source.builtInAddresses)
	if addressesError != nil {
		return addressesError
	}
	hubData, volumes, openDataError := openHubData(ctx, config, logger)
	if openDataError != nil {
		return unlessInterrupted(ctx, logger, namingHubUser(openDataError))
	}
	defer func() { runError = errors.Join(runError, hubData.Close()) }()
	process := &hubProcess{
		config: config, logger: logger, source: source, defaultAddresses: defaultAddresses, certificateChecks: certificateChecks, uiFiles: uiFiles,
		backupFolder: backupFolder, hubData: hubData, volumes: volumes,
	}
	var lastFailure *backupruns.Failure
	for {
		ready, startError := process.start(ctx, lastFailure)
		if ready == nil {
			return startError
		}
		lastFailure = process.putInPlace(ctx, ready, startError)
		if ctx.Err() != nil {
			return nil // it was asked to stop meanwhile
		}
	}
}

// putInPlace puts the data of a restore from the page in the place of the hub's, which has stopped for
// it. stopError is what went wrong when it did, or nil. If the restore isn't possible, nothing has
// changed: it logs and audits that, and returns the failure, for the next start to show.
func (process *hubProcess) putInPlace(ctx context.Context, ready *backupruns.ReadyRestore, stopError error) *backupruns.Failure {
	restoreError := stopError
	if restoreError == nil {
		restoreError = process.hubData.Swap(ctx, ready.Source, ready.Order)
	}
	if restoreError == nil {
		return nil
	}
	if errors.Is(restoreError, restore.ErrUnfinished) {
		process.logger.Warn("the restore was interrupted after it had begun to count; the next start finishes it", "error", restoreError)
		return nil
	}
	process.logger.Error("the restore failed; the hub goes on with the data that it had", "error", restoreError)
	// Also if the hub is to stop: the log has an entry already that says that the data was restored.
	if auditError := process.auditFailedRestore(context.WithoutCancel(ctx), ready, restoreError); auditError != nil {
		process.logger.Error("couldn't write into the audit log that the restore failed", "error", auditError)
	}
	return ready.Failed(time.Now(), restoreError)
}

// auditFailedRestore adds the entry about the failed restore to the audit log of the hub, which has
// stopped.
func (process *hubProcess) auditFailedRestore(ctx context.Context, ready *backupruns.ReadyRestore, restoreError error) error {
	auditDatabase, openError := openForCommand(ctx, auditDatabasePath(process.config.DataDirectory), database.AuditMigrations(), true, process.logger)
	if openError != nil {
		return openError
	}
	defer closeAfterCommand(auditDatabase, process.logger)
	return audit.New(auditDatabase).Append(ctx, restore.FailureEntry(ready.DataName, ready.Order, restoreError))
}

// start starts the hub, serves until ctx ends or a restore from the page is ready, and stops the hub. If
// it stopped for a restore, it returns that: then nothing works with the data any more, unless startError
// says otherwise. lastFailure is the backup or restore that failed before this start, or nil.
func (process *hubProcess) start(ctx context.Context, lastFailure *backupruns.Failure) (ready *backupruns.ReadyRestore, startError error) {
	config, logger, hubData, backupFolder := process.config, process.logger, process.hubData, process.backupFolder
	if finishError := finishRestore(ctx, hubData, logger); finishError != nil {
		return nil, unlessInterrupted(ctx, logger, namingHubUser(finishError))
	}
	hasMainDatabase, checkError := checkStart(ctx, config, process.volumes, logger)
	if checkError != nil {
		return nil, unlessInterrupted(ctx, logger, namingHubUser(checkError))
	}
	// Before the migration, whose snapshot may need the space.
	if copiesError := backupFolder.DeleteLeftoverCopies(); copiesError != nil {
		logger.Warn("couldn't delete what an interrupted backup left in the data folder; the next start tries again", "error", copiesError)
	}
	stopDeletingPartialFiles := startDeletingPartialFiles(ctx, backupFolder, logger)
	defer stopDeletingPartialFiles()
	mainDatabase, openError := database.Open(ctx, mainDatabasePath(config.DataDirectory))
	if openError != nil {
		return nil, unlessInterrupted(ctx, logger, openError)
	}
	defer func() {
		if closeError := mainDatabase.Close(); closeError != nil {
			startError = errors.Join(startError, fmt.Errorf("closing the main database: %w", closeError))
		}
	}()
	if temporaryFilesError := database.KeepTemporaryFilesIn(ctx, mainDatabase, config.DataDirectory); temporaryFilesError != nil {
		return nil, unlessInterrupted(ctx, logger, temporaryFilesError)
	}
	migrateError := database.MigrateMain(ctx, mainDatabase, database.MainMigrations(), version.String(), snapshotDirectory(config.DataDirectory), logger)
	if migrateError != nil {
		return nil, unlessInterrupted(ctx, logger, withWayBack(ctx, config, migrateError))
	}

	auditDatabase, openAuditError := database.Open(ctx, auditDatabasePath(config.DataDirectory))
	if openAuditError != nil {
		return nil, unlessInterrupted(ctx, logger, openAuditError)
	}
	defer func() {
		if closeError := auditDatabase.Close(); closeError != nil {
			startError = errors.Join(startError, fmt.Errorf("closing the audit database: %w", closeError))
		}
	}()
	if migrateAuditError := database.MigrateAudit(ctx, auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		return nil, unlessInterrupted(ctx, logger, migrateAuditError)
	}
	auditLog := audit.New(auditDatabase)
	wasRestored, restoreError := completeRestore(ctx, hubData, mainDatabase, auditLog, logger)
	if restoreError != nil {
		return nil, unlessInterrupted(ctx, logger, restoreError)
	}
	keys, keysError := loadKeys(ctx, config.MasterKeyFile, mainDatabase, auditLog, logger, process.certificateChecks.now)
	if keysError != nil {
		return nil, unlessInterrupted(ctx, logger, keysError)
	}
	// Buffered, so a settings change never waits for the fetcher.
	fetchSettingsChanged := make(chan struct{}, 1)
	settingsStore := settings.NewStore(mainDatabase, auditLog, process.defaultAddresses, fetchSettingsChanged)
	// Before the dialer, so that the dialer is also stopped first: nothing
	// stores samples once the store closes.
	metricsStore, openMetricsError := history.Open(ctx, history.Config{
		// After a restore, a missing history is among the replaced data.
		Path: metricsDatabasePath(config.DataDirectory), IsFirstStart: !hasMainDatabase || wasRestored, Settings: settingsStore, Now: time.Now, Logger: logger,
	})
	if openMetricsError != nil {
		return nil, unlessInterrupted(ctx, logger, openMetricsError)
	}
	defer func() {
		if closeError := metricsStore.Close(); closeError != nil {
			startError = errors.Join(startError, closeError)
		}
	}()
	stopRetention := startRetention(ctx, metricsStore)
	defer stopRetention()
	requests := newRunningRequests()
	// Deferred here, so that it runs once the live channel is closed, whose connections
	// are requests too, and before the databases are.
	defer func() {
		if requests.waitForEnd(drainTimeout) {
			return
		}
		logger.Warn("a request is still running although its connection is closed")
		if ready != nil {
			startError = errors.Join(startError, errRequestsRunning)
		}
	}()
	// Before whatever publishes to it. It closes after serveUntilDone: Shutdown
	// doesn't wait for live connections.
	liveChannel, channelError := live.NewChannel(logger)
	if channelError != nil {
		return nil, channelError
	}
	// Deferred here, so that it runs after the deferred stops below of the
	// dialer and the comparison of machines: each waits until nothing of it runs
	// any more, and whatever still published once the channel is closed would fail
	// and log that as an error at a normal shutdown.
	defer func() {
		// Like the drain, it gets a deadline of its own.
		closeContext, cancelClose := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
		defer cancelClose()
		liveChannel.Close(closeContext)
	}()
	screenValidator, validatorError := screens.NewValidator()
	if validatorError != nil {
		return nil, validatorError
	}
	agentDialer, dialerError := agents.NewDialer(agents.Config{
		MainDatabase: mainDatabase, AuditLog: auditLog, AgentCA: keys.agentCA, Identity: keys.identity, Now: time.Now, Logger: logger,
		LookupIP: func(ctx context.Context, hostname string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", hostname)
		},
		MetricsStore: metricsStore, LivePublisher: liveChannel, ModuleSettings: modules.NewSettingsSource(mainDatabase),
		ScreenValidator: screenValidator,
	})
	if dialerError != nil {
		return nil, dialerError
	}
	machineRegistry := machines.NewRegistry(mainDatabase, auditLog, time.Now, agentDialer, metricsStore, logger)
	moduleRegistry := modules.NewRegistry(mainDatabase, auditLog, agentDialer, logger)
	zoneRegistry := zones.NewRegistry(mainDatabase, auditLog, machineRegistry)
	accountStore := accounts.NewStore(mainDatabase, keys.vault, auditLog, time.Now, logger, liveChannel.EndSessions)
	setupToken, setupTokenError := accountStore.IssueSetupToken(ctx)
	if setupTokenError != nil {
		return nil, unlessInterrupted(ctx, logger, setupTokenError)
	}
	// The machines registered in earlier runs; later ones are woken by the
	// registry.
	if wakeError := agentDialer.WakeAll(ctx); wakeError != nil {
		return nil, unlessInterrupted(ctx, logger, wakeError)
	}
	stopDialer := startDialer(ctx, agentDialer)
	defer stopDialer()
	releaseFetcher := hubrelease.New(hubrelease.Config{
		MainDatabase: mainDatabase, AuditLog: auditLog, Settings: settingsStore, FetchSettingsChanged: fetchSettingsChanged,
		BuildVersion: process.source.buildVersion, TrustedKeys: process.source.trustedKeys, HTTPClient: process.source.httpClient, Now: time.Now, Logger: logger,
	})
	if loadError := releaseFetcher.LoadStored(ctx); loadError != nil {
		return nil, unlessInterrupted(ctx, logger, loadError)
	}
	stopReleaseFetcher := startReleaseFetcher(ctx, releaseFetcher)
	defer stopReleaseFetcher()
	// After the stored release is loaded, or the machines that can be updated to
	// it would all change again once it is.
	stopPublishingChanges := startPublishingChanges(ctx, machineRegistry, liveChannel, releaseFetcher)
	defer stopPublishingChanges()

	var listenConfig net.ListenConfig
	listener, listenError := listenConfig.Listen(ctx, "tcp", config.ListenAddress)
	if listenError != nil {
		return nil, unlessInterrupted(ctx, logger, fmt.Errorf("listening on ELOHIM_LISTEN %s: %w", config.ListenAddress, listenError))
	}
	// It's as late as anything can still fail. The start fails without it (database.RecordStart).
	if recordError := database.RecordStart(ctx, mainDatabase, version.String()); recordError != nil {
		return nil, unlessInterrupted(ctx, logger, errors.Join(recordError, listener.Close()))
	}
	// Nothing of the start can fail any more, so the restored data works.
	if confirmError := hubData.Confirm(); confirmError != nil {
		logger.Warn("couldn't delete the data that an earlier restore had replaced", "error", confirmError)
	}
	boundAddress := listener.Addr().(*net.TCPAddr) // what a "tcp" listener has
	hubURL := addressToOpen(boundAddress, config.InContainer, os.Hostname)
	if setupToken != "" {
		// The only place where the token ever appears. A warning, so that
		// ELOHIM_LOG_LEVEL=warn doesn't hide it.
		logWithAddress(ctx, logger, slog.LevelWarn, "the hub has no users yet: create the first admin with this setup token, which the next start of the hub replaces",
			hubURL, "setup_token", setupToken, "valid_for", accounts.SetupTokenLifetime.String())
	}
	startedMessage := "hub started"
	if boundAddress.IP.IsUnspecified() && !config.InContainer {
		startedMessage = "hub started; the machine's IP addresses work in the URL too"
	}
	logWithAddress(ctx, logger, slog.LevelInfo, startedMessage, hubURL, "version", version.String(), "address", boundAddress.String(),
		"certificate_fingerprint", keys.tlsCertificate.inUse().Fingerprint())
	stopCertificateChecks := startCertificateChecks(ctx, keys.tlsCertificate, process.certificateChecks.interval, hubURL)
	defer stopCertificateChecks()

	servingContext, stopServing := context.WithCancel(ctx)
	defer stopServing()
	backupRunner := backupruns.NewRunner(ctx, backupruns.Config{
		Folder: backupFolder, Data: hubData, DataDirectory: config.DataDirectory, InContainer: config.InContainer, MainDatabase: mainDatabase,
		KeyVault: keys.vault, Settings: settingsStore, AuditLog: auditLog, HubVersion: version.String(), LastFailure: lastFailure,
		StopHub: stopServing, Now: time.Now, Logger: logger,
	})
	server := httpserver.New(logger, keys.tlsCertificate.forHandshake, process.uiFiles, boundAddress, liveChannel,
		accountStore, machineRegistry, moduleRegistry, zoneRegistry, keys.identity.Pin, settingsStore, metricsStore, releaseFetcher, backupRunner)
	server.Handler = requests.counting(server.Handler)
	serveError := serveUntilDone(servingContext, server, limitConnections(listener, hubConnectionLimits, time.Now, logger), drainTimeout, logger)
	return backupRunner.Stop(), serveError
}

// startDeletingPartialFiles deletes what interrupted backups left in the folder of the
// backups, in the background, and returns the function that stops it and waits for it to end.
// That doesn't take long on a share that hangs either (backup.Folder.DeletePartialFiles).
func startDeletingPartialFiles(ctx context.Context, backupFolder *backup.Folder, logger *slog.Logger) func() {
	deletingContext, cancelDeleting := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if deleteError := backupFolder.DeletePartialFiles(deletingContext); deleteError != nil {
			logger.Warn("couldn't delete the incomplete file that an interrupted backup left in the folder of the backups; the next start tries again, and it does no harm there", "error", deleteError)
		}
	}()
	return func() {
		cancelDeleting()
		<-stopped
	}
}

// startReleaseFetcher runs the release fetcher in the background and
// returns the function that stops it and waits for it to end.
func startReleaseFetcher(ctx context.Context, releaseFetcher *hubrelease.Fetcher) func() {
	fetcherContext, cancelFetcher := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		releaseFetcher.Run(fetcherContext)
	}()
	return func() {
		cancelFetcher()
		<-stopped
	}
}

// startPublishingChanges publishes which machines changed on liveChannel, in the
// background, and returns the function that stops it and waits for it to end.
func startPublishingChanges(
	ctx context.Context, machineRegistry *machines.Registry, liveChannel *live.Channel, releaseFetcher *hubrelease.Fetcher,
) func() {
	publishingContext, cancelPublishing := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		machineRegistry.PublishChanges(publishingContext, liveChannel, func() string { return releaseFetcher.Status().VerifiedVersion() })
	}()
	return func() {
		cancelPublishing()
		<-stopped
	}
}

// startRetention runs the deletion of expired metric history in the
// background and returns the function that stops it and waits for it to end.
func startRetention(ctx context.Context, metricsStore *history.SQLiteStore) func() {
	retentionContext, cancelRetention := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		metricsStore.RunRetention(retentionContext)
	}()
	return func() {
		cancelRetention()
		<-stopped
	}
}

// startDialer runs the dialer of agents in the background and returns the
// function that stops it and waits for its connections to close.
func startDialer(ctx context.Context, agentDialer *agents.Dialer) func() {
	dialerContext, cancelDialer := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		agentDialer.Run(dialerContext)
	}()
	return func() {
		cancelDialer()
		<-stopped
	}
}

// loadedKeys are the keys and certificates that the hub loads at its start.
type loadedKeys struct {
	// vault has the secrets that aren't loaded at the start.
	vault *vault.Vault
	// agentCA signs the certificates of enrolling agents.
	agentCA *hubkeys.AgentCA
	// identity is the key the hub proves itself with to agents, whose pin
	// registered machines' agents are started with.
	identity *hubkeys.Identity
	// tlsCertificate is what browsers see.
	tlsCertificate *servedCertificate
}

// loadKeys opens the vault and loads, or on first start creates, the hub's
// keys and certificates, logging the CA fingerprint and the hub pin. now is
// the clock that the TLS certificate's age is judged by.
func loadKeys(
	ctx context.Context, masterKeyFile string, mainDatabase *sql.DB, auditLog *audit.Log, logger *slog.Logger, now func() time.Time,
) (loadedKeys, error) {
	keyVault, openVaultError := vault.Open(ctx, mainDatabase, masterKeyFile, auditLog, logger)
	if openVaultError != nil {
		return loadedKeys{}, fmt.Errorf("opening the vault: %w", openVaultError)
	}

	agentCA, agentCAError := hubkeys.LoadOrCreateAgentCA(ctx, mainDatabase, keyVault, auditLog)
	if agentCAError != nil {
		return loadedKeys{}, agentCAError
	}
	logger.Info("agent CA ready", "id", agentCA.ID, "algorithm", string(agentCA.Algorithm), "fingerprint", agentCA.Fingerprint())

	identity, identityError := hubkeys.LoadOrCreateIdentity(ctx, mainDatabase, keyVault, auditLog)
	if identityError != nil {
		return loadedKeys{}, identityError
	}
	logger.Info("hub identity ready", "id", identity.ID, "algorithm", string(identity.Algorithm), "pin", identity.Pin)

	certificateStore := &hubkeys.TLSCertificateStore{
		MainDatabase: mainDatabase, KeyVault: keyVault, AuditLog: auditLog, HostName: os.Hostname, Now: now, Logger: logger,
	}
	certificate, certificateError := certificateStore.LoadOrCreate(ctx)
	if certificateError != nil {
		return loadedKeys{}, certificateError
	}
	return loadedKeys{
		vault: keyVault, agentCA: agentCA, identity: identity,
		tlsCertificate: &servedCertificate{store: certificateStore, currentCertificate: certificate},
	}, nil
}

// fileExists reports whether there is anything at path.
func fileExists(path string) (bool, error) {
	_, inspectError := os.Stat(path)
	if errors.Is(inspectError, os.ErrNotExist) {
		return false, nil
	}
	if inspectError != nil {
		return false, fmt.Errorf("checking for %s: %w", path, inspectError)
	}
	return true, nil
}

// errOpenToOthers is in checkDataDirectory's error for a data directory that others
// than its owner can use.
var errOpenToOthers = errors.New("group or others can access it")

// checkDataDirectory returns an error unless the data directory exists and is
// owner-only: it holds the database, its WAL and snapshots, and the hub doesn't
// change the mode of a directory it didn't create (the operator may have
// reasons; they decide). The error wraps os.ErrNotExist if it's missing.
func checkDataDirectory(dataDirectory string) error {
	directoryInformation, inspectError := os.Stat(dataDirectory)
	if inspectError != nil {
		return fmt.Errorf("checking ELOHIM_DATA_DIR %s: %w", dataDirectory, inspectError)
	}
	if !directoryInformation.IsDir() {
		return fmt.Errorf("ELOHIM_DATA_DIR %s is not a directory", dataDirectory)
	}
	if permissions := directoryInformation.Mode().Perm(); permissions&0o077 != 0 {
		return fmt.Errorf("ELOHIM_DATA_DIR %s has mode %04o, so %w: it must be 0700 (chmod 0700 %s)",
			dataDirectory, permissions, errOpenToOthers, dataDirectory)
	}
	return nil
}

// unlessInterrupted returns startupError, unless it was caused by ctx being
// cancelled (a shutdown signal) while starting up: then the failure is the
// expected result of being stopped, so it's logged and the hub stops
// cleanly. Every startup step reports cancellation as context.Canceled:
// database/sql and modernc return ctx.Err(), even for a statement such as
// VACUUM INTO interrupted part-way; goose wraps with %w; net wraps a
// cancelled lookup. Only a commit can return sql.ErrTxDone instead, if database/sql
// has rolled the transaction back for the cancellation already. A genuine failure is returned even if a signal arrives
// at the same time. Migrations run in transactions and failed snapshots are
// removed, so an interrupted startup leaves nothing half-done. Key creations
// (master key, agent CA, hub identity, TLS certificate) append their audit
// entry before they become durable, so one interrupted part-way leaves no key
// without its entry, and the next start creates it again. An interrupted
// replacement of the TLS certificate leaves the old one.
func unlessInterrupted(ctx context.Context, logger *slog.Logger, startupError error) error {
	isCancellation := errors.Is(startupError, context.Canceled) || errors.Is(startupError, sql.ErrTxDone)
	if ctx.Err() == nil || !isCancellation {
		return startupError
	}
	logger.Info("startup interrupted by a shutdown signal", "error", startupError)
	return nil
}

// serveUntilDone serves HTTPS on listener until ctx is cancelled, then shuts
// the server down, giving in-flight requests up to drain to finish before
// their connections are closed. Running out of time is logged, not an error:
// the hub was asked to stop and it stops.
func serveUntilDone(ctx context.Context, server *http.Server, listener net.Listener, drain time.Duration, logger *slog.Logger) error {
	served := make(chan error, 1)
	go func() {
		// The certificate comes from the server's TLSConfig.
		served <- server.ServeTLS(listener, "", "")
	}()

	select {
	case serveError := <-served:
		// ServeTLS only returns early when it fails: nothing has shut it down.
		return fmt.Errorf("serving HTTPS: %w", serveError)
	case <-ctx.Done():
	}

	logger.Info("shutting down", "drain_timeout", drain)
	// ctx is already cancelled; the drain needs a deadline of its own.
	drainContext, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), drain)
	defer cancelDrain()
	if shutdownError := server.Shutdown(drainContext); shutdownError != nil {
		logger.Warn("in-flight requests didn't finish in time; closing their connections", "error", shutdownError)
		if closeError := server.Close(); closeError != nil {
			return fmt.Errorf("closing HTTPS connections: %w", closeError)
		}
	}
	// Wait for ServeTLS, so its goroutine doesn't outlive the caller. After
	// Shutdown or Close it returns http.ErrServerClosed.
	if serveError := <-served; !errors.Is(serveError, http.ErrServerClosed) {
		return fmt.Errorf("serving HTTPS: %w", serveError)
	}
	return nil
}
