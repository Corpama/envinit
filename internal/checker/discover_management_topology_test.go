package checker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"envinit/internal/inventory"
	"envinit/internal/spec"
)

// nicLine builds one NIC| line in the exact shape nicFactDiscoveryCommand
// emits: NIC|name|mac|pci|driver|vendor|device|current|max|mtu|carrier|oper|phys|devport
func nicLine(name, mac, pci string) string {
	return fmt.Sprintf("NIC|%s|%s|%s|mlx5_core|0x15b3|0x1017|100000|100000|1500|1|up|p0|0", name, mac, pci)
}

// bondLine builds one BOND| line: BOND|name|slaves|master
func bondLine(name, slaves, master string) string {
	return fmt.Sprintf("BOND|%s|%s|%s", name, slaves, master)
}

// discoverStub answers every remote command discovery issues for one machine.
type discoverStub struct {
	routeAndAddr string
	showGIDs     string
	nicFacts     string
}

func (s discoverStub) runner(_ spec.CheckConfig, _ Target, command string) (string, error) {
	switch {
	case strings.Contains(command, "--ADDR--"):
		return s.routeAndAddr, nil
	case strings.TrimSpace(command) == "show_gids":
		return s.showGIDs, nil
	case strings.Contains(command, "NIC|%s"):
		return s.nicFacts, nil
	default:
		return "", fmt.Errorf("unexpected command: %s", command)
	}
}

func readInventoryMap(t *testing.T, path string) (map[string]int, map[string]string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("inventory has no data row:\n%s", data)
	}
	header := strings.Split(lines[0], ",")
	row := strings.Split(lines[1], ",")
	index := map[string]int{}
	for idx, name := range header {
		index[name] = idx
	}
	values := map[string]string{}
	for idx, name := range header {
		if idx < len(row) {
			values[name] = row[idx]
		}
	}
	return index, values
}

// A bond machine must record BOTH member interfaces with their OWN MACs (never
// the bond device MAC), mgmt_mode=bond, and mgmt_target_name = the real bond
// device name. The member order must be stable across two runs.
func TestDiscoverRecordsBondMembersAndMode(t *testing.T) {
	stub := discoverStub{
		routeAndAddr: strings.Join([]string{
			"default via 10.61.10.1 dev bond0 proto static metric 100",
			"--ADDR--",
			"2: bond0    inet 10.61.10.41/24 brd 10.61.10.255 scope global bond0",
		}, "\n"),
		showGIDs: "DEV PORT INDEX GID IPv4 VER DEV\nmlx5_4 1 2 gid 25.16.1.2 v1 ens13f0np0\n",
		nicFacts: strings.Join([]string{
			nicLine("bond0", "aa:bb:cc:dd:ee:00", ""),
			nicLine("ens11f0np0", "aa:bb:cc:dd:ee:01", "0000:20:00.0"),
			nicLine("ens11f1np1", "aa:bb:cc:dd:ee:02", "0000:20:00.1"),
			bondLine("bond0", "ens11f0np0 ens11f1np1", ""),
			bondLine("ens11f0np0", "", "bond0"),
			bondLine("ens11f1np1", "", "bond0"),
		}, "\n"),
	}

	var order []string
	for run := 0; run < 2; run++ {
		var output strings.Builder
		target := Target{Input: "node1", Name: "node1", Address: "10.61.10.41"}
		updated, err := autoDiscoverNetworkTargets(DiscoverOptions{
			DryRun: true, Output: &output, CommandRunner: stub.runner,
		}, []Target{target})
		if err != nil {
			t.Fatalf("run %d: auto discover: %v\n%s", run, err, output.String())
		}
		got := updated[0]
		if got.ManagementMode != spec.MgmtModeBond {
			t.Fatalf("run %d: mgmt_mode = %q, want bond", run, got.ManagementMode)
		}
		if got.ManagementTargetName != "bond0" {
			t.Fatalf("run %d: mgmt_target_name = %q, want bond0", run, got.ManagementTargetName)
		}
		if got.ManagementIface1 != "ens11f0np0" || got.ManagementIface2 != "ens11f1np1" {
			t.Fatalf("run %d: members = %q/%q, want ens11f0np0/ens11f1np1", run, got.ManagementIface1, got.ManagementIface2)
		}
		if got.ManagementMAC1 != "aa:bb:cc:dd:ee:01" || got.ManagementMAC2 != "aa:bb:cc:dd:ee:02" {
			t.Fatalf("run %d: member MACs = %q/%q; the bond device MAC must never be recorded", run, got.ManagementMAC1, got.ManagementMAC2)
		}
		if got.ManagementMAC1 == "aa:bb:cc:dd:ee:00" || got.ManagementMAC2 == "aa:bb:cc:dd:ee:00" {
			t.Fatalf("run %d: bond device MAC leaked into a member slot", run)
		}
		// Prefix/gateway detection must keep working in bond mode.
		if got.ManagementPrefix != 24 || got.ManagementGateway != "10.61.10.1" {
			t.Fatalf("run %d: prefix/gateway = %d/%q, want 24/10.61.10.1", run, got.ManagementPrefix, got.ManagementGateway)
		}
		order = append(order, got.ManagementIface1+"|"+got.ManagementIface2)
	}
	if order[0] != order[1] {
		t.Fatalf("member order flipped between runs: %v", order)
	}
}

