package stateeval

import (
	"path/filepath"
	"reflect"
	"testing"
)

// The path judgements below are what apply uses to decide which files it
// rewrites and which files it may claim ownership of. The expectations are
// written as literal paths on purpose: they pin the path constants as well as
// the composition, so a changed constant fails here instead of silently
// moving a rendered file.

func TestResolveTargetPath(t *testing.T) {
	tests := []struct {
		name       string
		root       string
		systemPath string
		want       string
	}{
		{"live system root", "/", "/var/lib/envinit/nic-bindings.json", "/var/lib/envinit/nic-bindings.json"},
		{"empty root is the live system", "", "/etc/sysctl.conf", "/etc/sysctl.conf"},
		{"alternate root joins", "/tmp/root", "/var/lib/envinit/apply-progress.json", "/tmp/root/var/lib/envinit/apply-progress.json"},
		{"alternate root with trailing slash", "/tmp/root/", "/etc/netplan", "/tmp/root/etc/netplan"},
		{"system path without leading slash", "/tmp/root", "etc/netplan", "/tmp/root/etc/netplan"},
		{"joined path is cleaned", "/tmp/root", "/etc/../etc/sysctl.conf", "/tmp/root/etc/sysctl.conf"},
		{"live system path is returned verbatim, not cleaned", "/", "/etc/../etc/sysctl.conf", "/etc/../etc/sysctl.conf"},
		{"empty root path is returned verbatim", "", "/etc/../etc/sysctl.conf", "/etc/../etc/sysctl.conf"},
		{"root file", "/tmp/root", "/", "/tmp/root"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResolveTargetPath(tt.root, tt.systemPath); got != tt.want {
				t.Fatalf("ResolveTargetPath(%q, %q) = %q, want %q", tt.root, tt.systemPath, got, tt.want)
			}
		})
	}
}

func TestNetplanBackupTargets(t *testing.T) {
	tests := []struct {
		name string
		in   NetworkBackupInput
		want []string
	}{
		{
			"management bond plus two RDMA interfaces",
			NetworkBackupInput{ConfigureManagementNetwork: true, RDMAConfigureIPRoute: true, MgmtIfaces: []string{"ens20f0np0", "ens20f1np1"}, MgmtBondName: "bond0", RDMAInterfaces: []string{"xgbe1", "xgbe2"}},
			[]string{"/etc/netplan/00-kunlun-bond.yaml", "/etc/netplan/10-kunlun-xgbe1.yaml", "/etc/netplan/10-kunlun-xgbe2.yaml"},
		},
		{
			"management only when RDMA does not configure IP and route",
			NetworkBackupInput{ConfigureManagementNetwork: true, RDMAConfigureIPRoute: false, MgmtIfaces: []string{"ens20f0np0", "ens20f1np1"}, MgmtBondName: "bond0", RDMAInterfaces: []string{"xgbe1", "xgbe2"}},
			[]string{"/etc/netplan/00-kunlun-bond.yaml"},
		},
		{
			"RDMA only when management network is not configured",
			NetworkBackupInput{ConfigureManagementNetwork: false, RDMAConfigureIPRoute: true, RDMAInterfaces: []string{"xgbe1"}},
			[]string{"/etc/netplan/10-kunlun-xgbe1.yaml"},
		},
		{
			"nothing is rewritten when neither is configured",
			NetworkBackupInput{ConfigureManagementNetwork: false, RDMAConfigureIPRoute: false, RDMAInterfaces: []string{"xgbe1"}},
			[]string{},
		},
		{
			"RDMA mode without interfaces yields the management file only",
			NetworkBackupInput{ConfigureManagementNetwork: true, RDMAConfigureIPRoute: true, MgmtIfaces: []string{"ens20f0np0"}, RDMAInterfaces: nil},
			[]string{"/etc/netplan/00-kunlun-bond.yaml"},
		},
		{
			"record order is preserved",
			NetworkBackupInput{ConfigureManagementNetwork: false, RDMAConfigureIPRoute: true, RDMAInterfaces: []string{"xgbe4", "xgbe1", "xgbe3"}},
			[]string{"/etc/netplan/10-kunlun-xgbe4.yaml", "/etc/netplan/10-kunlun-xgbe1.yaml", "/etc/netplan/10-kunlun-xgbe3.yaml"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NetplanBackupTargets(tt.in)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("NetplanBackupTargets(%+v) = %#v, want %#v", tt.in, got, tt.want)
			}
			if got == nil {
				t.Fatalf("NetplanBackupTargets(%+v) returned a nil slice; callers test it with len", tt.in)
			}
		})
	}
}

