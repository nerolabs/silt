package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"strings"
	"testing"
	"time"
)

// A PUBLISH THAT WAITS SAYS SO, and passes on the answer it waited for.
func TestAWaitingPublishShowsThatItIsAlive(t *testing.T) {
	refused := errors.New("refused")
	var out bytes.Buffer
	err := waitForRecord(context.Background(), &out, 5*time.Millisecond, func(context.Context) error {
		time.Sleep(60 * time.Millisecond)
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("got %v, want the registry's own answer", err)
	}
	if n := strings.Count(out.String(), "still waiting"); n < 2 {
		t.Fatalf("a long wait printed %d notices, want one at every interval", n)
	}
}

// A PUBLISH THAT IS STOPPED COMES BACK, so that its caller can print the link; one that the network
// recorded first is a success, even if the signal arrived too.
func TestAStoppedPublishReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := waitForRecord(ctx, &bytes.Buffer{}, time.Hour, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, errPublishStopped) {
		t.Fatalf("got %v, want errPublishStopped", err)
	}
	if err := waitForRecord(ctx, &bytes.Buffer{}, time.Hour, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("a recorded publish reported %v", err)
	}
}

// A FILE NAME THAT READS AS A FLAG IS NAMED AS SUCH. Flags, their values and anything after "--" are not.
func TestAFileNameThatReadsAsAFlag(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, n := range []string{"-weird name.bin", "-peers", "-out.bin"} {
		if err := os.WriteFile(n, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("peers", "", "")
	fs.String("o", "", "")
	fs.Bool("quick", false, "")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-weird name.bin", "-peers", "x"}, "-weird name.bin"},
		{[]string{"-quick", "-weird name.bin"}, "-weird name.bin"},
		{[]string{"-peers=x", "-weird name.bin"}, "-weird name.bin"},
		{[]string{"-o", "-out.bin", "file"}, ""},
		{[]string{"-peers", "x", "./-weird name.bin"}, ""},
		{[]string{"-no-such-flag"}, ""},
		{[]string{"--", "-weird name.bin"}, ""},
	} {
		if got := fileReadAsFlag(fs, c.args); got != c.want {
			t.Errorf("%q: got %q, want %q", c.args, got, c.want)
		}
	}
}
