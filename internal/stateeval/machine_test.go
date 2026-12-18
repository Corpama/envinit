package stateeval

import (
	"reflect"
	"testing"

	"envinit/internal/spec"
)

func TestMatchesRecord(t *testing.T) {
	record := spec.MachineRecord{
		HostID:   " Node-1 ",
		Hostname: "node-1.example",
		MgmtIP:   "10.101.9.11",
		MgmtMAC1: "AA:BB:CC:DD:EE:01",
		MgmtMAC2: "not-a-mac",
		RDMA: []spec.RDMARecord{
			{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:02"},
		},
	}
	tests := []struct {
		name string
		host string
		want bool
	}{
		{"host id", "node-1", true},
		{"host id case insensitive", "NODE-1", true},
		{"host id with surrounding space in record", "node-1", true},
		{"hostname", "node-1.example", true},
		{"hostname case insensitive", "NODE-1.EXAMPLE", true},
		{"management ip", "10.101.9.11", true},
		{"management mac", "aa:bb:cc:dd:ee:01", true},
		{"management mac upper case", "AA:BB:CC:DD:EE:01", true},
		{"rdma mac", "aa:bb:cc:dd:ee:02", true},
		// The record side is normalized, the host side is compared as given, so
		// a dash-separated spelling of the same address does not match.
		{"rdma mac in dash form", "AA-BB-CC-DD-EE-02", false},
		{"host is trimmed", "  node-1  ", true},
		{"unparseable mac never matches", "not-a-mac", false},
		{"unknown host", "node-2", false},
		{"empty host", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchesRecord(record, tc.host); got != tc.want {
				t.Fatalf("MatchesRecord(record, %q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

func TestRecordMACs(t *testing.T) {
	tests := []struct {
		name   string
		record spec.MachineRecord
		want   []string
	}{
		{
			name: "management then rdma, normalized and in declaration order",
			record: spec.MachineRecord{
				MgmtMAC1: "AA:BB:CC:DD:EE:01",
				MgmtMAC2: "aa:bb:cc:dd:ee:02",
				RDMA: []spec.RDMARecord{
					{Name: "rdma1", MAC: "AA:BB:CC:DD:EE:03"},
					{Name: "rdma2", MAC: "aa:bb:cc:dd:ee:04"},
				},
			},
			want: []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02", "aa:bb:cc:dd:ee:03", "aa:bb:cc:dd:ee:04"},
		},
		{
			name: "unparseable and empty entries are skipped",
			record: spec.MachineRecord{
				MgmtMAC1: "",
				MgmtMAC2: "not-a-mac",
				RDMA: []spec.RDMARecord{
					{Name: "rdma1", MAC: "   "},
					{Name: "rdma2", MAC: "aa:bb:cc:dd:ee:04"},
				},
			},
			want: []string{"aa:bb:cc:dd:ee:04"},
		},
		{
			name: "dash separated macs are accepted",
			record: spec.MachineRecord{
				MgmtMAC1: "AA-BB-CC-DD-EE-01",
			},
			want: []string{"aa:bb:cc:dd:ee:01"},
		},
		{
			name:   "empty record yields an empty, non-nil slice",
			record: spec.MachineRecord{},
			want:   []string{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RecordMACs(tc.record)
			if got == nil {
				t.Fatal("RecordMACs must never return nil")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("RecordMACs = %#v, want %#v", got, tc.want)
			}
		})
	}
}
