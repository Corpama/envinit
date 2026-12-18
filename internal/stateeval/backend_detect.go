package stateeval

import (
	"fmt"
	"path/filepath"
	"strings"
)

// The network backend judgements that have to look at the machine: which
// backend a run uses, and where that backend keeps its route script.
//
// Nothing here runs a command or touches the filesystem. Every observation
// goes through the BackendSystemQuery capability, which internal/runner
// implements with `systemctl is-active --quiet` and PATH lookups (both
// read-only queries) and which a test replaces with a fake.
//
// The semantics are internal/runner's, because that is the code apply uses:
//
//   - A pinned backend (see ExplicitNetworkBackend) is returned without asking
//     the machine anything.
//   - "auto" and "ifcfg" detect; any other configured value resolves to the
//     empty backend, which is neither ifcfg nor NetworkManager.
//   - Detection prefers the legacy `network` service, then NetworkManager, and
//     falls back to NetworkManager when nothing answers — including when
//     `nmcli` is absent, so the final two branches are indistinguishable on
//     purpose. That redundancy is runner's behaviour and is preserved.

const (
	// BackendAuto and BackendIfcfg are the configured values that leave the
	// choice to detection rather than pinning a backend.
	BackendAuto  = "auto"
	BackendIfcfg = "ifcfg"
)

// BackendSystemQuery is the capability the backend judgements observe the
// machine through. Both methods are read-only queries and must never change
// any state: resolving a backend must not start, stop or reconfigure a
// service.
type BackendSystemQuery interface {
	// CommandAvailable reports whether name resolves to an executable on PATH.
	// It must not execute the command.
	CommandAvailable(name string) bool
	// ServiceIsActive reports whether `systemctl is-active --quiet <service>`
	// exited zero. It is only ever called after CommandAvailable("systemctl")
	// reported true.
	ServiceIsActive(service string) bool
}

// ServiceActive reports whether a systemd service is currently active.
//
// Without systemctl on PATH the answer is false and nothing is executed: on a
// machine without systemd there is no service to be active. Otherwise the
// answer is whether `systemctl is-active --quiet <service>` exited zero, which
// is what runner asked before this judgement moved here.
func ServiceActive(q BackendSystemQuery, service string) bool {
	if !q.CommandAvailable("systemctl") {
		return false
	}
	return q.ServiceIsActive(service)
}

// DetectIfcfgNetworkBackend picks the backend of a machine that does not pin
// one: the legacy `network` service wins when it is active, then
// NetworkManager, and NetworkManager is also the answer when neither is active
// or when `nmcli` is missing.
func DetectIfcfgNetworkBackend(q BackendSystemQuery) string {
	if ServiceActive(q, "network") {
		return BackendNetwork
	}
	if ServiceActive(q, "NetworkManager") {
		return BackendNetworkManager
	}
	if q.CommandAvailable("nmcli") {
		return BackendNetworkManager
	}
	return BackendNetworkManager
}

// NetworkBackend resolves the backend a run uses.
//
// A configured value that pins a backend is returned as-is; "auto" and "ifcfg"
// detect on the machine; every other configured value (netplan, an empty
// value, an unknown spelling) resolves to "", which callers treat as "not
// ifcfg and not NetworkManager".
func NetworkBackend(q BackendSystemQuery, configured string) string {
	if backend, ok := ExplicitNetworkBackend(configured); ok {
		return backend
	}
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case BackendAuto, BackendIfcfg:
		return DetectIfcfgNetworkBackend(q)
	default:
		return ""
	}
}

// UsesIfcfgNetwork reports whether the resolved backend writes ifcfg files:
// NetworkManager and the legacy network service both do, netplan does not.
func UsesIfcfgNetwork(q BackendSystemQuery, configured string) bool {
	backend := NetworkBackend(q, configured)
	return backend == BackendNetworkManager || backend == BackendNetwork
}

// UsesNetworkManager reports whether the resolved backend is NetworkManager.
func UsesNetworkManager(q BackendSystemQuery, configured string) bool {
	return NetworkBackend(q, configured) == BackendNetworkManager
}

// RouteScriptPath returns the route script path of an interface under the
// backend the configured value resolves to.
//
// The ifcfg backends read the script from /usr/local/sbin with a "kunlun-"
// prefix, because the legacy network service has no dispatcher directory;
// netplan/networkd reads it from the networkd dispatcher directory.
func RouteScriptPath(q BackendSystemQuery, configured string, iface string) string {
	return RouteScriptPathFor(iface, UsesIfcfgNetwork(q, configured))
}

// RouteScriptPathFor is RouteScriptPath with the backend decision already
// made, for callers that resolved the backend once and must not ask the
// machine again per interface.
func RouteScriptPathFor(iface string, usesIfcfgNetwork bool) string {
	name := fmt.Sprintf("config_rt_%s.sh", iface)
	if usesIfcfgNetwork {
		return filepath.Join(LocalSbinDir, "kunlun-"+name)
	}
	return filepath.Join(RouteDir, name)
}
