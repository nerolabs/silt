package httpregistry_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/httpregistry"
	"github.com/nerolabs/silt/ports"
)

// TestAnEntryNotCheckedYetIsUnavailableNotRefused: a validator that could not check an entry yet
// (a token signer's issuer key it does not hold) answers 503, which the client reads as
// unavailability and may retry or take elsewhere. A refusal with a reason stays 422, which every
// honest registry would repeat. CONTROL: the refusal is not reported as unavailability.
func TestAnEntryNotCheckedYetIsUnavailableNotRefused(t *testing.T) {
	defer httpregistry.SetPublishPollKnobsForTest(5*time.Millisecond, 50*time.Millisecond, time.Second)()
	for _, tc := range []struct {
		name        string
		refuse      error
		unavailable bool
		status      string
	}{
		{"not checked yet", fmt.Errorf("%w: token signer keys unavailable", ports.ErrEntryRetryLater), true, "503"},
		{"CONTROL: refused", fmt.Errorf("%w: too few distinct qualified validator signatures", ports.ErrEntryRefused), false, "422"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := &asyncReg{committed: map[ports.Hash]ports.Entry{}, failed: map[ports.Hash]error{}, refuse: tc.refuse}
			addr, shutdown, err := httpregistry.Serve("127.0.0.1:0", reg)
			if err != nil {
				t.Fatal(err)
			}
			defer shutdown()
			err = httpregistry.NewClient("http://"+addr).Publish(context.Background(), ports.Entry{Root: ports.HashBytes([]byte(tc.name)), FileSize: 1})
			if err == nil {
				t.Fatal("the publish succeeded")
			}
			if errors.Is(err, httpregistry.ErrUnavailable) != tc.unavailable || !strings.Contains(err.Error(), tc.status) {
				t.Fatalf("want status %s (unavailable %v); got %v", tc.status, tc.unavailable, err)
			}
		})
	}
}

// TestABusyRegistryIsAskedAgain: a registry that says it can't take the entry yet is asked again with
// the same entry, alone or in a set, and the publish then succeeds. CONTROL: a registry that is down
// without saying so (no Retry-After) is asked once.
func TestABusyRegistryIsAskedAgain(t *testing.T) {
	defer httpregistry.SetPublishPollKnobsForTest(5*time.Millisecond, 5*time.Second, time.Second)()
	serve := func(retryAfter bool) (*httpregistry.Client, *atomic.Int32) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if posts.Add(1) < 3 {
				if retryAfter {
					w.Header().Set("Retry-After", "10")
				}
				http.Error(w, "queue full", http.StatusServiceUnavailable)
			}
		}))
		t.Cleanup(srv.Close)
		return httpregistry.NewClient(srv.URL), &posts
	}
	e := ports.Entry{Root: ports.HashBytes([]byte("busy")), FileSize: 1}
	one, posts := serve(true)
	if err := one.Publish(context.Background(), e); err != nil || posts.Load() != 3 {
		t.Fatalf("one busy registry: %v after %d posts; want success on the third", err, posts.Load())
	}
	a, _ := serve(true)
	b, _ := serve(true)
	if err := httpregistry.NewSet([]*httpregistry.Client{a, b}, 0).Publish(context.Background(), e); err != nil {
		t.Fatalf("a set of busy registries: %v", err)
	}
	down, posts := serve(false)
	if err := down.Publish(context.Background(), e); !errors.Is(err, httpregistry.ErrUnavailable) || posts.Load() != 1 {
		t.Fatalf("a registry that is down: %v after %d posts; want one attempt", err, posts.Load())
	}
}
