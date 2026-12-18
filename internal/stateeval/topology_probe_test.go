package stateeval

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"envinit/internal/spec"
)

// fakeTopologyObserver is the fake for all three topology capability
// interfaces. Every method records the paths it was asked about so a test can
// assert that stateeval composed the sysfs path itself.
type fakeTopologyObserver struct {
	existingDirs map[string]bool
	existingPath map[string]bool
	index        map[string]string
	indexErr     error
	links        map[string]string
	linkErr      error
	addresses    map[string]string
	addressErr   error

	askedExists []string
	askedPaths  []string
	askedLinks  []string
	askedRoot   string
	askedAddr   []string
}

func (f *fakeTopologyObserver) InterfaceExists(netDir string, name string) bool {
	path := netDir + "/" + name
	f.askedExists = append(f.askedExists, path)
	return f.existingDirs[path]
}

func (f *fakeTopologyObserver) PathExists(path string) bool {
	f.askedPaths = append(f.askedPaths, path)
	return f.existingPath[path]
}

func (f *fakeTopologyObserver) InterfaceIndex(root string) (map[string]string, error) {
	f.askedRoot = root
	if f.indexErr != nil {
		return nil, f.indexErr
	}
	return f.index, nil
}

func (f *fakeTopologyObserver) ReadLink(path string) (string, error) {
	f.askedLinks = append(f.askedLinks, path)
	if f.linkErr != nil {
		return "", f.linkErr
	}
	target, ok := f.links[path]
	if !ok {
		return "", errors.New("no such symlink: " + path)
	}
	return target, nil
}

func (f *fakeTopologyObserver) QueryAddresses(name string) (string, error) {
	f.askedAddr = append(f.askedAddr, name)
	if f.addressErr != nil {
		return "", f.addressErr
	}
	out, ok := f.addresses[name]
	if !ok {
		return "", errors.New("no address output for " + name)
	}
	return out, nil
}

func TestInterfaceMaster(t *testing.T) {
	tests := []struct {
		name      string
		root      string
		iface     string
		links     map[string]string
		linkErr   error
		want      string
		wantAsked string
	}{
		{
			name:      "relative symlink target resolves to the master name",
			root:      "/",
			iface:     "mgmt0",
			links:     map[string]string{"/sys/class/net/mgmt0/master": "../bond0"},
			want:      "bond0",
			wantAsked: "/sys/class/net/mgmt0/master",
		},
		{
			name:      "absolute symlink target resolves to the master name",
			root:      "/",
			iface:     "mgmt1",
			links:     map[string]string{"/sys/class/net/mgmt1/master": "/sys/devices/virtual/net/bond0"},
			want:      "bond0",
			wantAsked: "/sys/class/net/mgmt1/master",
		},
		{
			name:      "an alternate root is applied to the sysfs path",
			root:      "/tmp/root",
			iface:     "mgmt0",
			links:     map[string]string{"/tmp/root/sys/class/net/mgmt0/master": "../bond0"},
			want:      "bond0",
			wantAsked: "/tmp/root/sys/class/net/mgmt0/master",
		},
		{
			name:      "an interface without a master symlink has no master",
			root:      "/",
			iface:     "eth0",
			want:      "",
			wantAsked: "/sys/class/net/eth0/master",
		},
		{
			name:      "an unreadable master symlink is reported as no master",
			root:      "/",
			iface:     "eth0",
			linkErr:   errors.New("permission denied"),
			want:      "",
			wantAsked: "/sys/class/net/eth0/master",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTopologyObserver{links: tc.links, linkErr: tc.linkErr}
			if got := InterfaceMaster(f, tc.root, tc.iface); got != tc.want {
				t.Fatalf("InterfaceMaster(%q) = %q, want %q", tc.iface, got, tc.want)
			}
			if !reflect.DeepEqual(f.askedLinks, []string{tc.wantAsked}) {
				t.Fatalf("asked for %v, want [%s]", f.askedLinks, tc.wantAsked)
			}
		})
	}
}