// The bond record must survive write-back into the inventory.
func TestDiscoverWritesBondColumnsToInventory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.csv")
	if err := os.WriteFile(path, []byte("hostname,mgmt_ip\nnode1,10.61.10.41\n"), 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	targets := []Target{{
		Input:                      "node1",
		Name:                       "node1",
		Address:                    "10.61.10.41",
		ManagementPrefix:           24,
		ManagementGateway:          "10.61.10.1",
		ManagementMode:             spec.MgmtModeBond,
		ManagementTargetName:       "bond0",
		ManagementIface1:           "ens11f0np0",
		ManagementMAC1:             "aa:bb:cc:dd:ee:01",
		ManagementIface2:           "ens11f1np1",
		ManagementMAC2:             "aa:bb:cc:dd:ee:02",
		ManagementTopologyObserved: true,
	}}
	if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
		t.Fatalf("update inventory: %v", err)
	}
	index, values := readInventoryMap(t, path)
	for _, key := range []string{"mgmt_mode", "mgmt_target_name", "mgmt_iface1", "mgmt_mac1", "mgmt_iface2", "mgmt_mac2"} {
		if _, ok := index[key]; !ok {
			t.Fatalf("missing %s column:\n%#v", key, index)
		}
	}
	want := map[string]string{
		"mgmt_mode":        "bond",
		"mgmt_target_name": "bond0",
		"mgmt_iface1":      "ens11f0np0",
		"mgmt_mac1":        "aa:bb:cc:dd:ee:01",
		"mgmt_iface2":      "ens11f1np1",
		"mgmt_mac2":        "aa:bb:cc:dd:ee:02",
		"mgmt_prefix":      "24",
		"mgmt_gateway":     "10.61.10.1",
	}
	for key, expected := range want {
		if values[key] != expected {
			t.Fatalf("%s = %q, want %q", key, values[key], expected)
		}
	}
}

// A single management NIC records itself as mgmt_iface1, mode=single, and
// mgmt_target_name equal to that same interface.
func TestDiscoverRecordsSingleManagementNIC(t *testing.T) {
	stub := discoverStub{
		routeAndAddr: strings.Join([]string{
			"default via 10.208.14.1 dev xgbe0 proto static metric 100",
			"--ADDR--",
			"2: xgbe0    inet 10.208.14.100/26 brd 10.208.14.127 scope global xgbe0",
		}, "\n"),
		showGIDs: "DEV PORT INDEX GID IPv4 VER DEV\nmlx5_0 1 2 gid 25.16.1.2 v1 xgbe1\n",
		nicFacts: strings.Join([]string{
			nicLine("xgbe0", "aa:bb:cc:dd:ee:10", "0000:20:00.0"),
			nicLine("xgbe1", "aa:bb:cc:dd:ee:11", "0000:20:00.1"),
		}, "\n"),
	}
	var output strings.Builder
	updated, err := autoDiscoverNetworkTargets(DiscoverOptions{
		DryRun: true, Output: &output, CommandRunner: stub.runner,
	}, []Target{{Input: "node1", Name: "node1", Address: "10.208.14.100"}})
	if err != nil {
		t.Fatalf("auto discover: %v\n%s", err, output.String())
	}
	got := updated[0]
	if got.ManagementMode != spec.MgmtModeSingle {
		t.Fatalf("mgmt_mode = %q, want single", got.ManagementMode)
	}
	if got.ManagementTargetName != "xgbe0" || got.ManagementIface1 != "xgbe0" {
		t.Fatalf("target name / iface1 = %q / %q, want xgbe0 / xgbe0", got.ManagementTargetName, got.ManagementIface1)
	}
	if got.ManagementMAC1 != "aa:bb:cc:dd:ee:10" {
		t.Fatalf("mgmt_mac1 = %q", got.ManagementMAC1)
	}
	if got.ManagementIface2 != "" || got.ManagementMAC2 != "" {
		t.Fatalf("a single NIC must not record a second slot: %q/%q", got.ManagementIface2, got.ManagementMAC2)
	}
	if got.ManagementPrefix != 26 || got.ManagementGateway != "10.208.14.1" {
		t.Fatalf("prefix/gateway = %d/%q, want 26/10.208.14.1", got.ManagementPrefix, got.ManagementGateway)
	}
	if len(got.ManagementNotices) != 0 {
		t.Fatalf("an unaddressed second NIC must not raise a notice: %#v", got.ManagementNotices)
	}
}

