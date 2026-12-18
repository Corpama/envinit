package stateeval

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// preflightProbe is the recording fake for TopologyPreflightProbe. Every method
// appends a description of the observation it was asked for to calls, so a test
// can assert the exact probe sequence — an added or reordered observation is a
// behaviour change on the live write path and must fail here.
type preflightProbe struct {
	dirs      map[string]bool   // interface name -> present in sysfs
	paths     map[string]bool   // resolved path -> exists
	index     map[string]string // lower-case MAC -> interface name
	masters   map[string]string // resolved master symlink path -> target
	addresses map[string]string // interface name -> raw `ip -j -4 address show` output
	files     map[string]string // resolved path -> content
	macs      map[string]string // interface name -> permanent MAC

	indexErr   error
	linkErr    error
	addressErr error
	fileErr    error

	calls []string
}

func newPreflightProbe() *preflightProbe {
	return &preflightProbe{
		dirs:      map[string]bool{},
		paths:     map[string]bool{},
		index:     map[string]string{},
		masters:   map[string]string{},
		addresses: map[string]string{},
		files:     map[string]string{},
		macs:      map[string]string{},
	}
}

func (p *preflightProbe) InterfaceExists(netDir string, name string) bool {
	p.calls = append(p.calls, fmt.Sprintf("exists %s/%s", netDir, name))
	return p.dirs[name]
}

func (p *preflightProbe) PathExists(path string) bool {
	p.calls = append(p.calls, "path "+path)
	return p.paths[path]
}

func (p *preflightProbe) InterfaceIndex(root string) (map[string]string, error) {
	p.calls = append(p.calls, "index root="+root)
	if p.indexErr != nil {
		return nil, p.indexErr
	}
	return p.index, nil
}

func (p *preflightProbe) ReadLink(path string) (string, error) {
	p.calls = append(p.calls, "readlink "+path)
	if p.linkErr != nil {
		return "", p.linkErr
	}
	target, ok := p.masters[path]
	if !ok {
		return "", errors.New("no such symlink: " + path)
	}
	return target, nil
}

func (p *preflightProbe) QueryAddresses(name string) (string, error) {
	p.calls = append(p.calls, "addresses "+name)
	if p.addressErr != nil {
		return "", p.addressErr
	}
	out, ok := p.addresses[name]
	if !ok {
		return "[]", nil
	}
	return out, nil
}

func (p *preflightProbe) ReadFile(path string) ([]byte, error) {
	p.calls = append(p.calls, "readfile "+path)
	if p.fileErr != nil {
		return nil, p.fileErr
	}
	data, ok := p.files[path]
	if !ok {
		return nil, errors.New("no such file: " + path)
	}
	return []byte(data), nil
}

func (p *preflightProbe) InterfaceMAC(netDir string, name string) (string, bool) {
	p.calls = append(p.calls, fmt.Sprintf("mac %s/%s", netDir, name))
	mac, ok := p.macs[name]
	return mac, ok
}

// addressOutput renders what `ip -j -4 address show dev <name>` prints for one
// address.
func addressOutput(local string, prefixlen int) string {
	return fmt.Sprintf(`[{"addr_info":[{"local":%q,"prefixlen":%d}]}]`, local, prefixlen)
}

// backendSwitchScenario records a management link and switches the backend
// without configuring the management network.
func backendSwitchScenario() TopologyPreflightInput {
	return TopologyPreflightInput{
		Old: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "mgmt0", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01"},
		}},
		Next:                       NetworkTopology{Backend: "networkmanager"},
		ConfigureManagementNetwork: false,
	}
}

// retiredLinkScenario is the shape every retired-link gate uses: one recorded
// RDMA link the next topology no longer has, resolved on the machine to eth9.
func retiredLinkScenario() (TopologyPreflightInput, *preflightProbe) {
	in := TopologyPreflightInput{
		Old: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "rdma0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:01", Address: "40.1.1.2/24"},
		}},
		Next:                       NetworkTopology{Backend: "network"},
		ConfigureManagementNetwork: true,
	}
	probe := newPreflightProbe()
	probe.index["aa:bb:cc:dd:ee:01"] = "eth9"
	return in, probe
}

