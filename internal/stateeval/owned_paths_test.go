package stateeval

import (
	"errors"
	"reflect"
	"testing"
)

// fakePlannedPathReader answers with the content a test declared and records
// the order it was asked in, so a test can assert that the walk stops at the
// first unreadable path.
type fakePlannedPathReader struct {
	contents map[string]string
	fail     map[string]error
	asked    []string
}

func (f *fakePlannedPathReader) ReadPlannedPath(path string) ([]byte, error) {
	f.asked = append(f.asked, path)
	if err, ok := f.fail[path]; ok {
		return nil, err
	}
	data, ok := f.contents[path]
	if !ok {
		return nil, errors.New("no such file or directory")
	}
	return []byte(data), nil
}

func TestPlannedOwnedPaths(t *testing.T) {
	const (
		nmDispatcher = NMDispatcherFile
		ifcfgBond    = "/etc/sysconfig/network-scripts/ifcfg-bond0"
		ifcfgMember  = "/etc/sysconfig/network-scripts/ifcfg-eno1"
		ifcfgRDMA    = "/etc/sysconfig/network-scripts/ifcfg-xgbe1"
		routeIfcfg   = "/usr/local/sbin/kunlun-config_rt_xgbe1.sh"
		netplanMgmt  = "/etc/netplan/00-kunlun-bond.yaml"
		netplanRDMA  = "/etc/netplan/10-kunlun-xgbe1.yaml"
		routeNetplan = "/etc/networkd-dispatcher/routable.d/config_rt_xgbe1.sh"
	)
	tests := []struct {
		name string
		in   PlannedOwnedPathsInput
		want []string
	}{
		{
			"ifcfg with NetworkManager owns the dispatcher script and the route scripts",
			PlannedOwnedPathsInput{
				UsesIfcfgNetwork:     true,
				UsesNetworkManager:   true,
				RDMAConfigureIPRoute: true,
				IfcfgTargets:         []string{ifcfgBond, ifcfgMember, ifcfgRDMA},
				NetplanTargets:       []string{netplanMgmt, netplanRDMA},
				RouteScriptPaths:     []string{routeIfcfg},
			},
			[]string{ifcfgBond, ifcfgMember, ifcfgRDMA, nmDispatcher, routeIfcfg},
		},
		{
			"ifcfg without NetworkManager owns no dispatcher script",
			PlannedOwnedPathsInput{
				UsesIfcfgNetwork:     true,
				UsesNetworkManager:   false,
				RDMAConfigureIPRoute: true,
				IfcfgTargets:         []string{ifcfgBond},
				RouteScriptPaths:     []string{routeIfcfg},
			},
			[]string{ifcfgBond, routeIfcfg},
		},
		{
			"the dispatcher script is not owned without RDMA IP and route",
			PlannedOwnedPathsInput{
				UsesIfcfgNetwork:   true,
				UsesNetworkManager: true,
				IfcfgTargets:       []string{ifcfgBond},
			},
			[]string{ifcfgBond},
		},
		{
			"netplan owns the netplan files and the dispatcher route scripts",
			PlannedOwnedPathsInput{
				RDMAConfigureIPRoute: true,
				NetplanTargets:       []string{netplanMgmt, netplanRDMA},
				RouteScriptPaths:     []string{routeNetplan},
			},
			[]string{netplanMgmt, netplanRDMA, routeNetplan},
		},
		{
			"the ifcfg targets are ignored by a netplan run",
			PlannedOwnedPathsInput{
				RDMAConfigureIPRoute: true,
				IfcfgTargets:         []string{ifcfgBond},
				NetplanTargets:       []string{netplanMgmt},
				RouteScriptPaths:     []string{routeNetplan},
			},
			[]string{netplanMgmt, routeNetplan},
		},
		{
			"nothing is owned when neither backend configures anything",
			PlannedOwnedPathsInput{},
			[]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := PlannedOwnedPaths(tt.in)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("PlannedOwnedPaths() = %#v, want %#v", got, tt.want)
			}
			if got == nil {
				t.Fatal("PlannedOwnedPaths() must never return nil")
			}
		})
	}
}