// Two management-capable NICs, only ONE enabled/used as management: record only
// the enabled one, mode=single, and do NOT record the unused one.
func TestDiscoverRecordsOnlyEnabledManagementNICOfTwo(t *testing.T) {
	stub := discoverStub{
		routeAndAddr: strings.Join([]string{
			"default via 10.208.14.1 dev xgbe0 proto static metric 100",
			"--ADDR--",
			"2: xgbe0    inet 10.208.14.100/26 brd 10.208.14.127 scope global xgbe0",
		}, "\n"),
		showGIDs: "DEV PORT INDEX GID IPv4 VER DEV\nmlx5_0 1 2 gid 25.16.1.2 v1 xgbe2\n",
		nicFacts: strings.Join([]string{
			nicLine("xgbe0", "aa:bb:cc:dd:ee:10", "0000:20:00.0"),
			// Present and management-capable, but down and carrying no address.
			"NIC|xgbe1|aa:bb:cc:dd:ee:11|0000:20:00.1|mlx5_core|0x15b3|0x1017||100000|1500|0|down|p0|0",
			nicLine("xgbe2", "aa:bb:cc:dd:ee:12", "0000:20:00.2"),
		}, "\n"),
	}
	var output strings.Builder
	updated, err := autoDiscoverNetworkTargets(DiscoverOptions{
		DryRun: true, Output: &output, CommandRunner: stub.runner,
	}, []Target{{Input: "node1", Name: "node1", Address: "10.208.14.100"}})
	if err != nil {
		t.Fatalf("auto discover: %v\n%s", err, output.String())
	}
	got := updated[0]
	if got.ManagementMode != spec.MgmtModeSingle {
		t.Fatalf("mgmt_mode = %q, want single", got.ManagementMode)
	}
	if got.ManagementIface1 != "xgbe0" || got.ManagementTargetName != "xgbe0" {
		t.Fatalf("recorded %q/%q, want xgbe0", got.ManagementIface1, got.ManagementTargetName)
	}
	if got.ManagementIface2 != "" || got.ManagementMAC2 != "" {
		t.Fatalf("the unused NIC must not be recorded: %q/%q", got.ManagementIface2, got.ManagementMAC2)
	}
	if strings.Contains(output.String(), "xgbe1") && strings.Contains(output.String(), "NOT recorded") {
		t.Fatalf("an unaddressed NIC must not raise an unrecorded-NIC notice:\n%s", output.String())
	}
}

