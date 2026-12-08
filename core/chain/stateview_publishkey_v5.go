package chain

import "github.com/nerolabs/silt/ports"

// viewPublishKeys reads class PK's committed leaves through a StateView (publishkey.go).
type viewPublishKeys struct{ v StateView }

func (p viewPublishKeys) entry(tag string, id ports.NodeID) (publishKeyEntry, bool, bool) {
	raw, av := p.v.PublishKeyLeaf(tag, id[:])
	switch av {
	case Present:
		e, ok := decodePublishKeyEntry(raw)
		return e, ok, ok
	case ProvenAbsent:
		return publishKeyEntry{}, false, true
	}
	return publishKeyEntry{}, false, false
}
func (p viewPublishKeys) cur(id ports.NodeID) (publishKeyEntry, bool, bool) {
	return p.entry(tagPublishKey, id)
}
func (p viewPublishKeys) prev(id ports.NodeID) (publishKeyEntry, bool, bool) {
	return p.entry(tagPublishKeyPrev, id)
}
func (p viewPublishKeys) owner(h ports.Hash) (ports.NodeID, bool, bool) {
	raw, av := p.v.PublishKeyLeaf(tagPublishKeyOwner, h[:])
	switch av {
	case Present:
		if len(raw) != len(ports.NodeID{}) {
			return ports.NodeID{}, false, false
		}
		var id ports.NodeID
		copy(id[:], raw)
		return id, true, true
	case ProvenAbsent:
		return ports.NodeID{}, false, true
	}
	return ports.NodeID{}, false, false
}
