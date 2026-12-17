package agent

import (
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

// testClock is a clock a test advances by hand.
type testClock struct {
	mutex   sync.Mutex // guards current
	current time.Time
}

func newTestClock() *testClock {
	return &testClock{current: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}

func (clock *testClock) now() time.Time {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	return clock.current
}

func (clock *testClock) advance(duration time.Duration) {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.current = clock.current.Add(duration)
}

// admitTimes makes attempts connection attempts from source and returns how
// many were admitted.
func admitTimes(limiter *RateLimiter, source netip.Addr, attempts int) int {
	admittedCount := 0
	for range attempts {
		if admitted, _ := limiter.Admit(source); admitted {
			admittedCount++
		}
	}
	return admittedCount
}

// AC-11: one source address gets 10 attempts a minute; the eleventh is
// refused, while another source is still admitted.
func TestRateLimiterRefusesTheEleventhAttemptFromOneSource(test *testing.T) {
	limiter := NewRateLimiter(newTestClock().now)
	source := netip.MustParseAddr("192.0.2.1")

	if admittedCount := admitTimes(limiter, source, 10); admittedCount != 10 {
		test.Fatalf("%d of the first 10 attempts were admitted, want all", admittedCount)
	}
	if admitted, _ := limiter.Admit(source); admitted {
		test.Error("the eleventh attempt within a minute was admitted")
	}
	if admitted, _ := limiter.Admit(netip.MustParseAddr("192.0.2.2")); !admitted {
		test.Error("another source was refused")
	}
}

// AC-11: all sources together get 60 attempts a minute; the next is
// refused, whichever source it comes from.
func TestRateLimiterRefusesTheSixtyFirstAttemptOverall(test *testing.T) {
	limiter := NewRateLimiter(newTestClock().now)
	for sourceNumber := range 60 {
		source := netip.AddrFrom4([4]byte{192, 0, 2, byte(sourceNumber)})
		if admitted, _ := limiter.Admit(source); !admitted {
			test.Fatalf("attempt %d, the first from its source, was refused", sourceNumber+1)
		}
	}
	if admitted, _ := limiter.Admit(netip.MustParseAddr("198.51.100.1")); admitted {
		test.Error("the sixty-first attempt within a minute was admitted")
	}
}

// AC-11: the minute slides. Each admitted attempt stops counting exactly a
// minute after it was made, not at a fixed boundary.
func TestRateLimiterWindowSlides(test *testing.T) {
	clock := newTestClock()
	limiter := NewRateLimiter(clock.now)
	source := netip.MustParseAddr("192.0.2.1")

	admitTimes(limiter, source, 5)
	clock.advance(30 * time.Second)
	admitTimes(limiter, source, 5)
	clock.advance(30*time.Second - time.Nanosecond)
	if admitted, _ := limiter.Admit(source); admitted {
		test.Fatal("an attempt was admitted while 10 were within the last minute")
	}
	clock.advance(time.Nanosecond)
	if admittedCount := admitTimes(limiter, source, 6); admittedCount != 5 {
		test.Errorf("%d attempts were admitted a minute after the first 5, want 5", admittedCount)
	}
}

// AC-11: only admitted attempts count. A source that keeps trying while
// refused isn't kept out for longer, and the limiter never remembers more
// than 60 attempts however many arrive.
func TestRateLimiterCountsOnlyAdmittedAttempts(test *testing.T) {
	clock := newTestClock()
	limiter := NewRateLimiter(clock.now)
	source := netip.MustParseAddr("192.0.2.1")
	admitTimes(limiter, source, 10)

	clock.advance(59 * time.Second)
	if admittedCount := admitTimes(limiter, source, 1000); admittedCount != 0 {
		test.Fatalf("%d attempts over the limit were admitted", admittedCount)
	}
	for sourceNumber := range 1000 {
		limiter.Admit(netip.AddrFrom4([4]byte{198, 51, byte(sourceNumber / 256), byte(sourceNumber % 256)}))
	}
	if remembered := len(limiter.admissions); remembered > maximumAttemptsOverall {
		test.Errorf("the limiter remembers %d attempts, want at most %d", remembered, maximumAttemptsOverall)
	}

	clock.advance(time.Second)
	if admitted, _ := limiter.Admit(source); !admitted {
		test.Error("the source was still refused a minute after its admitted attempts")
	}
}

// AC-11 (logging): refused attempts are reported as a count at most once a
// minute: the first at once, the rest with the first refusal after the
// minute.
func TestRateLimiterReportsRefusalsAtMostOnceAMinute(test *testing.T) {
	clock := newTestClock()
	limiter := NewRateLimiter(clock.now)
	source := netip.MustParseAddr("192.0.2.1")
	admitTimes(limiter, source, 10)

	if _, closedToReport := limiter.Admit(source); closedToReport != 1 {
		test.Errorf("the first refusal reported %d, want 1", closedToReport)
	}
	for range 7 {
		clock.advance(time.Second)
		if _, closedToReport := limiter.Admit(source); closedToReport != 0 {
			test.Errorf("a refusal within a minute of the last report reported %d, want 0", closedToReport)
		}
	}
	clock.advance(53*time.Second - time.Nanosecond)
	if _, closedToReport := limiter.Admit(source); closedToReport != 0 {
		test.Errorf("a refusal just under a minute after the last report reported %d, want 0", closedToReport)
	}
	// The source's own admitted attempts have expired by now, so another
	// source that has used up its attempts provides the refusal.
	other := netip.MustParseAddr("192.0.2.2")
	admitTimes(limiter, other, 10)
	clock.advance(time.Nanosecond)
	if _, closedToReport := limiter.Admit(other); closedToReport != 9 {
		test.Errorf("the first refusal after a minute reported %d, want the 9 since the last report", closedToReport)
	}
}

// AC-11: the source is the peer's exact IP: an IPv4-mapped IPv6 address is
// the IPv4 address, a zone is dropped, and the port doesn't matter.
func TestSourceAddress(test *testing.T) {
	cases := []struct {
		remote net.Addr
		want   string
	}{
		{remote: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1).To4(), Port: 40000}, want: "192.0.2.1"},
		{remote: &net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.1"), Port: 40001}, want: "192.0.2.1"},
		{remote: &net.TCPAddr{IP: net.ParseIP("fe80::1"), Zone: "eth0", Port: 40002}, want: "fe80::1"},
		{remote: &net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 40003}, want: "2001:db8::1"},
	}
	for _, testCase := range cases {
		if source := sourceAddress(testCase.remote); source != netip.MustParseAddr(testCase.want) {
			test.Errorf("source of %v = %v, want %s", testCase.remote, source, testCase.want)
		}
	}
	if source := sourceAddress(&net.UnixAddr{Name: "socket", Net: "unix"}); source.IsValid() {
		test.Errorf("source of a peer with no IP address = %v, want the zero address", source)
	}
}
