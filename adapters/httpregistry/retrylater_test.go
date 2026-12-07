package httpregistry_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nerolabs/silt/adapters/httpregistry"
	"github.com/nerolabs/silt/ports"
)

// TestAnEntryNotCheckedYetIsUnavailableNotRefused: a validator that could not check an entry yet
// (a token signer's issuer key it does not hold) answers 503, which the client reads as
// unavailability and may retry or take elsewhere. A refusal with a reason stays 422, which every
// honest registry would repeat. CONTROL: the refusal is not reported as unavailability.
func TestAnEntryNotCheckedYetIsUnavailableNotRefused(t *testing.T) {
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
