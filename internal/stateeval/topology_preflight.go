package stateeval

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
)

// The topology preflight comparison: the eight gates apply evaluates before it
// retires any live network object.
//
// This file holds the judgement only. It never touches sysfs, ip(8) or any
// other live source: every observation goes through TopologyPreflightProbe,
// which internal/runner implements against the real machine and which a test
// replaces with a recording fake. The probing therefore stays on each caller's
// side, which is what lets a caller that must not probe (status) supply
// sysfs-derived actual state and share this exact comparison.
//
// The semantics are internal/runner's preflightNetworkTopology, gate by gate,
// in the same order, returning on the FIRST gate that fires:
//
//  1. topology-backend-switch    — a backend switch while the management
//     network is preserved
//  2. topology-external-master   — an old link that is enslaved to something
//     this transaction does not own
//  3. topology-unmanaged-address — an old link carrying an address this
//     transaction does not own
//  4. topology-unmanaged-member  — a retired bond holding a member this
//     transaction does not own
//  5. topology-target-master     — a target physical port enslaved to
//     something this transaction does not own
//  6. topology-target-address    — a newly adopted target physical port
//     carrying an address this transaction does not own
//  7. topology-name-occupied     — a target interface name held by a physical
//     port this transaction does not own
//  8. topology-bond-unowned      — a bond target that exists without topology
//     ownership and without a prepared file
//
// The probe ORDER and the probe COUNT are part of the contract: this runs on
// the live write path before anything is retired, so an added or reordered
// observation is a behaviour change on a real machine. The probe-sequence test
// in topology_preflight_test.go pins both.

// The stable identifiers of the eight topology preflight gates. They are
// status's existing gate ids, so a caller can map a violation onto its own
// reporting without matching on message text.
const (
	TopologyGateBackendSwitch    = "topology-backend-switch"
	TopologyGateExternalMaster   = "topology-external-master"
	TopologyGateUnmanagedAddress = "topology-unmanaged-address"
	TopologyGateUnmanagedMember  = "topology-unmanaged-member"
	TopologyGateTargetMaster     = "topology-target-master"
	TopologyGateTargetAddress    = "topology-target-address"
	TopologyGateNameOccupied     = "topology-name-occupied"
	TopologyGateBondUnowned      = "topology-bond-unowned"
)

// TopologyViolation is one fired gate: the stable gate id plus the message
// apply prints, already formatted.
type TopologyViolation struct {
	// Gate is one of the TopologyGate* identifiers.
	Gate string
	// Message is apply's error text for this gate, formatted with the observed
	// interface names, masters, addresses and MACs.
	Message string
}

// TopologyPreflightInput is the neutral input of TopologyPreflight.
//
// Every decision that needs App, bundle or record state is resolved by the
// caller and passed in: whether the management network is configured, and the
// alternate root the observations run against. The two specific writes gate 8
// looks for are derived here from this package's own path constants, so the
// spelling of those keys has exactly one definition in the repository.
type TopologyPreflightInput struct {
	// Old is the topology the in-flight transaction recorded, whose links are
	// about to be retired. Its Backend is compared against Next's.
	Old NetworkTopology
	// Next is the topology this run wants to converge on.
	Next NetworkTopology
	// Writes is the transaction's journaled file writes: path -> content. Gate
	// 5 asks whether it is non-empty, gate 8 whether it holds the ifcfg file of
	// the bond or the netplan management bond file.
	Writes map[string]string
	// ConfigureManagementNetwork is the caller's already-resolved decision to
	// configure the management network. While it is false, management links
	// are preserved: gate 1 fires on a backend switch and every management
	// link is skipped by both walks.
	ConfigureManagementNetwork bool
	// Root is the alternate root the sysfs observations are resolved against.
	// The empty root and "/" both mean the live system.
	Root string
}

// TopologyPreflightProbe is the capability TopologyPreflight observes the
// machine through. It declares no method of its own: it is the union of the
// narrow capabilities the individual observations already use, so a caller
// supplies the same live implementations it uses everywhere else.
//
// Every method must be side-effect free. This gates a destructive transition,
// and it must only ever read.
type TopologyPreflightProbe interface {
	InterfaceState
	SymlinkReader
	AddressQuery
	FileContentReader
	SysfsMACReader
}