func TestIfcfgBackupTargets(t *testing.T) {
	tests := []struct {
		name string
		in   NetworkBackupInput
		want []string
	}{
		{
			"single management interface plus two RDMA interfaces",
			NetworkBackupInput{ConfigureManagementNetwork: true, RDMAConfigureIPRoute: true, MgmtIfaces: []string{"ens20f0np0"}, MgmtBondName: "bond0", RDMAInterfaces: []string{"xgbe1", "xgbe2"}},
			[]string{
				"/etc/sysconfig/network-scripts/ifcfg-ens20f0np0",
				"/etc/sysconfig/network-scripts/ifcfg-xgbe1",
				"/etc/sysconfig/network-scripts/route-xgbe1",
				"/etc/sysconfig/network-scripts/rule-xgbe1",
				"/etc/sysconfig/network-scripts/ifcfg-xgbe2",
				"/etc/sysconfig/network-scripts/route-xgbe2",
				"/etc/sysconfig/network-scripts/rule-xgbe2",
			},
		},
		{
			"bonded management writes the bond and every member",
			NetworkBackupInput{ConfigureManagementNetwork: true, RDMAConfigureIPRoute: true, MgmtIfaces: []string{"ens20f0np0", "ens20f1np1"}, MgmtBondName: "bond0", RDMAInterfaces: []string{"xgbe1"}},
			[]string{
				"/etc/sysconfig/network-scripts/ifcfg-bond0",
				"/etc/sysconfig/network-scripts/ifcfg-ens20f0np0",
				"/etc/sysconfig/network-scripts/ifcfg-ens20f1np1",
				"/etc/sysconfig/network-scripts/ifcfg-xgbe1",
				"/etc/sysconfig/network-scripts/route-xgbe1",
				"/etc/sysconfig/network-scripts/rule-xgbe1",
			},
		},
		{
			"management only when RDMA does not configure IP and route",
			NetworkBackupInput{ConfigureManagementNetwork: true, RDMAConfigureIPRoute: false, MgmtIfaces: []string{"ens20f0np0"}, MgmtBondName: "bond0", RDMAInterfaces: []string{"xgbe1"}},
			[]string{"/etc/sysconfig/network-scripts/ifcfg-ens20f0np0"},
		},
		{
			"RDMA only when management network is not configured",
			NetworkBackupInput{ConfigureManagementNetwork: false, RDMAConfigureIPRoute: true, RDMAInterfaces: []string{"xgbe1"}},
			[]string{
				"/etc/sysconfig/network-scripts/ifcfg-xgbe1",
				"/etc/sysconfig/network-scripts/route-xgbe1",
				"/etc/sysconfig/network-scripts/rule-xgbe1",
			},
		},
		{
			"nothing is rewritten when neither is configured",
			NetworkBackupInput{ConfigureManagementNetwork: false, RDMAConfigureIPRoute: false, RDMAInterfaces: []string{"xgbe1"}},
			[]string{},
		},
		{
			"management with no interfaces still writes the bond file",
			NetworkBackupInput{ConfigureManagementNetwork: true, RDMAConfigureIPRoute: false, MgmtIfaces: nil, MgmtBondName: "bond0"},
			[]string{"/etc/sysconfig/network-scripts/ifcfg-bond0"},
		},
		{
			"record order is preserved",
			NetworkBackupInput{ConfigureManagementNetwork: false, RDMAConfigureIPRoute: true, RDMAInterfaces: []string{"xgbe4", "xgbe1"}},
			[]string{
				"/etc/sysconfig/network-scripts/ifcfg-xgbe4",
				"/etc/sysconfig/network-scripts/route-xgbe4",
				"/etc/sysconfig/network-scripts/rule-xgbe4",
				"/etc/sysconfig/network-scripts/ifcfg-xgbe1",
				"/etc/sysconfig/network-scripts/route-xgbe1",
				"/etc/sysconfig/network-scripts/rule-xgbe1",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IfcfgBackupTargets(tt.in)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("IfcfgBackupTargets(%+v) = %#v, want %#v", tt.in, got, tt.want)
			}
			if got == nil {
				t.Fatalf("IfcfgBackupTargets(%+v) returned a nil slice; callers test it with len", tt.in)
			}
		})
	}
}

