package stateeval

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"envinit/internal/spec"
)

// The topology judgements that have to observe the machine: which interface a
// recorded link actually is right now, what master and addresses it has, and
// which topology a run wants to converge on.
//
// Nothing in this file touches sysfs, ip(8) or any other live source. Every
// observation goes through one of the narrow capability interfaces declared
// below, and internal/runner (what apply does) and internal/status (what
// status reports) each supply their own implementation.

// netdevSysfsDir is the sysfs directory that exposes every kernel network
// device. Callers resolve it against their own --root through
// ResolveTargetPath before handing it to a capability.
const netdevSysfsDir = "/sys/class/net"

// InterfaceState observes the live kernel state of network interfaces.
//
// Every method must be side-effect free: it reads, it never renames, brings up
// or configures an interface.
type InterfaceState interface {
	// InterfaceExists reports whether netDir/<name> exists and is a directory,
	// which is how sysfs exposes a present interface.
	InterfaceExists(netDir string, name string) bool
	// PathExists reports whether an already-resolved path exists at all. It
	// deliberately does not care whether the path is a file or a directory:
	// it answers "is there anything here".
	PathExists(path string) bool
	// InterfaceIndex returns the host's physical interface index: the
	// lower-cased permanent MAC address of every physical interface mapped to
	// its current name. Aggregate interfaces (bond, bridge, team) must be
	// excluded so their runtime MAC cannot shadow a member's permanent one.
	//
	// It takes the alternate root rather than a resolved directory because the
	// walker that builds the index resolves the directory itself and reports
	// the resolved path in its error.
	InterfaceIndex(root string) (map[string]string, error)
}

// SymlinkReader reads the target of a symlink.
type SymlinkReader interface {
	// ReadLink returns the target of the symlink at an already-resolved path.
	// A path that is not a symlink, or does not exist, is an error.
	ReadLink(path string) (string, error)
}

// AddressQuery runs the read-only address query of one interface.
type AddressQuery interface {
	// QueryAddresses returns the raw stdout of
	// `ip -j -4 address show dev <name>`. It must only ever run that query.
	QueryAddresses(name string) (string, error)
}

// InterfaceMaster returns the name of the interface that currently enslaves
// name, or the empty string when name has no master.
//
// The result is deliberately empty for every failure: an interface that is not
// enslaved, one that does not exist, and a master symlink that cannot be read
// are indistinguishable to every caller, and apply treats all three as "no
// master". Absent and unreadable therefore collapse here on purpose.
func InterfaceMaster(r SymlinkReader, root string, name string) string {
	p, err := r.ReadLink(ResolveTargetPath(root, filepath.Join(netdevSysfsDir, name, "master")))
	if err != nil {
		return ""
	}
	return filepath.Base(p)
}

