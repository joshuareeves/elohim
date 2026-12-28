package hub

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Tests for spec m2/backup, decision "The restart".

// The databases are only closed once every request has ended, however long after its connection. A request
// that comes later isn't handled.
func TestRunningRequestsAreWaitedFor(test *testing.T) {
	requests := newRunningRequests()
	begun, mayEnd, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letEnd := sync.OnceFunc(func() { close(mayEnd) })
	defer letEnd()
	handledCount := 0
	handler := requests.counting(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		handledCount++
		close(begun)
		<-mayEnd
	}))
	send := func() int {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(test.Context(), http.MethodGet, "/", http.NoBody))
		return response.Code
	}
	go func() {
		defer close(ended)
		send()
	}()
	<-begun
	haveEnded := make(chan bool, 1)
	go func() { haveEnded <- requests.waitForEnd(time.Minute) }()
	waitUntil(test, "a new request is refused", func() bool {
		if requests.begin() {
			requests.end()
			return false
		}
		return true
	})
	if status := send(); status != http.StatusServiceUnavailable || handledCount != 1 {
		test.Errorf("a request during the stop gets %d, and %d were handled, want 503 and 1", status, handledCount)
	}
	select {
	case <-haveEnded:
		test.Error("the wait is over while a request runs")
		haveEnded <- true
	case <-time.After(20 * time.Millisecond):
	}
	letEnd()
	if !waitFor(test, haveEnded, "the end of the wait") {
		test.Error("the wait says that a request still runs")
	}
	waitFor(test, ended, "the end of the request")
}

// A request that doesn't end holds the stop up only for so long.
func TestTheWaitForRequestsHasALimit(test *testing.T) {
	requests := newRunningRequests()
	if !requests.begin() {
		test.Fatal("a request is refused")
	}
	if requests.waitForEnd(time.Millisecond) {
		test.Error("the wait says that no request runs")
	}
	requests.end() // it may end after all
	if !newRunningRequests().waitForEnd(time.Minute) {
		test.Error("without a request the wait says that one runs")
	}
}