func TestInterfaceAddresses(t *testing.T) {
	tests := []struct {
		name       string
		iface      string
		addresses  map[string]string
		addressErr error
		want       []string
		wantErr    string
	}{
		{
			name:      "every address of every link is reported in ip order",
			iface:     "eth0",
			addresses: map[string]string{"eth0": `[{"addr_info":[{"local":"10.1.0.2","prefixlen":24},{"local":"10.1.0.3","prefixlen":32}]}]`},
			want:      []string{"10.1.0.2/24", "10.1.0.3/32"},
		},
		{
			name:      "an interface without addresses yields no entries",
			iface:     "eth0",
			addresses: map[string]string{"eth0": `[{"addr_info":[]}]`},
			want:      nil,
		},
		{
			name:      "an empty link list yields no entries",
			iface:     "eth0",
			addresses: map[string]string{"eth0": `[]`},
			want:      nil,
		},
		{
			name:      "output that is not JSON is a decode failure naming the interface",
			iface:     "eth0",
			addresses: map[string]string{"eth0": "Device does not exist."},
			wantErr:   "decode addresses for eth0: ",
		},
		{
			name:       "a failed query is returned verbatim",
			iface:      "eth0",
			addressErr: errors.New("run ip -j -4 address show dev eth0: exit status 1"),
			wantErr:    "run ip -j -4 address show dev eth0: exit status 1",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTopologyObserver{addresses: tc.addresses, addressErr: tc.addressErr}
			got, err := InterfaceAddresses(f, tc.iface)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("InterfaceAddresses(%q) error = %v, want it to contain %q", tc.iface, err, tc.wantErr)
				}
				if got != nil {
					t.Fatalf("InterfaceAddresses(%q) = %v, want no addresses on error", tc.iface, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("InterfaceAddresses(%q) unexpected error: %v", tc.iface, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("InterfaceAddresses(%q) = %#v, want %#v", tc.iface, got, tc.want)
			}
			if !reflect.DeepEqual(f.askedAddr, []string{tc.iface}) {
				t.Fatalf("queried %v, want [%s]", f.askedAddr, tc.iface)
			}
		})
	}
}