// retiredBondScenario records a bond with one owned member.
func retiredBondScenario() (TopologyPreflightInput, *preflightProbe) {
	in := TopologyPreflightInput{
		Old: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "bond0", Role: "mgmt", Bond: true},
			{Name: "eth1", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01", Master: "bond0"},
		}},
		Next:                       NetworkTopology{Backend: "network"},
		ConfigureManagementNetwork: true,
	}
	probe := newPreflightProbe()
	probe.dirs["bond0"] = true
	probe.paths["/sys/class/net/bond0/bonding"] = true
	probe.index["aa:bb:cc:dd:ee:01"] = "eth1"
	probe.files["/sys/class/net/bond0/bonding/slaves"] = "eth1"
	return in, probe
}

// targetPortScenario wants one physical port the old topology never recorded,
// resolved on the machine to eth5.
func targetPortScenario() (TopologyPreflightInput, *preflightProbe) {
	in := TopologyPreflightInput{
		Old: NetworkTopology{Backend: "network"},
		Next: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "rdma0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02", Master: "bond1", Address: "40.1.1.2/24"},
		}},
		ConfigureManagementNetwork: true,
	}
	probe := newPreflightProbe()
	probe.index["aa:bb:cc:dd:ee:02"] = "eth5"
	return in, probe
}

// bondTargetScenario wants a bond that already exists and was never owned.
func bondTargetScenario() (TopologyPreflightInput, *preflightProbe) {
	in := TopologyPreflightInput{
		Old: NetworkTopology{Backend: "network"},
		Next: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "bond0", Role: "mgmt", Bond: true},
		}},
		ConfigureManagementNetwork: true,
	}
	probe := newPreflightProbe()
	probe.dirs["bond0"] = true
	return in, probe
}

func runPreflight(t *testing.T, in TopologyPreflightInput, probe *preflightProbe) (*TopologyViolation, error) {
	t.Helper()
	return TopologyPreflight(in, probe)
}

func requireNoViolation(t *testing.T, violation *TopologyViolation, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected observation error: %v", err)
	}
	if violation != nil {
		t.Fatalf("unexpected violation: gate=%s message=%q", violation.Gate, violation.Message)
	}
}

func requireViolation(t *testing.T, violation *TopologyViolation, err error, gate string, message string) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected observation error: %v", err)
	}
	if violation == nil {
		t.Fatalf("expected gate %s to fire, got no violation", gate)
	}
	if violation.Gate != gate {
		t.Fatalf("gate = %q, want %q (message %q)", violation.Gate, gate, violation.Message)
	}
	if violation.Message != message {
		t.Fatalf("message = %q, want %q", violation.Message, message)
	}
}

// ---------------------------------------------------------------- gate 1 ---

func TestTopologyPreflightBackendSwitchGate(t *testing.T) {
	t.Run("fires when the backend switches while a management link is preserved", func(t *testing.T) {
		in := backendSwitchScenario()
		probe := newPreflightProbe()
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateBackendSwitch,
			"cannot switch network backend while preserving management network")
		if len(probe.calls) != 0 {
			t.Fatalf("gate 1 must fire before any observation, got %v", probe.calls)
		}
	})

	t.Run("passes when the backend does not change", func(t *testing.T) {
		in := backendSwitchScenario()
		in.Next.Backend = in.Old.Backend
		probe := newPreflightProbe()
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when no management link is recorded", func(t *testing.T) {
		in := backendSwitchScenario()
		in.Old.Links = nil
		probe := newPreflightProbe()
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ---------------------------------------------------------------- gate 2 ---

func TestTopologyPreflightExternalMasterGate(t *testing.T) {
	t.Run("fires when a retired link is enslaved to something unowned", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		probe.masters["/sys/class/net/eth9/master"] = "../br0"
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateExternalMaster,
			"interface eth9 has external master br0")
	})

	t.Run("passes when the retired link has no master", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the master is the one the record already has", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		in.Old.Links[0].Master = "br0"
		probe.masters["/sys/class/net/eth9/master"] = "../br0"
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the master is the one the next topology wants", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		in.Next.Links = []OwnedNetworkLink{
			{Name: "rdma0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:01", Master: "br0"},
		}
		// The same master is also seen by the target walk, which only tolerates
		// the wanted master while the transaction journals writes.
		in.Writes = map[string]string{filepath.Join(NetplanDir, "00-kunlun-bond.yaml"): "network: {}"}
		probe.masters["/sys/class/net/eth9/master"] = "../br0"
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ---------------------------------------------------------------- gate 3 ---

func TestTopologyPreflightUnmanagedAddressGate(t *testing.T) {
	t.Run("fires when a retired link carries an address this transaction does not own", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		probe.addresses["eth9"] = addressOutput("172.16.1.1", 24)
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateUnmanagedAddress,
			"interface eth9 has unmanaged address 172.16.1.1/24; cannot retire its topology")
	})

	t.Run("passes when the only address is the recorded one", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		probe.addresses["eth9"] = addressOutput("40.1.1.2", 24)
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the address is the one the next topology wants", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		in.Next.Links = []OwnedNetworkLink{
			{Name: "rdma0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:01", Address: "172.16.1.1/24"},
		}
		probe.addresses["eth9"] = addressOutput("172.16.1.1", 24)
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ---------------------------------------------------------------- gate 4 ---

