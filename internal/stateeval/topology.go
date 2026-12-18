package stateeval

// The pure topology judgements: reading a recorded topology and deriving the
// NetworkManager profile UUID of a link. Nothing here touches sysfs, ip(8) or
// any other live source; the live probing stays on each caller's side.

// NetworkProfileUUID derives the stable NetworkManager connection UUID of a
// managed link from its name. The version and variant nibbles are pinned to 5
// and a so the value is a syntactically valid v5 UUID and never collides with
// a UUID NetworkManager generated itself.
func NetworkProfileUUID(name string) string {
	h := ContentDigest([]byte("envinit/network/" + name))
	return h[:8] + "-" + h[8:12] + "-5" + h[13:16] + "-a" + h[17:20] + "-" + h[20:32]
}

// TopologyLink returns the recorded link with the given name. The first match
// wins; a topology that records the same name twice keeps its first entry,
// which is the order the recorder wrote.
func TopologyLink(t NetworkTopology, name string) (OwnedNetworkLink, bool) {
	for _, link := range t.Links {
		if link.Name == name {
			return link, true
		}
	}
	return OwnedNetworkLink{}, false
}

// ContainsString reports whether value is one of items, comparing exactly.
func ContainsString(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}
