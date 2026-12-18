package stateeval

import "testing"

// ExplicitNetworkBackend decides whether the bundle pins a network backend, and
// to which one. Everything it does not pin is left to detection, which is not
// in this package.

func TestExplicitNetworkBackend(t *testing.T) {
	tests := []struct {
		name         string
		configured   string
		wantBackend  string
		wantExplicit bool
	}{
		{"networkmanager", "networkmanager", BackendNetworkManager, true},
		{"NetworkManager keeps its case-insensitive spelling", "NetworkManager", BackendNetworkManager, true},
		{"upper case", "NETWORKMANAGER", BackendNetworkManager, true},
		{"surrounding whitespace", "  networkmanager  ", BackendNetworkManager, true},
		{"network-manager alias", "network-manager", BackendNetworkManager, true},
		{"nm alias", "nm", BackendNetworkManager, true},
		{"network", "network", BackendNetwork, true},
		{"Network keeps its case-insensitive spelling", "Network", BackendNetwork, true},
		{"network-scripts alias", "network-scripts", BackendNetwork, true},
		{"alias with whitespace and case", " Network-Scripts ", BackendNetwork, true},
		{"auto is not explicit", "auto", "", false},
		{"ifcfg is not explicit", "ifcfg", "", false},
		{"netplan is not explicit", "netplan", "", false},
		{"empty is not explicit", "", "", false},
		{"whitespace only is not explicit", "   ", "", false},
		{"unknown value is not explicit", "nmcli", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend, explicit := ExplicitNetworkBackend(tt.configured)
			if backend != tt.wantBackend || explicit != tt.wantExplicit {
				t.Fatalf("ExplicitNetworkBackend(%q) = (%q, %t), want (%q, %t)",
					tt.configured, backend, explicit, tt.wantBackend, tt.wantExplicit)
			}
		})
	}
}