func TestPlannedOwnedPathsKeepsRecordOrder(t *testing.T) {
	got := PlannedOwnedPaths(PlannedOwnedPathsInput{
		RDMAConfigureIPRoute: true,
		NetplanTargets:       []string{"/etc/netplan/10-kunlun-xgbe4.yaml", "/etc/netplan/10-kunlun-xgbe1.yaml"},
		RouteScriptPaths: []string{
			"/etc/networkd-dispatcher/routable.d/config_rt_xgbe4.sh",
			"/etc/networkd-dispatcher/routable.d/config_rt_xgbe1.sh",
		},
	})
	want := []string{
		"/etc/netplan/10-kunlun-xgbe4.yaml",
		"/etc/netplan/10-kunlun-xgbe1.yaml",
		"/etc/networkd-dispatcher/routable.d/config_rt_xgbe4.sh",
		"/etc/networkd-dispatcher/routable.d/config_rt_xgbe1.sh",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PlannedOwnedPaths() = %#v, want %#v", got, want)
	}
}

func TestReadPlannedOwnedPaths(t *testing.T) {
	t.Run("reads every planned path in order", func(t *testing.T) {
		r := &fakePlannedPathReader{contents: map[string]string{
			"/etc/netplan/00-kunlun-bond.yaml":  "mgmt",
			"/etc/netplan/10-kunlun-xgbe1.yaml": "rdma",
		}}
		paths := []string{"/etc/netplan/00-kunlun-bond.yaml", "/etc/netplan/10-kunlun-xgbe1.yaml"}

		contents, err := ReadPlannedOwnedPaths(r, paths)
		if err != nil {
			t.Fatalf("ReadPlannedOwnedPaths() error = %v", err)
		}
		want := map[string][]byte{
			"/etc/netplan/00-kunlun-bond.yaml":  []byte("mgmt"),
			"/etc/netplan/10-kunlun-xgbe1.yaml": []byte("rdma"),
		}
		if !reflect.DeepEqual(contents, want) {
			t.Fatalf("contents = %#v, want %#v", contents, want)
		}
		if !reflect.DeepEqual(r.asked, paths) {
			t.Fatalf("read order = %#v, want %#v", r.asked, paths)
		}
	})

	t.Run("an empty plan reads nothing", func(t *testing.T) {
		r := &fakePlannedPathReader{}
		contents, err := ReadPlannedOwnedPaths(r, nil)
		if err != nil {
			t.Fatalf("ReadPlannedOwnedPaths() error = %v", err)
		}
		if len(contents) != 0 || len(r.asked) != 0 {
			t.Fatalf("contents = %#v, asked = %#v", contents, r.asked)
		}
	})

	t.Run("the first unreadable path aborts with its own error", func(t *testing.T) {
		boom := errors.New("open /etc/netplan/10-kunlun-xgbe1.yaml: permission denied")
		r := &fakePlannedPathReader{
			contents: map[string]string{"/etc/netplan/00-kunlun-bond.yaml": "mgmt"},
			fail:     map[string]error{"/etc/netplan/10-kunlun-xgbe1.yaml": boom},
		}
		paths := []string{
			"/etc/netplan/00-kunlun-bond.yaml",
			"/etc/netplan/10-kunlun-xgbe1.yaml",
			"/etc/networkd-dispatcher/routable.d/config_rt_xgbe1.sh",
		}

		contents, err := ReadPlannedOwnedPaths(r, paths)
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want %v", err, boom)
		}
		if contents != nil {
			t.Fatalf("contents = %#v, want nil after a failed read", contents)
		}
		if len(r.asked) != 2 {
			t.Fatalf("read order = %#v, want the walk to stop at the failing path", r.asked)
		}
	})

	t.Run("an absent planned path is an error, not an empty set", func(t *testing.T) {
		r := &fakePlannedPathReader{}
		if _, err := ReadPlannedOwnedPaths(r, []string{"/etc/netplan/00-kunlun-bond.yaml"}); err == nil {
			t.Fatal("a planned path that cannot be read must abort reconciliation")
		}
	})
}
