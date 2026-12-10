package inventory

import (
	"strings"
	"testing"

	"envinit/internal/spec"
)

// discoveryBundle mirrors the bundle shape that produced the reported failures:
// management configuration on (the default) and RDMA routes configured.
func discoveryBundle() spec.Bundle {
	b := spec.Bundle{}
	b.ApplyDefaults()
	return b
}

func canonicalRow(hostname string) spec.MachineRecord {
	return spec.MachineRecord{
		Hostname:      hostname,
		FromInventory: true,
		MgmtMode:      spec.MgmtModeSingle,
		MgmtIP:        "10.208.14.100",
		MgmtIface1:    "xgbe0",
		MgmtMAC1:      "00:11:22:33:44:55",
		RDMA: []spec.RDMARecord{
			{Name: "xgbe1", MAC: "00:11:22:33:44:66", IP: "25.16.1.2"},
		},
	}
}

// The reported failure: discover refused to start because a row lacked the
// planning fields that discover itself is supposed to collect.
func TestDiscoveryAcceptsRowMissingPlanningFields(t *testing.T) {
	b := discoveryBundle()
	records := []spec.MachineRecord{canonicalRow("szlj-sys-rpm-20260417-guyanan4.szlj.baidu.com")}

	warnings, err := ValidateRecordsForDiscovery(b, records)
	if err != nil {
		t.Fatalf("discover must tolerate an unfilled plan, got: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatal("expected the unfilled planning fields to be reported as warnings")
	}
	joined := strings.Join(warnings, "\n")
	for _, want := range []string{"prefix", "gateway"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected a %q warning, got:\n%s", want, joined)
		}
	}
}

// The strict path must be unchanged: plan, apply and check still refuse.
func TestStrictValidationStillRejectsMissingPlanningFields(t *testing.T) {
	b := discoveryBundle()
	records := []spec.MachineRecord{canonicalRow("node1")}

	if err := ValidateRecords(b, records); err == nil {
		t.Fatal("strict validation must still reject a row without planning fields")
	}
	if err := ValidateRecordsWithOptions(b, records, ValidateOptions{RequireExplicitPlanning: true}); err == nil {
		t.Fatal("the configuration tool path must stay strict")
	}
}

// Relaxing "required but absent" must never relax "present but wrong".
func TestDiscoveryStillRejectsStructuralAndMalformedErrors(t *testing.T) {
	b := discoveryBundle()

	t.Run("missing hostname", func(t *testing.T) {
		row := canonicalRow("node1")
		row.Hostname = ""
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("a row without a hostname must still fail")
		}
	})
	t.Run("duplicate hostname", func(t *testing.T) {
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{canonicalRow("node1"), canonicalRow("node1")}); err == nil {
			t.Fatal("a duplicate hostname must still fail")
		}
	})
	t.Run("duplicate ip", func(t *testing.T) {
		other := canonicalRow("node2")
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{canonicalRow("node1"), other}); err == nil {
			t.Fatal("a duplicate IP must still fail")
		}
	})
	t.Run("duplicate mac", func(t *testing.T) {
		other := canonicalRow("node2")
		other.MgmtIP = "10.208.14.101"
		other.RDMA[0].IP = "25.16.1.3"
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{canonicalRow("node1"), other}); err == nil {
			t.Fatal("a duplicate MAC must still fail")
		}
	})
	t.Run("invalid mgmt_mode", func(t *testing.T) {
		row := canonicalRow("node1")
		row.MgmtMode = "bonded"
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("an invalid mgmt_mode must still fail")
		}
	})
	t.Run("malformed mgmt_prefix", func(t *testing.T) {
		row := canonicalRow("node1")
		row.MgmtPrefix = "abc"
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("a malformed mgmt_prefix must still fail")
		}
	})
	t.Run("invalid mac", func(t *testing.T) {
		row := canonicalRow("node1")
		row.MgmtMAC1 = "not-a-mac"
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("an invalid MAC must still fail")
		}
	})
	t.Run("invalid interface name", func(t *testing.T) {
		row := canonicalRow("node1")
		row.MgmtIface1 = "way-too-long-interface-name"
		if _, err := ValidateRecordsForDiscovery(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("an invalid interface name must still fail")
		}
	})
}

