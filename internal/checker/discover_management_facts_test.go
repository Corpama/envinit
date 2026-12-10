package checker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"envinit/internal/spec"
)

// The default route's next hop must be attributed to the interface that
// carries that route, never to another interface.
func TestParseManagementIPCandidatesCapturesDefaultRouteGateway(t *testing.T) {
	output := strings.Join([]string{
		"default via 10.208.14.1 dev xgbe0 proto static metric 100",
		"--ADDR--",
		"2: xgbe0    inet 10.208.14.100/26 brd 10.208.14.127 scope global xgbe0",
		"3: xgbe1    inet 25.16.1.2/28 brd 25.16.1.15 scope global xgbe1",
	}, "\n")

	addrs := parseManagementIPCandidates(output)
	byIface := map[string]discoveredIPv4Address{}
	for _, addr := range addrs {
		byIface[addr.Iface] = addr
	}

	mgmt, ok := byIface["xgbe0"]
	if !ok {
		t.Fatalf("expected xgbe0 in candidates, got %#v", addrs)
	}
	if mgmt.Prefix != 26 {
		t.Fatalf("expected the observed prefix 26, got %d", mgmt.Prefix)
	}
	if mgmt.Gateway != "10.208.14.1" {
		t.Fatalf("expected the default-route gateway 10.208.14.1, got %q", mgmt.Gateway)
	}

	rdma, ok := byIface["xgbe1"]
	if !ok {
		t.Fatalf("expected xgbe1 in candidates, got %#v", addrs)
	}
	if rdma.Prefix != 28 {
		t.Fatalf("expected prefix 28 for xgbe1, got %d", rdma.Prefix)
	}
	if rdma.Gateway != "" {
		t.Fatalf("an interface without the default route must not receive a gateway, got %q", rdma.Gateway)
	}
}

// A management gateway is only accepted for the interface that actually carries
// the default route; nothing is invented otherwise.
func TestApplyManagementFactsOnlyFromSelectedInterface(t *testing.T) {
	target := Target{
		ManagementIface: "xgbe0",
		Management: []discoveredIPv4Address{
			{Iface: "xgbe0", IP: "10.208.14.100", Prefix: 26, Gateway: "10.208.14.1"},
			{Iface: "xgbe1", IP: "25.16.1.2", Prefix: 28, Gateway: "25.16.1.1"},
		},
	}
	applyManagementFacts(&target)
	if target.ManagementPrefix != 26 {
		t.Fatalf("expected prefix 26, got %d", target.ManagementPrefix)
	}
	if target.ManagementGateway != "10.208.14.1" {
		t.Fatalf("expected gateway 10.208.14.1, got %q", target.ManagementGateway)
	}

	// Selecting an interface that carries no default route must yield no
	// gateway rather than borrowing another interface's.
	other := Target{
		ManagementIface: "xgbe1",
		Management: []discoveredIPv4Address{
			{Iface: "xgbe0", IP: "10.208.14.100", Prefix: 26, Gateway: "10.208.14.1"},
			{Iface: "xgbe1", IP: "25.16.1.2", Prefix: 28},
		},
	}
	applyManagementFacts(&other)
	if other.ManagementGateway != "" {
		t.Fatalf("must not borrow another interface's gateway, got %q", other.ManagementGateway)
	}
	if other.ManagementPrefix != 28 {
		t.Fatalf("expected the selected interface's prefix 28, got %d", other.ManagementPrefix)
	}
}

// An observed fact overwrites the planned value; an unobserved fact leaves it
// alone so a human-confirmed plan is never blanked.
func TestWriteBackManagementFactsOverwriteAndPreserve(t *testing.T) {
	t.Run("observed facts overwrite", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "inventory.csv")
		content := "hostname,mgmt_ip,mgmt_prefix,mgmt_gateway\nnode1,10.208.14.100,24,10.208.14.254\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write inventory: %v", err)
		}
		targets := []Target{{
			Input:             "node1",
			Name:              "node1",
			Address:           "10.208.14.100",
			ManagementIface:   "xgbe0",
			ManagementPrefix:  26,
			ManagementGateway: "10.208.14.1",
		}}
		if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
			t.Fatalf("update inventory: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read inventory: %v", err)
		}
		got := string(data)
		if !strings.Contains(got, "node1,10.208.14.100,26,10.208.14.1") {
			t.Fatalf("expected observed prefix/gateway to overwrite the plan, got:\n%s", got)
		}
	})

	t.Run("unobserved facts preserve the plan", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "inventory.csv")
		content := "hostname,mgmt_ip,mgmt_prefix,mgmt_gateway\nnode1,10.208.14.100,24,10.208.14.254\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write inventory: %v", err)
		}
		targets := []Target{{
			Input:           "node1",
			Name:            "node1",
			Address:         "10.208.14.100",
			ManagementIface: "xgbe0",
		}}
		if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
			t.Fatalf("update inventory: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read inventory: %v", err)
		}
		got := string(data)
		if !strings.Contains(got, "node1,10.208.14.100,24,10.208.14.254") {
			t.Fatalf("an unobserved fact must never blank a planned value, got:\n%s", got)
		}
	})

	t.Run("columns are added when facts are observed", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "inventory.csv")
		content := "hostname,mgmt_ip\nnode1,10.208.14.100\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write inventory: %v", err)
		}
		targets := []Target{{
			Input:             "node1",
			Name:              "node1",
			Address:           "10.208.14.100",
			ManagementIface:   "xgbe0",
			ManagementPrefix:  26,
			ManagementGateway: "10.208.14.1",
		}}
		if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
			t.Fatalf("update inventory: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read inventory: %v", err)
		}
		got := string(data)
		if !strings.Contains(got, "mgmt_prefix") || !strings.Contains(got, "mgmt_gateway") {
			t.Fatalf("expected the management fact columns to be added, got:\n%s", got)
		}
		if !strings.Contains(got, "node1,10.208.14.100,26,10.208.14.1") {
			t.Fatalf("expected the observed facts to be written, got:\n%s", got)
		}
	})
}

// An inventory discover cannot enrich must keep its original shape.
func TestWriteBackWithoutManagementFactsKeepsHeader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.csv")
	content := "hostname,mgmt_ip\nnode1,10.208.14.100\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	targets := []Target{{
		Input:   "node1",
		Name:    "node1",
		Address: "10.208.14.100",
		RDMA:    []spec.RDMARecord{{Name: "xgbe1", IP: "25.16.1.2"}},
	}}
	if err := updateDelimitedInventoryRDMA(path, targets); err != nil {
		t.Fatalf("update inventory: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	got := string(data)
	if strings.Contains(got, "mgmt_prefix") || strings.Contains(got, "mgmt_gateway") {
		t.Fatalf("columns must not be added without an observed fact, got:\n%s", got)
	}
}
