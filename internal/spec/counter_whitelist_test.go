package spec

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeCounterName(t *testing.T) {
	cases := map[string]string{
		"rx_prio3_pause_duration":       "rx_prio#_pause_duration",
		"rx_err_lane_0_phy":             "rx_err_lane#_phy",
		"phy_raw_errors_lane_0":         "phy_raw_errors_lane#",
		"counters.port_xmit_wait":       "port_xmit_wait",
		"hw_counters.rp_cnp_handled":    "rp_cnp_handled",
		"port.link_xoff_tx":             "link_xoff_tx",
		"link_xon_rx.nic":               "link_xon_rx",
		"port.rx_priority_3_xon_2_xoff": "rx_priority#_xon#_xoff",
		"cnpHandled":                    "cnphandled",
		"RNR sent":                      "rnr sent",
	}
	for input, want := range cases {
		if got := NormalizeCounterName(input); got != want {
			t.Fatalf("NormalizeCounterName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestCounterWhitelistValidation(t *testing.T) {
	if err := (CheckCounterWhitelist{}).Validate(); err != nil {
		t.Fatalf("empty whitelist must be valid: %v", err)
	}
	if err := (CheckCounterWhitelist{Pass: []string{"rx_prio#_pause", "res_*"}}).Validate(); err != nil {
		t.Fatalf("valid entries were rejected: %v", err)
	}
	invalid := []CheckCounterWhitelist{
		{Pass: []string{""}},
		{Warn: []string{" rx_packets"}},
		{Pass: []string{"rx*packets"}},
		{Pass: []string{"rx|packets"}},
		{Pass: []string{"rx_packets"}, Ignore: []string{"RX_PACKETS"}},
	}
	for idx, cfg := range invalid {
		if err := cfg.Validate(); err == nil {
			t.Fatalf("case %d: invalid whitelist was accepted", idx)
		}
	}
}

func TestBundleRoundTripPreservesCounterWhitelist(t *testing.T) {
	raw := []byte(`{"check":{"bandwidth":{},"rdma_ping":{},"ssh":{},"xccl":{},"counter_whitelist":{"pass":["rx_prio#_pause"],"warn":["my_counter"],"ignore":["rx_crc_errors_phy"]}}}`)
	var bundle Bundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatal(err)
	}
	if len(bundle.Check.CounterWhitelist.Pass) != 1 || len(bundle.Check.CounterWhitelist.Warn) != 1 || len(bundle.Check.CounterWhitelist.Ignore) != 1 {
		t.Fatalf("counter whitelist was not decoded: %#v", bundle.Check.CounterWhitelist)
	}
	encoded, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), "counter_whitelist") || !strings.Contains(string(encoded), "my_counter") {
		t.Fatalf("counter whitelist was lost on save: %s", encoded)
	}
}

func TestPostTaskSafety(t *testing.T) {
	safe := []PostTask{
		{Type: "mkdir", Path: "/opt/playbook"},
		{Type: "copy", Source: "/tmp/a", Target: "/opt/b"},
		{Type: "cmd", Command: "true"},
	}
	for idx, task := range safe {
		if err := ValidatePostTaskSafety(idx, task); err != nil {
			t.Fatalf("task %d must not be guarded: %v", idx, err)
		}
	}
	refused := []PostTask{
		{Type: "rm", Path: "/opt/playbook/remove-me"},
		{Type: "mv", Source: "/opt/a", Target: "/opt/b"},
	}
	for idx, task := range refused {
		if err := ValidatePostTaskSafety(idx, task); err == nil || !strings.Contains(err.Error(), "allow_dangerous") {
			t.Fatalf("task %d must be refused without the danger switch: %v", idx, err)
		}
	}
	unsafe := []PostTask{
		{Type: "rm", Path: "/", AllowDangerous: true},
		{Type: "rm", Path: "/etc", AllowDangerous: true},
		{Type: "rm", Path: "relative/path", AllowDangerous: true},
		{Type: "rm", Path: "/opt/*", AllowDangerous: true},
		{Type: "mv", Source: "/usr", Target: "/opt/usr", AllowDangerous: true},
	}
	for idx, task := range unsafe {
		if err := ValidatePostTaskSafety(idx, task); err == nil {
			t.Fatalf("unsafe task %d was accepted: %#v", idx, task)
		}
	}
	if err := ValidatePostTaskSafety(0, PostTask{Type: "rm", Path: "/opt/playbook/remove-me", AllowDangerous: true}); err != nil {
		t.Fatalf("explicitly allowed delete was refused: %v", err)
	}
}
