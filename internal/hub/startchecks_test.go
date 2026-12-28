package hub

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
	"elohim/internal/hub/vault"
	"elohim/web"
)

// Tests for spec m2/hub-image; AC numbers refer to it. In these tests a file stands in
// for Linux's mount table, and cmd/elohim-hub has the same with real containers.

const (
	startedInContainerMessage = "hub started" + openInContainerHint
	openInContainerHint       = "; in a browser, open https:// and the address of the machine that the hub's container runs on"
	sharedVolumeWarning       = "the master key lies on the same volume or in the same folder as the hub's data, so a copy of the data gives away the hub's secrets: give the key a volume of its own"
	emptyStartWarning         = "there is a master key but no main database, so the hub starts empty; if it had data before, stop it and correct the line for the data folder in the compose file"
)

// dataVolumeRoot and keyVolumeRoot are two volumes with a name, as mountLine's root.
const (
	dataVolumeRoot = "/var/lib/docker/volumes/elohim-hub-data/_data"
	keyVolumeRoot  = "/var/lib/docker/volumes/elohim-hub-key/_data"
)

// containerLayer is the mount table's line for what lies in the container itself.
const containerLayer = "301 200 0:84 / / ro,relatime - overlay overlay rw"

// mountLine is a line of a mount table: root, on one disk of the machine, at point.
func mountLine(root, point string) string {
	return fmt.Sprintf("326 301 8:48 %s %s rw,relatime master:91 - ext4 /dev/sdd rw", root, point)
}

// containerFolders returns two empty folders of a hub in its container, for its data
// and for its master key.
func containerFolders(test *testing.T) (dataFolder, keyFolder string) {
	test.Helper()
	dataFolder, keyFolder = ownerOnlyDirectory(test), filepath.Join(test.TempDir(), "key")
	if createDirectoryError := os.Mkdir(keyFolder, 0o700); createDirectoryError != nil {
		test.Fatal(createDirectoryError)
	}
	return dataFolder, keyFolder
}

// containerConfig is the configuration of a hub in its container, with the lines of
// mountLines mounted.
func containerConfig(test *testing.T, dataFolder, masterKeyFile string, mountLines ...string) Config {
	test.Helper()
	config := testConfig(dataFolder, "127.0.0.1:0")
	config.MasterKeyFile, config.InContainer = masterKeyFile, true
	config.MountTable = filepath.Join(test.TempDir(), "mountinfo")
	content := strings.Join(append([]string{containerLayer}, mountLines...), "\n")
	if writeError := os.WriteFile(config.MountTable, []byte(content), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	return config
}

// refusedStart runs a hub that has to refuse to start, and returns the text of its error
// and what it logged.
func refusedStart(test *testing.T, config Config) (refusal, logs string) {
	test.Helper()
	var logged bytes.Buffer
	runContext, cancelRun := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelRun()
	startError := Run(runContext, config, slog.New(slog.NewJSONHandler(&logged, nil)))
	if startError == nil {
		test.Fatalf("the hub started, want a refusal; logs:\n%s", &logged)
	}
	return startError.Error(), logged.String()
}

// checkEmpty fails the test if there is anything in folder.
func checkEmpty(test *testing.T, folder string) {
	test.Helper()
	entries, listError := os.ReadDir(folder)
	if listError != nil {
		test.Fatal(listError)
	}
	for _, entry := range entries {
		test.Errorf("the hub created %s in %s, want nothing", entry.Name(), folder)
	}
}

// checkContains fails the test for each of parts that isn't in text.
func checkContains(test *testing.T, text string, parts ...string) {
	test.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			test.Errorf("%q doesn't have %q", text, part)
		}
	}
}

