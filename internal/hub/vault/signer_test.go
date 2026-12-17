package vault

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// AC-10, AC-12: a created signer signs through crypto.Signer, and loading
// it by ID and algorithm gives the same key.
func TestCreateSignerThenLoadSignerGivesTheSameKey(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)

	created, createError := createSigner(test, stores, keyVault, Ed25519)
	if createError != nil {
		test.Fatal(createError)
	}
	loaded, loadError := keyVault.LoadSigner(testContext, created.ID(), Ed25519)
	if loadError != nil {
		test.Fatal(loadError)
	}

	message := []byte("signed by the hub")
	signature, signError := loaded.Sign(rand.Reader, message, crypto.Hash(0))
	if signError != nil {
		test.Fatal(signError)
	}
	publicKey, isEd25519 := created.Public().(ed25519.PublicKey)
	if !isEd25519 || !ed25519.Verify(publicKey, message, signature) {
		test.Error("the loaded signer's signature doesn't verify with the created key")
	}
	if loaded.ID() != created.ID() || loaded.Algorithm() != Ed25519 {
		test.Errorf("loaded %s/%s, want %s/ed25519", loaded.ID(), loaded.Algorithm(), created.ID())
	}
}

// createSigner creates a signer in a transaction of its own and commits it,
// as hubkeys does together with the key's record.
func createSigner(test *testing.T, stores testStores, keyVault *Vault, algorithm KeyAlgorithm) (Signer, error) {
	test.Helper()
	transaction, beginError := stores.mainDatabase.BeginTx(context.Background(), nil)
	if beginError != nil {
		test.Fatal(beginError)
	}
	signer, createError := keyVault.CreateSigner(context.Background(), transaction, algorithm)
	if createError != nil {
		if rollbackError := transaction.Rollback(); rollbackError != nil {
			test.Fatal(rollbackError)
		}
		return nil, createError
	}
	if commitError := transaction.Commit(); commitError != nil {
		test.Fatal(commitError)
	}
	return signer, nil
}

// AC-11: an algorithm the hub doesn't know is refused, naming it, both when
// creating and when loading.
func TestSignersRefuseUnknownAlgorithms(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	created, createError := createSigner(test, stores, keyVault, Ed25519)
	if createError != nil {
		test.Fatal(createError)
	}

	_, loadError := keyVault.LoadSigner(testContext, created.ID(), "ml-dsa-65")
	if !errors.Is(loadError, ErrUnknownKeyAlgorithm) || !strings.Contains(loadError.Error(), "ml-dsa-65") {
		test.Errorf("LoadSigner error %v, want ErrUnknownKeyAlgorithm naming ml-dsa-65", loadError)
	}
	_, createError = createSigner(test, stores, keyVault, "rsa-1024")
	if !errors.Is(createError, ErrUnknownKeyAlgorithm) || !strings.Contains(createError.Error(), "rsa-1024") {
		test.Errorf("CreateSigner error %v, want ErrUnknownKeyAlgorithm naming rsa-1024", createError)
	}
}

// AC-8, AC-9: the private key is stored only encrypted: its bytes appear
// nowhere in the database files.
func TestCreateSignerStoresThePrivateKeyOnlyEncrypted(test *testing.T) {
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	created, createError := createSigner(test, stores, keyVault, Ed25519)
	if createError != nil {
		test.Fatal(createError)
	}
	privateKey, isEd25519 := created.(*memorySigner).key.(ed25519.PrivateKey)
	if !isEd25519 {
		test.Fatal("the created key isn't Ed25519")
	}

	// The database stays open, so its pages may still be in the WAL: both
	// files are searched.
	for _, name := range []string{"elohim.db", "elohim.db-wal", "audit.db", "audit.db-wal"} {
		content, readError := os.ReadFile(filepath.Clean(filepath.Join(stores.directory, name)))
		if errors.Is(readError, os.ErrNotExist) {
			continue
		}
		if readError != nil {
			test.Fatal(readError)
		}
		if bytes.Contains(content, privateKey.Seed()) {
			test.Errorf("%s contains the private key in plaintext", name)
		}
	}
}

// AC-12: the SecretStore methods can't reach a private key: its entry name
// is outside the secret name pattern.
func TestSecretStoreCannotReadReplaceOrDeleteAPrivateKey(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	created, createError := createSigner(test, stores, keyVault, Ed25519)
	if createError != nil {
		test.Fatal(createError)
	}
	entryName := signingKeyPrefix + created.ID()

	if value, getError := keyVault.Get(testContext, entryName); getError == nil || value != nil {
		test.Errorf("Get(%s) = %d bytes, %v; want it refused", entryName, len(value), getError)
	}
	if putError := keyVault.Put(testContext, entryName, []byte("replacement")); putError == nil {
		test.Errorf("Put(%s) succeeded, want it refused", entryName)
	}
	if deleteError := keyVault.Delete(testContext, entryName); deleteError == nil {
		test.Errorf("Delete(%s) succeeded, want it refused", entryName)
	}
	if _, loadError := keyVault.LoadSigner(testContext, created.ID(), Ed25519); loadError != nil {
		test.Errorf("the key is gone after the refused calls: %v", loadError)
	}
}

