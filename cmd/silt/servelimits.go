package main

import (
	"fmt"
	"path/filepath"

	"github.com/nerolabs/silt/adapters/servestore"
	"github.com/nerolabs/silt/core/node"
)

// applyServeLimits sets a node's serving limits from -serve-rate and -serve-daily, and says what they
// are. A node with no daily limit says so: whoever pays for its traffic should read it here first.
func applyServeLimits(nd *node.Node, storeDir, serveRate, serveDaily, writers string) error {
	var rate, daily int64
	var err error
	if serveRate != "" {
		if rate, err = parseSize(serveRate); err != nil {
			return fmt.Errorf("-serve-rate: %w", err)
		}
	}
	if serveDaily != "" {
		if daily, err = parseSize(serveDaily); err != nil {
			return fmt.Errorf("-serve-daily: %w", err)
		}
	}
	if rate > 0 || daily > 0 {
		nd.SetServeLimits(rate, daily)
	}
	if daily > 0 {
		// The day's served total is saved in the store, so a restart does not reset it.
		if err := nd.SetServeDayStore(servestore.New(filepath.Join(storeDir, "serve-day.json"))); err != nil {
			return fmt.Errorf("-serve-daily: %w", err)
		}
	}
	if serveRate == "" && serveDaily == "" {
		fmt.Println("serve limits: none (-serve-daily 50G caps what this node sends in a day)")
		return nil
	}
	who := "every peer"
	if writers != "" {
		who = "peers outside -writers"
	}
	fmt.Printf("serve limits: %s per peer per second, %s per UTC day, for %s\n", orNone(serveRate), orNone(serveDaily), who)
	return nil
}
