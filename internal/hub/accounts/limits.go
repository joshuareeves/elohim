package accounts

import (
	"container/list"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	// failuresUntilUsernameWait is how many failures for one username make it
	// wait.
	failuresUntilUsernameWait = 5
	// usernameCountLifetime is how long after its last failure a username's
	// count is forgotten. The same goes for a user's changes of their password.
	usernameCountLifetime = time.Hour

	// maximumAddressFailures is how many failures an address may have within
	// addressWindow.
	maximumAddressFailures = 20
	addressWindow          = 15 * time.Minute

	// maximumCounts is how many keys each kind of count is kept for, which
	// bounds the memory they take. Failures from 1,000 addresses at their limit
	// reach it.
	maximumCounts = 20_000
	// maximumFailureTimes is how many failures are kept for one key. More than a
	// wait needs, so that an attempt that is taken back while there are many
	// others doesn't shorten one.
	maximumFailureTimes = 32

	// networkPrefixBits is how much of an IPv6 address counts as the caller's:
	// one device can use any address of its /64.
	networkPrefixBits = 64
)

// usernameWaits is how long a username waits after the failure that makes it
// wait, and after each one that follows. The last one repeats.
var usernameWaits = [...]time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute}

// WaitError is returned for an attempt that came during a wait. Nothing of it
// was looked at, so it says nothing about the username or the password, and it
// doesn't count.
type WaitError struct {
	// Remaining is how long the wait still lasts.
	Remaining time.Duration
	// IsForCodes says that wrong codes of the user's second factor are a reason for
	// it. Whoever typed them had the password, or a session of the user.
	IsForCodes bool
}

func (waitError *WaitError) Error() string {
	return fmt.Sprintf("too many failed attempts: %s to wait", waitError.Remaining)
}

// Seconds is Remaining in whole seconds. It's rounded up, so whoever waits that
// long doesn't come too early.
func (waitError *WaitError) Seconds() int { return wholeSeconds(waitError.Remaining) }

// wholeSeconds returns duration in seconds, rounded up.
func wholeSeconds(duration time.Duration) int {
	return int((duration + time.Second - 1) / time.Second)
}

// failureCount is the latest failures under one key.
type failureCount struct {
	key string
	// times are the oldest first, and never empty.
	times []time.Time
}

// failureCounts has the failures of each key of one kind. loginLimits guards it.
type failureCounts struct {
	// elements has each key's element of byLastFailure.
	elements map[string]*list.Element
	// byLastFailure has a *failureCount for each key, in the order of their last
	// failures, so that the one to forget first is at the front.
	byLastFailure *list.List
	// lifetime is how long after its last failure a key's count is forgotten.
	lifetime time.Duration
	// waitEnd returns until when a key with these failures has to wait: a time
	// that is over, or the zero time, if it doesn't.
	waitEnd func(failureTimes []time.Time) time.Time
}

func newFailureCounts(lifetime time.Duration, waitEnd func(failureTimes []time.Time) time.Time) failureCounts {
	return failureCounts{elements: map[string]*list.Element{}, byLastFailure: list.New(), lifetime: lifetime, waitEnd: waitEnd}
}

// usernameWaitEnd is the waitEnd of waits that grow with each failure.
func usernameWaitEnd(failureTimes []time.Time) time.Time {
	waitIndex := len(failureTimes) - failuresUntilUsernameWait
	if waitIndex < 0 {
		return time.Time{}
	}
	return failureTimes[len(failureTimes)-1].Add(usernameWaits[min(waitIndex, len(usernameWaits)-1)])
}

// addressWaitEnd is the waitEnd of a sliding window: the wait lasts until fewer
// than maximumAddressFailures are in it.
func addressWaitEnd(failureTimes []time.Time) time.Time {
	if len(failureTimes) < maximumAddressFailures {
		return time.Time{}
	}
	return failureTimes[len(failureTimes)-maximumAddressFailures].Add(addressWindow)
}

// remainingWait returns how long the key still has to wait, or 0.
func (counts *failureCounts) remainingWait(key string, now time.Time) time.Duration {
	element, isCounted := counts.elements[key]
	if !isCounted {
		return 0
	}
	return max(0, counts.waitEnd(element.Value.(*failureCount).times).Sub(now))
}

