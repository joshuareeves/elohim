package accounts

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// limitsClock is login limits with a clock that the test moves.
type limitsClock struct {
	*loginLimits
	current time.Time
}

func newLimitsClock() *limitsClock {
	clock := &limitsClock{current: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	clock.loginLimits = newLoginLimits(func() time.Time { return clock.current })
	return clock
}

// checkFailures counts this many failures for the keys, none of which may have
// to wait.
func (clock *limitsClock) checkFailures(test *testing.T, situation string, failureCount int, keys ...limitedKey) {
	test.Helper()
	for failureNumber := 1; failureNumber <= failureCount; failureNumber++ {
		if _, waitError := clock.begin(keys); waitError != nil {
			test.Fatalf("%s: attempt %d of %d gives %v, want it let through", situation, failureNumber, failureCount, waitError)
		}
	}
}

// AC-7: the fifth failure for a username makes it wait a minute, and each one
// after that longer, up to 15 minutes. An attempt during a wait changes nothing.
func TestAUsernamesWaitsGrow(test *testing.T) {
	clock := newLimitsClock()
	username := clock.username("admin")
	clock.checkFailures(test, "the first failures", 4, username)
	for waitIndex, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute} {
		situation := fmt.Sprintf("failure %d", waitIndex+5)
		clock.checkFailures(test, situation, 1, username)
		for range 3 {
			_, waitError := clock.begin([]limitedKey{username})
			checkWait(test, "after "+situation, waitError, wait)
		}
		clock.current = clock.current.Add(wait - time.Millisecond)
		_, waitError := clock.begin([]limitedKey{username})
		checkWait(test, "just before the end of the wait after "+situation, waitError, time.Millisecond)
		clock.current = clock.current.Add(time.Millisecond)
	}
}

// AC-7: a username's count is forgotten one hour after the last failure, not
// before.
func TestAUsernamesCountIsForgottenAfterAnHour(test *testing.T) {
	clock := newLimitsClock()
	username := clock.username("admin")
	clock.checkFailures(test, "the first failures", 4, username)
	clock.current = clock.current.Add(time.Hour - time.Millisecond)
	clock.checkFailures(test, "just before the hour is over", 1, username)
	_, waitError := clock.begin([]limitedKey{username})
	checkWait(test, "five failures, each within an hour of the one before,", waitError, time.Minute)

	clock.current = clock.current.Add(time.Hour)
	clock.checkFailures(test, "an hour after the last failure", 5, username)
}

// Decisions: the waits leave fewer than 200 guesses a day for one username,
// however an attacker spreads them: guessing without a pause, or letting the
// count be forgotten after any number of failures.
func TestAUsernameLeavesFewerThan200GuessesADay(test *testing.T) {
	for guessesPerRound := 1; guessesPerRound <= 100; guessesPerRound++ {
		clock := newLimitsClock()
		username := clock.username("admin")
		endOfDay := clock.current.Add(24 * time.Hour)
		guessCount := 0
		for clock.current.Before(endOfDay) {
			_, attemptError := clock.begin([]limitedKey{username})
			if wait, isWait := errors.AsType[*WaitError](attemptError); isWait {
				clock.current = clock.current.Add(wait.Remaining)
				continue
			}
			guessCount++
			if guessCount%guessesPerRound == 0 {
				clock.current = clock.current.Add(time.Hour)
			}
		}
		if guessCount >= 200 {
			test.Errorf("%d guesses at a time leave %d a day, want fewer than 200", guessesPerRound, guessCount)
		}
	}
}

// AC-7: an address has at most 20 failures in any 15 minutes, over all usernames.
func TestAnAddressHasASlidingWindow(test *testing.T) {
	clock := newLimitsClock()
	address := clock.address("192.0.2.7")
	for usernameNumber := range 10 {
		clock.checkFailures(test, "ten failures", 1, address, clock.username(fmt.Sprintf("user%d", usernameNumber)))
	}
	clock.current = clock.current.Add(10 * time.Minute)
	clock.checkFailures(test, "ten more", 10, address)
	_, waitError := clock.begin([]limitedKey{address, clock.username("someone-else")})
	checkWait(test, "a 21st failure for another username", waitError, 5*time.Minute)
	clock.checkFailures(test, "another address", 1, clock.address("192.0.2.8"))

	clock.current = clock.current.Add(5 * time.Minute)
	clock.checkFailures(test, "once the first ten are 15 minutes old", 10, address)
	_, waitError = clock.begin([]limitedKey{address})
	checkWait(test, "with 20 in the window again", waitError, 10*time.Minute)
}

