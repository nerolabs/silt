package main

import (
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
)

// A taken address names the option to change and a port to try, and still carries the error that
// decides the exit status. Any other error passes through unchanged.
func TestStartupBindNamesTheOption(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, taken := net.Listen("tcp", ln.Addr().String())
	if taken == nil {
		t.Fatal("the second listener on the same address must fail")
	}

	got := startupBind(taken, "-listen", "0.0.0.0:4001")
	for _, want := range []string{"-listen 0.0.0.0:4001 is already in use", "-listen 0.0.0.0:4011", "-advertise"} {
		if !strings.Contains(got.Error(), want) {
			t.Errorf("message %q lacks %q", got, want)
		}
	}
	var sb startupBindError
	if !errors.As(got, &sb) || !errors.Is(got, syscall.EADDRINUSE) {
		t.Errorf("%v must stay a startup-bind failure", got)
	}
	if ui := startupBind(taken, "-ui", "127.0.0.1:8081").Error(); !strings.Contains(ui, "-ui 127.0.0.1:8091") || strings.Contains(ui, "-advertise") {
		t.Errorf("-ui message: %q", ui)
	}
	if high := startupBind(taken, "-listen", "0.0.0.0:65530").Error(); strings.Contains(high, "65540") {
		t.Errorf("suggested a port that does not exist: %q", high)
	}

	other := errors.New("no such host")
	if startupBind(other, "-listen", "nowhere:1") != other || startupBind(nil, "-listen", "") != nil {
		t.Error("any other error must pass through unchanged")
	}
}
