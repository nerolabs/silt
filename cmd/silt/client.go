package main

// The desktop client (M14): a long-lived node that CONSUMES and SERVES
// in the same process — the project owner's "every client is also a serving node".
// It pledges a slice of disk by default (so downloading and contributing
// are the same act), bootstraps via discovery, keeps a link book (the
// files you hold keys for), serves the local web UI, and opens your
// browser to the library. One Go binary; `go build` targets Mac,
// Windows, and Linux from the same source (see build.sh).

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nerolabs/silt/adapters/capstore"
	"github.com/nerolabs/silt/adapters/discovery"
	"github.com/nerolabs/silt/adapters/diskstore"
	"github.com/nerolabs/silt/adapters/eventloop"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/linkbook"
	"github.com/nerolabs/silt/adapters/tcpnet"
	"github.com/nerolabs/silt/adapters/walltime"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// clientNodeConfig is the node config the shipped desktop client runs with. The H5-B
// eclipse-resistance defenses are ON here, NOT left at node.DefaultConfig's
// legacy-off: a shipped consumer must resolve/announce provider records over a
// domain-spread, signed set, or an adversary owning the NodeIDs closest to a root's
// keys but sitting in one failure domain (a ~$4 /24 key-surround) can make that root
// undiscoverable — censoring it at the routing layer for a user who opted into no
// takedown (red-team BREAK 2, 2026-08-08; the daemon and the swarm fetcher already
// default these on, only the client path shipped them off). Invariant B: the safe
// config is the DEFAULT for the untrusted client posture — asserted in
// invariant_b_test.go so this can't silently regress.
func clientNodeConfig() node.Config {
	cfg := node.DefaultConfig()
	cfg.RequireSignedProviders = true                        // reject forged/unsigned provider records on fetch (H5)
	cfg.ProviderRecordTTL = ports.Duration(30 * time.Minute) // re-served records prove freshness (no ancient replay)
	cfg.DHTDomainCap = 2                                     // resolve/announce over a domain-spread set — eclipse resistance (H5-B)
	return cfg
}

