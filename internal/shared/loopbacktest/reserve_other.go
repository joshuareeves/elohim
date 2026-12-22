//go:build !linux

package loopbacktest

import (
	"context"
	"net"
	"testing"
)

// reserve finds a port that is free now.
func reserve(_ testing.TB, host string) (string, error) {
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort(host, "0"))
	if listenError != nil {
		return "", listenError
	}
	return listener.Addr().String(), listener.Close()
}