// TopologyPreflight evaluates the eight gates apply checks before retiring any
// live network object, and returns the FIRST one that fires.
//
// A non-nil violation means a gate fired and the change must not proceed; its
// Message is byte-identical to the error apply returns. A non-nil error means
// an observation failed, and it is the capability's error verbatim: apply
// aborts on it exactly as it did before this comparison moved. The two are
// never both non-nil.
//
// The walk is apply's, unchanged:
//
//   - gate 1 runs before any observation;
//   - the recorded links are then walked in record order, skipping the ones
//     the next topology keeps unchanged under an unchanged backend;
//   - the target links are walked last, in next-topology order.
//
// The gate 8 keys are the ifcfg file of the bond name and the netplan
// management bond file.
func TopologyPreflight(in TopologyPreflightInput, probe TopologyPreflightProbe) (*TopologyViolation, error) {
	configureManagement := in.ConfigureManagementNetwork
	if !configureManagement && in.Old.Backend != in.Next.Backend {
		for _, link := range in.Old.Links {
			if link.Role == "mgmt" {
				return topologyViolation(TopologyGateBackendSwitch, "cannot switch network backend while preserving management network"), nil
			}
		}
	}
	netDir := ResolveTargetPath(in.Root, netdevSysfsDir)
	for _, old := range in.Old.Links {
		if old.Role == "mgmt" && !configureManagement {
			continue
		}
		want, ok := TopologyLink(in.Next, old.Name)
		if ok && reflect.DeepEqual(old, want) && in.Old.Backend == in.Next.Backend {
			continue
		}
		name, err := ActualOwnedLink(probe, in.Root, old)
		if err != nil {
			return nil, err
		}
		if name == "" {
			continue
		}
		master := InterfaceMaster(probe, in.Root, name)
		if master != "" && master != old.Master && master != want.Master {
			return topologyViolation(TopologyGateExternalMaster, "interface %s has external master %s", name, master), nil
		}
		addresses, err := InterfaceAddresses(probe, name)
		if err != nil {
			return nil, err
		}
		for _, address := range addresses {
			if address != old.Address && address != want.Address {
				return topologyViolation(TopologyGateUnmanagedAddress, "interface %s has unmanaged address %s; cannot retire its topology", name, address), nil
			}
		}
		if old.Bond {
			members := strings.Fields(ReadOptionalTrim(probe, ResolveTargetPath(in.Root, filepath.Join(netdevSysfsDir, name, "bonding/slaves"))))
			for _, member := range members {
				owned := false
				for _, candidate := range in.Old.Links {
					if candidate.Master == old.Name {
						actual, e := ActualOwnedLink(probe, in.Root, candidate)
						if e != nil {
							return nil, e
						}
						owned = owned || actual == member
					}
				}
				if !owned {
					return topologyViolation(TopologyGateUnmanagedMember, "bond %s contains unmanaged member %s", name, member), nil
				}
			}
		}
	}
	for _, want := range in.Next.Links {
		if want.Role == "mgmt" && !configureManagement {
			continue
		}
		if !want.Bond {
			name, err := ActualOwnedLink(probe, in.Root, want)
			if err != nil {
				return nil, err
			}
			if name != "" {
				var previous OwnedNetworkLink
				for _, old := range in.Old.Links {
					if !old.Bond && strings.EqualFold(old.MAC, want.MAC) {
						previous = old
						break
					}
				}
				master := InterfaceMaster(probe, in.Root, name)
				if master != "" && master != previous.Master && !(master == want.Master && len(in.Writes) > 0) {
					return topologyViolation(TopologyGateTargetMaster, "target physical port %s has unmanaged master %s", name, master), nil
				}
				if previous.Name == "" {
					addresses, err := InterfaceAddresses(probe, name)
					if err != nil {
						return nil, err
					}
					for _, address := range addresses {
						if address != want.Address {
							return topologyViolation(TopologyGateTargetAddress, "target physical port %s has unmanaged address %s", name, address), nil
						}
					}
				}
			}
		}
		// The target name must be free, or held by a port this transaction owns
		// and may therefore move aside. Checking it here keeps an occupied name
		// from being discovered only after live objects were already retired.
		if !want.Bond && probe.InterfaceExists(netDir, want.Name) {
			mac, err := ReadMAC(probe, in.Root, want.Name)
			if err != nil {
				return nil, err
			}
			if !strings.EqualFold(mac, want.MAC) {
				owned := false
				for _, old := range in.Old.Links {
					if !old.Bond && old.Name == want.Name && strings.EqualFold(old.MAC, mac) {
						owned = true
						break
					}
				}
				if !owned {
					return topologyViolation(TopologyGateNameOccupied, "target interface name %s is occupied by unowned physical port %s; free the name before changing the network", want.Name, mac), nil
				}
			}
		}
		if !probe.InterfaceExists(netDir, want.Name) {
			continue
		}
		if want.Bond {
			old, owned := TopologyLink(in.Old, want.Name)
			prepared := in.Writes[IfcfgPath(want.Name)] != "" || in.Writes[filepath.Join(NetplanDir, "00-kunlun-bond.yaml")] != ""
			if (!owned || !old.Bond) && !prepared {
				return topologyViolation(TopologyGateBondUnowned, "bond target %s exists without topology ownership", want.Name), nil
			}
		}
	}
	return nil, nil
}

// topologyViolation formats one gate's message. The format strings are apply's
// error texts, so the produced Message is byte-identical to what
// fmt.Errorf produced before this comparison moved.
func topologyViolation(gate string, format string, args ...any) *TopologyViolation {
	return &TopologyViolation{Gate: gate, Message: fmt.Sprintf(format, args...)}
}
