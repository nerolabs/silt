package blindtoken

// testChainID is the network these tests mint and verify on: every token kind is bound to one.
var testChainID = ChainID{0x7e, 0x57}

// mustBound is chainBoundMsg under testChainID.
func mustBound(t interface{ Fatal(...any) }, rest []byte) []byte {
	m, err := chainBoundMsg(testChainID, rest)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
