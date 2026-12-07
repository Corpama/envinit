// Package configure validates project planning without reading the local
// operating system, interfaces, or kernel. The target profile is authoritative.
package configure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"envinit/internal/inventory"
	"envinit/internal/spec"
)

type Summary struct {
	MachineCount int
	RDMASlots    int
	Warnings     []string
	Machines     []spec.MachineConfig
}

// DecodeBundle checks schema compatibility without consulting the local host or
// filling defaults. The wizard uses the same decoder before asking for inputs.
func DecodeBundle(bundleJSON []byte) (spec.Bundle, error) {
	var b spec.Bundle
	d := json.NewDecoder(bytes.NewReader(bundleJSON))
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil {
		return b, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return b, fmt.Errorf("bundle must contain exactly one JSON object")
	}
	if bytes.Equal(bytes.TrimSpace(bundleJSON), []byte("null")) {
		return b, fmt.Errorf("bundle must be an object")
	}
	return b, nil
}

func ValidateProject(bundleJSON, inventoryCSV []byte) (Summary, error) {
	var summary Summary
	b, err := DecodeBundle(bundleJSON)
	if err != nil {
		return summary, err
	}
	summary.Warnings = append(summary.Warnings, b.Warnings...)
	if b.Platform.OSFamily == "" || b.Platform.OSFamily == "auto" {
		return summary, fmt.Errorf("target platform.os_family must be explicit")
	}
	b.ApplyDefaults()
	if err := b.Validate(); err != nil {
		return summary, err
	}
	records, err := inventory.ParseDelimitedBytes(inventoryCSV)
	if err != nil {
		return summary, err
	}
	if err := inventory.ValidateRecordsWithOptions(b, records, inventory.ValidateOptions{RequireExplicitPlanning: true}); err != nil {
		return summary, err
	}
	for _, r := range records {
		id := strings.TrimSpace(r.Hostname)
		if id == "" {
			id = strings.TrimSpace(r.HostID)
		}
		m, err := spec.ResolveMachine(b, r, nil)
		if err != nil {
			return summary, fmt.Errorf("%s: %w", id, err)
		}
		summary.Machines = append(summary.Machines, m)
		summary.RDMASlots += len(m.RDMA)
	}
	summary.MachineCount = len(records)
	summary.Warnings = append(summary.Warnings, "物理网卡与规划的对应关系尚待目标服务器核对；下载机不会探测或配置网卡。", "post 内置调优包含 CNP DSCP=48、RoCE priority=5；具体生效情况须在目标机验证。")
	for stage, material := range map[string]string{"ofed": b.Artifacts.OFEDArchive, "xre": b.Artifacts.XREInstaller, "xdr": b.Artifacts.XDRArchive, "firmware": b.Artifacts.FirmwareArchive} {
		if material != "" && b.StageChecks[stage] == "" {
			summary.Warnings = append(summary.Warnings, stage+" 未提供 stage_checks 完成检查；执行状态未验证时，后续重跑会要求处理。")
		}
	}
	sort.Strings(summary.Warnings)
	return summary, nil
}