// AC-12: a signer exposes only crypto.Signer, ID, Algorithm and the
// redacting Format and LogValue; it can't be converted back to a private key.
func TestSignerExposesNoPrivateKey(test *testing.T) {
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	created, createError := createSigner(test, stores, keyVault, Ed25519)
	if createError != nil {
		test.Fatal(createError)
	}

	signerType := reflect.TypeOf(created)
	methods := make([]string, 0, signerType.NumMethod())
	for methodIndex := range signerType.NumMethod() {
		methods = append(methods, signerType.Method(methodIndex).Name)
	}
	if want := []string{"Algorithm", "Format", "ID", "LogValue", "Public", "Sign"}; !slices.Equal(methods, want) {
		test.Errorf("signer methods %v, want only %v", methods, want)
	}
	if _, isPrivateKey := any(created).(ed25519.PrivateKey); isPrivateKey {
		test.Error("the signer is an ed25519.PrivateKey")
	}
	if _, hasSeed := any(created).(interface{ Seed() []byte }); hasSeed {
		test.Error("the signer exposes its seed")
	}
}

// privateKeyResultTypes are result types that could carry private key bytes
// out of the package.
var privateKeyResultTypes = map[string]struct{}{
	"[]byte": {}, "string": {}, "any": {}, "interface{}": {}, "crypto.PrivateKey": {}, "ed25519.PrivateKey": {},
}

// allowedExportedResults are the exported functions and methods allowed to
// return one of privateKeyResultTypes, and why none of them can return a
// private key.
var allowedExportedResults = map[string]struct{}{
	"Vault.Get":         {}, // refuses signing-key entries (tested above)
	"SecretStore.Get":   {}, // the interface Vault.Get implements
	"Vault.MasterKeyID": {}, // a hash, not the key
	"Signer.ID":         {},
	"memorySigner.ID":   {}, // unexported type; reached through Signer.ID
	"Signer.Sign":       {}, // a signature
	"memorySigner.Sign": {},
}

// AC-12: no exported function, method or interface method of the package
// returns bytes, strings or private key types, other than the reviewed list.
// A new accessor that could hand out key material fails here.
func TestExportedAPIReturnsNoPrivateKeyBytes(test *testing.T) {
	files := token.NewFileSet()
	sources, globError := filepath.Glob("*.go")
	if globError != nil {
		test.Fatal(globError)
	}
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		parsed, parseError := parser.ParseFile(files, source, nil, 0)
		if parseError != nil {
			test.Fatal(parseError)
		}
		for _, declaration := range parsed.Decls {
			switch declared := declaration.(type) {
			case *ast.FuncDecl:
				if declared.Name.IsExported() {
					checkResults(test, qualifiedName(declared), declared.Type)
				}
			case *ast.GenDecl:
				checkInterfaceMethods(test, declared)
			}
		}
	}
}

func qualifiedName(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return function.Name.Name
	}
	receiverType := function.Recv.List[0].Type
	if pointer, isPointer := receiverType.(*ast.StarExpr); isPointer {
		receiverType = pointer.X
	}
	return fmt.Sprintf("%s.%s", types.ExprString(receiverType), function.Name.Name)
}

func checkInterfaceMethods(test *testing.T, declaration *ast.GenDecl) {
	test.Helper()
	for _, specification := range declaration.Specs {
		typeSpecification, isType := specification.(*ast.TypeSpec)
		if !isType || !typeSpecification.Name.IsExported() {
			continue
		}
		methods, isInterface := typeSpecification.Type.(*ast.InterfaceType)
		if !isInterface {
			continue
		}
		for _, method := range methods.Methods.List {
			signature, isFunction := method.Type.(*ast.FuncType)
			if !isFunction {
				continue // an embedded interface, e.g. crypto.Signer
			}
			checkResults(test, fmt.Sprintf("%s.%s", typeSpecification.Name.Name, method.Names[0].Name), signature)
		}
	}
}

func checkResults(test *testing.T, name string, signature *ast.FuncType) {
	test.Helper()
	if signature.Results == nil {
		return
	}
	for _, result := range signature.Results.List {
		resultType := types.ExprString(result.Type)
		if _, risky := privateKeyResultTypes[resultType]; !risky {
			continue
		}
		if _, allowed := allowedExportedResults[name]; !allowed {
			test.Errorf("%s returns %s: an exported way to return key material? Review it and add it to allowedExportedResults", name, resultType)
		}
	}
}