func TestTopologyPreflightUnmanagedMemberGate(t *testing.T) {
	t.Run("fires when a retired bond holds a member this transaction does not own", func(t *testing.T) {
		in, probe := retiredBondScenario()
		probe.files["/sys/class/net/bond0/bonding/slaves"] = "eth1 eth2"
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateUnmanagedMember,
			"bond bond0 contains unmanaged member eth2")
	})

	t.Run("passes when every member resolves to an owned link", func(t *testing.T) {
		in, probe := retiredBondScenario()
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ---------------------------------------------------------------- gate 5 ---

func TestTopologyPreflightTargetMasterGate(t *testing.T) {
	t.Run("fires when a target port is enslaved to something unowned", func(t *testing.T) {
		in, probe := targetPortScenario()
		probe.masters["/sys/class/net/eth5/master"] = "../br9"
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateTargetMaster,
			"target physical port eth5 has unmanaged master br9")
	})

	t.Run("passes when the wanted master is already in place and the transaction writes files", func(t *testing.T) {
		in, probe := targetPortScenario()
		probe.masters["/sys/class/net/eth5/master"] = "../bond1"
		in.Writes = map[string]string{"/etc/sysconfig/network-scripts/ifcfg-bond1": "DEVICE=bond1"}
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the master is the one the previous record already has", func(t *testing.T) {
		in, probe := targetPortScenario()
		in.Old.Links = []OwnedNetworkLink{
			{Name: "old0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02", Master: "br9", Address: "40.1.1.2/24"},
		}
		probe.masters["/sys/class/net/eth5/master"] = "../br9"
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ---------------------------------------------------------------- gate 6 ---

func TestTopologyPreflightTargetAddressGate(t *testing.T) {
	t.Run("fires when a newly adopted target port carries a foreign address", func(t *testing.T) {
		in, probe := targetPortScenario()
		probe.addresses["eth5"] = addressOutput("172.16.9.9", 24)
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateTargetAddress,
			"target physical port eth5 has unmanaged address 172.16.9.9/24")
	})

	t.Run("passes when the target port only carries the address it is meant to have", func(t *testing.T) {
		in, probe := targetPortScenario()
		probe.addresses["eth5"] = addressOutput("40.1.1.2", 24)
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ---------------------------------------------------------------- gate 7 ---

func TestTopologyPreflightNameOccupiedGate(t *testing.T) {
	t.Run("fires when the target name is held by an unowned physical port", func(t *testing.T) {
		in, probe := targetPortScenario()
		probe.dirs["rdma0"] = true
		probe.macs["rdma0"] = "aa:bb:cc:dd:ee:99"
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateNameOccupied,
			"target interface name rdma0 is occupied by unowned physical port aa:bb:cc:dd:ee:99; free the name before changing the network")
	})

	t.Run("passes when the name is free", func(t *testing.T) {
		in, probe := targetPortScenario()
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the name is held by the very port the target wants", func(t *testing.T) {
		in, probe := targetPortScenario()
		probe.dirs["rdma0"] = true
		probe.macs["rdma0"] = "AA:BB:CC:DD:EE:02"
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the occupying port is one this transaction owns", func(t *testing.T) {
		in, probe := targetPortScenario()
		in.Old.Links = []OwnedNetworkLink{
			{Name: "rdma0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:99"},
		}
		probe.dirs["rdma0"] = true
		probe.macs["rdma0"] = "aa:bb:cc:dd:ee:99"
		probe.index["aa:bb:cc:dd:ee:99"] = "eth7"
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ---------------------------------------------------------------- gate 8 ---

func TestTopologyPreflightBondUnownedGate(t *testing.T) {
	t.Run("fires when an unowned bond target exists without a prepared file", func(t *testing.T) {
		in, probe := bondTargetScenario()
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateBondUnowned,
			"bond target bond0 exists without topology ownership")
	})

	t.Run("passes when the ifcfg file of the bond is already journaled", func(t *testing.T) {
		in, probe := bondTargetScenario()
		in.Writes = map[string]string{IfcfgPath("bond0"): "DEVICE=bond0"}
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the netplan management bond file is already journaled", func(t *testing.T) {
		in, probe := bondTargetScenario()
		in.Writes = map[string]string{filepath.Join(NetplanDir, "00-kunlun-bond.yaml"): "network: {}"}
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})

	t.Run("passes when the old topology already owns the bond", func(t *testing.T) {
		in, probe := bondTargetScenario()
		in.Old.Links = []OwnedNetworkLink{{Name: "bond0", Role: "mgmt", Bond: true}}
		violation, err := runPreflight(t, in, probe)
		requireNoViolation(t, violation, err)
	})
}

// ------------------------------------------------------- ordering & errors ---

// multiViolationScenario fires gates 1, 2, 3, 5 and 7 at once. Each sub-case
// disables the earliest still-firing gate and asserts the next one in apply's
// order wins.
func multiViolationScenario() (TopologyPreflightInput, *preflightProbe) {
	in := TopologyPreflightInput{
		Old: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "mgmt0", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01"},
			{Name: "rdma9", Role: "rdma", MAC: "aa:bb:cc:dd:ee:09", Address: "40.9.9.9/24"},
		}},
		Next: NetworkTopology{Backend: "networkmanager", Links: []OwnedNetworkLink{
			{Name: "rdma0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02", Master: "bond1", Address: "40.1.1.2/24"},
		}},
		ConfigureManagementNetwork: false,
	}
	probe := newPreflightProbe()
	probe.index["aa:bb:cc:dd:ee:09"] = "eth9"
	probe.index["aa:bb:cc:dd:ee:02"] = "eth5"
	probe.masters["/sys/class/net/eth9/master"] = "../br0"
	probe.masters["/sys/class/net/eth5/master"] = "../br9"
	probe.addresses["eth9"] = addressOutput("172.16.1.1", 24)
	probe.dirs["rdma0"] = true
	probe.macs["rdma0"] = "aa:bb:cc:dd:ee:99"
	return in, probe
}

func TestTopologyPreflightReturnsTheFirstGateInOrder(t *testing.T) {
	t.Run("gate 1 wins over every later gate", func(t *testing.T) {
		in, probe := multiViolationScenario()
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateBackendSwitch,
			"cannot switch network backend while preserving management network")
	})

	t.Run("gate 2 wins once the backend no longer switches", func(t *testing.T) {
		in, probe := multiViolationScenario()
		in.Next.Backend = in.Old.Backend
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateExternalMaster,
			"interface eth9 has external master br0")
	})

	t.Run("gate 3 wins once the retired link has no external master", func(t *testing.T) {
		in, probe := multiViolationScenario()
		in.Next.Backend = in.Old.Backend
		delete(probe.masters, "/sys/class/net/eth9/master")
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateUnmanagedAddress,
			"interface eth9 has unmanaged address 172.16.1.1/24; cannot retire its topology")
	})

	t.Run("gate 5 wins once the retired link carries no foreign address", func(t *testing.T) {
		in, probe := multiViolationScenario()
		in.Next.Backend = in.Old.Backend
		delete(probe.masters, "/sys/class/net/eth9/master")
		delete(probe.addresses, "eth9")
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateTargetMaster,
			"target physical port eth5 has unmanaged master br9")
	})

	t.Run("gate 7 wins once the target port has no external master", func(t *testing.T) {
		in, probe := multiViolationScenario()
		in.Next.Backend = in.Old.Backend
		delete(probe.masters, "/sys/class/net/eth9/master")
		delete(probe.addresses, "eth9")
		delete(probe.masters, "/sys/class/net/eth5/master")
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateNameOccupied,
			"target interface name rdma0 is occupied by unowned physical port aa:bb:cc:dd:ee:99; free the name before changing the network")
	})

	t.Run("gate 4 of an earlier link wins over a later link's gate 2", func(t *testing.T) {
		in, probe := retiredBondScenario()
		in.Old.Links = append(in.Old.Links, OwnedNetworkLink{
			Name: "rdma9", Role: "rdma", MAC: "aa:bb:cc:dd:ee:09", Address: "40.9.9.9/24",
		})
		probe.index["aa:bb:cc:dd:ee:09"] = "eth9"
		probe.masters["/sys/class/net/eth9/master"] = "../br0"
		probe.files["/sys/class/net/bond0/bonding/slaves"] = "eth1 eth2"
		violation, err := runPreflight(t, in, probe)
		requireViolation(t, violation, err, TopologyGateUnmanagedMember,
			"bond bond0 contains unmanaged member eth2")
	})
}

