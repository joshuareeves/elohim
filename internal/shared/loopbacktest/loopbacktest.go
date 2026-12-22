// Package loopbacktest gives tests loopback ports that stay theirs while nothing
// listens on them. Only tests import it.
package loopbacktest

import "testing"

// ReserveAddress returns an address, as host:port, on which the test can have a
// program listen, stop it, and have another one listen, as often as it likes. host
// is a loopback IPv4 address. Call it where the port has to be known before the
// program runs, or outlives it; otherwise listen on port 0.
//
// On Linux no other program is given the port until the test ends, whichever
// address it asks for a free port on: a socket of the test's is bound to it, which
// doesn't listen, so that connections are refused while no program does. A program
// that listens there must set SO_REUSEADDR, as Go's listeners do. Elsewhere the port
// is only one that was free a moment ago.
func ReserveAddress(test testing.TB, host string) string {
	test.Helper()
	address, reserveError := reserve(test, host)
	if reserveError != nil {
		test.Fatalf("reserving a port on %s: %v", host, reserveError)
	}
	return address
}
