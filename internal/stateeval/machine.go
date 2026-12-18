package stateeval

import (
	"strings"

	"envinit/internal/spec"
)

// The pure parts of machine matching: deciding whether an inventory record is
// the one an operator named, and collecting the record's MAC addresses.
// Selecting a record from live host state (hostname, local IPs, local MACs) is
// not here: it needs the host and stays on each caller's side.

// MatchesRecord reports whether host names this inventory record: by host id,
// hostname, management IP, or by any MAC address the record carries.
// Comparison is case-insensitive and the host is trimmed first.
func MatchesRecord(record spec.MachineRecord, host string) bool {
	host = strings.TrimSpace(host)
	if strings.EqualFold(strings.TrimSpace(record.HostID), host) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(record.Hostname), host) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(record.MgmtIP), host) {
		return true
	}
	for _, mac := range RecordMACs(record) {
		if strings.EqualFold(mac, host) {
			return true
		}
	}
	return false
}

// RecordMACs returns the normalized MAC addresses of an inventory record:
// management MACs first, then the RDMA ones, in declaration order. Entries that
// are empty or not a parseable MAC are skipped rather than reported, so a
// record with a blank slot still matches on its remaining addresses.
//
// The result is never nil: an empty record yields an empty slice.
func RecordMACs(record spec.MachineRecord) []string {
	out := make([]string, 0, 6)
	for _, raw := range []string{record.MgmtMAC1, record.MgmtMAC2} {
		if mac, err := spec.NormalizeMAC(raw); err == nil && mac != "" {
			out = append(out, mac)
		}
	}
	for _, item := range record.RDMA {
		if mac, err := spec.NormalizeMAC(item.MAC); err == nil && mac != "" {
			out = append(out, mac)
		}
	}
	return out
}