func TestTopologyPreflightReportsObservationFailuresWithoutAViolation(t *testing.T) {
	t.Run("the interface index failure is returned verbatim", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		boom := errors.New("read /sys/class/net: permission denied")
		probe.indexErr = boom
		violation, err := runPreflight(t, in, probe)
		if violation != nil {
			t.Fatalf("expected no violation, got gate=%s", violation.Gate)
		}
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})

	t.Run("the address query failure is returned verbatim", func(t *testing.T) {
		in, probe := retiredLinkScenario()
		boom := errors.New("ip: exit status 1")
		probe.addressErr = boom
		violation, err := runPreflight(t, in, probe)
		if violation != nil {
			t.Fatalf("expected no violation, got gate=%s", violation.Gate)
		}
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})

	t.Run("a member resolution failure aborts the retired bond", func(t *testing.T) {
		in, probe := retiredBondScenario()
		boom := errors.New("read /sys/class/net: permission denied")
		probe.indexErr = boom
		violation, err := runPreflight(t, in, probe)
		if violation != nil {
			t.Fatalf("expected no violation, got gate=%s", violation.Gate)
		}
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})

	t.Run("an unreadable target MAC aborts instead of reporting an occupied name", func(t *testing.T) {
		in, probe := targetPortScenario()
		probe.dirs["rdma0"] = true
		violation, err := runPreflight(t, in, probe)
		if violation != nil {
			t.Fatalf("expected no violation, got gate=%s", violation.Gate)
		}
		if err == nil || err.Error() != "read mac for rdma0" {
			t.Fatalf("err = %v, want \"read mac for rdma0\"", err)
		}
	})
}