// Two management NICs that BOTH carry addresses on different subnets: record
// everything else normally but only ONE interface as management, mode=single,
// and emit a prominent warning naming the other.
func TestDiscoverRecordsOneInterfaceAndWarnsAboutOtherAddressedNIC(t *testing.T) {
	stub := discoverStub{
		routeAndAddr: strings.Join([]string{
			"default via 10.208.14.1 dev xgbe0 proto static metric 100",
			"--ADDR--",
			"2: xgbe0    inet 10.208.14.100/26 brd 10.208.14.127 scope global xgbe0",
			"3: xgbe1    inet 10.208.15.100/26 brd 10.208.15.127 scope global xgbe1",
		}, "\n"),
		showGIDs: "DEV PORT INDEX GID IPv4 VER DEV\nmlx5_0 1 2 gid 25.16.1.2 v1 xgbe2\n",
		nicFacts: strings.Join([]string{
			nicLine("xgbe0", "aa:bb:cc:dd:ee:10", "0000:20:00.0"),
			nicLine("xgbe1", "aa:bb:cc:dd:ee:11", "0000:20:00.1"),
			nicLine("xgbe2", "aa:bb:cc:dd:ee:12", "0000:20:00.2"),
		}, "\n"),
	}
	var output strings.Builder
	updated, err := autoDiscoverNetworkTargets(DiscoverOptions{
		DryRun: true, Output: &output, CommandRunner: stub.runner,
	}, []Target{{Input: "node1", Name: "node1", Address: "10.208.14.100"}})
	if err != nil {
		t.Fatalf("auto discover: %v\n%s", err, output.String())
	}
	got := updated[0]
	if got.ManagementMode != spec.MgmtModeSingle {
		t.Fatalf("two addressed NICs are NOT a bond; mgmt_mode = %q, want single", got.ManagementMode)
	}
	if got.ManagementIface1 != "xgbe0" {
		t.Fatalf("mgmt_iface1 = %q, want xgbe0", got.ManagementIface1)
	}
	if got.ManagementIface2 != "" || got.ManagementMAC2 != "" {
		t.Fatalf("the second addressed NIC must not be recorded: %q/%q", got.ManagementIface2, got.ManagementMAC2)
	}
	if len(got.ManagementNotices) != 1 {
		t.Fatalf("expected exactly one unrecorded-NIC notice, got %#v", got.ManagementNotices)
	}
	notice := got.ManagementNotices[0]
	if notice.SkippedIface != "xgbe1" || notice.SkippedIP != "10.208.15.100" || notice.SkippedPrefix != 26 {
		t.Fatalf("notice must name the other addressed NIC with its IP/subnet: %#v", notice)
	}
	if notice.RecordedIface != "xgbe0" {
		t.Fatalf("notice must name the recorded interface: %#v", notice)
	}

	text := output.String()
	// Prominent banner, not a routine WARN line: a boxed block naming the
	// non-recorded interface, its IP and subnet, and requiring review.
	for _, want := range []string{
		"ATTENTION - OPERATOR REVIEW REQUIRED: UNRECORDED MANAGEMENT NIC",
		"==========",
		"host:                node1",
		"recorded management: xgbe0 (10.208.14.100)",
		"NOT recorded:        xgbe1 (10.208.15.100/26)",
		"deliberately NOT written into the inventory",
		"advisory and does not fail the run",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("banner missing %q:\n%s", want, text)
		}
	}
	// Printed inline AND in the end-of-run summary.
	if count := strings.Count(text, "UNRECORDED MANAGEMENT NIC"); count < 2 {
		t.Fatalf("banner must appear inline and in the end-of-run summary, got %d occurrence(s):\n%s", count, text)
	}
	if !strings.Contains(text, "DISCOVER SUMMARY: 1 UNRECORDED MANAGEMENT NIC(S)") {
		t.Fatalf("missing end-of-run summary banner:\n%s", text)
	}
	// --yes must not suppress it and must not fail the run.
	if strings.Contains(text, "cannot accept an uncertain mapping") {
		t.Fatalf("an unrecorded addressed NIC is advisory, it must not block --yes:\n%s", text)
	}
}