// AC-7: in the container, the hub refuses to start if its data or its master key would
// be lost with it. One message names each of the folders at fault and the line that the
// compose file lacks, and no other folder. Nothing has been created or logged by then.
func TestRunInItsContainerRefusesFoldersThatDoNotLast(test *testing.T) {
	dataFolder, keyFolder := containerFolders(test)
	masterKeyFile := filepath.Join(keyFolder, "master.key")
	const unnamedVolumeRoot = "/var/lib/docker/volumes/6f285dfbec620f0fe8c596dece4e4db7413b01fdfd1b518205aa1f334fae44c4/_data"
	dataFault, keyFault := fmt.Sprintf("the data folder %s lies ", dataFolder), fmt.Sprintf("the master key's folder %s lies ", keyFolder)
	dataLine, keyLine := fmt.Sprintf("- <volume or folder>:%s", dataFolder), fmt.Sprintf("- <volume or folder>:%s", keyFolder)
	for _, testCase := range []struct {
		name         string
		mountLines   []string
		wantParts    []string
		wantNotNamed string
	}{
		{"no volumes", nil, []string{dataFault + "inside the container", keyFault + "inside the container", dataLine, keyLine}, ""},
		{"no volume for the data", []string{mountLine(keyVolumeRoot, keyFolder)}, []string{dataFault + "inside the container", dataLine}, keyFolder},
		{"no volume for the key", []string{mountLine(dataVolumeRoot, dataFolder)}, []string{keyFault + "inside the container", keyLine}, dataFolder},
		{"a volume without a name", []string{mountLine(unnamedVolumeRoot, dataFolder), mountLine(keyVolumeRoot, keyFolder)},
			[]string{dataFault + "on a volume without a name", dataLine}, keyFolder},
		{"memory", []string{mountLine(dataVolumeRoot, dataFolder), fmt.Sprintf("324 301 0:93 / %s rw - tmpfs tmpfs rw", keyFolder)},
			[]string{keyFault + "in memory", keyLine}, dataFolder},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			refusal, logs := refusedStart(test, containerConfig(test, dataFolder, masterKeyFile, testCase.mountLines...))

			checkContains(test, refusal, testCase.wantParts...)
			if testCase.wantNotNamed != "" && strings.Contains(refusal, testCase.wantNotNamed) {
				test.Errorf("%q names %s, which has a volume", refusal, testCase.wantNotNamed)
			}
			if logs != "" {
				test.Errorf("the hub logged %s, want nothing", logs)
			}
			checkEmpty(test, dataFolder)
			checkEmpty(test, keyFolder)
		})
	}

	test.Run("one folder for both", func(test *testing.T) {
		refusal, _ := refusedStart(test, containerConfig(test, dataFolder, filepath.Join(dataFolder, "master.key")))
		if count := strings.Count(refusal, dataLine); count != 1 {
			test.Errorf("%q names the missing line %d times, want once", refusal, count)
		}
	})
	test.Run("a data folder that isn't there", func(test *testing.T) {
		missingFolder := filepath.Join(test.TempDir(), "missing")
		refusedStart(test, containerConfig(test, missingFolder, masterKeyFile, mountLine(keyVolumeRoot, keyFolder)))
		if _, inspectError := os.Stat(missingFolder); !os.IsNotExist(inspectError) {
			test.Errorf("the hub created its data folder before it refused (%v)", inspectError)
		}
	})
	test.Run("a link that leads out of the volume", func(test *testing.T) {
		linkedFolder := filepath.Join(ownerOnlyDirectory(test), "linked")
		if linkError := os.Symlink(dataFolder, linkedFolder); linkError != nil {
			test.Fatal(linkError)
		}
		refusal, _ := refusedStart(test, containerConfig(test, linkedFolder, masterKeyFile, mountLine(dataVolumeRoot, filepath.Dir(linkedFolder)), mountLine(keyVolumeRoot, keyFolder)))
		checkContains(test, refusal, fmt.Sprintf("the data folder %s lies inside the container", linkedFolder))
	})
	test.Run("no mount table", func(test *testing.T) {
		config := containerConfig(test, dataFolder, masterKeyFile)
		config.MountTable = filepath.Join(test.TempDir(), "missing")
		refusal, _ := refusedStart(test, config)
		checkContains(test, refusal, config.MountTable)
	})
}

