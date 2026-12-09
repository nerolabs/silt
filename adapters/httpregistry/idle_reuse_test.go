package httpregistry

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/nerolabs/silt/ports"
)

// closesIdleOnNextRequest serves HTTP/1.1 keep-alive, but a connection idle for longer than idle is
// closed the moment its next request arrives, unanswered: the server's idle timeout firing at the
// instant the client reuses the connection. That race is the one a client loses when it keeps idle
// connections longer than the server does, made deterministic.
func closesIdleOnNextRequest(t *testing.T, idle time.Duration) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				var last time.Time
				for {
					req, err := http.ReadRequest(br)
					if err != nil {
						return
					}
					req.Body.Close()
					if !last.IsZero() && time.Since(last) > idle {
						return // idle past the server's limit: closed, the request unanswered
					}
					if _, err := c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")); err != nil {
						return
					}
					last = time.Now()
				}
			}(c)
		}
	}()
	return "http://" + ln.Addr().String()
}

// A CLIENT NEVER REUSES A CONNECTION THE SERVER MAY BE CLOSING.
//
// The registry server drops a connection idle for serverIdleTimeout. A client that kept idle
// connections longer could send a publish down one the server was closing that instant, and a POST
// that dies before any response is not replayed, so the publish failed with EOF (seen once under
// nightly-netem's loss arm). The client's idle limit is half the server's, so it dials afresh
// instead. Scaled here: the server closes after 400 ms idle, the client holds idle connections 200
// ms, and the second publish comes 600 ms after the first.
func TestAPublishNeverReusesAConnectionTheServerIsClosing(t *testing.T) {
	defer func(d time.Duration) { clientIdleConnTimeout = d }(clientIdleConnTimeout)
	const serverIdle = 400 * time.Millisecond
	var events []map[string]any
	publish := func(clientIdle time.Duration) error {
		clientIdleConnTimeout = clientIdle
		c := NewClient(closesIdleOnNextRequest(t, serverIdle))
		events = nil
		c.SetDebugLog(func(event string, kv ...any) {
			m := map[string]any{"event": event}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
			events = append(events, m)
		})
		e := ports.Entry{Root: ports.HashBytes([]byte("idle-reuse")), FileSize: 1}
		if err := c.Publish(context.Background(), e); err != nil {
			t.Fatalf("setup: the first publish failed: %v", err)
		}
		time.Sleep(serverIdle + 200*time.Millisecond)
		return c.Publish(context.Background(), e)
	}
	if err := publish(serverIdle / 2); err != nil {
		t.Fatalf("a publish after the server's idle limit failed with the client's idle limit below it: %v", err)
	}
	// CONTROL: a client that keeps idle connections past the server's limit reuses the closing
	// connection and its publish fails, so the check above can see the race.
	if err := publish(0); err == nil {
		t.Fatal("CONTROL FAILED: with no client idle limit the second publish should have reused the closing connection and failed")
	}
	// And the debug trace says what happened: the connection was reused, the request written, and
	// the server closed it.
	last := events[len(events)-1]
	if last["event"] != "registry publish failed" || last["reused"] != true || last["request_written"] != true || last["closed_by"] != "server (connection closed)" {
		t.Fatalf("the failed publish's trace must name a reused connection, a written request and the server closing it: %v", last)
	}
}

// The shipped limits keep the client's idle window inside the server's.
func TestTheClientsIdleLimitIsBelowTheServers(t *testing.T) {
	if clientIdleConnTimeout <= 0 || clientIdleConnTimeout >= serverIdleTimeout {
		t.Fatalf("client idle limit %v must be positive and below the server's %v", clientIdleConnTimeout, serverIdleTimeout)
	}
	if got := NewPinnedClient("https://127.0.0.1:1", ports.NodeID{}).hc.Transport.(*http.Transport).IdleConnTimeout; got != clientIdleConnTimeout {
		t.Fatalf("the pinned client's transport keeps idle connections %v, want %v", got, clientIdleConnTimeout)
	}
	if got := NewClient("http://127.0.0.1:1").hc.Transport.(*http.Transport).IdleConnTimeout; got != clientIdleConnTimeout {
		t.Fatalf("the plain client's transport keeps idle connections %v, want %v", got, clientIdleConnTimeout)
	}
}
