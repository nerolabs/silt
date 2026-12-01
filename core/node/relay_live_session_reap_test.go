package node

import (
	"testing"

	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/relaypay"
	"github.com/nerolabs/silt/ports"
)

// TestRelayPaidSessionSurvivesAStrangersOpenAcrossEpochs: a relay that has forwarded
// and been paid (revealed preimages) for increments on a live session must still be
// able to settle them. The session sweep runs on every MsgRelayOpen before any check
// on the opener, so an unauthenticated stranger's open — here one declaring durable
// funding, refused at once — two epochs after the session opened must not delete a
// session that holds revealed, funded increments without settling them.
func TestRelayPaidSessionSurvivesAStrangersOpenAcrossEpochs(t *testing.T) {
	const S = 6
	fetcher, relay, _, sched := relayPairForTest(t, nil)
	var epoch uint64
	relay.setRelayEpochFnForTest(func() uint64 { return epoch })

	c, _ := relaypay.BuildChain([]byte("live-session-reap-fresh-tip-32b!!")[:32], S)
	var handle uint64
	var openErr error
	fetcher.OpenRelaySessionRemote(relay.id, c.Root(), S, FundingEphemeralBlind, mintAnchorsFor(t, relay, 0, 1),
		func(h uint64, e error) { handle, openErr = h, e })
	sched.Run()
	if openErr != nil || handle == 0 {
		t.Fatalf("open: handle=%d err=%v", handle, openErr)
	}
	for k := 1; k <= S; k++ {
		var payErr error
		fetcher.SubmitRelayPay(relay.id, handle, c.Preimage(k), k, func(_ int, e error) { payErr = e })
		sched.Run()
		if payErr != nil {
			t.Fatalf("pay %d: %v", k, payErr)
		}
	}

	// Two epochs later a stranger sends a well-formed open that is refused on its
	// first check. It costs the stranger nothing.
	epoch = relayRetentionEpochs + 1
	stranger := ports.HashBytes([]byte("stranger"))
	blob, err := relaypay.RelayOpen{Root: make([]byte, 32), S: 1, Funding: int(FundingDurableAccount)}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	relay.handleRelayOpen(stranger, ports.Message{Kind: ports.MsgRelayOpen, Data: blob})

	paid := relay.SettleRelaySession(handle)
	if want := credit.RelayNet(int64(S) * relaypay.RelayIncrementCredit); paid != want {
		t.Fatalf("relay settled %d for %d revealed, funded increments, want %d: a stranger's refused open reaped the paid session unsettled", paid, S, want)
	}
}
