package stateeval

import (
	"errors"
	"net"
	"reflect"
	"testing"

	"envinit/internal/spec"
)

// fakeMachineFacts is the fake for the machine-selection capability. When
// consulted is false the fake fails the test, which pins that an explicitly
// named host never observes the machine.
type fakeMachineFacts struct {
	hostname    string
	hostnameErr error
	localIPv4s  []string

	consulted bool
}

func (f *fakeMachineFacts) Hostname() (string, error) {
	f.consulted = true
	return f.hostname, f.hostnameErr
}

func (f *fakeMachineFacts) LocalIPv4s() []string {
	f.consulted = true
	return f.localIPv4s
}

// fakeLocalAddresses is the fake for the local address capability.
type fakeLocalAddresses struct {
	ifaces []HostInterface
	err    error
}

func (f fakeLocalAddresses) Interfaces() ([]HostInterface, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.ifaces, nil
}

func ipv4(cidr string) *net.IPNet {
	ip, network, err := net.ParseCIDR(cidr)
	if err != nil {
		panic(err)
	}
	return &net.IPNet{IP: ip, Mask: network.Mask}
}

func TestLocalIPv4s(t *testing.T) {
	tests := []struct {
		name   string
		source fakeLocalAddresses
		want   []string
	}{
		{
			name: "only IPv4 addresses are reported, sorted",
			source: fakeLocalAddresses{ifaces: []HostInterface{
				{Name: "eth0", Addrs: []net.Addr{ipv4("10.1.0.2/24"), ipv4("192.168.0.5/16")}},
				{Name: "eth1", Addrs: []net.Addr{ipv4("172.16.0.9/24")}},
			}},
			want: []string{"10.1.0.2", "172.16.0.9", "192.168.0.5"},
		},
		{
			name: "IPv6 addresses and non-IPNet address types are skipped",
			source: fakeLocalAddresses{ifaces: []HostInterface{
				{Name: "eth0", Addrs: []net.Addr{
					ipv4("10.1.0.2/24"),
					&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
					&net.IPAddr{IP: net.ParseIP("10.1.0.3")},
				}},
			}},
			want: []string{"10.1.0.2"},
		},
		{
			name: "an address entry without an IP is skipped",
			source: fakeLocalAddresses{ifaces: []HostInterface{
				{Name: "eth0", Addrs: []net.Addr{&net.IPNet{}, ipv4("10.1.0.2/24")}},
			}},
			want: []string{"10.1.0.2"},
		},
		{
			name: "an interface whose addresses cannot be listed contributes nothing",
			source: fakeLocalAddresses{ifaces: []HostInterface{
				{Name: "eth0", Err: errors.New("permission denied")},
				{Name: "eth1", Addrs: []net.Addr{ipv4("10.1.0.2/24")}},
			}},
			want: []string{"10.1.0.2"},
		},
		{
			name:   "a host whose interface list cannot be read yields no address",
			source: fakeLocalAddresses{err: errors.New("permission denied")},
			want:   nil,
		},
		{
			name:   "a host without interfaces yields no address",
			source: fakeLocalAddresses{},
			want:   nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := LocalIPv4s(tc.source)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("LocalIPv4s = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestSelectMachine(t *testing.T) {
	node1 := spec.MachineRecord{
		HostID:   "node-1",
		Hostname: "node-1.example",
		MgmtIP:   "10.101.9.11",
		MgmtMAC1: "AA:BB:CC:DD:EE:01",
		RDMA: []spec.RDMARecord{
			{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:11", IP: "40.1.1.11"},
		},
	}
	node2 := spec.MachineRecord{
		HostID:   "node-2",
		Hostname: "node-2.example",
		MgmtIP:   "10.101.9.12",
		MgmtMAC1: "aa:bb:cc:dd:ee:02",
		RDMA: []spec.RDMARecord{
			{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:12", IP: "40.1.1.12"},
		},
	}
	records := []spec.MachineRecord{node1, node2}

	tests := []struct {
		name        string
		records     []spec.MachineRecord
		host        string
		localMACs   []string
		facts       fakeMachineFacts
		want        spec.MachineRecord
		wantErr     string
		wantObserve bool
	}{
		{
			name:        "an explicitly named host is looked up without observing the machine",
			records:     records,
			host:        "  node-2  ",
			facts:       fakeMachineFacts{hostname: "node-1.example"},
			want:        node2,
			wantObserve: false,
		},
		{
			name:        "an explicitly named host that the inventory does not contain is an error",
			records:     records,
			host:        "node-3",
			facts:       fakeMachineFacts{hostname: "node-1.example"},
			wantErr:     `inventory does not contain host "node-3"`,
			wantObserve: false,
		},
		{
			name:        "a unique hostname match wins",
			records:     records,
			facts:       fakeMachineFacts{hostname: "NODE-1.EXAMPLE", localIPv4s: []string{"10.101.9.12"}},
			want:        node1,
			wantObserve: true,
		},
		{
			name:        "a host id also matches by hostname",
			records:     records,
			facts:       fakeMachineFacts{hostname: "node-2"},
			want:        node2,
			wantObserve: true,
		},
		{
			name:    "an ambiguous hostname falls through to the local addresses",
			records: []spec.MachineRecord{node1, node2, {HostID: "node-3", Hostname: "node-1.example", MgmtIP: "10.101.9.13"}},
			facts:   fakeMachineFacts{hostname: "node-1.example", localIPv4s: []string{"10.101.9.12"}},
			want:    node2,
		},
		{
			name:    "an unknown hostname falls through to the local addresses",
			records: records,
			facts:   fakeMachineFacts{hostname: "node-9.example", localIPv4s: []string{"10.101.9.12"}},
			want:    node2,
		},
		{
			name:    "a local RDMA address matches the record too",
			records: records,
			facts:   fakeMachineFacts{hostname: "node-9.example", localIPv4s: []string{"40.1.1.11"}},
			want:    node1,
		},
		{
			name:      "a record without a management IP is not matched by an address",
			records:   []spec.MachineRecord{{HostID: "node-9", Hostname: "node-9.example", MgmtMAC1: "aa:bb:cc:dd:ee:09"}},
			facts:     fakeMachineFacts{hostname: "unknown", localIPv4s: []string{"10.101.9.11"}},
			localMACs: []string{"aa:bb:cc:dd:ee:09"},
			want:      spec.MachineRecord{HostID: "node-9", Hostname: "node-9.example", MgmtMAC1: "aa:bb:cc:dd:ee:09"},
		},
		{
			name:      "ambiguous addresses fall through to the local MAC addresses",
			records:   []spec.MachineRecord{node1, node2, {HostID: "node-3", Hostname: "node-3.example", MgmtIP: "10.101.9.12"}},
			facts:     fakeMachineFacts{hostname: "unknown", localIPv4s: []string{"10.101.9.12"}},
			localMACs: []string{"aa:bb:cc:dd:ee:01"},
			want:      node1,
		},
		{
			name:      "a unique MAC match wins",
			records:   records,
			facts:     fakeMachineFacts{hostname: "unknown"},
			localMACs: []string{"aa:bb:cc:dd:ee:12"},
			want:      node2,
		},
		{
			name:      "a MAC the host does not have does not match",
			records:   records,
			facts:     fakeMachineFacts{hostname: "unknown"},
			localMACs: []string{"aa:bb:cc:dd:ee:99"},
			wantErr:   "failed to auto-match the current machine; specify --host with a hostname/mgmt_ip from the inventory, or add MAC addresses to the inventory",
		},
		{
			name:    "an undeterminable hostname is not fatal",
			records: records,
			facts:   fakeMachineFacts{hostnameErr: errors.New("no hostname"), localIPv4s: []string{"10.101.9.11"}},
			want:    node1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			facts := tc.facts
			got, err := SelectMachine(tc.records, tc.host, tc.localMACs, &facts)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("SelectMachine error = %v, want %q", err, tc.wantErr)
				}
				if !reflect.DeepEqual(got, spec.MachineRecord{}) {
					t.Fatalf("SelectMachine = %#v, want the zero record on error", got)
				}
			} else {
				if err != nil {
					t.Fatalf("SelectMachine unexpected error: %v", err)
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("SelectMachine = %#v, want %#v", got, tc.want)
				}
			}
			if tc.wantObserve && !facts.consulted {
				t.Fatal("auto-matching must observe the machine")
			}
		})
	}
}

func TestSelectMachineDoesNotObserveTheMachineForANamedHost(t *testing.T) {
	facts := fakeMachineFacts{hostname: "node-1.example", localIPv4s: []string{"10.101.9.11"}}
	record := spec.MachineRecord{HostID: "node-1", Hostname: "node-1.example"}
	if _, err := SelectMachine([]spec.MachineRecord{record}, "node-1", nil, &facts); err != nil {
		t.Fatalf("SelectMachine unexpected error: %v", err)
	}
	if facts.consulted {
		t.Fatal("an explicitly named host must not observe the machine")
	}
}