// add counts a failure of the key, after forgetting every count that is over.
// If there's no room for another key, the count whose last failure is the oldest
// is forgotten early. So whoever wants a count forgotten has to fail for
// maximumCounts other keys each time.
func (counts *failureCounts) add(key string, now time.Time) {
	for oldestElement := counts.byLastFailure.Front(); oldestElement != nil && counts.isOver(oldestElement, now); {
		counts.forget(oldestElement)
		oldestElement = counts.byLastFailure.Front()
	}
	element, isCounted := counts.elements[key]
	if isCounted && counts.isOver(element, now) {
		// It isn't at the front if a later failure of it was taken back.
		counts.forget(element)
		isCounted = false
	}
	if !isCounted {
		if len(counts.elements) == maximumCounts {
			counts.forget(counts.byLastFailure.Front())
		}
		counts.elements[key] = counts.byLastFailure.PushBack(&failureCount{key: key, times: []time.Time{now}})
		return
	}
	count := element.Value.(*failureCount)
	if len(count.times) == maximumFailureTimes {
		copy(count.times, count.times[1:])
		count.times = count.times[:maximumFailureTimes-1]
	}
	count.times = append(count.times, now)
	counts.byLastFailure.MoveToBack(element)
}

// isOver says whether the lifetime of the element's count is over.
func (counts *failureCounts) isOver(element *list.Element, now time.Time) bool {
	times := element.Value.(*failureCount).times
	return !now.Before(times[len(times)-1].Add(counts.lifetime))
}

func (counts *failureCounts) forget(element *list.Element) {
	delete(counts.elements, element.Value.(*failureCount).key)
	counts.byLastFailure.Remove(element)
}

// takeBack removes the key's failure at failedAt, if it's still kept.
func (counts *failureCounts) takeBack(key string, failedAt time.Time) {
	element, isCounted := counts.elements[key]
	if !isCounted {
		return
	}
	count := element.Value.(*failureCount)
	for timeIndex, failureTime := range count.times {
		if !failureTime.Equal(failedAt) {
			continue
		}
		if len(count.times) == 1 {
			counts.forget(element)
			return
		}
		count.times = append(count.times[:timeIndex], count.times[timeIndex+1:]...)
		return
	}
}

// loginLimits slows down guessing. It counts failed attempts in memory only, so
// a restart of the hub ends every wait. It's safe for concurrent use.
type loginLimits struct {
	now func() time.Time
	// mutex guards the counts below.
	mutex sync.Mutex
	// usernames has a count for each username that was tried, whether or not a
	// user has it, by the username's hash: people type passwords there.
	usernames failureCounts
	// addresses has a count for each IPv4 address and each /64 network of IPv6.
	addresses failureCounts
	// passwordChanges has a count for each user's ID, of wrong current passwords
	// typed to change the password.
	passwordChanges failureCounts
}

func newLoginLimits(now func() time.Time) *loginLimits {
	return &loginLimits{
		now:             now,
		usernames:       newFailureCounts(usernameCountLifetime, usernameWaitEnd),
		addresses:       newFailureCounts(addressWindow, addressWaitEnd),
		passwordChanges: newFailureCounts(usernameCountLifetime, usernameWaitEnd),
	}
}

// limitedKey is something whose failures are counted: a username, an address or
// a user's changes of their password.
type limitedKey struct {
	counts *failureCounts
	key    string
}

// username returns what the failures for a username count towards. It may be any
// text from a client.
func (limits *loginLimits) username(username string) limitedKey {
	if usernameForm.MatchString(username) {
		// Users are found without regard to the case of ASCII letters.
		username = strings.ToLower(username)
	}
	hash := sha256.Sum256([]byte(username))
	return limitedKey{counts: &limits.usernames, key: string(hash[:])}
}

// address returns what the failures from an address, as the hub records it,
// count towards.
func (limits *loginLimits) address(sourceIP string) limitedKey {
	return limitedKey{counts: &limits.addresses, key: CountedAddress(sourceIP)}
}

