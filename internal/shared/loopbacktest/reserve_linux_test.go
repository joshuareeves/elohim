package loopbacktest

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
)

// listen listens on address and stops at once.
func listen(config net.ListenConfig, address string) error {
	listener, listenError := config.Listen(context.Background(), "tcp", address)
	if listenError != nil {
		return listenError
	}
	return listener.Close()
}

// m2/accounts-and-sessions, leftovers: a reserved port is held on every address until
// the test ends, and yet programs of the test can listen on it one after the other.
func TestReservedPortIsTheTestsOwn(test *testing.T) {
	// Linux gives a listener on port 0 only a port that it could also have without
	// SO_REUSEADDR, which Go sets.
	exclusiveConfig := net.ListenConfig{Control: func(_, _ string, connection syscall.RawConn) error {
		var optionError error
		controlError := connection.Control(func(socket uintptr) {
			optionError = syscall.SetsockoptInt(int(socket), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
		})
		return errors.Join(controlError, optionError)
	}}
	for _, host := range []string{"127.0.0.1", "127.1.2.3"} {
		test.Run(host, func(test *testing.T) {
			address := ReserveAddress(test, host)
			_, port, splitError := net.SplitHostPort(address)
			if splitError != nil {
				test.Fatal(splitError)
			}
			addresses := []string{address, net.JoinHostPort("0.0.0.0", port), net.JoinHostPort("", port)}
			for _, program := range []string{"first", "second"} {
				if _, dialError := (&net.Dialer{}).DialContext(context.Background(), "tcp", address); !errors.Is(dialError, syscall.ECONNREFUSED) {
					test.Errorf("connecting before the %s program listens gave %v, want it refused", program, dialError)
				}
				for _, takenAddress := range addresses {
					if listenError := listen(exclusiveConfig, takenAddress); !errors.Is(listenError, syscall.EADDRINUSE) {
						test.Errorf("before the %s program listens, taking %s gave %v, want that it's in use", program, takenAddress, listenError)
					}
				}
				if listenError := listen(net.ListenConfig{}, address); listenError != nil {
					test.Errorf("the %s program can't listen: %v", program, listenError)
				}
			}
		})
	}
}
