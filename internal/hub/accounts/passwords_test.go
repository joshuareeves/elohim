package accounts

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
)

// Decisions: usernames are 1 to 64 ASCII letters, digits, dots, underscores and
// hyphens.
func TestUsernameRules(test *testing.T) {
	for _, username := range []string{"a", "Admin", "a.b_c-9", strings.Repeat("a", 64)} {
		if detail := checkUsername(username); detail != "" {
			test.Errorf("%q is refused: %s", username, detail)
		}
	}
	// The last one begins with a Cyrillic letter.
	for _, username := range []string{"", strings.Repeat("a", 65), "a b", "admin\n", "ädmin", "a@b", "a/b", "\u0430dmin"} {
		if checkUsername(username) == "" {
			test.Errorf("%q is accepted", username)
		}
	}
}

// Decisions: a password has 15 to 128 code points in NFC, whatever they are.
func TestPasswordRules(test *testing.T) {
	const decomposedLetter = "e\u0301" // é as two code points
	for _, password := range []string{
		strings.Repeat("a", 15), strings.Repeat("a", 128), strings.Repeat(" ", 15), strings.Repeat("🔑", 128), strings.Repeat(decomposedLetter, 128),
	} {
		if detail := checkPassword(password); detail != "" {
			test.Errorf("%q is refused: %s", password, detail)
		}
	}
	for _, password := range []string{
		"", strings.Repeat("a", 14), strings.Repeat("a", 129), strings.Repeat("🔑", 14), strings.Repeat(decomposedLetter, 14),
	} {
		if checkPassword(password) == "" {
			test.Errorf("%q is accepted", password)
		}
	}
}

// Decisions: a password is stored as its argon2id hash with a salt of its own,
// beside the parameters it was made with, and is the same in every Unicode form.
func TestPasswordsAreStoredAsArgon2idHashes(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	const composedForm, decomposedForm = "caf\u00e9 au lait, dix", "cafe\u0301 au lait, dix"
	setup := Setup{Token: store.issueSetupToken(test), Username: "admin", Password: decomposedForm}
	if _, setupError := store.CompleteSetup(testContext, setup, testSourceIP); setupError != nil {
		test.Fatal(setupError)
	}

	var storedHash passwordHash
	scanError := store.mainDatabase.QueryRowContext(testContext,
		"SELECT password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes FROM users").
		Scan(&storedHash.key, &storedHash.salt, &storedHash.cost.memoryKibibytes, &storedHash.cost.passes, &storedHash.cost.lanes)
	if scanError != nil {
		test.Fatal(scanError)
	}
	if want := (hashCost{memoryKibibytes: 64 * 1024, passes: 3, lanes: 4}); storedHash.cost != want || len(storedHash.salt) != 16 || len(storedHash.key) != 32 {
		test.Errorf("stored the cost %+v, a salt of %d bytes and a hash of %d, want %+v, 16 and 32", storedHash.cost, len(storedHash.salt), len(storedHash.key), want)
	}
	wantKey := argon2.IDKey([]byte(composedForm), storedHash.salt, storedHash.cost.passes, storedHash.cost.memoryKibibytes, storedHash.cost.lanes, 32)
	if !bytes.Equal(storedHash.key, wantKey) {
		test.Error("the stored hash isn't that of the password in NFC with the stored salt and parameters")
	}
	otherHash, hashError := store.hashNewPassword(testContext, decomposedForm)
	if hashError != nil || bytes.Equal(otherHash.salt, storedHash.salt) || bytes.Equal(otherHash.key, storedHash.key) {
		test.Errorf("the same password again has the same salt or hash (%v)", hashError)
	}
}

// AC-7: at most two passwords are hashed at once and eight wait. One more is
// refused at once, a client that gives up while it waits makes room, and one
// that gives up while its password is hashed doesn't.
func TestTheHashingQueueIsBounded(test *testing.T) {
	queue := newHashingQueue()
	const enoughRoom = 20
	hashingStarted, releaseHashing := make(chan struct{}, enoughRoom), make(chan struct{})
	block := func() {
		hashingStarted <- struct{}{}
		<-releaseHashing
	}
	results := make(chan error, enoughRoom)
	enter := func(ctx context.Context) { go func() { results <- queue.run(ctx, block) }() }
	hashingContext, leaveHashing := context.WithCancel(context.Background())
	defer leaveHashing()
	enter(hashingContext)
	enter(hashingContext)
	<-hashingStarted
	<-hashingStarted
	for range 7 {
		enter(context.Background())
	}
	waitingContext, leaveWaiting := context.WithCancel(context.Background())
	defer leaveWaiting()
	enter(waitingContext)
	waitForPlaces(test, queue, 10)

	leaveHashing()
	impatientContext, stopWaiting := context.WithTimeout(context.Background(), time.Second)
	defer stopWaiting()
	if runError := queue.run(impatientContext, func() {}); !errors.Is(runError, ErrHashingBusy) {
		test.Errorf("an eleventh password gives %v, want %v", runError, ErrHashingBusy)
	}
	leaveWaiting()
	if waitError := nextResult(test, results); !errors.Is(waitError, context.Canceled) {
		test.Errorf("a client that stopped waiting gets %v, want %v", waitError, context.Canceled)
	}
	waitForPlaces(test, queue, 9)
	enter(context.Background())
	waitForPlaces(test, queue, 10)
	if len(hashingStarted) != 0 {
		test.Errorf("%d more passwords are hashed while two are, want none", len(hashingStarted))
	}

	close(releaseHashing)
	for range 10 {
		if runError := nextResult(test, results); runError != nil {
			test.Errorf("a password with a place in the queue gives %v, want it hashed", runError)
		}
	}
	waitForPlaces(test, queue, 0)
}

// AC-7: the memory of a hash is free again when its turn ends, so that finished
// ones don't add up to more than the queue's bound.
func TestAFinishedHashLeavesNoMemoryBehind(test *testing.T) {
	store := newTestStore(test)
	var memoryBefore, memoryAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&memoryBefore)
	if _, hashError := store.hashNewPassword(context.Background(), testPassword); hashError != nil {
		test.Fatal(hashError)
	}
	runtime.ReadMemStats(&memoryAfter)
	if limit := memoryBefore.HeapAlloc + 32<<20; memoryAfter.HeapAlloc > limit {
		test.Errorf("after a hash %d bytes are in use, up from %d, want at most %d", memoryAfter.HeapAlloc, memoryBefore.HeapAlloc, limit)
	}
}

// nextResult returns the next result, and ends the test if none comes.
func nextResult(test *testing.T, results <-chan error) error {
	test.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(10 * time.Second):
		test.Fatal("no password left the queue within 10s")
		return nil
	}
}

// waitForPlaces waits until this many are in the queue.
func waitForPlaces(test *testing.T, queue *hashingQueue, want int) {
	test.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(queue.places) != want {
		if time.Now().After(deadline) {
			test.Fatalf("%d are in the queue, want %d", len(queue.places), want)
		}
		time.Sleep(time.Millisecond)
	}
}