// CountedAddress returns what a limit for each address counts sourceIP as: an
// IPv4 address as itself, also if it's written in IPv6 form, and an IPv6 address
// as its /64 network, without a zone. Any other text counts as itself, so all
// callers without a known address share one count.
func CountedAddress(sourceIP string) string {
	address, parseError := netip.ParseAddr(sourceIP)
	if parseError != nil {
		return sourceIP
	}
	// Before the mask, which would put every IPv4 address into one network.
	address = address.Unmap()
	if address.Is4() {
		return address.String()
	}
	// PrefixFrom drops the zone.
	return netip.PrefixFrom(address, networkPrefixBits).Masked().String()
}

// passwordChange returns what the failures of a user to change their password
// count towards.
func (limits *loginLimits) passwordChange(userID string) limitedKey {
	return limitedKey{counts: &limits.passwordChanges, key: userID}
}

// countedAttempt is an attempt that counts as a failure, until takeBack.
type countedAttempt struct {
	limits    *loginLimits
	startedAt time.Time
	keys      []limitedKey
	// waitingKeys are those of the keys that this attempt makes wait, and that
	// didn't before.
	waitingKeys []limitedKey
}

// begin returns a *WaitError if one of limitingKeys has to wait, with the longest
// wait, and otherwise counts a failure for them and for otherKeys. It counts
// before anyone knows whether the attempt fails, so that attempts at the same
// time can't get past a limit together. Call takeBack if it doesn't fail.
func (limits *loginLimits) begin(limitingKeys []limitedKey, otherKeys ...limitedKey) (*countedAttempt, error) {
	limits.mutex.Lock()
	defer limits.mutex.Unlock()
	now := limits.now()
	if longestWait := longestRemainingWait(limitingKeys, now); longestWait > 0 {
		return nil, &WaitError{Remaining: longestWait}
	}
	attempt := &countedAttempt{limits: limits, startedAt: now, keys: append(limitingKeys, otherKeys...)}
	for _, attemptKey := range attempt.keys {
		wasWaiting := attemptKey.counts.remainingWait(attemptKey.key, now) > 0
		attemptKey.counts.add(attemptKey.key, now)
		if !wasWaiting && attemptKey.counts.remainingWait(attemptKey.key, now) > 0 {
			attempt.waitingKeys = append(attempt.waitingKeys, attemptKey)
		}
	}
	return attempt, nil
}

// longestWait returns the longest wait of the keys, or 0, without counting
// anything. Only begin decides whether an attempt has to wait.
func (limits *loginLimits) longestWait(keys []limitedKey) time.Duration {
	limits.mutex.Lock()
	defer limits.mutex.Unlock()
	return longestRemainingWait(keys, limits.now())
}

// longestRemainingWait is longestWait for a caller that holds the limits' mutex.
func longestRemainingWait(keys []limitedKey, now time.Time) time.Duration {
	var longestWait time.Duration
	for _, waitingKey := range keys {
		longestWait = max(longestWait, waitingKey.counts.remainingWait(waitingKey.key, now))
	}
	return longestWait
}

// takeBack makes the attempt count as no failure, as if it had never been.
func (attempt *countedAttempt) takeBack() {
	attempt.limits.mutex.Lock()
	defer attempt.limits.mutex.Unlock()
	for _, attemptKey := range attempt.keys {
		attemptKey.counts.takeBack(attemptKey.key, attempt.startedAt)
	}
}

// startedWait is a wait that began with an attempt.
type startedWait struct {
	limitedKey
	length time.Duration
}

// startedWaits returns the waits that began with this attempt, unless one is over
// because an earlier attempt was taken back. If an attempt that began a wait is
// taken back and a later one keeps the wait up, neither returns it. That takes a
// wrong password change while another attempt for the same username or from the
// same address is under way, and the change is audited itself.
func (attempt *countedAttempt) startedWaits() []startedWait {
	attempt.limits.mutex.Lock()
	defer attempt.limits.mutex.Unlock()
	now := attempt.limits.now()
	waits := make([]startedWait, 0, len(attempt.waitingKeys))
	for _, waitingKey := range attempt.waitingKeys {
		if remaining := waitingKey.counts.remainingWait(waitingKey.key, now); remaining > 0 {
			waits = append(waits, startedWait{limitedKey: waitingKey, length: now.Add(remaining).Sub(attempt.startedAt)})
		}
	}
	return waits
}