// InterfaceAddresses returns the IPv4 addresses currently configured on name,
// in "local/prefixlen" form, in the order ip(8) reports them.
//
// The query itself is the caller's; this function only decodes its output and
// turns it into the address strings every topology judgement compares against.
// A query failure is returned verbatim so the caller's error text is unchanged,
// and output that is not valid JSON is reported as a decode failure naming the
// interface.
func InterfaceAddresses(q AddressQuery, name string) ([]string, error) {
	out, err := q.QueryAddresses(name)
	if err != nil {
		return nil, err
	}
	var links []struct {
		AddrInfo []struct {
			Local  string `json:"local"`
			Prefix int    `json:"prefixlen"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal([]byte(out), &links); err != nil {
		return nil, fmt.Errorf("decode addresses for %s: %w", name, err)
	}
	var result []string
	for _, link := range links {
		for _, addr := range link.AddrInfo {
			result = append(result, fmt.Sprintf("%s/%d", addr.Local, addr.Prefix))
		}
	}
	return result, nil
}

// ActualOwnedLink resolves a recorded link to the interface name it currently
// has on this machine.
//
// A bond is resolved by name: it is an abstract device, so the name is the
// identity, and a name that exists but is not a bond is refused rather than
// silently adopted. A physical link is resolved by MAC address, because its
// name may have changed since it was recorded; a link without a recorded MAC
// has no physical identity to resolve and is refused.
//
// The empty string with a nil error means "this link is not present right
// now", which callers treat as nothing to retire.
func ActualOwnedLink(s InterfaceState, root string, link OwnedNetworkLink) (string, error) {
	if link.Bond {
		netDir := ResolveTargetPath(root, netdevSysfsDir)
		if !s.InterfaceExists(netDir, link.Name) {
			return "", nil
		}
		if !s.PathExists(filepath.Join(netDir, link.Name, "bonding")) {
			return "", fmt.Errorf("owned bond %s is occupied by a different device", link.Name)
		}
		return link.Name, nil
	}
	if link.MAC == "" {
		return "", fmt.Errorf("missing physical identity for owned link %s", link.Name)
	}
	byMAC, err := s.InterfaceIndex(root)
	if err != nil {
		return "", err
	}
	return byMAC[strings.ToLower(link.MAC)], nil
}

// DesiredTopologyInput is the neutral input of DesiredNetworkTopology.
//
// Every decision that needs bundle, record or machine state is resolved by the
// caller and passed in, most importantly Backend: detecting the network backend
// runs commands, so it is an explicit parameter here and never computed inside
// this package.
type DesiredTopologyInput struct {
	// Backend is the already-resolved network backend ("networkmanager",
	// "network", or whatever detection returned). It is recorded verbatim in
	// the topology.
	Backend string
	// Bundle and Machine are this run's resolved configuration and machine.
	Bundle  spec.Bundle
	Machine spec.MachineConfig
	// Bindings are the NIC bindings the run will apply. For apply these are the
	// confirmed bindings; for a caller that must not probe they are derived
	// from the machine record instead (see NonProbingBindings).
	Bindings []InterfaceBinding
	// Previous is the topology of the in-flight network transaction and
	// HasPrevious reports whether there is one. Management links are carried
	// over from it only while a transaction exists and this run does not
	// configure the management network; with no transaction there is nothing
	// recorded to preserve.
	Previous    NetworkTopology
	HasPrevious bool
}

// DesiredNetworkTopology derives the topology a run wants to converge on.
//
// When the management network is not configured by this run, the recorded
// management links of an in-flight transaction are carried over unchanged, and
// management bindings are dropped. Every other binding becomes one link, with
// the bond, address, gateway and MTU the resolved machine asks for; a
// NetworkManager backend additionally pins the stable profile UUID of every
// link it manages. A multi-interface management network adds its bond link and
// points every management member at it.
//
// The result is sorted by link name. The sort is not stable, matching apply.
func DesiredNetworkTopology(in DesiredTopologyInput) NetworkTopology {
	configureManagement := ConfigureManagementNetwork(in.Bundle, in.Machine)
	t := NetworkTopology{Backend: in.Backend}
	if in.HasPrevious && !configureManagement {
		for _, link := range in.Previous.Links {
			if link.Role == "mgmt" {
				t.Links = append(t.Links, link)
			}
		}
	}
	for _, b := range in.Bindings {
		if b.Kind == "mgmt" && !configureManagement {
			continue
		}
		link := OwnedNetworkLink{Name: b.Name, Role: b.Kind, MAC: b.MAC}
		if b.Kind == "mgmt" {
			link.MTU = in.Machine.MgmtMTU
			if len(in.Machine.MgmtIfaces) > 1 {
				link.Master = in.Machine.MgmtBondName
			} else {
				link.Address = fmt.Sprintf("%s/%d", in.Machine.MgmtIP, in.Machine.MgmtPrefix)
				link.Gateway = in.Machine.MgmtGateway
			}
		} else if in.Bundle.RDMAConfigureIPRoute() {
			for _, item := range in.Machine.RDMA {
				if item.Name == b.Name {
					link.Address = fmt.Sprintf("%s/%d", item.IP, item.Prefix)
					link.MTU = in.Machine.RDMAMTU
				}
			}
		}
		if t.Backend == BackendNetworkManager && (link.Role == "mgmt" || in.Bundle.RDMAConfigureIPRoute()) {
			link.UUID = NetworkProfileUUID(link.Name)
		}
		t.Links = append(t.Links, link)
	}
	if configureManagement && len(in.Machine.MgmtIfaces) > 1 {
		link := OwnedNetworkLink{Name: in.Machine.MgmtBondName, Role: "mgmt", Bond: true, BondMode: in.Machine.BondMode, MTU: in.Machine.MgmtMTU,
			Address: fmt.Sprintf("%s/%d", in.Machine.MgmtIP, in.Machine.MgmtPrefix), Gateway: in.Machine.MgmtGateway}
		if t.Backend == BackendNetworkManager {
			link.UUID = NetworkProfileUUID(link.Name)
		}
		t.Links = append(t.Links, link)
		for i := range t.Links {
			if t.Links[i].Role == "mgmt" && !t.Links[i].Bond && ContainsString(in.Machine.MgmtIfaces, t.Links[i].Name) {
				t.Links[i].Master = in.Machine.MgmtBondName
			}
		}
	}
	sort.Slice(t.Links, func(i, j int) bool { return t.Links[i].Name < t.Links[j].Name })
	return t
}

// NonProbingBindings derives the NIC bindings a caller can build without
// probing the host: one management binding per planned management interface
// with the positionally matching planned MAC, then one binding per RDMA
// interface.
//
// Only Kind, Name and MAC are filled in, because those are the only fields the
// desired topology reads. A management interface beyond the planned MAC list
// gets an empty MAC rather than being dropped, so the planned name still
// appears in the topology.
//
// This is NOT what apply uses: apply resolves and confirms the physical NICs
// first and passes the confirmed bindings to DesiredNetworkTopology. A machine
// whose management interfaces were resolved against the host therefore yields
// different names and MACs here than apply would use.
func NonProbingBindings(machine spec.MachineConfig) []InterfaceBinding {
	var bindings []InterfaceBinding
	for i, name := range machine.MgmtIfaces {
		mac := ""
		if i < len(machine.MgmtMACs) {
			mac = machine.MgmtMACs[i]
		}
		bindings = append(bindings, InterfaceBinding{Kind: "mgmt", Name: name, MAC: mac})
	}
	for _, item := range machine.RDMA {
		bindings = append(bindings, InterfaceBinding{Kind: "rdma", Name: item.Name, MAC: item.MAC})
	}
	return bindings
}
