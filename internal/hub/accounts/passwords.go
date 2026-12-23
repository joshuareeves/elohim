package accounts

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"
)

const (
	// minimumPasswordLength and maximumPasswordLength are in Unicode code
	// points, in NFC.
	minimumPasswordLength = 15
	maximumPasswordLength = 128

	saltBytes = 16
	keyBytes  = 32

	// TemporaryPasswordLifetime is how long signing in accepts a temporary password
	// (ResetPassword).
	TemporaryPasswordLifetime = time.Hour
	// temporaryPasswordBytes is how many random bytes one has: as text they are 16
	// characters.
	temporaryPasswordBytes = 10

	// maximumHashings and maximumWaitingHashings bound the memory that passwords
	// take, however many arrive at once: each being hashed takes
	// newHashCost.memoryKibibytes.
	maximumHashings        = 2
	maximumWaitingHashings = 8
)

// ErrHashingBusy is returned, before any work is done, when as many passwords
// as may are being hashed or waiting for it. It says nothing about the
// password: trying again shortly may succeed.
var ErrHashingBusy = errors.New("too many passwords are being hashed")

var usernameForm = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// checkUsername returns why username isn't acceptable for a new user, or "".
func checkUsername(username string) (detail string) {
	if !usernameForm.MatchString(username) {
		return "Must be 1 to 64 characters: letters from a to z, digits, dots, underscores and hyphens."
	}
	return ""
}

// checkPassword returns why password isn't acceptable as a new one, or "".
func checkPassword(password string) (detail string) {
	length := utf8.RuneCountInString(norm.NFC.String(password))
	if length < minimumPasswordLength {
		return fmt.Sprintf("Must be at least %d characters.", minimumPasswordLength)
	}
	if length > maximumPasswordLength {
		return fmt.Sprintf("Must be at most %d characters.", maximumPasswordLength)
	}
	return ""
}

// hashCost is how much work argon2id does for a hash. Another cost gives
// another hash.
type hashCost struct {
	memoryKibibytes uint32
	passes          uint32
	lanes           uint8
}

// newHashCost is the cost of new hashes: the second recommendation of RFC 9106.
//
// The password for an unknown username is hashed at this cost, and a user's at the
// cost stored with their hash. If the two differ, the time that signing in takes
// shows which usernames exist. So raising this needs signing in to store a hash at
// the new cost, or unknown usernames to use the cost that stored hashes have.
var newHashCost = hashCost{memoryKibibytes: 64 * 1024, passes: 3, lanes: 4}

// passwordHash is what is stored of a password: all that checking one needs.
type passwordHash struct {
	key  []byte
	salt []byte
	cost hashCost
	// resetAt is when ResetPassword made the password, if it's a temporary one, and
	// otherwise zero.
	resetAt time.Time
}

// isTemporary says whether the password leads only to choosing a new one.
func (hash passwordHash) isTemporary() bool { return !hash.resetAt.IsZero() }

// hasRunOut says whether the password is a temporary one whose time is over at now. One
// from the future has run out too: the clock was set back, and it could last for long.
func (hash passwordHash) hasRunOut(now time.Time) bool {
	return hash.isTemporary() && (now.Before(hash.resetAt) || now.Sub(hash.resetAt) >= TemporaryPasswordLifetime)
}

// newTemporaryPassword returns a random password that is easy to type: lower-case
// letters and digits from 2 to 7, in groups.
func newTemporaryPassword() string {
	secret := make([]byte, temporaryPasswordBytes)
	// It never returns an error: without random numbers it ends the program.
	_, _ = rand.Read(secret)
	return inGroups(strings.ToLower(base32.StdEncoding.EncodeToString(secret)))
}

// hashNewPassword returns the hash to store for a password that checkPassword
// accepts. It returns ErrHashingBusy when it can't take a turn in the queue.
func (store *Store) hashNewPassword(ctx context.Context, password string) (passwordHash, error) {
	var hash passwordHash
	if queueError := store.hashing.run(ctx, func() { hash = newPasswordHash(password) }); queueError != nil {
		return passwordHash{}, queueError
	}
	return hash, nil
}

// newPasswordHash hashes password with a salt of its own. Call it only in the
// hashing queue, as deriveKey.
func newPasswordHash(password string) passwordHash {
	hash := passwordHash{salt: make([]byte, saltBytes), cost: newHashCost}
	// It never returns an error: without random numbers it ends the program.
	_, _ = rand.Read(hash.salt)
	hash.key = deriveKey(password, hash.salt, hash.cost)
	return hash
}

// isOf says whether the hash was made from password, which may be any text from
// a client. Call it only in the hashing queue, as deriveKey.
func (hash passwordHash) isOf(password string) bool {
	return subtle.ConstantTimeCompare(deriveKey(password, hash.salt, hash.cost), hash.key) == 1
}

// deriveKey returns the argon2id hash of the password in NFC, so that an
// accented letter is the same however a system writes it. Call it only in the
// hashing queue: it takes cost.memoryKibibytes of memory.
func deriveKey(password string, salt []byte, cost hashCost) []byte {
	key := argon2.IDKey(norm.NFC.Bytes([]byte(password)), salt, cost.passes, cost.memoryKibibytes, cost.lanes, keyBytes)
	// Otherwise the memory of several finished hashes adds up until the next
	// collection. It takes little time beside the hash.
	runtime.GC()
	return key
}

// hashingQueue lets maximumHashings callers hash at once and
// maximumWaitingHashings wait for that. It's safe for concurrent use.
type hashingQueue struct {
	// places has an element for everyone in the queue, also those hashing.
	places chan struct{}
	// turns has an element for everyone hashing.
	turns chan struct{}
}

func newHashingQueue() *hashingQueue {
	return &hashingQueue{
		places: make(chan struct{}, maximumHashings+maximumWaitingHashings),
		turns:  make(chan struct{}, maximumHashings),
	}
}

// run calls hash when it's its turn, and returns when hash has. It returns
// ErrHashingBusy at once if the queue is full, and what takeTurn does.
func (queue *hashingQueue) run(ctx context.Context, hash func()) error {
	leave, busyError := queue.takePlace()
	if busyError != nil {
		return busyError
	}
	defer leave()
	return queue.takeTurn(ctx, hash)
}

// takePlace takes a place in the queue, for takeTurn, or returns ErrHashingBusy at
// once if it's full. Use it instead of run to know that there is a place before
// doing anything else. Call leave when done.
func (queue *hashingQueue) takePlace() (leave func(), busyError error) {
	select {
	case queue.places <- struct{}{}:
		return func() { <-queue.places }, nil
	default:
		return nil, ErrHashingBusy
	}
}

// takeTurn calls hash when it's its turn, for a caller with a place in the queue.
// It returns ctx's error if ctx ends while it waits. Hashing that has begun can't
// be interrupted, so it keeps its turn to the end, also when ctx has ended.
func (queue *hashingQueue) takeTurn(ctx context.Context, hash func()) error {
	select {
	case queue.turns <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("waiting to hash a password: %w", ctx.Err())
	}
	defer func() { <-queue.turns }()
	hash()
	return nil
}