// AC-7: outside its container, the hub doesn't look for volumes.
func TestRunOutsideItsContainerNeedsNoVolumes(test *testing.T) {
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	config.MountTable = filepath.Join(test.TempDir(), "missing")
	hub := startHubWithConfig(test, config)
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
}

// AC-7: with data and key in places that last, the hub starts, and starts again. It
// warns if a copy of the data's volume or folder would have the key too.
func TestRunInItsContainerWarnsIfTheKeyLiesWithTheData(test *testing.T) {
	for _, testCase := range []struct {
		name string
		// mountLines gives the lines for the two folders.
		mountLines     func(dataFolder, keyFolder string) []string
		isKeyWithData  bool // the master key file is in the data folder
		wantTheWarning bool
	}{
		{"a volume each", func(dataFolder, keyFolder string) []string {
			return []string{mountLine(dataVolumeRoot, dataFolder), mountLine(keyVolumeRoot, keyFolder)}
		}, false, false},
		{"a folder and a volume", func(dataFolder, keyFolder string) []string {
			return []string{fmt.Sprintf("329 301 8:64 /elohim/data %s rw - ext4 /dev/sde rw", dataFolder), mountLine(keyVolumeRoot, keyFolder)}
		}, false, false},
		{"folders side by side with names that begin alike", func(dataFolder, keyFolder string) []string {
			return []string{mountLine("/srv/elohim", dataFolder), mountLine("/srv/elohim-key", keyFolder)}
		}, false, false},
		{"the same folder on two disks", func(dataFolder, keyFolder string) []string {
			return []string{fmt.Sprintf("329 301 8:64 /elohim %s rw - ext4 /dev/sde rw", dataFolder), mountLine("/elohim", keyFolder)}
		}, false, false},
		{"one volume at both places", func(dataFolder, keyFolder string) []string {
			return []string{mountLine(dataVolumeRoot, dataFolder), mountLine(dataVolumeRoot, keyFolder)}
		}, false, true},
		{"the key's folder in the data's on the machine", func(dataFolder, keyFolder string) []string {
			return []string{mountLine("/srv/elohim", dataFolder), mountLine("/srv/elohim/key", keyFolder)}
		}, false, true},
		{"the key in the data folder", func(dataFolder, _ string) []string {
			return []string{mountLine(dataVolumeRoot, dataFolder)}
		}, true, true},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataFolder, keyFolder := containerFolders(test)
			masterKeyFile := filepath.Join(keyFolder, "master.key")
			if testCase.isKeyWithData {
				masterKeyFile = filepath.Join(dataFolder, "master.key")
			}
			config := containerConfig(test, dataFolder, masterKeyFile, testCase.mountLines(dataFolder, keyFolder)...)
			for _, startName := range []string{"the first start", "the second start"} {
				hub := startHubWithConfig(test, config)
				if stopError := hub.stop(); stopError != nil {
					test.Fatalf("%s: Run returned %v, want nil", startName, stopError)
				}
				warning, isWarned := findLogEntry(test, hub.logs.String(), sharedVolumeWarning)
				if isWarned != testCase.wantTheWarning || isWarned && warning["level"] != "WARN" {
					test.Errorf("%s: the warning about one place for both is %v (logged: %t), want it logged: %t", startName, warning, isWarned, testCase.wantTheWarning)
				}
				if _, isLogged := findLogEntry(test, hub.logs.String(), emptyStartWarning); isLogged {
					test.Errorf("%s warned about a key without a database", startName)
				}
			}
		})
	}
}