// The rule-4 warning must not invent a new inventory column for the other NIC.
func TestRule4WarningAddsNoNewColumn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.csv")
	if err := os.WriteFile(path, []byte("hostname,mgmt_ip\nnode1,10.208.14.100\n"), 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	targets := []Target{{
		Input:                      "node1",
		Name:                       "node1",
		Address:                    "10.208.14.100",
		ManagementMode:             spec.MgmtModeSingle,
		ManagementTargetName:       "xgbe0",
		ManagementIface1:           "xgbe0",
		ManagementMAC1:             "aa:bb:cc:dd:ee:10",
		ManagementTopologyObserved: true,
		ManagementNotices: []ManagementTopologyNotice{{
			Host: "node1", RecordedIface: "xgbe0", RecordedIP: "10.208.14.100",
			SkippedIface: "xgbe1", SkippedIP: "10.208.15.100", SkippedPrefix: 26,
		}},
	}}
	if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
		t.Fatalf("update inventory: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	header := strings.Split(strings.Split(string(data), "\n")[0], ",")
	allowed := map[string]bool{
		"hostname": true, "mgmt_ip": true,
		// Standard inventory schema columns only.
		"mgmt_mode": true, "mgmt_target_name": true,
		"mgmt_iface1": true, "mgmt_mac1": true,
		"mgmt_iface2": true, "mgmt_mac2": true,
		"mgmt_prefix": true, "mgmt_gateway": true,
	}
	for _, column := range header {
		if !allowed[column] && !strings.HasPrefix(column, "rdma") {
			t.Fatalf("write-back invented a non-schema column %q; header=%v", column, header)
		}
	}
	if strings.Contains(string(data), "xgbe1") || strings.Contains(string(data), "10.208.15.100") {
		t.Fatalf("the unrecorded NIC must never reach the inventory:\n%s", data)
	}
}

// Observed single mode must CLEAR a pre-existing mgmt_iface2/mgmt_mac2 pair.
// A stale bond pair would make spec.ResolveMachine reject the row or derive the
// wrong mode.
func TestObservedSingleClearsStaleBondPair(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.csv")
	content := "hostname,mgmt_ip,mgmt_mode,mgmt_target_name,mgmt_iface1,mgmt_mac1,mgmt_iface2,mgmt_mac2\n" +
		"node1,10.208.14.100,bond,bond0,old0,aa:bb:cc:dd:ee:01,old1,aa:bb:cc:dd:ee:02\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	targets := []Target{{
		Input:                      "node1",
		Name:                       "node1",
		Address:                    "10.208.14.100",
		ManagementMode:             spec.MgmtModeSingle,
		ManagementTargetName:       "xgbe0",
		ManagementIface1:           "xgbe0",
		ManagementMAC1:             "aa:bb:cc:dd:ee:10",
		ManagementTopologyObserved: true,
	}}
	if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
		t.Fatalf("update inventory: %v", err)
	}
	_, values := readInventoryMap(t, path)
	if values["mgmt_mode"] != "single" {
		t.Fatalf("mgmt_mode = %q, want single", values["mgmt_mode"])
	}
	if values["mgmt_target_name"] != "xgbe0" {
		t.Fatalf("mgmt_target_name = %q, want xgbe0", values["mgmt_target_name"])
	}
	if values["mgmt_iface1"] != "xgbe0" || values["mgmt_mac1"] != "aa:bb:cc:dd:ee:10" {
		t.Fatalf("slot 1 = %q/%q", values["mgmt_iface1"], values["mgmt_mac1"])
	}
	if values["mgmt_iface2"] != "" || values["mgmt_mac2"] != "" {
		t.Fatalf("a stale bond pair must be cleared, got %q/%q", values["mgmt_iface2"], values["mgmt_mac2"])
	}
}

// An unobserved topology must preserve the planned inventory untouched.
func TestUnobservedTopologyPreservesPlan(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.csv")
	content := "hostname,mgmt_ip,mgmt_mode,mgmt_target_name,mgmt_iface1,mgmt_mac1,mgmt_iface2,mgmt_mac2\n" +
		"node1,10.208.14.100,bond,bond0,old0,aa:bb:cc:dd:ee:01,old1,aa:bb:cc:dd:ee:02\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	targets := []Target{{Input: "node1", Name: "node1", Address: "10.208.14.100"}}
	if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
		t.Fatalf("update inventory: %v", err)
	}
	_, values := readInventoryMap(t, path)
	if values["mgmt_mode"] != "bond" || values["mgmt_iface2"] != "old1" || values["mgmt_mac2"] != "aa:bb:cc:dd:ee:02" {
		t.Fatalf("an unobserved topology must preserve the plan, got %#v", values)
	}
}

// A header discover cannot enrich must keep its original shape.
func TestNoManagementTopologyKeepsOriginalHeader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.csv")
	if err := os.WriteFile(path, []byte("hostname,mgmt_ip\nnode1,10.208.14.100\n"), 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	targets := []Target{{
		Input: "node1", Name: "node1", Address: "10.208.14.100",
		RDMA: []spec.RDMARecord{{Name: "xgbe1", IP: "25.16.1.2"}},
	}}
	if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
		t.Fatalf("update inventory: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	for _, forbidden := range []string{"mgmt_mode", "mgmt_target_name", "mgmt_iface2", "mgmt_mac2"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("column %s must not be added without an observed topology:\n%s", forbidden, data)
		}
	}
}