func cmdClient(args []string) error {
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	home, _ := os.UserHomeDir()
	defDir := filepath.Join(home, ".silt")
	storeDir := fs.String("store", defDir, "client data directory")
	listen := fs.String("listen", "0.0.0.0:0", "TCP listen address for swarm traffic")
	capacity := fs.String("capacity", "5G", "storage you contribute to the network (0 = consume only)")
	bootstrap := fs.String("bootstrap", "", "bootstrap peers: ID@HOST:PORT[,...]")
	// Empty default is deliberate: no built-in seed domain (neutral infra,
	// community-run) — see the discovery package doc (Part A).
	dnsSeed := fs.String("dns-seed", "", "domain whose TXT records list bootstrap peers")
	registryURL := fs.String("registry", "", "registry ref for browsing/publishing (ID@https://host:port)")
	uiAddr := fs.String("ui", "127.0.0.1:8090", "local web UI address")
	privacyFlag := fs.String("privacy", privacyModeName(privacyDefaultWithheld), "on or off. on: a reader without the UI's token doesn't see how much this node has served and earned. off: any reader on this computer does, and the page says so. A file's link is never shown without the token, whatever this is")
	allowWebOrigin := fs.String("allow-web-origin", "", "comma-separated web origins (e.g. https://app.example.com) allowed to draw content from this node's local API — off by default; lets a hosted resolver surface render from your local Silt node")
	open := fs.Bool("open", true, "open the library in your browser on start")
	debug := fs.Bool("debug", false, "shorthand for -log debug (the full firehose)")
	logLevel := fs.String("log", "", "write events at or above this level to <store>/debug.log (error|warn|info|debug); info narrates the normal path without the debug firehose")
	serveRate := fs.String("serve-rate", "", "most bytes per second this client serves each peer (e.g. 2M); empty = no limit")
	serveDaily := fs.String("serve-daily", "", "most bytes per UTC day this client serves in all (e.g. 20G); empty = no limit")
	writersFlag := fs.String("writers", "", "comma-separated IP addresses that may store pieces on this client; empty = any peer may, up to -capacity")
	fs.Parse(args)
	if err := noStrayArgs(fs); err != nil {
		return err
	}
	writers, err := parseWriters(*writersFlag)
	if err != nil {
		return err
	}

	storeLock, err := lockStore(*storeDir)
	if err != nil {
		return err
	}
	defer storeLock.Close()
	ident, err := identity.LoadOrCreate(filepath.Join(*storeDir, "identity.pem"))
	if err != nil {
		return err
	}
	id := ident.NodeID()

	loop := eventloop.New()
	tr, err := tcpnet.New(loop, ident, *listen)
	if err != nil {
		return err
	}

	// Pledge disk unless told to consume only. A client that contributes
	// is a healthier network than one that only takes.
	var store ports.ChunkStore
	disk, err := diskstore.Open(*storeDir)
	if err != nil {
		return err
	}
	store = disk
	consumeOnly := *capacity == "0" || *capacity == ""
	if !consumeOnly {
		pledge, err := parseSize(*capacity)
		if err != nil {
			return err
		}
		store, err = capstore.Open(disk, pledge)
		if err != nil {
			return err
		}
		fmt.Printf("contributing: %s of disk to the network\n", *capacity)
	} else {
		fmt.Println("consume-only: this client stores and serves nothing for others (drop -capacity 0 to contribute)")
	}

	nd := node.New(id, clientNodeConfig(), walltime.New(loop), tr, store)
	// Without the pledge there is no limit on the store, so consume-only has to refuse.
	nd.SetFreeload(consumeOnly)
	scratch, err := openScratch(*storeDir)
	if err != nil {
		return err
	}
	nd.SetScratchStore(scratch)
	// Sign self-certifying provider records: clientNodeConfig turns on
	// RequireSignedProviders (H5-B), which needs this node's key to produce its
	// OWN signed records — without a signer a contributing client would announce
	// unsigned records that strict peers reject, leaving its held content
	// undiscoverable. Same key whose hash is the NodeID.
	nd.SetSigner(ident.Signer())
	if !consumeOnly {
		if err := applyServeLimits(nd, *storeDir, *serveRate, *serveDaily, *writersFlag); err != nil {
			return err
		}
	}
	if writers != nil {
		open, _ := writerKinds(false)
		tr.SetWriters(writers, open)
		nd.SetWriterOracle(tr)
		fmt.Printf("writers: only %s may write to this node\n", *writersFlag)
	}

	level, logOn, err := resolveLogLevel(*logLevel, *debug, false) // a client is never a validator
	if err != nil {
		return err
	}
	if logOn {
		lg, err := openLog(*storeDir, level, tr, nd)
		if err != nil {
			return err
		}
		defer lg.Close()
	}

	var reg ports.Registry
	if *registryURL != "" {
		if reg, err = openRegistries(*registryURL); err != nil {
			return err
		}
	}

	links, err := linkbook.Open(filepath.Join(*storeDir, "links.json"))
	if err != nil {
		return err
	}

	fmt.Printf("identity: %s\n", id)
	fmt.Printf("peer:     %s@%s\n", id, tr.Addr())

	// Discovery: flags, DNS, and the persisted address book.
	peersPath := filepath.Join(*storeDir, "peers.json")
	var seeds []ports.NodeID
	addSeeds := func(peers []tcpnet.Peer, src string) {
		for _, p := range peers {
			if p.ID == id {
				continue
			}
			tr.AddPeer(p.ID, p.Addr)
			seeds = append(seeds, p.ID)
		}
		if len(peers) > 0 {
			fmt.Printf("discovery: %d peer(s) via %s\n", len(peers), src)
		}
	}
	if *bootstrap != "" {
		ps, err := discovery.ParseList(*bootstrap)
		if err != nil {
			return err
		}
		addSeeds(ps, "-bootstrap")
	}
	if *dnsSeed != "" {
		if ps, err := discovery.FromDNS(*dnsSeed); err == nil {
			addSeeds(ps, "dns:"+*dnsSeed)
		}
	}
	if ps, err := discovery.LoadFile(peersPath); err == nil {
		addSeeds(ps, "peers.json")
	}
	go func() {
		for wait := 5 * time.Second; ; wait = 30 * time.Second {
			time.Sleep(wait)
			discovery.SaveFile(peersPath, tr.Peers())
		}
	}()

	// Serve the UI (library-first).
	var capRep ports.CapacityReporter
	if rep, ok := store.(ports.CapacityReporter); ok {
		capRep = rep
	}
	token, err := loadOrCreateUIToken(*storeDir)
	if err != nil {
		return err
	}
	privacyOn, err := parsePrivacyFlag(*privacyFlag)
	if err != nil {
		return err
	}
	ui := &uiServer{
		loop: loop, nd: nd, reg: reg, capRep: capRep,
		selfPeer:  fmt.Sprintf("%s@%s", id, tr.Addr()),
		validator: false, started: time.Now(),
		peerCount:  func() int { return tr.PeerCount() },
		links:      links,
		token:      token,
		privacy:    privacyOn,
		webOrigins: parseWebOrigins(*allowWebOrigin),

		registryValidators: registryIDs(*registryURL),
	}
	bound, err := ui.serve(*uiAddr)
	if err != nil {
		return err
	}
	// The token rides the URL query so one click authorizes the operator's
	// browser for state-changing calls; reads work without it.
	url := "http://" + bound + "/library.html?token=" + token
	fmt.Printf("library:  %s\n", url)

	loop.Post("bootstrap", func() {
		nd.Bootstrap(seeds, func() {
			fmt.Printf("connected (%d peers known)\n", nd.Table().Size())
			// Which network: the genesis a peer serves names it, and its hash is its identity.
			nd.FetchNetworkIdentity(seeds, func(pn node.PeerNetwork, err error) {
				if err != nil {
					fmt.Println("network: unknown — no peer served the genesis block")
					return
				}
				fmt.Println("network: " + pn.Display)
				ui.setNetwork(pn.Display, pn.ID)
			})
			nd.AnnounceHeld(func(count int) {
				if count > 0 {
					fmt.Printf("re-announced %d held chunks\n", count)
				}
			})
			// Provider records lease out after ProviderRecordTTL; without a periodic
			// reprovide a contributing node's held content goes undiscoverable once the
			// startup records lapse. Re-announce on a timer set well inside the TTL.
			nd.StartReprovide()
		})
	})

	if *open {
		go openBrowser(url)
	}
	fmt.Println("running; Ctrl-C to stop")
	loop.Run()
	return nil
}

// openBrowser launches the platform's default browser — the one place
// the client is OS-aware, and it's three lines of os/exec, no native
// toolkit, so the single binary still builds for all three from source.
func openBrowser(url string) {
	time.Sleep(400 * time.Millisecond) // let the listener settle
	var cmd string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
	case "windows":
		cmd, args = "rundll32", []string{"url.dll,FileProtocolHandler"}
	default:
		cmd = "xdg-open"
	}
	exec.Command(cmd, append(args, url)...).Start()
}
