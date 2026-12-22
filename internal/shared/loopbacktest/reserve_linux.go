package loopbacktest

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"syscall"
	"testing"
)

// reserve binds a socket to a free port of host until the test ends. Linux lets
// another socket bind to the same port if both have SO_REUSEADDR and neither
// listens yet, but never picks such a port for one that asks for any.
func reserve(test testing.TB, host string) (string, error) {
	hostAddress, parseError := netip.ParseAddr(host)
	if parseError != nil {
		return "", parseError
	}
	// The programs that the test starts must not inherit it.
	socket, socketError := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if socketError != nil {
		return "", fmt.Errorf("opening a socket: %w", socketError)
	}
	test.Cleanup(func() {
		if closeError := syscall.Close(socket); closeError != nil {
			test.Errorf("giving back a reserved port: %v", closeError)
		}
	})
	if optionError := syscall.SetsockoptInt(socket, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); optionError != nil {
		return "", fmt.Errorf("setting SO_REUSEADDR: %w", optionError)
	}
	if bindError := syscall.Bind(socket, &syscall.SockaddrInet4{Addr: hostAddress.As4()}); bindError != nil {
		return "", fmt.Errorf("binding a socket: %w", bindError)
	}
	bound, nameError := syscall.Getsockname(socket)
	if nameError != nil {
		return "", fmt.Errorf("reading the socket's port: %w", nameError)
	}
	return net.JoinHostPort(host, strconv.Itoa(bound.(*syscall.SockaddrInet4).Port)), nil
}