// Decisions: an address is a /64 network for IPv6, without a zone, and one
// address for IPv4, also if it's written in IPv6 form.
func TestIPv6AddressesCountPerNetwork(test *testing.T) {
	limits := newLimitsClock()
	for _, testCase := range []struct {
		firstAddress, secondAddress string
		wantShared                  bool
	}{
		{"2001:db8:0:1::1", "2001:db8:0:1:ffff:ffff:ffff:ffff", true},
		{"2001:db8:0:1::1", "2001:db8:0:2::1", false},
		{"192.0.2.7", "192.0.2.8", false},
		{"192.0.2.7", "192.0.2.7", true},
		// As a listener for both kinds of addresses names an IPv4 client.
		{"::ffff:192.0.2.7", "192.0.2.7", true},
		{"::ffff:192.0.2.7", "::ffff:192.0.2.8", false},
		{"fe80::1%eth0", "fe80::2%eth1", true},
		{"fe80::1%eth0", "fe80:0:0:1::1%eth0", false},
	} {
		if isShared := limits.address(testCase.firstAddress) == limits.address(testCase.secondAddress); isShared != testCase.wantShared {
			test.Errorf("%s and %s share a count: %v, want %v", testCase.firstAddress, testCase.secondAddress, isShared, testCase.wantShared)
		}
	}
}

// Decisions: usernames are counted by a hash, since people type passwords there,
// and without regard to the case of ASCII letters, as users are found.
func TestUsernamesAreCountedByTheirHash(test *testing.T) {
	clock := newLimitsClock()
	const typedText = "my-Secret-Password"
	clock.checkFailures(test, "a password typed as a username", 1, clock.username(typedText))
	for key := range clock.usernames.elements {
		if len(key) != 32 || strings.Contains(strings.ToLower(key), strings.ToLower(typedText)) {
			test.Errorf("a username is counted under %q, want a hash of 32 bytes", key)
		}
	}
	if clock.username("admin") != clock.username("ADMIN") {
		test.Error("admin and ADMIN have different counts")
	}
	if clock.username("kim") == clock.username("\u212aim") {
		test.Error("kim shares its count with a name that begins with a Kelvin sign, which is a k in lower case")
	}
}

// Decisions: if both waits apply, the answer gives the longer one.
func TestTheLongerWaitCounts(test *testing.T) {
	clock := newLimitsClock()
	address, username, otherUsername := clock.address("192.0.2.7"), clock.username("admin"), clock.username("other")
	clock.checkFailures(test, "failures for one username", 5, username)
	clock.checkFailures(test, "failures from the address", 20, address)
	for _, limitingKeys := range [][]limitedKey{{username, address}, {address, username}, {otherUsername, address}} {
		_, waitError := clock.begin(limitingKeys)
		checkWait(test, "both waits", waitError, 15*time.Minute)
	}
}

// Decisions: attempts at once can't get past a limit together, and one that is
// taken back counts as if it had never been.
func TestSimultaneousAttemptsCannotPassALimit(test *testing.T) {
	limits := newLimitsClock()
	username := limits.username("admin")
	const attemptCount = 100
	attempts := make([]*countedAttempt, attemptCount)
	var beginnings sync.WaitGroup
	for attemptIndex := range attemptCount {
		// Most of them get a *WaitError and no attempt, which is what is counted below.
		beginnings.Go(func() { attempts[attemptIndex], _ = limits.begin([]limitedKey{username}) })
	}
	beginnings.Wait()

	admittedAttempts := make([]*countedAttempt, 0, attemptCount)
	for _, attempt := range attempts {
		if attempt != nil {
			admittedAttempts = append(admittedAttempts, attempt)
		}
	}
	if len(admittedAttempts) != 5 {
		test.Fatalf("%d of %d attempts at once were let through, want 5", len(admittedAttempts), attemptCount)
	}
	admittedAttempts[2].takeBack()
	limits.checkFailures(test, "after one was taken back", 1, username)
	_, waitError := limits.begin([]limitedKey{username})
	checkWait(test, "with five failures again", waitError, time.Minute)
	for _, attempt := range admittedAttempts {
		attempt.takeBack()
	}
}

// AC-15: one attempt says that a wait began: the one that made its username wait,
// not those before it or during the wait. If an earlier one is taken back, no wait
// began.
func TestOneAttemptBeginsAWait(test *testing.T) {
	clock := newLimitsClock()
	username := clock.username("admin")
	attempts := make([]*countedAttempt, 0, 6)
	for range 6 {
		// As changes of the password do, which no wait of the username stops.
		attempt, waitError := clock.begin(nil, username)
		if waitError != nil {
			test.Fatal(waitError)
		}
		attempts = append(attempts, attempt)
	}
	checkWaits := func(situation string, wantCounts []int) {
		test.Helper()
		for attemptIndex, attempt := range attempts {
			if waits := attempt.startedWaits(); len(waits) != wantCounts[attemptIndex] {
				test.Errorf("%s, attempt %d began %d waits, want %d", situation, attemptIndex+1, len(waits), wantCounts[attemptIndex])
			}
		}
	}
	checkWaits("after six failures", []int{0, 0, 0, 0, 1, 0})
	attempts[0].takeBack()
	attempts[1].takeBack()
	checkWaits("with two of them taken back", []int{0, 0, 0, 0, 0, 0})
}

