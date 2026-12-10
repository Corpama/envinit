package inventory

import (
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"

	"envinit/internal/spec"
)

var (
	hostnamePattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`)
	interfacePattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
)

var supportedBondModes = map[string]bool{
	"802.3ad":       true,
	"active-backup": true,
	"balance-rr":    true,
	"balance-xor":   true,
	"balance-tlb":   true,
	"balance-alb":   true,
}

// ValidateOptions selects the strictness that only makes sense while a human is
// still editing a plan.
type ValidateOptions struct {
	// RequireExplicitPlanning demands that the management mode and the planned
	// addresses are written out instead of inherited from bundle defaults. The
	// configuration tool sets it; execution keeps accepting legacy tables that
	// rely on defaults. Every correctness rule applies in both cases.
	RequireExplicitPlanning bool
	// AllowMissingPlanning tolerates rows that do not yet carry every planning
	// field (management prefix/gateway, RDMA ip/prefix/gateway). Discovery sets
	// it because it collects those facts from the target and writes them back
	// into the inventory, so demanding them up front would make discovery
	// impossible. Structural and malformed-value rules still apply: only
	// "required but absent" is relaxed, never "present but wrong".
	AllowMissingPlanning bool
	// CollectAdvisories does NOT relax any rule. It only makes the advisory
	// checks (see advisoryWarnings) run and be returned as warnings, so plan
	// and apply can point out a risky inference without refusing the table.
	CollectAdvisories bool
}

// advisoryWarnings receives non-blocking notices: a table that is valid and will
// be executed exactly as resolved, but where a value was inferred in a way an
// operator probably wants to confirm. It is separate from the discovery
// leniency in validatePlannedAddress: nothing here downgrades an error.
//
// The caller must treat an advisory as a warning only. A rule that is unsafe
// must stay an error in validateRecords.
var advisoryWarnings = func(bundle spec.Bundle, record spec.MachineRecord) []string {
	var out []string
	// Two management slots with an empty mgmt_mode resolve to bond, and the
	// bond device name then falls back to the default "bond0". That is a
	// reasonable inference, but it silently decides both the mode and the
	// device name, so the operator should see it before execution.
	if bundle.ConfigureManagementNetwork() &&
		strings.TrimSpace(record.MgmtMode) == "" &&
		spec.HasExplicitMgmtSlot(record, 1) && spec.HasExplicitMgmtSlot(record, 2) &&
		strings.TrimSpace(record.MgmtTargetName) == "" && strings.TrimSpace(record.MgmtBondName) == "" {
		out = append(out, fmt.Sprintf("mgmt_mode is empty with two management slots filled in; it resolves to bond with the default device name %q; set mgmt_mode and mgmt_target_name explicitly to confirm", spec.DefaultBondDeviceName))
	}
	return out
}

// ValidateRecords enforces the planning rules that must hold before anything is
// executed. The configuration tool and every execution path (apply, plan,
// check, discover) call the same function, so a table accepted by one is
// accepted by all of them.
func ValidateRecords(bundle spec.Bundle, records []spec.MachineRecord) error {
	return ValidateRecordsWithOptions(bundle, records, ValidateOptions{})
}

// ValidateRecordsForDiscovery validates structure only and returns the
// planning gaps that discovery is expected to fill from the target. Structural
// and malformed-value problems still fail. Callers must surface the returned
// warnings after write-back instead of treating them as a reason to stop.
func ValidateRecordsForDiscovery(bundle spec.Bundle, records []spec.MachineRecord) ([]string, error) {
	warnings := []string{}
	if err := validateRecords(bundle, records, ValidateOptions{AllowMissingPlanning: true}, &warnings); err != nil {
		return nil, err
	}
	return warnings, nil
}

func ValidateRecordsWithOptions(bundle spec.Bundle, records []spec.MachineRecord, opts ValidateOptions) error {
	return validateRecords(bundle, records, opts, nil)
}

// ValidateRecordsWithAdvisories keeps every strict rule and additionally
// returns the non-blocking advisories found in the table. Plan and apply use it
// to warn about a risky inference without refusing to run.
func ValidateRecordsWithAdvisories(bundle spec.Bundle, records []spec.MachineRecord) ([]string, error) {
	warnings := []string{}
	if err := validateRecords(bundle, records, ValidateOptions{CollectAdvisories: true}, &warnings); err != nil {
		return nil, err
	}
	return warnings, nil
}

func validateRecords(bundle spec.Bundle, records []spec.MachineRecord, opts ValidateOptions, warnings *[]string) error {
	// A warnings sink is NOT a leniency switch. Missing planning fields are only
	// tolerated when AllowMissingPlanning is set (discovery); plan, apply and
	// check must stay strict even while they also collect advisories.
	lenient := opts.AllowMissingPlanning
	hosts := map[string]bool{}
	ips := map[string]string{}
	macs := map[string]string{}
	for _, record := range records {
		id := strings.TrimSpace(record.Hostname)
		if id == "" {
			id = strings.TrimSpace(record.HostID)
		}
		if id == "" {
			return fmt.Errorf("inventory contains a row without a hostname")
		}
		if hosts[id] {
			return fmt.Errorf("duplicate hostname %q in inventory", id)
		}
		hosts[id] = true

		if opts.CollectAdvisories && warnings != nil {
			for _, advisory := range advisoryWarnings(bundle, record) {
				*warnings = append(*warnings, id+": "+advisory)
			}
		}

		machine, err := spec.ResolveMachineWithOptions(bundle, record, nil, spec.ResolveOptions{AllowMissingPlanning: opts.AllowMissingPlanning})
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if opts.RequireExplicitPlanning {
			if err := requireExplicitPlanning(id, bundle, record); err != nil {
				return err
			}
		}
		if err := validateHostname(machine.Hostname); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if err := validateInterfaceNames(id, machine); err != nil {
			return err
		}
		if err := validateMACs(id, machine, macs); err != nil {
			return err
		}
		if err := validateAddresses(id, bundle, machine, ips, lenient, warnings); err != nil {
			return err
		}
		if err := validateRDMAPlan(id, machine); err != nil {
			return err
		}
		if err := validateLinkSettings(id, machine); err != nil {
			return err
		}
	}
	return nil
}

// singleModeTargetIsSelectedInterface reports whether the management target
// name in single mode is just the already-registered selected interface.
// ResolveMachine derives MgmtTargetName from mgmtIfaces[0] in that case, so
// the two roles name the same NIC and must not count as a conflict.
func singleModeTargetIsSelectedInterface(machine spec.MachineConfig) bool {
	if machine.MgmtMode != spec.MgmtModeSingle {
		return false
	}
	target := strings.TrimSpace(machine.MgmtTargetName)
	if target == "" {
		return true
	}
	for _, name := range machine.MgmtIfaces {
		if strings.TrimSpace(name) == target {
			return true
		}
	}
	return false
}

func validateHostname(hostname string) error {
	if !hostnamePattern.MatchString(hostname) || len(hostname) > 253 {
		return fmt.Errorf("invalid target hostname %q", hostname)
	}
	return nil
}

// validateInterfaceNames rejects invalid and duplicated interface names. A
// duplicate would make two different configurations write the same file.
func validateInterfaceNames(id string, machine spec.MachineConfig) error {
	owners := map[string][]string{}
	add := func(role, name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		owners[name] = append(owners[name], role)
	}
	for idx, name := range machine.MgmtIfaces {
		add(fmt.Sprintf("mgmt_iface%d", idx+1), name)
	}
	if machine.MgmtMode == spec.MgmtModeBond {
		add("mgmt_target_name", machine.MgmtBondName)
	} else if !singleModeTargetIsSelectedInterface(machine) {
		// In single mode the target name IS the selected interface, so
		// registering both roles would report the same NIC as a conflict with
		// itself. Only a target name that differs from the selected interface
		// is a separate name owner.
		add("mgmt_target_name", machine.MgmtTargetName)
	}
	for idx, item := range machine.RDMA {
		add(fmt.Sprintf("rdma%d_name", idx+1), item.Name)
	}
	names := make([]string, 0, len(owners))
	for name := range owners {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == "." || name == ".." || len(name) > 15 || !interfacePattern.MatchString(name) {
			return fmt.Errorf("%s: invalid interface name %q (use 1..15 characters from a-z, 0-9, '_', '.', '-')", id, name)
		}
		if len(owners[name]) > 1 {
			return fmt.Errorf("%s: interface name %q is used by %s; every management, bond and RDMA interface name must be unique, fix the inventory and retry", id, name, strings.Join(owners[name], " and "))
		}
	}
	return nil
}

func validateMACs(id string, machine spec.MachineConfig, macs map[string]string) error {
	local := map[string]string{}
	check := func(role, mac string) error {
		mac = strings.ToLower(strings.TrimSpace(mac))
		if mac == "" {
			return nil
		}
		if _, err := spec.NormalizeMAC(mac); err != nil {
			return fmt.Errorf("%s: invalid %s MAC %q: %w", id, role, mac, err)
		}
		if other, exists := local[mac]; exists {
			return fmt.Errorf("%s: MAC %s is planned for both %s and %s", id, mac, other, role)
		}
		local[mac] = role
		if other, exists := macs[mac]; exists {
			return fmt.Errorf("duplicate MAC %s (%s and %s)", mac, other, id)
		}
		macs[mac] = id
		return nil
	}
	for idx, mac := range machine.MgmtMACs {
		if err := check(fmt.Sprintf("mgmt_mac%d", idx+1), mac); err != nil {
			return err
		}
	}
	for idx, item := range machine.RDMA {
		if err := check(fmt.Sprintf("rdma%d_mac", idx+1), item.MAC); err != nil {
			return err
		}
	}
	return nil
}

// validateAddresses checks every planned address. When lenient is true
// (discovery), a slot whose prefix or gateway is still unknown is recorded as a
// warning instead of an error, because discovery is about to fill it from the
// target. A value that IS present is always validated, so a malformed address
// or an inconsistent prefix/gateway pair still fails. Leniency is passed
// explicitly so that collecting advisories can never weaken plan or apply.
func validateAddresses(id string, bundle spec.Bundle, machine spec.MachineConfig, ips map[string]string, lenient bool, warnings *[]string) error {
	if bundle.ConfigureManagementNetwork() && strings.TrimSpace(machine.MgmtIP) != "" {
		if err := validatePlannedAddress(id+" management", machine.MgmtIP, machine.MgmtPrefix, machine.MgmtGateway, bundle.ConfigureManagementNetwork(), lenient, warnings); err != nil {
			return err
		}
		if err := registerIP(ips, machine.MgmtIP, id+" management"); err != nil {
			return err
		}
	}
	if lenient && warnings != nil && bundle.ConfigureManagementNetwork() && strings.TrimSpace(machine.MgmtIP) == "" {
		// Discovery tolerates a row without a management IP because it reads the
		// address from the target. The gap stays visible as a warning.
		*warnings = append(*warnings, id+": mgmt_ip is not filled in yet")
	}
	for idx, item := range machine.RDMA {
		if strings.TrimSpace(item.IP) == "" {
			if lenient && warnings != nil && bundle.RDMAConfigureIPRoute() {
				*warnings = append(*warnings, fmt.Sprintf("%s rdma%d: ip is not filled in yet", id, idx+1))
			}
			continue
		}
		label := fmt.Sprintf("%s rdma%d", id, idx+1)
		if err := validatePlannedAddress(label, item.IP, item.Prefix, item.Gateway, bundle.RDMAConfigureIPRoute(), lenient, warnings); err != nil {
			return err
		}
		if err := registerIP(ips, item.IP, label); err != nil {
			return err
		}
	}
	return nil
}

func registerIP(ips map[string]string, ip, label string) error {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil || parsed.To4() == nil {
		return fmt.Errorf("%s: invalid IPv4 address %q", label, ip)
	}
	key := parsed.String()
	if other, exists := ips[key]; exists {
		return fmt.Errorf("duplicate IP %s: %s and %s", key, other, label)
	}
	ips[key] = label
	return nil
}

// validatePlannedAddress applies the same rules the configuration tool uses: a
// usable prefix, and a gateway that is a distinct address inside the subnet.
// When lenient is true (discovery), a prefix or gateway that is not filled in
// yet is recorded as a warning instead of an error; anything that IS filled in
// is still checked exactly as strictly.
func validatePlannedAddress(label, ip string, prefix int, gateway string, required bool, lenient bool, warnings *[]string) error {
	address := net.ParseIP(strings.TrimSpace(ip)).To4()
	if address == nil || !address.IsGlobalUnicast() || address.IsLoopback() {
		return fmt.Errorf("%s: invalid unicast IPv4 address %q", label, ip)
	}
	missing := func(format string, args ...any) error {
		message := fmt.Sprintf(format, args...)
		if lenient && warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: %s", label, message))
			return nil
		}
		return fmt.Errorf("%s: %s", label, message)
	}
	if prefix == 0 {
		if err := missing("prefix is not filled in yet"); err != nil {
			return err
		}
	} else if prefix < 1 || prefix > 31 {
		return fmt.Errorf("%s: use IPv4 prefix 1..31 (got %d); /32 requires a separate routing plan", label, prefix)
	}
	gateway = strings.TrimSpace(gateway)
	if gateway == "" {
		if required {
			return missing("a gateway is required")
		}
		return nil
	}
	if prefix == 0 {
		// The subnet is still unknown, so the gateway cannot be checked against
		// it yet. The address itself is still validated below.
		if gw := net.ParseIP(gateway).To4(); gw == nil || !gw.IsGlobalUnicast() || gw.IsLoopback() {
			return fmt.Errorf("%s: invalid IPv4 gateway %q", label, gateway)
		}
		return nil
	}
	gw := net.ParseIP(gateway).To4()
	if gw == nil || !gw.IsGlobalUnicast() || gw.IsLoopback() {
		return fmt.Errorf("%s: invalid IPv4 gateway %q", label, gateway)
	}
	mask := net.CIDRMask(prefix, 32)
	network := &net.IPNet{IP: address.Mask(mask), Mask: mask}
	if !network.Contains(gw) || address.Equal(gw) {
		return fmt.Errorf("%s: gateway %s must be a distinct address inside %s", label, gateway, network)
	}
	for _, candidate := range []net.IP{address, gw} {
		isNetwork := true
		isBroadcast := true
		for i := 0; i < 4; i++ {
			if candidate[i]&^mask[i] != 0 {
				isNetwork = false
			}
			if candidate[i]|mask[i] != 255 {
				isBroadcast = false
			}
		}
		if isNetwork || isBroadcast {
			return fmt.Errorf("%s: network or broadcast address cannot be used (%s/%d)", label, candidate, prefix)
		}
	}
	return nil
}

func validateRDMAPlan(id string, machine spec.MachineConfig) error {
	tables := map[int]string{}
	subnets := map[string]string{}
	for idx, item := range machine.RDMA {
		role := fmt.Sprintf("rdma%d", idx+1)
		if item.Table != 0 {
			if item.Table < 1 || item.Table > 252 {
				return fmt.Errorf("%s: %s_table %d is outside the usable routing table range 1..252", id, role, item.Table)
			}
			if other, exists := tables[item.Table]; exists {
				return fmt.Errorf("%s: routing table %d is used by both %s and %s", id, item.Table, other, role)
			}
			tables[item.Table] = role
		}
		if item.IP != "" && item.Prefix > 0 {
			subnet := fmt.Sprintf("%s/%d", item.IP, item.Prefix)
			if _, network, err := net.ParseCIDR(subnet); err == nil {
				key := network.String()
				if other, exists := subnets[key]; exists {
					return fmt.Errorf("%s: RDMA subnet %s is planned for both %s and %s", id, key, other, role)
				}
				subnets[key] = role
			}
		}
		if item.RouteCIDR != "" && !strings.EqualFold(item.RouteCIDR, "auto") {
			if _, _, err := net.ParseCIDR(item.RouteCIDR); err != nil {
				return fmt.Errorf("%s: %s_route_cidr %q is not a valid CIDR", id, role, item.RouteCIDR)
			}
		}
	}
	return nil
}

func validateLinkSettings(id string, machine spec.MachineConfig) error {
	if machine.MgmtMTU != 0 && (machine.MgmtMTU < 68 || machine.MgmtMTU > 65535) {
		return fmt.Errorf("%s: mgmt_mtu %d is outside 68..65535", id, machine.MgmtMTU)
	}
	if machine.RDMAMTU != 0 && (machine.RDMAMTU < 68 || machine.RDMAMTU > 65535) {
		return fmt.Errorf("%s: rdma_mtu %d is outside 68..65535", id, machine.RDMAMTU)
	}
	if machine.MgmtMode == spec.MgmtModeBond {
		mode := strings.ToLower(strings.TrimSpace(machine.BondMode))
		if mode != "" && !supportedBondModes[mode] {
			return fmt.Errorf("%s: unsupported bond_mode %q; use one of 802.3ad, active-backup, balance-rr, balance-xor, balance-tlb, balance-alb", id, machine.BondMode)
		}
	}
	if machine.RoutePriority != 0 && (machine.RoutePriority < 1 || machine.RoutePriority > 32766) {
		return fmt.Errorf("%s: route_priority %d is outside 1..32766", id, machine.RoutePriority)
	}
	return nil
}

// requireExplicitPlanning rejects a plan that leaves the management mode or an
// address to bundle defaults.
func requireExplicitPlanning(id string, bundle spec.Bundle, record spec.MachineRecord) error {
	if bundle.ConfigureManagementNetwork() {
		mode := strings.ToLower(strings.TrimSpace(record.MgmtMode))
		switch mode {
		case spec.MgmtModeSingle, spec.MgmtModeBond, spec.MgmtModeAuto:
		case "":
			if record.LegacySchema {
				return fmt.Errorf("%s: mgmt_mode is required when management network configuration is enabled", id)
			}
		default:
			return fmt.Errorf("%s: specify mgmt_mode single, bond, or auto", id)
		}
		if strings.TrimSpace(record.MgmtIP) != "" {
			if strings.TrimSpace(record.MgmtPrefix) == "" && !(record.LegacySchema && bundle.Defaults.MgmtPrefix > 0) {
				return fmt.Errorf("%s management: IP, prefix and gateway must be explicitly planned", id)
			}
			if strings.TrimSpace(record.MgmtGateway) == "" && !(record.LegacySchema && strings.TrimSpace(bundle.Defaults.MgmtGateway) != "") {
				return fmt.Errorf("%s management: IP, prefix and gateway must be explicitly planned", id)
			}
		}
	}
	if bundle.RDMAConfigureIPRoute() {
		for idx, row := range record.RDMA {
			if strings.TrimSpace(row.IP) == "" {
				continue
			}
			label := fmt.Sprintf("%s rdma%d", id, idx+1)
			if strings.TrimSpace(row.Prefix) == "" && !(record.LegacySchema && bundle.Defaults.RDMAPrefix > 0) {
				return fmt.Errorf("%s: IP, prefix and gateway must be explicitly planned", label)
			}
			if strings.TrimSpace(row.Gateway) == "" && !(record.LegacySchema && idx < len(bundle.Defaults.RDMAInterfaces) && strings.TrimSpace(bundle.Defaults.RDMAInterfaces[idx].Gateway) != "") {
				return fmt.Errorf("%s: IP, prefix and gateway must be explicitly planned", label)
			}
		}
	}
	return nil
}
