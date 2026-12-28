// Package vaulttest gives tests of other packages a vault to work with. Only tests
// import it.
package vaulttest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"elohim/internal/hub/vault"
)

// masterKeyBytes is the length of a master key.
const masterKeyBytes = 32

// Open returns a vault over mainDatabase, which must be migrated and hold no
// secrets, with a master key of its own. Unlike vault.Open it audits nothing, so
// that a test finds only its own entries in the audit log.
func Open(test testing.TB, mainDatabase *sql.DB) *vault.Vault {
	test.Helper()
	return OpenIn(test, mainDatabase, test.TempDir())
}

// OpenIn is Open for a test that needs the file with the master key too: it's master.key in
// directory, as in the hub's data folder.
func OpenIn(test testing.TB, mainDatabase *sql.DB, directory string) *vault.Vault {
	test.Helper()
	key := make([]byte, masterKeyBytes)
	// It never returns an error: without random numbers it ends the program.
	_, _ = rand.Read(key)
	masterKeyFile := filepath.Join(directory, "master.key")
	keyLine := fmt.Sprintf("elohim-master-key-v1:%s\n", base64.StdEncoding.EncodeToString(key))
	if writeError := os.WriteFile(masterKeyFile, []byte(keyLine), 0o400); writeError != nil {
		test.Fatal(writeError)
	}
	keyVault, openError := vault.OpenExisting(context.Background(), mainDatabase, masterKeyFile)
	if openError != nil {
		test.Fatal(openError)
	}
	return keyVault
}
