package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// publishWaitNotice is how often a publish that is still waiting says so.
const publishWaitNotice = 15 * time.Second

// errPublishStopped is a publish ended by a stop signal after its entry may have been sent.
var errPublishStopped = errors.New("stopped before the network confirmed the registration")

// waitForRecord runs register, which returns once the network has recorded the file, and writes a
// line to w at every interval until it does. When ctx ends first, the error is errPublishStopped.
func waitForRecord(ctx context.Context, w io.Writer, every time.Duration, register func(context.Context) error) error {
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- register(ctx) }()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if err != nil && ctx.Err() != nil {
				return errPublishStopped
			}
			return err
		case <-tick.C:
			fmt.Fprintf(w, "still waiting for the network to record this file, %s so far\n", time.Since(started).Round(time.Second))
		}
	}
}