func TestOwnedNetworkPath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{"netplan management file", "/etc/netplan/00-kunlun-bond.yaml", true},
		{"netplan RDMA file", "/etc/netplan/10-kunlun-xgbe1.yaml", true},
		{"netplan file with another kunlun prefix", "/etc/netplan/10-kunlun-anything", true},
		{"foreign netplan file", "/etc/netplan/01-network-manager-all.yaml", false},
		{"netplan backup sibling keeps the owned prefix", "/etc/netplan/00-kunlun-bond.yaml.bak.20260903_161524", true},
		{"ifcfg file", "/etc/sysconfig/network-scripts/ifcfg-xgbe1", true},
		{"route file", "/etc/sysconfig/network-scripts/route-xgbe1", true},
		{"rule file", "/etc/sysconfig/network-scripts/rule-xgbe1", true},
		{"ifcfg backup sibling keeps the owned prefix", "/etc/sysconfig/network-scripts/ifcfg-eth0.bak", true},
		{"foreign network-scripts file", "/etc/sysconfig/network-scripts/network", false},
		{"local sbin route replay script", "/usr/local/sbin/kunlun-config_rt_xgbe1.sh", true},
		{"local sbin script without .sh suffix", "/usr/local/sbin/kunlun-config_rt_xgbe1", false},
		{"foreign local sbin file", "/usr/local/sbin/kunlun-post-boot.sh", false},
		{"networkd dispatcher route replay script", "/etc/networkd-dispatcher/routable.d/config_rt_xgbe1.sh", true},
		{"networkd dispatcher script without .sh suffix", "/etc/networkd-dispatcher/routable.d/config_rt_xgbe1", false},
		{"foreign networkd dispatcher file", "/etc/networkd-dispatcher/routable.d/10-foo.sh", false},
		{"NetworkManager dispatcher file", "/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes", true},
		{"other file in the NetworkManager dispatcher directory", "/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes.bak", false},
		{"management udev rule is not an owned network path", "/etc/udev/rules.d/70-kunlun-management-net.rules", false},
		{"RDMA udev rule is not an owned network path", "/etc/udev/rules.d/71-kunlun-rdma-net.rules", false},
		{"owned name in the wrong directory", "/etc/kunlun-config_rt_xgbe1.sh", false},
		{"unclean path with a trailing slash", "/etc/netplan/", false},
		{"unclean path with a dot segment", "/etc/netplan/./00-kunlun-bond.yaml", false},
		{"unclean path with a double slash", "/etc/netplan//00-kunlun-bond.yaml", false},
		{"relative path", "etc/netplan/00-kunlun-bond.yaml", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := OwnedNetworkPath(tt.path); got != tt.want {
				t.Fatalf("OwnedNetworkPath(%q) = %t, want %t", tt.path, got, tt.want)
			}
		})
	}
}

// TestOwnedNetworkPathConstantsAreUsed guards against the composition being
// re-pointed at a literal: every owned path in the table above must be built
// from the constants in paths.go.
func TestOwnedNetworkPathConstantsAreUsed(t *testing.T) {
	owned := []string{
		filepath.Join(NetplanDir, "00-kunlun-bond.yaml"),
		filepath.Join(NetworkScriptsDir, "ifcfg-xgbe1"),
		filepath.Join(LocalSbinDir, "kunlun-config_rt_xgbe1.sh"),
		filepath.Join(RouteDir, "config_rt_xgbe1.sh"),
		NMDispatcherFile,
	}
	for _, path := range owned {
		if !OwnedNetworkPath(path) {
			t.Fatalf("OwnedNetworkPath(%q) = false, want true", path)
		}
	}
}