// Decisions: attempts that are taken back shorten no wait, also when there were
// more failures than a wait needs and many attempts at once.
func TestTakenBackAttemptsLeaveTheWaitAsItWas(test *testing.T) {
	clock := newLimitsClock()
	username := clock.username("admin")
	for range 40 {
		clock.checkFailures(test, "a failure after each wait", 1, username)
		clock.current = clock.current.Add(15 * time.Minute)
	}
	clock.checkFailures(test, "the last failure", 1, username)
	attempts := make([]*countedAttempt, 0, 15)
	for range 15 {
		// As changes of the password do, which no wait of the username stops.
		attempt, waitError := clock.begin(nil, username)
		if waitError != nil {
			test.Fatal(waitError)
		}
		attempts = append(attempts, attempt)
	}
	for _, attempt := range attempts {
		attempt.takeBack()
	}
	_, waitError := clock.begin([]limitedKey{username})
	checkWait(test, "after the attempts were taken back", waitError, 15*time.Minute)
}

// Decisions: the number of counts is capped. For a new one, those that are over
// are forgotten, and otherwise the one with the oldest last failure.
func TestTheNumberOfCountsIsCapped(test *testing.T) {
	clock := newLimitsClock()
	username := clock.username("admin")
	clock.checkFailures(test, "a username's first failure", 1, username)
	clock.checkFailures(test, "another username", 1, clock.username("other"))
	clock.checkFailures(test, "the username's later failures", 4, username)
	addNames := func(prefix string, nameCount int) {
		for nameNumber := range nameCount {
			clock.checkFailures(test, "a new username", 1, clock.username(fmt.Sprintf("%s%d", prefix, nameNumber)))
		}
	}
	addNames("name", maximumCounts-1)
	if countedNames := len(clock.usernames.elements); countedNames != 20_000 {
		test.Errorf("%d usernames have a count, want 20,000", countedNames)
	}
	_, waitError := clock.begin([]limitedKey{username})
	checkWait(test, "after failures for 19,999 other usernames", waitError, time.Minute)
	addNames("late-name", 100)
	if countedNames, listedNames := len(clock.usernames.elements), clock.usernames.byLastFailure.Len(); countedNames != 20_000 || listedNames != 20_000 {
		test.Errorf("%d usernames have a count, %d in the list, want 20,000", countedNames, listedNames)
	}
	clock.checkFailures(test, "a username that was forgotten early", 1, username)

	clock.current = clock.current.Add(time.Hour)
	clock.checkFailures(test, "a new username an hour later", 1, clock.username("last"))
	if countedNames := len(clock.usernames.elements); countedNames != 1 {
		test.Errorf("%d usernames have a count, want only the one that isn't over", countedNames)
	}
}

// A count of which the last failure was taken back is over one hour after the
// failure before it.
func TestATakenBackAttemptDoesNotProlongACount(test *testing.T) {
	clock := newLimitsClock()
	username := clock.username("admin")
	clock.checkFailures(test, "four failures", 4, username)
	clock.current = clock.current.Add(30 * time.Minute)
	clock.checkFailures(test, "another username", 1, clock.username("other"))
	attempt, waitError := clock.begin([]limitedKey{username})
	if waitError != nil {
		test.Fatal(waitError)
	}
	attempt.takeBack()
	clock.current = clock.current.Add(30 * time.Minute)
	clock.checkFailures(test, "an hour after the four failures", 5, username)
}

// AC-10 of m2/upgrade: docs/getting-back-in.md names the shortest wait, the longest one after wrong passwords,
// for a username and for an address, and the longest one after wrong codes. It also says how far apart the
// clocks of the hub and of a phone may be.
func TestGettingBackInNamesTheHubsLimits(test *testing.T) {
	page, readError := os.ReadFile("../../../docs/getting-back-in.md")
	if readError != nil {
		test.Fatal(readError)
	}
	for _, wantText := range []string{
		"often from only a minute: at most 15 minutes after wrong passwords, and at most an hour after wrong codes", "the two may differ by half a minute at most",
	} {
		if !strings.Contains(string(page), wantText) {
			test.Errorf("the page doesn't say %q", wantText)
		}
	}
	if usernameWaits[0] != time.Minute || firstCodeWait != time.Minute {
		test.Errorf("the first waits are %s after wrong passwords and %s after wrong codes, want a minute", usernameWaits[0], firstCodeWait)
	}
	if acceptedSeconds := acceptedStepDistance * timeStepSeconds; acceptedSeconds != 30 {
		test.Errorf("the hub accepts codes that are %d seconds off, want 30", acceptedSeconds)
	}
	const wantPasswordWait = 15 * time.Minute
	if longestWait := max(usernameWaits[len(usernameWaits)-1], addressWindow); longestWait != wantPasswordWait || longestCodeWait != time.Hour {
		test.Errorf("the longest waits are %s after wrong passwords and %s after wrong codes, want %s and %s", longestWait, longestCodeWait, wantPasswordWait, time.Hour)
	}
}
