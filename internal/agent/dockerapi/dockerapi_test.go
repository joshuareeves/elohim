package dockerapi

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for spec m1/agent-update, AC-8 and AC-9; AC numbers refer to it. What
// an update does with this package is tested with it, in package agent against
// a stand-in for Docker and in package hub against a real one. Here is what
// keeps an answer within its limits.

// connectTo returns a client of a daemon that answers every request after
// the first with handler.
func connectTo(test *testing.T, handler http.HandlerFunc) *Client {
	test.Helper()
	// Not test.TempDir, whose paths can be too long for a socket.
	folder, folderError := os.MkdirTemp("", "docker")
	if folderError != nil {
		test.Fatal(folderError)
	}
	test.Cleanup(func() {
		if removeError := os.RemoveAll(folder); removeError != nil {
			test.Error(removeError)
		}
	})
	socketPath := filepath.Join(folder, "docker.sock")
	listener, listenError := (&net.ListenConfig{}).Listen(test.Context(), "unix", socketPath)
	if listenError != nil {
		test.Fatal(listenError)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/version" {
			writeText(test, writer, `{"ApiVersion": "1.57"}`)
			return
		}
		handler(writer, request)
	}))
	if closeError := server.Listener.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	server.Listener = listener
	server.Start()
	test.Cleanup(server.Close)
	client, connectError := Connect(context.Background(), socketPath)
	if connectError != nil {
		test.Fatal(connectError)
	}
	test.Cleanup(client.Close)
	return client
}

// writeText writes what a client may stop reading before its end.
func writeText(test *testing.T, writer io.Writer, text string) {
	if _, writeError := io.WriteString(writer, text); writeError != nil {
		test.Logf("the client stopped reading: %v", writeError)
	}
}

// AC-9: of a helper's log, at most 64 KiB reach the agent's, from any number
// of frames.
func TestContainerLogIsLimited(test *testing.T) {
	const frameLength = 1000
	for frameCount, want := range map[int]int{0: 0, 3: 3 * frameLength, 100: maximumLogBytes} {
		client := connectTo(test, func(writer http.ResponseWriter, _ *http.Request) {
			header := [8]byte{1}
			binary.BigEndian.PutUint32(header[4:], frameLength)
			for range frameCount {
				writeText(test, writer, fmt.Sprintf("%s%s", header[:], strings.Repeat("x", frameLength)))
			}
		})
		written, logError := client.ContainerLog(test.Context(), "helper1")
		if logError != nil || written != strings.Repeat("x", want) {
			test.Errorf("of %d frames the log has %d characters, error %v; want %d", frameCount, len(written), logError, want)
		}
	}
}

// AC-9: a log that ends within a frame is an error, not a short log.
func TestContainerLogThatBreaksOff(test *testing.T) {
	client := connectTo(test, func(writer http.ResponseWriter, _ *http.Request) {
		writeText(test, writer, "\x01\x00\x00\x00\x00\x00\x00\x09short")
	})
	if written, logError := client.ContainerLog(test.Context(), "helper1"); logError == nil {
		test.Errorf("the log is %q, want an error", written)
	}
}

// AC-8: what Docker or the registry behind it says about a failure is cut
// before it gets into the agent's log, whichever way it came.
func TestFailureMessagesAreCut(test *testing.T) {
	longMessage := strings.Repeat("y", 10*maximumMessageCharacters)
	for name, answer := range map[string]func(writer http.ResponseWriter){
		"a refusal": func(writer http.ResponseWriter) {
			writer.WriteHeader(http.StatusInternalServerError)
			writeText(test, writer, fmt.Sprintf(`{"message": "%s"}`, longMessage))
		},
		"a failure within the answer": func(writer http.ResponseWriter) {
			writeText(test, writer, fmt.Sprintf(`{"errorDetail": {"message": "%s"}}`, longMessage))
		},
	} {
		client := connectTo(test, func(writer http.ResponseWriter, _ *http.Request) { answer(writer) })
		pullError := client.PullImage(test.Context(), "registry.example.com/elohim-agent", "sha256:00", requestTimeLimit)
		if pullError == nil || strings.Count(pullError.Error(), "y") > maximumMessageCharacters+10 || !strings.Contains(pullError.Error(), "yyy") {
			test.Errorf("%s: the error is %v, want it to have the start of the message", name, pullError)
		}
	}
}

// AC-8: a line of a pull's answer without an end doesn't fill the agent's
// memory.
func TestPullRefusesAnEndlessLine(test *testing.T) {
	client := connectTo(test, func(writer http.ResponseWriter, _ *http.Request) {
		// Twice the limit, and no more if the client should go on reading.
		writeText(test, writer, strings.Repeat("z", 2*maximumPullLineBytes))
	})
	pullError := client.PullImage(test.Context(), "registry.example.com/elohim-agent", "sha256:00", requestTimeLimit)
	if pullError == nil || !strings.Contains(pullError.Error(), "too long") {
		test.Errorf("the error is %v, want the line refused as too long", pullError)
	}
}

// AC-8: a request that Docker refuses without an explanation still says so.
func TestARefusalWithoutAnExplanation(test *testing.T) {
	client := connectTo(test, func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNotFound)
		writeText(test, writer, "<html>")
	})
	_, inspectError := client.InspectContainer(test.Context(), "helper1")
	statusError, isStatus := errors.AsType[*StatusError](inspectError)
	if !isStatus || !IsNotFound(inspectError) || statusError.Message != "(no readable explanation)" {
		test.Errorf("the error is %v, want a status 404 without an explanation", inspectError)
	}
}
