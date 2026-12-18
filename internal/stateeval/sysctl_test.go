package stateeval

import "testing"

// The sysctl text judgements below decide which lines of /etc/sysctl.conf are
// settings, which key a line carries, and whether a runtime value still
// matches the value envinit wrote.

func TestNormalizedSysctlValue(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"already canonical", "212992000", "212992000"},
		{"surrounding spaces", "  2  ", "2"},
		{"inner runs collapse", "4096000   131072000\t629145600", "4096000 131072000 629145600"},
		{"leading and trailing newline", "\n2\n", "2"},
		{"tabs and newlines collapse", "a\t\tb\nc", "a b c"},
		{"empty", "", ""},
		{"whitespace only", " \t\n ", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizedSysctlValue(tt.value); got != tt.want {
				t.Fatalf("NormalizedSysctlValue(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestSysctlInterface(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want string
	}{
		{"ipv4 per-interface key", "net.ipv4.conf.xgbe1.arp_ignore", "xgbe1"},
		{"ipv4 rp_filter", "net.ipv4.conf.rdma9.rp_filter", "rdma9"},
		{"ipv6 per-interface key", "net.ipv6.conf.xgbe1.disable_ipv6", "xgbe1"},
		{"renamed interface with a dot-free name", "net.ipv4.conf.ens20f0np0.arp_announce", "ens20f0np0"},
		{"global key", "net.core.rmem_default", ""},
		{"global tcp key with four parts", "net.ipv4.tcp_rmem", ""},
		{"too many parts", "net.ipv4.conf.xgbe1.arp_ignore.extra", ""},
		{"wrong family", "net.ipv5.conf.xgbe1.arp_ignore", ""},
		{"not a conf key", "net.ipv4.sysctl.xgbe1.arp_ignore", ""},
		{"not a net key", "kernel.ipv4.conf.xgbe1.arp_ignore", ""},
		{"empty interface segment", "net.ipv4.conf..arp_ignore", ""},
		{"empty key", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SysctlInterface(tt.key); got != tt.want {
				t.Fatalf("SysctlInterface(%q) = %q, want %q", tt.key, got, tt.want)
			}
		})
	}
}

func TestParseSysctlLine(t *testing.T) {
	tests := []struct {
		name      string
		line      string
		wantKey   string
		wantValue string
		wantOK    bool
	}{
		{"rendered setting", "net.ipv4.conf.xgbe1.arp_ignore=2", "net.ipv4.conf.xgbe1.arp_ignore", "2", true},
		{"spaces around the separator", "net.ipv4.conf.xgbe1.arp_ignore = 2", "net.ipv4.conf.xgbe1.arp_ignore", "2", true},
		{"indented setting", "\tnet.core.rmem_default = 212992000", "net.core.rmem_default", "212992000", true},
		{"value with inner spaces is kept", "net.ipv4.tcp_rmem = 4096000 131072000 629145600", "net.ipv4.tcp_rmem", "4096000 131072000 629145600", true},
		{"only the first separator splits", "net.ipv4.tcp_rmem = a=b", "net.ipv4.tcp_rmem", "a=b", true},
		{"empty value", "net.ipv4.conf.xgbe1.arp_ignore =", "net.ipv4.conf.xgbe1.arp_ignore", "", true},
		{"comment", "# custom", "", "", false},
		{"indented comment", "   # net.core.rmem_default = 1", "", "", false},
		{"blank line", "", "", "", false},
		{"whitespace only", "   \t ", "", "", false},
		{"no separator", "net.core.rmem_default", "", "", false},
		{"empty key", " = 2", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, value, ok := ParseSysctlLine(tt.line)
			if key != tt.wantKey || value != tt.wantValue || ok != tt.wantOK {
				t.Fatalf("ParseSysctlLine(%q) = (%q, %q, %t), want (%q, %q, %t)",
					tt.line, key, value, ok, tt.wantKey, tt.wantValue, tt.wantOK)
			}
		})
	}
}
