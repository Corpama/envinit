package configure

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"envinit/internal/inventory"
)

// LegacyMigration describes what saving a deprecated host_id inventory changes
// on the target machines. The deployment loader treats a legacy row differently:
// it names RDMA interfaces rdma1..rdmaN and fills a missing prefix or gateway on
// its own. Once the table is written with the modern hostname header those
// derivations no longer apply, so the operator has to see the exact list before
// the save happens.
type LegacyMigration struct {
	Legacy bool
	// Header is the column rename that marks the schema change.
	Header string
	// RenamedNICs lists every interface whose effective name changes.
	RenamedNICs []string
	// LostDerivations lists the fields that used to be filled automatically and
	// are empty in the saved table.
	LostDerivations []string
}

// Empty reports whether saving changes nothing the operator could notice.
func (m LegacyMigration) Empty() bool {
	return !m.Legacy || (len(m.RenamedNICs) == 0 && len(m.LostDerivations) == 0)
}

// Describe renders the migration for the confirmation prompt.
func (m LegacyMigration) Describe() string {
	var out strings.Builder
	out.WriteString("这会把老格式（host_id 表头）迁移为新格式（hostname 表头）。\n")
	if m.Header != "" {
		fmt.Fprintf(&out, "表头：%s\n", m.Header)
	}
	if len(m.RenamedNICs) > 0 {
		out.WriteString("\n网卡名会被改：\n")
		for _, item := range m.RenamedNICs {
			fmt.Fprintf(&out, "  %s\n", item)
		}
	}
	if len(m.LostDerivations) > 0 {
		out.WriteString("\n以下字段不再自动补全（保存后为空，需要人工填写）：\n")
		for _, item := range m.LostDerivations {
			fmt.Fprintf(&out, "  %s\n", item)
		}
	}
	return out.String()
}

// DetectLegacyMigration reports what writing the modern table changes compared
// with the legacy source it came from. It only reports slots that carry data, so
// an unused column group does not produce noise.
func DetectLegacyMigration(legacySource bool, final *inventory.TemplateTable) LegacyMigration {
	if !legacySource || final == nil {
		return LegacyMigration{}
	}
	migration := LegacyMigration{Legacy: true, Header: "host_id -> hostname"}
	slots := InventorySlots(final)
	index := map[string]int{}
	for i, column := range final.Header {
		index[column] = i
	}
	cell := func(row []string, column string) string {
		i, ok := index[column]
		if !ok || i >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[i])
	}
	for rowIndex, row := range final.Rows {
		label := fmt.Sprintf("第 %d 行", rowIndex+2)
		if hostname := cell(row, "hostname"); hostname != "" {
			label += " (" + hostname + ")"
		}
		for slot := 1; slot <= slots; slot++ {
			prefix := fmt.Sprintf("rdma%d_", slot)
			fields := []string{"name", "ip", "prefix", "gateway", "mac", "rail_id", "table", "route_cidr"}
			used := false
			for _, field := range fields {
				if cell(row, prefix+field) != "" {
					used = true
					break
				}
			}
			if !used {
				continue
			}
			name := cell(row, prefix+"name")
			legacyName := name
			if legacyName == "" {
				legacyName = fmt.Sprintf("rdma%d", slot)
			}
			modernName := name
			if modernName == "" {
				modernName = fmt.Sprintf("xgbe%d", slot-1)
			}
			if legacyName != modernName {
				migration.RenamedNICs = append(migration.RenamedNICs, fmt.Sprintf("%s rdma%d: %s -> %s", label, slot, legacyName, modernName))
			}
			if cell(row, prefix+"prefix") == "" {
				migration.LostDerivations = append(migration.LostDerivations, fmt.Sprintf("%s rdma%d_prefix（原按默认值自动补全）", label, slot))
			}
			if cell(row, prefix+"gateway") == "" {
				migration.LostDerivations = append(migration.LostDerivations, fmt.Sprintf("%s rdma%d_gateway（原按 IP 自动推导）", label, slot))
			}
		}
	}
	sort.Strings(migration.RenamedNICs)
	sort.Strings(migration.LostDerivations)
	return migration
}

// explicitBundleJSON keeps the bundle exactly as the operator wrote it. Saving
// the fully defaulted bundle would freeze every default into the project file,
// so a later tool upgrade could no longer change them, and it would drop the
// legacy compatibility fields. Only the power action is materialized, because an
// absent action must never inherit the runtime default.
func explicitBundleJSON(data []byte) ([]byte, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if root == nil {
		root = map[string]any{}
	}
	post, _ := root["post_power_action"].(map[string]any)
	if post == nil {
		post = map[string]any{}
		root["post_power_action"] = post
	}
	if action, _ := post["action"].(string); strings.TrimSpace(action) == "" {
		post["action"] = "none"
	}
	encoded, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}