// ------------------------------------------------------------- probe order ---

// TestTopologyPreflightProbeSequence pins the exact observation sequence of a
// representative scenario: a retired bond with one owned member, a retired
// member of that bond, a bond target that is already owned, and a new physical
// target port whose name is still free.
//
// The double interface-existence observation of the target name is deliberate:
// apply asks twice (once for the occupied-name gate, once before the bond
// ownership gate), and collapsing the two would change the probe count on the
// live write path.
func TestTopologyPreflightProbeSequence(t *testing.T) {
	in := TopologyPreflightInput{
		Old: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "bond0", Role: "mgmt", Bond: true, Address: "10.1.0.2/24"},
			{Name: "eth1", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01", Master: "bond0"},
		}},
		Next: NetworkTopology{Backend: "network", Links: []OwnedNetworkLink{
			{Name: "bond0", Role: "mgmt", Bond: true, Address: "10.1.0.3/24"},
			{Name: "rdma0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02", Address: "40.1.1.2/24"},
		}},
		ConfigureManagementNetwork: true,
	}
	probe := newPreflightProbe()
	probe.dirs["bond0"] = true
	probe.paths["/sys/class/net/bond0/bonding"] = true
	probe.index["aa:bb:cc:dd:ee:01"] = "eth1"
	probe.index["aa:bb:cc:dd:ee:02"] = "eth2"
	probe.masters["/sys/class/net/eth1/master"] = "../bond0"
	probe.addresses["eth2"] = addressOutput("40.1.1.2", 24)
	probe.files["/sys/class/net/bond0/bonding/slaves"] = "eth1"

	want := []string{
		// retired bond0: resolve it, read its master, read its addresses, read
		// its members, then resolve the recorded member that owns eth1.
		"exists /sys/class/net/bond0",
		"path /sys/class/net/bond0/bonding",
		"readlink /sys/class/net/bond0/master",
		"addresses bond0",
		"readfile /sys/class/net/bond0/bonding/slaves",
		"index root=",
		// retired member eth1: resolve it, read its master, read its addresses.
		"index root=",
		"readlink /sys/class/net/eth1/master",
		"addresses eth1",
		// target bond0: one existence observation, then the ownership judgement.
		"exists /sys/class/net/bond0",
		// target rdma0: resolve it, read its master, read its addresses, then
		// the two existence observations of the target name.
		"index root=",
		"readlink /sys/class/net/eth2/master",
		"addresses eth2",
		"exists /sys/class/net/rdma0",
		"exists /sys/class/net/rdma0",
	}

	violation, err := runPreflight(t, in, probe)
	requireNoViolation(t, violation, err)
	if !reflect.DeepEqual(probe.calls, want) {
		t.Fatalf("probe sequence changed:\n got: %#v\nwant: %#v", probe.calls, want)
	}
}