// A bond machine with an unambiguous topology must be accepted under --yes.
func TestBondMachineAcceptedUnderAssumeYes(t *testing.T) {
	stub := discoverStub{
		routeAndAddr: strings.Join([]string{
			"default via 10.61.10.1 dev bond0 proto static metric 100",
			"--ADDR--",
			"2: bond0    inet 10.61.10.41/24 brd 10.61.10.255 scope global bond0",
		}, "\n"),
		showGIDs: "DEV PORT INDEX GID IPv4 VER DEV\nmlx5_4 1 2 gid 25.16.1.2 v1 ens13f0np0\n",
		nicFacts: strings.Join([]string{
			nicLine("bond0", "aa:bb:cc:dd:ee:00", ""),
			nicLine("ens11f0np0", "aa:bb:cc:dd:ee:01", "0000:20:00.0"),
			nicLine("ens11f1np1", "aa:bb:cc:dd:ee:02", "0000:20:00.1"),
			nicLine("ens13f0np0", "aa:bb:cc:dd:ee:03", "0000:21:00.0"),
			bondLine("bond0", "ens11f0np0 ens11f1np1", ""),
			bondLine("ens11f0np0", "", "bond0"),
			bondLine("ens11f1np1", "", "bond0"),
		}, "\n"),
	}
	var output strings.Builder
	updated, err := autoDiscoverNetworkTargets(DiscoverOptions{
		DryRun: true, Confirm: false, Output: &output, CommandRunner: stub.runner,
	}, []Target{{Input: "node1", Name: "node1", Address: "10.61.10.41"}})
	if err != nil {
		t.Fatalf("a bond machine with an unambiguous topology must not be rejected under --yes: %v\n%s", err, output.String())
	}
	if updated[0].ManagementMode != spec.MgmtModeBond {
		t.Fatalf("mgmt_mode = %q, want bond", updated[0].ManagementMode)
	}
}

// An ambiguous topology must still be rejected under --yes.
func TestAmbiguousTopologyRejectedUnderAssumeYes(t *testing.T) {
	stub := discoverStub{
		routeAndAddr: strings.Join([]string{
			"default via 10.61.10.1 dev bond0 proto static metric 100",
			"--ADDR--",
			"2: bond0    inet 10.61.10.41/24 brd 10.61.10.255 scope global bond0",
		}, "\n"),
		showGIDs: "DEV PORT INDEX GID IPv4 VER DEV\nmlx5_4 1 2 gid 25.16.1.2 v1 ens13f0np0\n",
		nicFacts: strings.Join([]string{
			nicLine("bond0", "aa:bb:cc:dd:ee:00", ""),
			nicLine("ens11f0np0", "aa:bb:cc:dd:ee:01", "0000:20:00.0"),
			nicLine("ens13f0np0", "aa:bb:cc:dd:ee:03", "0000:21:00.0"),
			// A three-member bond cannot be recorded as a two-slot inventory row.
			bondLine("bond0", "ens11f0np0 ens11f1np1 ens11f2np2", ""),
		}, "\n"),
	}
	var output strings.Builder
	_, err := autoDiscoverNetworkTargets(DiscoverOptions{
		DryRun: true, Confirm: false, Output: &output, CommandRunner: stub.runner,
	}, []Target{{Input: "node1", Name: "node1", Address: "10.61.10.41"}})
	if err == nil {
		t.Fatalf("an ambiguous topology must be rejected under --yes:\n%s", output.String())
	}
	if !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("rejection must explain the ambiguity and name --yes, got %v", err)
	}
}

