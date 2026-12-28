package hub

import (
	"net/http"
	"sync"
	"time"
)

// runningRequests counts the requests that the HTTPS server is handling. http.Server doesn't wait for
// the handlers of the connections that it closes, nor for those that have taken their connection over,
// and none may still work with the databases when a restore moves them. The zero value isn't usable: get
// one from newRunningRequests.
type runningRequests struct {
	// mutex guards count and isEnding.
	mutex sync.Mutex
	count int
	// isEnding is whether waitForEnd was called. No request is handled after that.
	isEnding bool
	// ended is closed once isEnding is set and no request is left.
	ended chan struct{}
}

func newRunningRequests() *runningRequests {
	return &runningRequests{ended: make(chan struct{})}
}

// counting returns handler with its requests counted.
func (runningRequests *runningRequests) counting(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !runningRequests.begin() {
			writer.WriteHeader(http.StatusServiceUnavailable) // its connection is closed already
			return
		}
		defer runningRequests.end()
		handler.ServeHTTP(writer, request)
	})
}

// begin counts one more request, unless they are ending.
func (runningRequests *runningRequests) begin() bool {
	runningRequests.mutex.Lock()
	defer runningRequests.mutex.Unlock()
	if runningRequests.isEnding {
		return false
	}
	runningRequests.count++
	return true
}

func (runningRequests *runningRequests) end() {
	runningRequests.mutex.Lock()
	defer runningRequests.mutex.Unlock()
	runningRequests.count--
	if runningRequests.isEnding && runningRequests.count == 0 {
		close(runningRequests.ended)
	}
}

// waitForEnd waits until no request is handled any more, but no longer than limit, and reports whether
// that is so. Call it once, when the server has stopped and the live channel is closed.
func (runningRequests *runningRequests) waitForEnd(limit time.Duration) bool {
	runningRequests.mutex.Lock()
	runningRequests.isEnding = true
	if runningRequests.count == 0 {
		close(runningRequests.ended)
	}
	runningRequests.mutex.Unlock()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-runningRequests.ended:
		return true
	case <-timer.C:
		return false
	}
}