// ------------------------------------------------------------ message text ---

// TestTopologyPreflightMessagesAreApplysTexts pins every gate's message
// byte-for-byte against the text preflightNetworkTopology produced with
// fmt.Errorf before the comparison moved. The parameters are the ones each
// gate formats.
func TestTopologyPreflightMessagesAreApplysTexts(t *testing.T) {
	tests := []struct {
		name  string
		gate  string
		want  string
		build func() (TopologyPreflightInput, *preflightProbe)
	}{
		{
			name: "backend switch",
			gate: TopologyGateBackendSwitch,
			want: "cannot switch network backend while preserving management network",
			build: func() (TopologyPreflightInput, *preflightProbe) {
				return backendSwitchScenario(), newPreflightProbe()
			},
		},
		{
			name: "external master",
			gate: TopologyGateExternalMaster,
			want: fmt.Sprintf("interface %s has external master %s", "eth9", "br0"),
			build: func() (TopologyPreflightInput, *preflightProbe) {
				in, probe := retiredLinkScenario()
				probe.masters["/sys/class/net/eth9/master"] = "../br0"
				return in, probe
			},
		},
		{
			name: "unmanaged address",
			gate: TopologyGateUnmanagedAddress,
			want: fmt.Sprintf("interface %s has unmanaged address %s; cannot retire its topology", "eth9", "172.16.1.1/24"),
			build: func() (TopologyPreflightInput, *preflightProbe) {
				in, probe := retiredLinkScenario()
				probe.addresses["eth9"] = addressOutput("172.16.1.1", 24)
				return in, probe
			},
		},
		{
			name: "unmanaged member",
			gate: TopologyGateUnmanagedMember,
			want: fmt.Sprintf("bond %s contains unmanaged member %s", "bond0", "eth2"),
			build: func() (TopologyPreflightInput, *preflightProbe) {
				in, probe := retiredBondScenario()
				probe.files["/sys/class/net/bond0/bonding/slaves"] = "eth1 eth2"
				return in, probe
			},
		},
		{
			name: "target master",
			gate: TopologyGateTargetMaster,
			want: fmt.Sprintf("target physical port %s has unmanaged master %s", "eth5", "br9"),
			build: func() (TopologyPreflightInput, *preflightProbe) {
				in, probe := targetPortScenario()
				probe.masters["/sys/class/net/eth5/master"] = "../br9"
				return in, probe
			},
		},
		{
			name: "target address",
			gate: TopologyGateTargetAddress,
			want: fmt.Sprintf("target physical port %s has unmanaged address %s", "eth5", "172.16.9.9/24"),
			build: func() (TopologyPreflightInput, *preflightProbe) {
				in, probe := targetPortScenario()
				probe.addresses["eth5"] = addressOutput("172.16.9.9", 24)
				return in, probe
			},
		},
		{
			name: "name occupied",
			gate: TopologyGateNameOccupied,
			want: fmt.Sprintf("target interface name %s is occupied by unowned physical port %s; free the name before changing the network", "rdma0", "aa:bb:cc:dd:ee:99"),
			build: func() (TopologyPreflightInput, *preflightProbe) {
				in, probe := targetPortScenario()
				probe.dirs["rdma0"] = true
				probe.macs["rdma0"] = "aa:bb:cc:dd:ee:99"
				return in, probe
			},
		},
		{
			name: "bond unowned",
			gate: TopologyGateBondUnowned,
			want: fmt.Sprintf("bond target %s exists without topology ownership", "bond0"),
			build: func() (TopologyPreflightInput, *preflightProbe) {
				return bondTargetScenario()
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in, probe := test.build()
			violation, err := runPreflight(t, in, probe)
			if err != nil {
				t.Fatalf("unexpected observation error: %v", err)
			}
			if violation == nil {
				t.Fatalf("expected gate %s to fire", test.gate)
			}
			if violation.Gate != test.gate {
				t.Fatalf("gate = %q, want %q", violation.Gate, test.gate)
			}
			if violation.Message != test.want {
				t.Fatalf("message = %q, want %q", violation.Message, test.want)
			}
		})
	}
}
