package stateeval

import (
	"path/filepath"
	"testing"
)

// fakeBackendQuery is a machine that answers nothing unless a test says so.
// It records every query, so a test can assert that a pinned backend never
// asks the machine anything and that systemctl is never asked for when it is
// not installed.
type fakeBackendQuery struct {
	available map[string]bool
	active    map[string]bool
	asked     []string
}

func (f *fakeBackendQuery) CommandAvailable(name string) bool {
	f.asked = append(f.asked, "lookpath:"+name)
	return f.available[name]
}

func (f *fakeBackendQuery) ServiceIsActive(service string) bool {
	f.asked = append(f.asked, "is-active:"+service)
	return f.active[service]
}

func newFakeBackendQuery() *fakeBackendQuery {
	return &fakeBackendQuery{available: map[string]bool{}, active: map[string]bool{}}
}

// The cases below mirror what internal/runner exercises against a stub
// systemctl on PATH (TestAutoNetworkBackendPrefersLegacyNetworkService,
// TestAutoNetworkBackendUsesNetworkManagerWhenActive) plus the branches those
// tests do not reach.

func TestServiceActive(t *testing.T) {
	tests := []struct {
		name      string
		available map[string]bool
		active    map[string]bool
		service   string
		want      bool
	}{
		{
			"active service",
			map[string]bool{"systemctl": true},
			map[string]bool{"network": true},
			"network",
			true,
		},
		{
			"inactive service",
			map[string]bool{"systemctl": true},
			map[string]bool{},
			"network",
			false,
		},
		{
			"only the named service counts",
			map[string]bool{"systemctl": true},
			map[string]bool{"NetworkManager": true},
			"network",
			false,
		},
		{
			"without systemctl nothing is active and nothing runs",
			map[string]bool{},
			map[string]bool{"network": true},
			"network",
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &fakeBackendQuery{available: tt.available, active: tt.active}
			if got := ServiceActive(q, tt.service); got != tt.want {
				t.Fatalf("ServiceActive(%q) = %t, want %t", tt.service, got, tt.want)
			}
		})
	}
}

func TestServiceActiveNeverRunsSystemctlWhenItIsMissing(t *testing.T) {
	q := newFakeBackendQuery()
	if ServiceActive(q, "network") {
		t.Fatal("a machine without systemctl cannot have an active service")
	}
	for _, ask := range q.asked {
		if ask == "is-active:network" {
			t.Fatalf("systemctl was asked for even though it is not installed: %v", q.asked)
		}
	}
}

