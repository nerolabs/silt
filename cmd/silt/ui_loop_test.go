package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/eventloop"
)

// A request the node never got to ends as "busy", not as a page of zeros read as the node's state.
func TestABusyNodeSaysSo(t *testing.T) {
	s := &uiServer{token: "tok"}
	h := s.guard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(errNodeBusy) }))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/api/status", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "busy") {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
}

// A task the loop did not reach in time is cancelled: the caller has gone, so it must never run.
func TestATaskABusyLoopMissedNeverRuns(t *testing.T) {
	defer func(d time.Duration) { uiLoopWait = d }(uiLoopWait)
	uiLoopWait = 20 * time.Millisecond
	loop := eventloop.New()
	go loop.Run()
	defer loop.Stop()
	release := make(chan struct{})
	loop.Post("busy", func() { <-release })
	s := &uiServer{token: "tok", loop: loop}
	ran := false
	h := s.guard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { s.onLoop(func() { ran = true }) }))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/api/status", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("a request the loop never reached got %d, want 503", w.Code)
	}
	close(release)
	drained := make(chan struct{})
	loop.Post("after", func() { close(drained) })
	<-drained
	if ran {
		t.Error("the task ran after its request had been answered")
	}
}

// An upload without the token is refused before its body is read.
func TestAnUploadWithoutTheTokenIsNotRead(t *testing.T) {
	s := &uiServer{token: "tok"}
	h := s.guard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached the handler") }))
	body := &countingBody{Reader: strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"token\"\r\n\r\ntok\r\n--b--\r\n")}
	r := httptest.NewRequest("POST", "http://127.0.0.1/api/publish", body)
	r.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || body.reads != 0 {
		t.Fatalf("got %d after %d reads of the body", w.Code, body.reads)
	}
}

type countingBody struct {
	*strings.Reader
	reads int
}

func (c *countingBody) Read(p []byte) (int, error) { c.reads++; return c.Reader.Read(p) }