func TestActualOwnedLink(t *testing.T) {
	tests := []struct {
		name           string
		root           string
		link           OwnedNetworkLink
		existingDirs   map[string]bool
		existingPath   map[string]bool
		index          map[string]string
		indexErr       error
		want           string
		wantErr        string
		wantAskedExist []string
		wantAskedPath  []string
		wantAskedRoot  string
	}{
		{
			name:           "a present bond resolves to its own name",
			root:           "/",
			link:           OwnedNetworkLink{Name: "bond0", Role: "mgmt", Bond: true},
			existingDirs:   map[string]bool{"/sys/class/net/bond0": true},
			existingPath:   map[string]bool{"/sys/class/net/bond0/bonding": true},
			want:           "bond0",
			wantAskedExist: []string{"/sys/class/net/bond0"},
			wantAskedPath:  []string{"/sys/class/net/bond0/bonding"},
		},
		{
			name:           "an absent bond is not present and is not an error",
			root:           "/",
			link:           OwnedNetworkLink{Name: "bond0", Role: "mgmt", Bond: true},
			want:           "",
			wantAskedExist: []string{"/sys/class/net/bond0"},
		},
		{
			name:           "a name that is not a bond is refused",
			root:           "/",
			link:           OwnedNetworkLink{Name: "bond0", Role: "mgmt", Bond: true},
			existingDirs:   map[string]bool{"/sys/class/net/bond0": true},
			wantErr:        "owned bond bond0 is occupied by a different device",
			wantAskedExist: []string{"/sys/class/net/bond0"},
			wantAskedPath:  []string{"/sys/class/net/bond0/bonding"},
		},
		{
			name:           "an alternate root is applied to the bond checks",
			root:           "/tmp/root",
			link:           OwnedNetworkLink{Name: "bond0", Role: "mgmt", Bond: true},
			existingDirs:   map[string]bool{"/tmp/root/sys/class/net/bond0": true},
			existingPath:   map[string]bool{"/tmp/root/sys/class/net/bond0/bonding": true},
			want:           "bond0",
			wantAskedExist: []string{"/tmp/root/sys/class/net/bond0"},
			wantAskedPath:  []string{"/tmp/root/sys/class/net/bond0/bonding"},
		},
		{
			name:    "a physical link without a recorded MAC has no identity",
			root:    "/",
			link:    OwnedNetworkLink{Name: "eth0", Role: "rdma"},
			wantErr: "missing physical identity for owned link eth0",
		},
		{
			name:          "a physical link resolves by its recorded MAC",
			root:          "/",
			link:          OwnedNetworkLink{Name: "eth0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:01"},
			index:         map[string]string{"aa:bb:cc:dd:ee:01": "eth9"},
			want:          "eth9",
			wantAskedRoot: "/",
		},
		{
			name:          "the recorded MAC is lower-cased before the lookup",
			root:          "/",
			link:          OwnedNetworkLink{Name: "eth0", Role: "rdma", MAC: "AA:BB:CC:DD:EE:01"},
			index:         map[string]string{"aa:bb:cc:dd:ee:01": "eth9"},
			want:          "eth9",
			wantAskedRoot: "/",
		},
		{
			name:          "a MAC the host does not have resolves to no interface",
			root:          "/",
			link:          OwnedNetworkLink{Name: "eth0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:01"},
			index:         map[string]string{"aa:bb:cc:dd:ee:02": "eth9"},
			want:          "",
			wantAskedRoot: "/",
		},
		{
			// apply does not trim the recorded MAC before the lookup, so a
			// record with surrounding whitespace resolves to nothing.
			name:          "a recorded MAC with surrounding space is not trimmed",
			root:          "/",
			link:          OwnedNetworkLink{Name: "eth0", Role: "rdma", MAC: " aa:bb:cc:dd:ee:01 "},
			index:         map[string]string{"aa:bb:cc:dd:ee:01": "eth9"},
			want:          "",
			wantAskedRoot: "/",
		},
		{
			name:          "an index failure is returned verbatim",
			root:          "/",
			link:          OwnedNetworkLink{Name: "eth0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:01"},
			indexErr:      errors.New("read /sys/class/net: permission denied"),
			wantErr:       "read /sys/class/net: permission denied",
			wantAskedRoot: "/",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTopologyObserver{
				existingDirs: tc.existingDirs,
				existingPath: tc.existingPath,
				index:        tc.index,
				indexErr:     tc.indexErr,
			}
			got, err := ActualOwnedLink(f, tc.root, tc.link)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("ActualOwnedLink error = %v, want %q", err, tc.wantErr)
				}
				if got != "" {
					t.Fatalf("ActualOwnedLink = %q, want no name on error", got)
				}
			} else {
				if err != nil {
					t.Fatalf("ActualOwnedLink unexpected error: %v", err)
				}
				if got != tc.want {
					t.Fatalf("ActualOwnedLink = %q, want %q", got, tc.want)
				}
			}
			if tc.wantAskedExist != nil && !reflect.DeepEqual(f.askedExists, tc.wantAskedExist) {
				t.Fatalf("asked existence of %v, want %v", f.askedExists, tc.wantAskedExist)
			}
			if tc.wantAskedPath != nil && !reflect.DeepEqual(f.askedPaths, tc.wantAskedPath) {
				t.Fatalf("asked existence of %v, want %v", f.askedPaths, tc.wantAskedPath)
			}
			if tc.wantAskedRoot != "" && f.askedRoot != tc.wantAskedRoot {
				t.Fatalf("indexed root %q, want %q", f.askedRoot, tc.wantAskedRoot)
			}
		})
	}
}

