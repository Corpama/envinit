package stateeval

import "strings"

// Pure sysctl text judgements shared by internal/runner and internal/status.
// They read only their argument.

// NormalizedSysctlValue collapses every run of whitespace in a sysctl value to
// a single space, so a value read from a file, from /proc or from `sysctl -n`
// compares equal to the rendered value regardless of spacing.
func NormalizedSysctlValue(value string) string { return strings.Join(strings.Fields(value), " ") }

// SysctlInterface returns the interface name embedded in a per-interface sysctl
// key of the form net.<ipv4|ipv6>.conf.<iface>.<param>, or "" for any other
// key.
func SysctlInterface(key string) string {
	parts := strings.Split(key, ".")
	if len(parts) == 5 && parts[0] == "net" && (parts[1] == "ipv4" || parts[1] == "ipv6") && parts[2] == "conf" {
		return parts[3]
	}
	return ""
}

// ParseSysctlLine splits one /etc/sysctl.conf line into its key and value.
//
// Blank lines and comment lines are not settings and report false. Only the
// first "=" separates key from value, so a value may itself contain "=". A line
// without "=" or with an empty key is not a setting either.
func ParseSysctlLine(line string) (string, string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	parts := strings.SplitN(trimmed, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	key := strings.TrimSpace(parts[0])
	value := strings.TrimSpace(parts[1])
	if key == "" {
		return "", "", false
	}
	return key, value, true
}