// AC-7: a master key without a main database stops the hub in its container, which says
// that the data folder is probably the wrong one and how to start over, and has created
// nothing by then. A key file that is itself mounted, as a Docker secret is, looks the
// same at a first start, so the hub starts and warns, also if the file is in memory.
// Outside the container it starts.
func TestRunInItsContainerRefusesAKeyWithoutADatabase(test *testing.T) {
	dataFolder, keyFolder := containerFolders(test)
	masterKeyFile := filepath.Join(keyFolder, "master.key")
	writeRandomKeyFile(test, masterKeyFile)

	refusal, logs := refusedStart(test, containerConfig(test, dataFolder, masterKeyFile, mountLine(dataVolumeRoot, dataFolder), mountLine(keyVolumeRoot, keyFolder)))

	checkContains(test, refusal, "the data folder is probably the wrong one", dataFolder, masterKeyFile, "To start over", "remove the volume or folder that holds the master key")
	if logs != "" {
		test.Errorf("the hub logged %s, want nothing", logs)
	}
	checkEmpty(test, dataFolder)

	// As Swarm mounts a secret.
	memoryDataFolder := ownerOnlyDirectory(test)
	memoryKeyConfig := containerConfig(test, memoryDataFolder, masterKeyFile,
		mountLine(dataVolumeRoot, memoryDataFolder), fmt.Sprintf("333 301 0:77 /secret %s ro - tmpfs tmpfs rw", masterKeyFile))
	mountedKeyConfig := containerConfig(test, dataFolder, masterKeyFile, mountLine(dataVolumeRoot, dataFolder), mountLine("/home/admin/hub.key", masterKeyFile))
	for _, testCase := range []struct {
		name        string
		config      Config
		wantWarning bool
	}{
		{"a first start with the key file mounted", mountedKeyConfig, true},
		{"the next one", mountedKeyConfig, false},
		{"a first start with the key file mounted from memory", memoryKeyConfig, true},
		{"the next one from memory", memoryKeyConfig, false},
		{"outside the container", testConfig(ownerOnlyDirectory(test), "127.0.0.1:0"), false},
	} {
		testCase.config.MasterKeyFile = masterKeyFile
		hub := startHubWithConfig(test, testCase.config)
		if stopError := hub.stop(); stopError != nil {
			test.Fatalf("%s: Run returned %v, want nil", testCase.name, stopError)
		}
		if warning, isWarned := findLogEntry(test, hub.logs.String(), emptyStartWarning); isWarned != testCase.wantWarning || isWarned && warning["level"] != "WARN" {
			test.Errorf("%s: the warning about an empty hub is %v (logged: %t), want it logged: %t", testCase.name, warning, isWarned, testCase.wantWarning)
		}
	}
}

// createOlderHub fills dataDirectory with the databases of a hub of an older version,
// which has a secret, and puts its master key at masterKeyFile.
func createOlderHub(test *testing.T, dataDirectory, masterKeyFile string) {
	test.Helper()
	testContext := context.Background()
	quietLogger := slog.New(slog.DiscardHandler)
	mainDatabase, openError := database.Open(testContext, mainDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	auditDatabase, openAuditError := database.Open(testContext, auditDatabasePath(dataDirectory))
	if openAuditError != nil {
		test.Fatal(openAuditError)
	}
	olderMigrations := databasetest.MigrationsBefore(test, database.MainMigrations(), "00019")
	if migrateError := database.MigrateMain(testContext, mainDatabase, olderMigrations, "v0.1.0", test.TempDir(), quietLogger); migrateError != nil {
		test.Fatal(migrateError)
	}
	if migrateError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), quietLogger); migrateError != nil {
		test.Fatal(migrateError)
	}
	keyVault, vaultError := vault.Open(testContext, mainDatabase, masterKeyFile, audit.New(auditDatabase), quietLogger)
	if vaultError != nil {
		test.Fatal(vaultError)
	}
	if putError := keyVault.Put(testContext, "example", []byte("value")); putError != nil {
		test.Fatal(putError)
	}
	for _, closeDatabase := range []func() error{mainDatabase.Close, auditDatabase.Close} {
		if closeError := closeDatabase(); closeError != nil {
			test.Fatal(closeError)
		}
	}
}

