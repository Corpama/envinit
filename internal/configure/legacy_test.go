package configure

import (
	"encoding/json"
	"strings"
	"testing"

	"envinit/internal/inventory"
)

func TestDetectLegacyMigrationListsRenamesAndLostDerivations(t *testing.T) {
	source, err := inventory.ParseTemplate([]byte("host_id,mgmt_ip,rdma1_ip,rdma2_ip,rdma2_name\na,10.0.0.2,172.18.0.2,172.18.0.3,\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !source.Legacy {
		t.Fatal("a host_id inventory must be detected as legacy")
	}
	final, err := inventory.ParseTemplate(source.CSV())
	if err != nil {
		t.Fatal(err)
	}
	if final.Legacy {
		t.Fatal("the rewritten table must not look legacy")
	}
	migration := DetectLegacyMigration(source.Legacy, final)
	if migration.Empty() {
		t.Fatal("expected a migration impact")
	}
	joined := strings.Join(migration.RenamedNICs, "\n")
	if !strings.Contains(joined, "rdma1: rdma1 -> xgbe0") || !strings.Contains(joined, "rdma2: rdma2 -> xgbe1") {
		t.Fatalf("renamed NICs are missing:\n%s", joined)
	}
	lost := strings.Join(migration.LostDerivations, "\n")
	for _, want := range []string{"rdma1_prefix", "rdma1_gateway", "rdma2_prefix", "rdma2_gateway"} {
		if !strings.Contains(lost, want) {
			t.Fatalf("%s is missing from the lost derivations:\n%s", want, lost)
		}
	}
	if !strings.Contains(migration.Describe(), "host_id -> hostname") {
		t.Fatalf("the header change must be announced: %s", migration.Describe())
	}
}

func TestDetectLegacyMigrationIgnoresModernInventory(t *testing.T) {
	table, err := inventory.ParseTemplate([]byte("hostname,mgmt_ip,rdma1_ip\na,10.0.0.2,172.18.0.2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if migration := DetectLegacyMigration(table.Legacy, table); !migration.Empty() {
		t.Fatalf("a modern inventory must not report a migration: %#v", migration)
	}
}

func TestExplicitBundleKeepsLegacyFieldsAndSkipsDefaults(t *testing.T) {
	data := []byte(`{"platform":{"os_family":"ubuntu"},"defaults":{"rdma_interfaces":[{"name":"rdma1"}],"mgmt_prefix":24}}`)
	table, err := inventory.ParseTemplate([]byte("hostname,mgmt_ip\na,10.0.0.2\n"))
	if err != nil {
		t.Fatal(err)
	}
	template, err := PrepareTemplate(data, table)
	if err != nil {
		t.Fatal(err)
	}
	var explicit map[string]any
	if err := json.Unmarshal(template.ExplicitBundleJSON, &explicit); err != nil {
		t.Fatal(err)
	}
	defaults, _ := explicit["defaults"].(map[string]any)
	if defaults == nil {
		t.Fatalf("defaults are missing: %s", template.ExplicitBundleJSON)
	}
	if _, ok := defaults["rdma_interfaces"]; !ok {
		t.Fatalf("legacy compatibility fields must survive a save: %s", template.ExplicitBundleJSON)
	}
	for _, key := range []string{"backup_root", "mgmt_mtu", "rdma_mtu", "route_priority"} {
		if _, ok := defaults[key]; ok {
			t.Fatalf("default %s must not be frozen into the project: %s", key, template.ExplicitBundleJSON)
		}
	}
	post, _ := explicit["post_power_action"].(map[string]any)
	if post == nil || post["action"] != "none" {
		t.Fatalf("an absent power action must be materialized as none: %s", template.ExplicitBundleJSON)
	}
	// The fully defaulted form is still produced for validation and reporting.
	if !strings.Contains(string(template.BundleJSON), "backup_root") {
		t.Fatalf("the defaulted bundle is expected to carry defaults: %s", template.BundleJSON)
	}
}