func TestDetectIfcfgNetworkBackend(t *testing.T) {
	tests := []struct {
		name      string
		available map[string]bool
		active    map[string]bool
		want      string
	}{
		{
			"legacy network service wins",
			map[string]bool{"systemctl": true, "nmcli": true},
			map[string]bool{"network": true, "NetworkManager": true},
			BackendNetwork,
		},
		{
			"NetworkManager when only it is active",
			map[string]bool{"systemctl": true},
			map[string]bool{"NetworkManager": true},
			BackendNetworkManager,
		},
		{
			"nmcli on PATH decides when no service is active",
			map[string]bool{"systemctl": true, "nmcli": true},
			map[string]bool{},
			BackendNetworkManager,
		},
		{
			"NetworkManager is also the answer without nmcli",
			map[string]bool{"systemctl": true},
			map[string]bool{},
			BackendNetworkManager,
		},
		{
			"NetworkManager is the answer without systemctl at all",
			map[string]bool{},
			map[string]bool{"network": true},
			BackendNetworkManager,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &fakeBackendQuery{available: tt.available, active: tt.active}
			if got := DetectIfcfgNetworkBackend(q); got != tt.want {
				t.Fatalf("DetectIfcfgNetworkBackend() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNetworkBackend(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		available  map[string]bool
		active     map[string]bool
		want       string
	}{
		{"pinned networkmanager", "networkmanager", nil, nil, BackendNetworkManager},
		{"pinned NetworkManager spelling", " NetworkManager ", nil, nil, BackendNetworkManager},
		{"pinned network", "network", nil, nil, BackendNetwork},
		{"pinned network-scripts alias", "network-scripts", nil, nil, BackendNetwork},
		{
			"auto detects the legacy network service",
			"auto",
			map[string]bool{"systemctl": true},
			map[string]bool{"network": true},
			BackendNetwork,
		},
		{
			"auto detects NetworkManager",
			"AUTO",
			map[string]bool{"systemctl": true},
			map[string]bool{"NetworkManager": true},
			BackendNetworkManager,
		},
		{
			"ifcfg detects too",
			" ifcfg ",
			map[string]bool{"systemctl": true},
			map[string]bool{"network": true},
			BackendNetwork,
		},
		{
			"netplan is neither ifcfg nor NetworkManager",
			"netplan",
			map[string]bool{"systemctl": true},
			map[string]bool{"network": true},
			"",
		},
		{
			"an unset backend is neither",
			"",
			map[string]bool{"systemctl": true},
			map[string]bool{"network": true},
			"",
		},
		{
			"an unknown spelling is neither",
			"nmcli",
			map[string]bool{"systemctl": true},
			map[string]bool{"network": true},
			"",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &fakeBackendQuery{available: tt.available, active: tt.active}
			if got := NetworkBackend(q, tt.configured); got != tt.want {
				t.Fatalf("NetworkBackend(%q) = %q, want %q", tt.configured, got, tt.want)
			}
		})
	}
}

func TestNetworkBackendDoesNotProbeWhenTheBackendIsPinned(t *testing.T) {
	q := newFakeBackendQuery()
	if got := NetworkBackend(q, "networkmanager"); got != BackendNetworkManager {
		t.Fatalf("NetworkBackend() = %q, want %q", got, BackendNetworkManager)
	}
	if len(q.asked) != 0 {
		t.Fatalf("a pinned backend must not ask the machine anything, asked: %v", q.asked)
	}
}

func TestUsesIfcfgNetworkAndUsesNetworkManager(t *testing.T) {
	tests := []struct {
		name            string
		configured      string
		available       map[string]bool
		active          map[string]bool
		wantIfcfg       bool
		wantNetworkMgmt bool
	}{
		{"pinned networkmanager", "networkmanager", nil, nil, true, true},
		{"pinned network", "network", nil, nil, true, false},
		{"netplan", "netplan", nil, nil, false, false},
		{"unset", "", nil, nil, false, false},
		{
			"auto with the legacy network service",
			"auto",
			map[string]bool{"systemctl": true},
			map[string]bool{"network": true},
			true,
			false,
		},
		{
			"auto with NetworkManager",
			"auto",
			map[string]bool{"systemctl": true},
			map[string]bool{"NetworkManager": true},
			true,
			true,
		},
		{
			"auto with nothing active falls back to NetworkManager",
			"auto",
			map[string]bool{"systemctl": true},
			map[string]bool{},
			true,
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &fakeBackendQuery{available: tt.available, active: tt.active}
			if got := UsesIfcfgNetwork(q, tt.configured); got != tt.wantIfcfg {
				t.Fatalf("UsesIfcfgNetwork(%q) = %t, want %t", tt.configured, got, tt.wantIfcfg)
			}
			if got := UsesNetworkManager(q, tt.configured); got != tt.wantNetworkMgmt {
				t.Fatalf("UsesNetworkManager(%q) = %t, want %t", tt.configured, got, tt.wantNetworkMgmt)
			}
		})
	}
}

func TestRouteScriptPath(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		active     map[string]bool
		iface      string
		want       string
	}{
		{"ifcfg backend", "network", nil, "xgbe1", "/usr/local/sbin/kunlun-config_rt_xgbe1.sh"},
		{"networkmanager backend", "networkmanager", nil, "enp10s0", "/usr/local/sbin/kunlun-config_rt_enp10s0.sh"},
		{
			"detected legacy network service",
			"auto",
			map[string]bool{"network": true},
			"xgbe1",
			"/usr/local/sbin/kunlun-config_rt_xgbe1.sh",
		},
		{"netplan backend", "netplan", nil, "xgbe1", "/etc/networkd-dispatcher/routable.d/config_rt_xgbe1.sh"},
		{"unset backend", "", nil, "xgbe1", "/etc/networkd-dispatcher/routable.d/config_rt_xgbe1.sh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &fakeBackendQuery{
				available: map[string]bool{"systemctl": true},
				active:    tt.active,
			}
			if got := RouteScriptPath(q, tt.configured, tt.iface); got != tt.want {
				t.Fatalf("RouteScriptPath(%q, %q) = %q, want %q", tt.configured, tt.iface, got, tt.want)
			}
			// The pure half must agree with the observing one.
			want := RouteScriptPathFor(tt.iface, UsesIfcfgNetwork(q, tt.configured))
			if want != tt.want {
				t.Fatalf("RouteScriptPathFor(%q, …) = %q, want %q", tt.iface, want, tt.want)
			}
		})
	}
}

func TestRouteScriptPathForComposesTheBackendDirectories(t *testing.T) {
	if got, want := RouteScriptPathFor("xgbe1", true), filepath.Join(LocalSbinDir, "kunlun-config_rt_xgbe1.sh"); got != want {
		t.Fatalf("RouteScriptPathFor ifcfg = %q, want %q", got, want)
	}
	if got, want := RouteScriptPathFor("xgbe1", false), filepath.Join(RouteDir, "config_rt_xgbe1.sh"); got != want {
		t.Fatalf("RouteScriptPathFor netplan = %q, want %q", got, want)
	}
}
