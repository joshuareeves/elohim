package vault

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// AC-13: the types holding key material print only their ID, through every
// fmt verb and both slog handlers, also when nested in another value.
func TestKeyHoldingTypesPrintOnlyTheirID(test *testing.T) {
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	signer, createError := createSigner(test, stores, keyVault, Ed25519)
	if createError != nil {
		test.Fatal(createError)
	}
	privateKey, isEd25519 := signer.(*memorySigner).key.(ed25519.PrivateKey)
	if !isEd25519 {
		test.Fatal("the created key isn't Ed25519")
	}
	seal := newTestSeal(test, keyVault, "a backup")
	cases := []struct {
		name     string
		value    any
		id       string
		material []byte
	}{
		{"master key", keyVault.masterKey, keyVault.MasterKeyID(), keyVault.masterKey.material},
		{"vault", keyVault, keyVault.MasterKeyID(), keyVault.masterKey.material},
		{"signer", signer, signer.ID(), privateKey.Seed()},
		// With words that only its own methods print: its fields have the ID too.
		{"backup seal", seal, "backup seal with master key " + keyVault.MasterKeyID(), testSealKey(test, keyVault)},
		// Dereferenced: fmt can't call pointer methods on these values.
		{"dereferenced vault", *keyVault, keyVault.MasterKeyID(), keyVault.masterKey.material},
		{"dereferenced signer", *signer.(*memorySigner), signer.ID(), privateKey.Seed()},
		{"dereferenced backup seal", *seal, "backup seal with master key " + keyVault.MasterKeyID(), testSealKey(test, keyVault)},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			outputs := map[string]string{}
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%q"} {
				outputs[verb] = fmt.Sprintf(verb, testCase.value)
			}
			// Nested, as a field of a struct being printed.
			outputs["nested %+v"] = fmt.Sprintf("%+v", struct{ Held any }{testCase.value})
			for handlerName, newHandler := range map[string]func(*bytes.Buffer) slog.Handler{
				"slog text": func(logs *bytes.Buffer) slog.Handler { return slog.NewTextHandler(logs, nil) },
				"slog JSON": func(logs *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(logs, nil) },
			} {
				var logs bytes.Buffer
				slog.New(newHandler(&logs)).Info("logging a key holder", "value", testCase.value)
				outputs[handlerName] = logs.String()
			}

			for format, output := range outputs {
				if !strings.Contains(output, testCase.id) {
					test.Errorf("%s gives %q, want the ID %s", format, output, testCase.id)
				}
				for _, encoded := range []string{
					string(testCase.material), hex.EncodeToString(testCase.material),
					base64.StdEncoding.EncodeToString(testCase.material), base64.RawStdEncoding.EncodeToString(testCase.material),
					// How fmt prints a byte slice inside a struct: decimal numbers.
					strings.Trim(fmt.Sprintf("%d", testCase.material[:8]), "[]"),
				} {
					if strings.Contains(output, encoded) {
						test.Errorf("%s output contains the key material", format)
					}
				}
			}
		})
	}
}
