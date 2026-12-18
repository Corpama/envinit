package stateeval

import "testing"

// The ifcfg path composition decides where apply writes and where status looks
// for the management, RDMA, route and rule files.

func TestIfcfgPaths(t *testing.T) {
	tests := []struct {
		name  string
		fn    func(string) string
		iface string
		want  string
	}{
		{"ifcfg file", IfcfgPath, "xgbe1", "/etc/sysconfig/network-scripts/ifcfg-xgbe1"},
		{"ifcfg file of a bond", IfcfgPath, "bond0", "/etc/sysconfig/network-scripts/ifcfg-bond0"},
		{"route file", IfcfgRoutePath, "xgbe1", "/etc/sysconfig/network-scripts/route-xgbe1"},
		{"rule file", IfcfgRulePath, "xgbe1", "/etc/sysconfig/network-scripts/rule-xgbe1"},
		{"empty interface name", IfcfgPath, "", "/etc/sysconfig/network-scripts/ifcfg-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.fn(tt.iface); got != tt.want {
				t.Fatalf("%s(%q) = %q, want %q", tt.name, tt.iface, got, tt.want)
			}
		})
	}
}