// mainSchemaVersions returns the schema version of the hub's main database in
// dataDirectory, and the newest one that this hub knows.
func mainSchemaVersions(test *testing.T, dataDirectory string) (currentVersion, newestVersion int64) {
	test.Helper()
	pool, openError := database.OpenExisting(context.Background(), mainDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	currentVersion, newestVersion, versionsError := database.SchemaVersions(context.Background(), pool, database.MainMigrations())
	if closeError := pool.Close(); versionsError != nil || closeError != nil {
		test.Fatal(versionsError, closeError)
	}
	return currentVersion, newestVersion
}

// AC-7, "check first, then change", also outside the container: a new version that can't
// use the master key refuses before it migrates or takes a snapshot, so that the version
// before it still starts. With the right key it migrates.
func TestRunChecksTheMasterKeyBeforeItMigrates(test *testing.T) {
	for _, testCase := range []struct {
		name string
		// spoil makes the master key file unusable.
		spoil    func(test *testing.T, masterKeyFile string) error
		wantText string
	}{
		{"missing", func(_ *testing.T, masterKeyFile string) error { return os.Remove(masterKeyFile) }, "restore the file from its off-host backup"},
		{"another hub's", func(test *testing.T, masterKeyFile string) error {
			removeError := os.Remove(masterKeyFile)
			writeRandomKeyFile(test, masterKeyFile)
			return removeError
		}, "use the key file that belongs to this database"},
		{"not a key", func(_ *testing.T, masterKeyFile string) error {
			if removeError := os.Remove(masterKeyFile); removeError != nil {
				return removeError
			}
			return os.WriteFile(masterKeyFile, []byte("nonsense"), 0o400)
		}, "want one line, elohim-master-key-v1"},
		{"open to others", func(_ *testing.T, masterKeyFile string) error {
			return os.Chmod(masterKeyFile, 0o444) //nolint:gosec // G302: the loose mode is the point of this case.
		}, fmt.Sprintf("the hub runs as the user with the number %d", os.Geteuid())},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory := ownerOnlyDirectory(test)
			masterKeyFile := filepath.Join(dataDirectory, "master.key")
			createOlderHub(test, dataDirectory, masterKeyFile)
			olderVersion, _ := mainSchemaVersions(test, dataDirectory)
			if spoilError := testCase.spoil(test, masterKeyFile); spoilError != nil {
				test.Fatal(spoilError)
			}

			refusal, logs := refusedStart(test, testConfig(dataDirectory, "127.0.0.1:0"))

			checkContains(test, refusal, testCase.wantText)
			if logs != "" {
				test.Errorf("the hub logged %s, want nothing", logs)
			}
			if currentVersion, _ := mainSchemaVersions(test, dataDirectory); currentVersion != olderVersion {
				test.Errorf("the main database has version %d, want still %d", currentVersion, olderVersion)
			}
			if _, inspectError := os.Stat(snapshotDirectory(dataDirectory)); !os.IsNotExist(inspectError) {
				test.Errorf("the hub took a snapshot before it refused (%v)", inspectError)
			}
			if actions := auditActions(test, dataDirectory); !slices.Equal(actions, []string{"master_key.generated"}) {
				test.Errorf("audit actions %v, want none of the refused start", actions)
			}
		})
	}

	test.Run("the right key", func(test *testing.T) {
		dataDirectory := ownerOnlyDirectory(test)
		createOlderHub(test, dataDirectory, filepath.Join(dataDirectory, "master.key"))
		startAndStop(test, dataDirectory)
		if currentVersion, newestVersion := mainSchemaVersions(test, dataDirectory); currentVersion != newestVersion {
			test.Errorf("the main database has version %d, want %d", currentVersion, newestVersion)
		}
	})
}

