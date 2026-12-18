package stateeval

import (
	"strings"

	"envinit/internal/spec"
)

// ConfigureManagementNetwork reports whether this run owns the management
// network: the bundle must allow configuring it (defaults
// configure_management_network, defaulting to true) and the resolved machine
// must actually have a management IP. A machine without one keeps its existing
// management network untouched even when the bundle allows configuring it.
func ConfigureManagementNetwork(bundle spec.Bundle, machine spec.MachineConfig) bool {
	return bundle.ConfigureManagementNetwork() && strings.TrimSpace(machine.MgmtIP) != ""
}
