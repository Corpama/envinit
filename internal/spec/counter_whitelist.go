package spec

import (
	"fmt"
	"strings"
)

// CheckCounterWhitelist extends the builtin NIC/RDMA counter classification.
// Names are matched after normalization (see NormalizeCounterName), so an entry
// may use "#" for a digit segment and a trailing "*" for a prefix rule.
type CheckCounterWhitelist struct {
	Pass   []string `json:"pass,omitempty"`
	Warn   []string `json:"warn,omitempty"`
	Ignore []string `json:"ignore,omitempty"`
}

// Empty reports whether the configuration adds nothing.
func (w CheckCounterWhitelist) Empty() bool {
	return len(w.Pass) == 0 && len(w.Warn) == 0 && len(w.Ignore) == 0
}

var counterNamePrefixes = []string{"counters.", "hw_counters.", "port."}

// NormalizeCounterName reduces a raw counter name to its lookup key: driver
// prefixes and the Intel ".nic" suffix are removed, digit segments become "#"
// and an underscore before a digit segment is folded away so that both
// "rx_err_lane_0_phy" and "rx_err_lane#_phy" map to the same key.
func NormalizeCounterName(name string) string {
	value := strings.ToLower(strings.TrimSpace(name))
	for {
		stripped := false
		for _, prefix := range counterNamePrefixes {
			if strings.HasPrefix(value, prefix) {
				value = value[len(prefix):]
				stripped = true
			}
		}
		if !stripped {
			break
		}
	}
	value = strings.TrimSuffix(value, ".nic")
	var b strings.Builder
	inDigits := false
	for _, r := range value {
		if r >= '0' && r <= '9' {
			if !inDigits {
				b.WriteByte('#')
				inDigits = true
			}
			continue
		}
		inDigits = false
		b.WriteRune(r)
	}
	return strings.ReplaceAll(b.String(), "_#", "#")
}

// ValidateCounterWhitelistEntry rejects entries that cannot be matched safely.
func ValidateCounterWhitelistEntry(entry string) error {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" {
		return fmt.Errorf("counter name must not be empty")
	}
	if trimmed != entry {
		return fmt.Errorf("counter name %q must not have leading or trailing spaces", entry)
	}
	for idx, r := range entry {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '.' || r == '-' || r == ' ' || r == '#':
		case r == '*':
			if idx != len(entry)-1 {
				return fmt.Errorf("counter name %q may only use * as the last character", entry)
			}
		default:
			return fmt.Errorf("counter name %q contains the unsupported character %q", entry, string(r))
		}
	}
	return nil
}

// Validate rejects malformed or contradictory whitelist configuration.
func (w CheckCounterWhitelist) Validate() error {
	groups := []struct {
		name    string
		entries []string
	}{
		{"pass", w.Pass},
		{"warn", w.Warn},
		{"ignore", w.Ignore},
	}
	seen := map[string]string{}
	for _, group := range groups {
		for _, entry := range group.entries {
			if err := ValidateCounterWhitelistEntry(entry); err != nil {
				return fmt.Errorf("check.counter_whitelist.%s: %w", group.name, err)
			}
			key := NormalizeCounterName(entry)
			if previous, exists := seen[key]; exists {
				return fmt.Errorf("check.counter_whitelist: %q is listed in both %s and %s", entry, previous, group.name)
			}
			seen[key] = group.name
		}
	}
	return nil
}