// An older hub refuses a newer main database for its version, also when it can't use the
// master key, which a newer hub may keep in another way.
func TestRunRefusesANewerDatabaseBeforeItChecksTheMasterKey(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	masterKeyFile := filepath.Join(dataDirectory, "master.key")
	createOlderHub(test, dataDirectory, masterKeyFile)
	executeOn(test, mainDatabasePath(dataDirectory), "INSERT INTO goose_db_version (version_id, is_applied) VALUES (99999, 1)")
	if removeError := os.Remove(masterKeyFile); removeError != nil {
		test.Fatal(removeError)
	}

	refusal, logs := refusedStart(test, testConfig(dataDirectory, "127.0.0.1:0"))

	checkContains(test, refusal, "the main database has schema version 99999")
	if logs != "" {
		test.Errorf("the hub logged %s, want nothing", logs)
	}
}

// AC-7, "check first, then change": a hub that can't create its master key refuses
// before it logs or audits a new one, and before it creates a database.
func TestRunChecksTheMasterKeysFolderBeforeItMakesAKey(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	config := testConfig(dataDirectory, "127.0.0.1:0")
	config.MasterKeyFile = filepath.Join(test.TempDir(), "missing", "master.key")

	refusal, logs := refusedStart(test, config)

	checkContains(test, refusal, "can't create its file in "+filepath.Dir(config.MasterKeyFile))
	if logs != "" {
		test.Errorf("the hub logged %s, want nothing", logs)
	}
	// All that it has made is the file with its lock (m2/backup).
	if removeError := os.Remove(filepath.Join(dataDirectory, "hub.lock")); removeError != nil {
		test.Fatal(removeError)
	}
	checkEmpty(test, dataDirectory)
}

// Spec m2/hub-image, "Fixed for good": what a hub says about who may use its folders
// and files has the number of its user. TestHubNamesItsUserForFoldersOfOthers in
// cmd/elohim-hub has the cases that need another user.
func TestRunNamesItsUserForADataFolderOpenToOthers(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	//nolint:gosec // G302: the loose mode is the point of this test.
	if loosenPermissionsError := os.Chmod(dataDirectory, 0o750); loosenPermissionsError != nil {
		test.Fatal(loosenPermissionsError)
	}
	refusal, _ := refusedStart(test, testConfig(dataDirectory, "127.0.0.1:0"))
	checkContains(test, refusal, "it must be 0700", fmt.Sprintf("the hub runs as the user with the number %d", os.Geteuid()))
}

// AC-12: in the container, the lines that tell a user to open the hub (the setup token,
// the start and a new certificate) have no address, and say to open the machine's. The
// certificate's fingerprint stays.
func TestRunInItsContainerLogsNoAddressToOpen(test *testing.T) {
	dataFolder, keyFolder := containerFolders(test)
	config := containerConfig(test, dataFolder, filepath.Join(keyFolder, "master.key"), mountLine(dataVolumeRoot, dataFolder), mountLine(keyVolumeRoot, keyFolder))
	clock := &checkClock{currentTime: time.Now()}
	hub := startHubSignedOut(test, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, config, logger, releaseSource{buildVersion: "dev", httpClient: &http.Client{}},
			certificateSchedule{interval: testCertificateCheckInterval, now: clock.now}, web.BuiltUI(), newBackupFolder(config))
	})
	clock.set(time.Now().AddDate(10, 0, 0))
	waitUntil(test, "the certificate was replaced", func() bool { return strings.Contains(hub.logs.String(), replacedMessage) })
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}

	logs := hub.logs.String()
	loggedField(test, logs, noUsersMessage+openInContainerHint, "setup_token")
	loggedField(test, logs, startedInContainerMessage, "certificate_fingerprint")
	loggedField(test, logs, replacedMessage+openInContainerHint, "certificate_fingerprint")
	for _, entry := range logEntries(test, logs) {
		if url, hasURL := entry["url"]; hasURL {
			test.Errorf("the line %q has the address %v, want none", entry["msg"], url)
		}
	}
}
