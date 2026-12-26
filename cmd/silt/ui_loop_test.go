package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