// A member interface selected as management while the address lives on the bond
// would record half a bond; that must be refused rather than guessed.
func TestBondMemberAsManagementDeviceIsAmbiguous(t *testing.T) {
	target := Target{
		Name:            "node1",
		ManagementIface: "ens11f0np0",
		Management:      []discoveredIPv4Address{{Iface: "ens11f0np0", IP: "10.61.10.41", Prefix: 24}},
	}
	topology := &managementTopologyFacts{
		SlavesByBond:  map[string][]string{"bond0": {"ens11f0np0", "ens11f1np1"}},
		MasterByIface: map[string]string{"ens11f0np0": "bond0"},
		MACByIface:    map[string]string{"ens11f0np0": "aa:bb:cc:dd:ee:01"},
		PCIByIface:    map[string]string{},
	}
	resolveManagementTopology(&target, topology)
	if !target.ManagementTopologyAmbiguous {
		t.Fatalf("a bond member selected as the management device must be ambiguous: %#v", target)
	}
	if target.ManagementTopologyObserved {
		t.Fatalf("an ambiguous topology must not be marked observed")
	}
}

// The remote command must read the sysfs bond topology in the SAME round trip.
func TestNICFactCommandReadsBondTopologyInOneRoundTrip(t *testing.T) {
	command := nicFactDiscoveryCommand()
	for _, want := range []string{`/sys/class/net/*`, `bonding/slaves`, `bonding`, `master`, `BOND|%s`} {
		if !strings.Contains(command, want) {
			t.Fatalf("NIC fact command must read %q in the same round trip:\n%s", want, command)
		}
	}
}

// The recorded management topology must be accepted by the same resolver that
// plan and apply use. This drives spec.ResolveMachine and the strict inventory
// validation on the record discovery would write, so an invariant that only
// holds inside the checker cannot pass.
func TestRecordedTopologyIsResolveMachineConsistent(t *testing.T) {
	cases := []struct {
		name   string
		target Target
	}{
		{
			name: "bond",
			target: Target{
				ManagementMode: spec.MgmtModeBond, ManagementTargetName: "bond0",
				ManagementIface1: "ens11f0np0", ManagementMAC1: "aa:bb:cc:dd:ee:01",
				ManagementIface2: "ens11f1np1", ManagementMAC2: "aa:bb:cc:dd:ee:02",
			},
		},
		{
			name: "single",
			target: Target{
				ManagementMode: spec.MgmtModeSingle, ManagementTargetName: "xgbe0",
				ManagementIface1: "xgbe0", ManagementMAC1: "aa:bb:cc:dd:ee:01",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := recordedManagementRecord(t, tc.target)

			bundle := spec.Bundle{}
			bundle.ApplyDefaults()
			machine, err := spec.ResolveMachine(bundle, record, nil)
			if err != nil {
				t.Fatalf("recorded topology must resolve: %v", err)
			}
			if machine.MgmtMode != tc.target.ManagementMode {
				t.Fatalf("resolved mgmt_mode = %q, want %q", machine.MgmtMode, tc.target.ManagementMode)
			}
			if machine.MgmtTargetName != tc.target.ManagementTargetName {
				t.Fatalf("resolved mgmt_target_name = %q, want %q", machine.MgmtTargetName, tc.target.ManagementTargetName)
			}
			wantIfaces := []string{tc.target.ManagementIface1}
			if tc.target.ManagementIface2 != "" {
				wantIfaces = append(wantIfaces, tc.target.ManagementIface2)
			}
			if strings.Join(machine.MgmtIfaces, ",") != strings.Join(wantIfaces, ",") {
				t.Fatalf("resolved members = %v, want %v", machine.MgmtIfaces, wantIfaces)
			}
			if err := inventory.ValidateRecords(bundle, []spec.MachineRecord{record}); err != nil {
				t.Fatalf("recorded row must pass strict validation: %v", err)
			}
		})
	}
}

// recordedManagementRecord builds the inventory row discovery writes for a
// management topology, with a complete plan so strict validation is exercised.
func recordedManagementRecord(t *testing.T, target Target) spec.MachineRecord {
	t.Helper()
	return spec.MachineRecord{
		Hostname:       "node1",
		FromInventory:  true,
		MgmtMode:       target.ManagementMode,
		MgmtTargetName: target.ManagementTargetName,
		MgmtIP:         "10.61.10.41",
		MgmtPrefix:     "24",
		MgmtGateway:    "10.61.10.1",
		MgmtIface1:     target.ManagementIface1,
		MgmtMAC1:       target.ManagementMAC1,
		MgmtIface2:     target.ManagementIface2,
		MgmtMAC2:       target.ManagementMAC2,
	}
}
