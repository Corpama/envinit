package runner

import (
	"strings"
	"testing"

	"envinit/internal/spec"
)

// A run that selects neither network nor udev must not probe physical NICs or
// fail on a missing management candidate.
func TestNewSkipsManagementResolutionWithoutNetworkOrUdev(t *testing.T) {
	root := t.TempDir()
	// No /sys/class/net entries at all: resolution would fail with
	// "no management NIC candidates".
	bundle := spec.Bundle{}
	bundle.ApplyDefaults()
	record := spec.MachineRecord{
		HostID:      "xpu-nonet",
		Hostname:    "xpu-nonet",
		MgmtIP:      "10.101.9.20",
		MgmtPrefix:  "26",
		MgmtGateway: "10.101.9.1",
	}

	for _, stages := range []map[string]bool{
		{"sysctl": true},
		{"mlxconfig": true},
		{"post": true},
		{"hostname": true},
		{"software": true},
	} {
		app, err := New(bundle, []spec.MachineRecord{record}, "xpu-nonet", root, true, stages, ioDiscard{})
		if err != nil {
			t.Fatalf("stages %v must not probe NICs: %v", stages, err)
		}
		if app.ManagementInterfacesResolved() {
			t.Fatalf("stages %v must report management interfaces as unresolved", stages)
		}
		if len(app.Machine.MgmtIfaces) != 0 {
			t.Fatalf("stages %v must not resolve members, got %v", stages, app.Machine.MgmtIfaces)
		}
	}
}

// network or udev still resolves the management interfaces.
func TestNewResolvesManagementForNetworkAndUdev(t *testing.T) {
	root := t.TempDir()
	mustWriteNetDevice(t, root, "eno1", "aa:bb:cc:dd:ee:01", "0000:20:00.0", "ixgbe", 0, "p0")

	bundle := spec.Bundle{}
	bundle.ApplyDefaults()
	record := spec.MachineRecord{
		HostID:      "xpu-net",
		Hostname:    "xpu-net",
		MgmtIP:      "10.101.9.21",
		MgmtPrefix:  "26",
		MgmtGateway: "10.101.9.1",
	}

	for _, stages := range []map[string]bool{
		{"network": true},
		{"udev": true},
		{"all": true},
	} {
		app, err := New(bundle, []spec.MachineRecord{record}, "xpu-net", root, true, stages, ioDiscard{})
		if err != nil {
			t.Fatalf("stages %v must resolve management interfaces: %v", stages, err)
		}
		if !app.ManagementInterfacesResolved() {
			t.Fatalf("stages %v must report management interfaces as resolved", stages)
		}
		if got := strings.Join(app.Machine.MgmtIfaces, ","); got != "eno1" {
			t.Fatalf("stages %v: unexpected members %q", stages, got)
		}
	}
}

// Describe must say the member list was not probed instead of printing an empty
// members= that reads like "no members".
func TestDescribeExplainsUnresolvedManagementMembers(t *testing.T) {
	root := t.TempDir()
	bundle := spec.Bundle{}
	bundle.ApplyDefaults()
	record := spec.MachineRecord{
		HostID:      "xpu-desc",
		Hostname:    "xpu-desc",
		MgmtIP:      "10.101.9.22",
		MgmtPrefix:  "26",
		MgmtGateway: "10.101.9.1",
	}

	app, err := New(bundle, []spec.MachineRecord{record}, "xpu-desc", root, true, map[string]bool{"sysctl": true}, ioDiscard{})
	if err != nil {
		t.Fatalf("new app: %v", err)
	}
	out, err := app.Describe()
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if strings.Contains(out, "members=\n") || strings.Contains(out, "members=,") {
		t.Fatalf("describe must not print an empty members list:\n%s", out)
	}
	if !strings.Contains(out, "not resolved") {
		t.Fatalf("describe must explain that members were not resolved:\n%s", out)
	}
}

// A resolved run keeps the real member list in Describe.
func TestDescribeShowsResolvedManagementMembers(t *testing.T) {
	root := t.TempDir()
	mustWriteNetDevice(t, root, "eno1", "aa:bb:cc:dd:ee:01", "0000:20:00.0", "ixgbe", 0, "p0")

	bundle := spec.Bundle{}
	bundle.ApplyDefaults()
	record := spec.MachineRecord{
		HostID:      "xpu-desc2",
		Hostname:    "xpu-desc2",
		MgmtIP:      "10.101.9.23",
		MgmtPrefix:  "26",
		MgmtGateway: "10.101.9.1",
	}

	app, err := New(bundle, []spec.MachineRecord{record}, "xpu-desc2", root, true, map[string]bool{"network": true}, ioDiscard{})
	if err != nil {
		t.Fatalf("new app: %v", err)
	}
	out, err := app.Describe()
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if !strings.Contains(out, "members=eno1") {
		t.Fatalf("describe must show the resolved members:\n%s", out)
	}
	if strings.Contains(out, "not resolved") {
		t.Fatalf("a resolved run must not claim members were skipped:\n%s", out)
	}
}
