package vault

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"testing"
)

func newTestSeal(test *testing.T, keyVault *Vault, content string) *BackupSeal {
	test.Helper()
	seal, sealError := keyVault.NewBackupSeal()
	if sealError != nil {
		test.Fatal(sealError)
	}
	if _, writeError := seal.Write([]byte(content)); writeError != nil {
		test.Fatal(writeError)
	}
	return seal
}

// m2/backup AC-5: the seal is an HMAC-SHA-256 whose key comes from the master key, and
// isn't the master key itself. It fits what it was made of, and nothing else.
func TestBackupSealFitsOnlyWhatItWasMadeOf(test *testing.T) {
	keyVault, otherVault := openTestVault(test, openTestStores(test)), openTestVault(test, openTestStores(test))
	stored := newTestSeal(test, keyVault, "a backup").Sum()

	authenticationCode := hmac.New(sha256.New, testSealKey(test, keyVault))
	authenticationCode.Write([]byte("a backup"))
	if !bytes.Equal(stored, authenticationCode.Sum(nil)) || len(stored) != BackupSealSize {
		test.Errorf("the seal is %x, want the HMAC-SHA-256 with the key for seals", stored)
	}

	for _, testCase := range []struct {
		name      string
		seal      *BackupSeal
		candidate []byte
		wantFits  bool
	}{
		{"the same content", newTestSeal(test, keyVault, "a backup"), stored, true},
		{"other content", newTestSeal(test, keyVault, "a backuP"), stored, false},
		{"more content", newTestSeal(test, keyVault, "a backup and more"), stored, false},
		{"another master key", newTestSeal(test, otherVault, "a backup"), stored, false},
		{"a part of the seal", newTestSeal(test, keyVault, "a backup"), stored[:BackupSealSize-1], false},
		{"no seal", newTestSeal(test, keyVault, "a backup"), nil, false},
	} {
		if fits := testCase.seal.Fits(testCase.candidate); fits != testCase.wantFits {
			test.Errorf("%s: the seal fits: %t, want %t", testCase.name, fits, testCase.wantFits)
		}
	}
}

// testSealKey returns the key that keyVault makes its seals with.
func testSealKey(test *testing.T, keyVault *Vault) []byte {
	test.Helper()
	sealKey, deriveError := hkdf.Key(sha256.New, keyVault.masterKey.material, nil, "elohim backup seal v1", 32)
	if deriveError != nil {
		test.Fatal(deriveError)
	}
	return sealKey
}
