package stateeval

import "strings"

// Pure network backend judgements shared by internal/runner and
// internal/status. They read only their argument.

// BackendNetworkManager and BackendNetwork are the two backends envinit can be
// pinned to explicitly. Any other configured value (including "auto" and
// "ifcfg") is not explicit and leaves the choice to detection.
const (
	BackendNetworkManager = "networkmanager"
	BackendNetwork        = "network"
)

// ExplicitNetworkBackend maps the configured network backend to the backend it
// pins, and reports whether it pins one at all.
//
// The comparison ignores surrounding whitespace and case, so "NetworkManager"
// and " nm " both pin networkmanager. Detection of the backend on a machine
// that does not pin one is deliberately not here: it runs commands.
func ExplicitNetworkBackend(configured string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "networkmanager", "network-manager", "nm":
		return BackendNetworkManager, true
	case "network", "network-scripts":
		return BackendNetwork, true
	default:
		return "", false
	}
}