// The reported bug: single mode derives mgmt_target_name from mgmt_iface1, and
// both were registered as owners of the same name, so every such row failed.
func TestSingleModeTargetNameIsNotAConflictWithItself(t *testing.T) {
	b := discoveryBundle()
	row := canonicalRow("node1")
	row.MgmtPrefix = "24"
	row.MgmtGateway = "10.208.14.1"
	row.RDMA[0].Prefix = "28"
	row.RDMA[0].Gateway = "25.16.1.1"

	if err := ValidateRecords(b, []spec.MachineRecord{row}); err != nil {
		t.Fatalf("single mode must not conflict with its own target name, got: %v", err)
	}
}

func TestSingleModeExplicitTargetNameEqualToInterfaceIsNotAConflict(t *testing.T) {
	b := discoveryBundle()
	row := canonicalRow("node1")
	row.MgmtTargetName = "xgbe0"
	row.MgmtPrefix = "24"
	row.MgmtGateway = "10.208.14.1"
	row.RDMA[0].Prefix = "28"
	row.RDMA[0].Gateway = "25.16.1.1"

	if err := ValidateRecords(b, []spec.MachineRecord{row}); err != nil {
		t.Fatalf("an explicit target name equal to the selected interface must not conflict, got: %v", err)
	}
}

// Real collisions must survive the fix.
func TestRealInterfaceNameConflictsStillFail(t *testing.T) {
	b := discoveryBundle()
	fill := func(row *spec.MachineRecord) {
		row.MgmtPrefix = "24"
		row.MgmtGateway = "10.208.14.1"
		row.RDMA[0].Prefix = "28"
		row.RDMA[0].Gateway = "25.16.1.1"
	}

	t.Run("mgmt iface vs rdma iface", func(t *testing.T) {
		row := canonicalRow("node1")
		fill(&row)
		row.RDMA[0].Name = "xgbe0"
		if err := ValidateRecords(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("a management iface colliding with an RDMA iface must still fail")
		}
	})
	t.Run("rdma name vs rdma name", func(t *testing.T) {
		row := canonicalRow("node1")
		fill(&row)
		row.RDMA = append(row.RDMA, spec.RDMARecord{Name: "xgbe1", MAC: "00:11:22:33:44:77", IP: "25.16.2.2", Prefix: "28", Gateway: "25.16.2.1"})
		if err := ValidateRecords(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("two RDMA slots sharing a name must still fail")
		}
	})
	t.Run("bond name vs member iface", func(t *testing.T) {
		row := canonicalRow("node1")
		row.MgmtMode = spec.MgmtModeBond
		row.MgmtIface1 = "xgbe0"
		row.MgmtIface2 = "xgbe9"
		row.MgmtMAC2 = "00:11:22:33:44:88"
		row.MgmtTargetName = "xgbe0"
		fill(&row)
		if err := ValidateRecords(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("a bond name equal to a member interface must still fail")
		}
	})
	t.Run("bond name vs rdma iface", func(t *testing.T) {
		row := canonicalRow("node1")
		row.MgmtMode = spec.MgmtModeBond
		row.MgmtIface1 = "xgbe0"
		row.MgmtIface2 = "xgbe9"
		row.MgmtMAC2 = "00:11:22:33:44:88"
		row.MgmtTargetName = "bond0"
		row.RDMA[0].Name = "bond0"
		fill(&row)
		if err := ValidateRecords(b, []spec.MachineRecord{row}); err == nil {
			t.Fatal("a bond name colliding with an RDMA name must still fail")
		}
	})
}