func topologyBoolPtr(v bool) *bool { return &v }

func TestDesiredNetworkTopology(t *testing.T) {
	singleMgmt := spec.MachineConfig{
		MgmtIP:      "10.1.0.2",
		MgmtPrefix:  24,
		MgmtGateway: "10.1.0.1",
		MgmtIfaces:  []string{"mgmt0"},
		MgmtMTU:     1500,
		RDMAMTU:     9000,
		RDMA: []spec.RDMAConfig{
			{Name: "rdma1", IP: "40.1.1.2", Prefix: 24},
		},
	}
	bondMgmt := spec.MachineConfig{
		MgmtIP:       "10.1.0.2",
		MgmtPrefix:   24,
		MgmtGateway:  "10.1.0.1",
		MgmtIfaces:   []string{"mgmt0", "mgmt1"},
		MgmtBondName: "bond0",
		MgmtMTU:      1500,
		BondMode:     "802.3ad",
	}
	previous := NetworkTopology{Links: []OwnedNetworkLink{
		{Name: "mgmt-old", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:09", Address: "10.1.0.9/24"},
		{Name: "rdma-old", Role: "rdma", MAC: "aa:bb:cc:dd:ee:08"},
	}}

	tests := []struct {
		name string
		in   DesiredTopologyInput
		want NetworkTopology
	}{
		{
			name: "a single management interface carries address, gateway and MTU",
			in: DesiredTopologyInput{
				Backend:  "netplan",
				Machine:  singleMgmt,
				Bindings: []InterfaceBinding{{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"}},
			},
			want: NetworkTopology{Backend: "netplan", Links: []OwnedNetworkLink{
				{Name: "mgmt0", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01", Address: "10.1.0.2/24", Gateway: "10.1.0.1", MTU: 1500},
			}},
		},
		{
			name: "a multi-interface management network adds the bond and enslaves its members",
			in: DesiredTopologyInput{
				Backend: "netplan",
				Machine: bondMgmt,
				Bindings: []InterfaceBinding{
					{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"},
					{Kind: "mgmt", Name: "mgmt1", MAC: "aa:bb:cc:dd:ee:02"},
				},
			},
			want: NetworkTopology{Backend: "netplan", Links: []OwnedNetworkLink{
				{Name: "bond0", Role: "mgmt", Bond: true, BondMode: "802.3ad", MTU: 1500, Address: "10.1.0.2/24", Gateway: "10.1.0.1"},
				{Name: "mgmt0", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01", Master: "bond0", MTU: 1500},
				{Name: "mgmt1", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:02", Master: "bond0", MTU: 1500},
			}},
		},
		{
			name: "a NetworkManager backend pins the profile UUID of every managed link",
			in: DesiredTopologyInput{
				Backend:  "networkmanager",
				Machine:  singleMgmt,
				Bindings: []InterfaceBinding{{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"}, {Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:02"}},
			},
			want: NetworkTopology{Backend: "networkmanager", Links: []OwnedNetworkLink{
				{Name: "mgmt0", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01", Address: "10.1.0.2/24", Gateway: "10.1.0.1", MTU: 1500, UUID: NetworkProfileUUID("mgmt0")},
				{Name: "rdma1", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02", Address: "40.1.1.2/24", MTU: 9000, UUID: NetworkProfileUUID("rdma1")},
			}},
		},
		{
			name: "an RDMA binding without IP configuration carries only identity",
			in: DesiredTopologyInput{
				Backend: "netplan",
				Bundle:  spec.Bundle{Defaults: spec.Defaults{RDMAMode: spec.RDMAModeNamesOnly}},
				Machine: singleMgmt,
				Bindings: []InterfaceBinding{
					{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:02"},
					{Kind: "rdma", Name: "rdma-unknown", MAC: "aa:bb:cc:dd:ee:03"},
				},
			},
			want: NetworkTopology{Backend: "netplan", Links: []OwnedNetworkLink{
				{Name: "rdma-unknown", Role: "rdma", MAC: "aa:bb:cc:dd:ee:03"},
				{Name: "rdma1", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02"},
			}},
		},
		{
			name: "an untouched management network is carried over from the in-flight transaction",
			in: DesiredTopologyInput{
				Backend:     "netplan",
				Bundle:      spec.Bundle{Defaults: spec.Defaults{ConfigureManagementNetwork: topologyBoolPtr(false)}},
				Machine:     singleMgmt,
				Bindings:    []InterfaceBinding{{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"}},
				Previous:    previous,
				HasPrevious: true,
			},
			want: NetworkTopology{Backend: "netplan", Links: []OwnedNetworkLink{
				{Name: "mgmt-old", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:09", Address: "10.1.0.9/24"},
			}},
		},
		{
			name: "without a transaction there is no recorded management network to preserve",
			in: DesiredTopologyInput{
				Backend:  "netplan",
				Bundle:   spec.Bundle{Defaults: spec.Defaults{ConfigureManagementNetwork: topologyBoolPtr(false)}},
				Machine:  singleMgmt,
				Bindings: []InterfaceBinding{{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"}},
				Previous: previous,
			},
			want: NetworkTopology{Backend: "netplan"},
		},
		{
			name: "a machine without a management IP keeps its management network untouched",
			in: DesiredTopologyInput{
				Backend:     "netplan",
				Machine:     spec.MachineConfig{MgmtIfaces: []string{"mgmt0"}},
				Bindings:    []InterfaceBinding{{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"}},
				Previous:    previous,
				HasPrevious: true,
			},
			want: NetworkTopology{Backend: "netplan", Links: []OwnedNetworkLink{
				{Name: "mgmt-old", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:09", Address: "10.1.0.9/24"},
			}},
		},
		{
			name: "the backend is recorded verbatim and links are sorted by name",
			in: DesiredTopologyInput{
				Backend: "",
				Machine: singleMgmt,
				Bindings: []InterfaceBinding{
					{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:02"},
					{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"},
				},
			},
			want: NetworkTopology{Links: []OwnedNetworkLink{
				{Name: "mgmt0", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01", Address: "10.1.0.2/24", Gateway: "10.1.0.1", MTU: 1500},
				{Name: "rdma1", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02", Address: "40.1.1.2/24", MTU: 9000},
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DesiredNetworkTopology(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DesiredNetworkTopology =\n%#v\nwant\n%#v", got, tc.want)
			}
		})
	}
}

func TestNonProbingBindings(t *testing.T) {
	tests := []struct {
		name    string
		machine spec.MachineConfig
		want    []InterfaceBinding
	}{
		{
			name: "management interfaces take the positionally matching MAC",
			machine: spec.MachineConfig{
				MgmtIfaces: []string{"mgmt0", "mgmt1"},
				MgmtMACs:   []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"},
				RDMA: []spec.RDMAConfig{
					{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
				},
			},
			want: []InterfaceBinding{
				{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "mgmt1", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
		},
		{
			name: "a management interface without a planned MAC is kept with an empty one",
			machine: spec.MachineConfig{
				MgmtIfaces: []string{"mgmt0", "mgmt1"},
				MgmtMACs:   []string{"aa:bb:cc:dd:ee:01"},
			},
			want: []InterfaceBinding{
				{Kind: "mgmt", Name: "mgmt0", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "mgmt1", MAC: ""},
			},
		},
		{
			name:    "a machine without interfaces yields no bindings at all",
			machine: spec.MachineConfig{},
			want:    nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NonProbingBindings(tc.machine)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("NonProbingBindings = %#v, want %#v", got, tc.want)
			}
		})
	}
}
