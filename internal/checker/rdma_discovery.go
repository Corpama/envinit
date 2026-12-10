package checker

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"envinit/internal/nicdetect"
	"envinit/internal/spec"
)

type discoveredRDMAInterface struct {
	Name             string
	IP               string
	Prefix           int
	MAC              string
	IBDevice         string
	MaxSpeedMbps     int
	CurrentSpeedMbps int
	MTU              int
	Model            string
	LinkUp           bool
	LinkKnown        bool
	Reason           string
	Confidence       string
}

func DiscoverNetwork(opts DiscoverOptions) error {
	if opts.Output == nil {
		opts.Output = os.Stdout
	}
	targets, err := ResolveDiscoveryTargets(opts.Records, opts.Hosts)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return fmt.Errorf("discover requires at least one host")
	}
	targets = markLocalTargets(targets)
	if opts.CommandRunner == nil {
		if err := preflightTargetConnectivity(context.Background(), opts.Bundle.Check, targets, opts.Output); err != nil {
			return err
		}
	}
	targets, err = bindDiscoveryTargetIdentities(opts, targets)
	if err != nil {
		return err
	}
	_, err = autoDiscoverNetworkTargets(opts, targets)
	return err
}

func bindDiscoveryTargetIdentities(opts DiscoverOptions, targets []Target) ([]Target, error) {
	bound := append([]Target(nil), targets...)

	// Probe every target's hostname concurrently with a per-target deadline so a
	// single unresponsive host cannot serialize or stall identity binding. The
	// binding decisions below stay sequential and ordered for deterministic
	// inventory matching and log output.
	targetNeedsHostname := func(t Target) bool {
		return !(t.InventoryMatched && !t.ExplicitIdentity)
	}
	hostnames, probeErr := probeTargetsConcurrently(context.Background(), bound, func(ctx context.Context, target Target) (string, error) {
		if !targetNeedsHostname(target) {
			return "", nil
		}
		output, err := runNetworkDiscoveryCommandContext(ctx, opts, target, "hostnamectl --static 2>/dev/null || hostname")
		if err != nil {
			return "", fmt.Errorf("discover hostname through %s: %w", targetControlAddress(target), err)
		}
		hostname := firstNonEmptyLine(output)
		if hostname == "" {
			return "", fmt.Errorf("discover hostname through %s: remote command returned an empty hostname", targetControlAddress(target))
		}
		return hostname, nil
	})
	if probeErr != nil {
		return nil, probeErr
	}

	for idx := range bound {
		target := bound[idx]
		if !targetNeedsHostname(target) {
			continue
		}
		hostname := hostnames[idx]
		target.DiscoveredHostname = hostname

		if target.ExplicitIdentity {
			if !target.InventoryMatched {
				target.Name = hostname
				target.ExpectedHostname = hostname
			}
			if target.InventoryMatched && target.ExpectedHostname != "" && !hostnameEquivalent(target.ExpectedHostname, hostname) {
				fmt.Fprintf(opts.Output, "WARN discover target bind: explicit inventory=%s control=%s reports hostname=%s, expected=%s; keeping explicit mapping\n",
					target.InventoryIdentity, targetControlAddress(target), hostname, target.ExpectedHostname)
			} else {
				fmt.Fprintf(opts.Output, "INFO discover target bind: explicit inventory=%s control=%s hostname=%s\n",
					target.InventoryIdentity, targetControlAddress(target), hostname)
			}
			bound[idx] = target
			continue
		}

		record, err := uniqueInventoryRecordForHostname(opts.Records, hostname)
		if err != nil {
			return nil, fmt.Errorf("bind SSH endpoint %s reporting hostname=%s: %w; use --hosts <inventory-id>=%s to select the intended row explicitly", targetControlAddress(target), hostname, err, targetControlAddress(target))
		}
		if record == nil {
			target.Name = hostname
			target.ExpectedHostname = hostname
			target.InventoryIdentity = hostname
			target.InventoryMatched = false
			bound[idx] = target
			fmt.Fprintf(opts.Output, "INFO discover target bind: control=%s hostname=%s inventory=new-row\n", targetControlAddress(target), hostname)
			continue
		}
		controlAddress := targetControlAddress(target)
		target.Name = firstNonEmpty(record.Hostname, record.HostID, record.MgmtIP)
		target.ExpectedHostname = firstNonEmpty(record.Hostname, record.HostID)
		target.InventoryIdentity = firstNonEmpty(record.HostID, record.Hostname, record.MgmtIP)
		target.InventoryMatched = true
		target.ControlAddress = controlAddress
		if strings.TrimSpace(record.MgmtIP) != "" {
			target.Address = strings.TrimSpace(record.MgmtIP)
		}
		target.RDMA = append([]spec.RDMARecord(nil), record.RDMA...)
		bound[idx] = target
		fmt.Fprintf(opts.Output, "INFO discover target bind: control=%s hostname=%s inventory=%s\n", controlAddress, hostname, target.InventoryIdentity)
	}
	return bound, nil
}

func firstNonEmptyLine(output string) string {
	for _, rawLine := range strings.Split(output, "\n") {
		if line := strings.TrimSpace(rawLine); line != "" {
			return line
		}
	}
	return ""
}

func uniqueInventoryRecordForHostname(records []spec.MachineRecord, hostname string) (*spec.MachineRecord, error) {
	var hostnameMatches []spec.MachineRecord
	for _, record := range records {
		if strings.TrimSpace(record.Hostname) != "" && hostnameEquivalent(record.Hostname, hostname) {
			hostnameMatches = append(hostnameMatches, record)
		}
	}
	if len(hostnameMatches) > 1 {
		return nil, fmt.Errorf("hostname matches %d inventory rows", len(hostnameMatches))
	}
	if len(hostnameMatches) == 1 {
		return &hostnameMatches[0], nil
	}
	var hostIDMatches []spec.MachineRecord
	for _, record := range records {
		if strings.TrimSpace(record.HostID) != "" && hostnameEquivalent(record.HostID, hostname) {
			hostIDMatches = append(hostIDMatches, record)
		}
	}
	if len(hostIDMatches) > 1 {
		return nil, fmt.Errorf("hostname matches %d inventory host_id values", len(hostIDMatches))
	}
	if len(hostIDMatches) == 1 {
		return &hostIDMatches[0], nil
	}
	return nil, nil
}

func hostnameEquivalent(left, right string) bool {
	normalize := func(value string) string {
		return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	}
	short := func(value string) string {
		if idx := strings.IndexByte(value, '.'); idx > 0 {
			return value[:idx]
		}
		return value
	}
	left = normalize(left)
	right = normalize(right)
	return left != "" && right != "" && (left == right || short(left) == short(right))
}

func autoDiscoverNetworkTargets(opts DiscoverOptions, targets []Target) ([]Target, error) {
	updated := make([]Target, len(targets))
	copy(updated, targets)
	mgmtDiscovered := map[string][]discoveredIPv4Address{}
	discovered := map[string][]discoveredRDMAInterface{}

	type targetProbe struct {
		mgmt     []discoveredIPv4Address
		items    []discoveredRDMAInterface
		routes   []discoveredRDMARoute
		decision nicdetect.Decision
		topology *managementTopologyFacts
	}
	probes, probeErr := probeTargetsConcurrently(context.Background(), updated, func(ctx context.Context, target Target) (targetProbe, error) {
		mgmtItems, err := discoverTargetManagementInterfaces(ctx, opts, target)
		if err != nil {
			return targetProbe{}, err
		}
		items, err := discoverTargetRDMAInterfaces(ctx, opts, target)
		if err != nil {
			return targetProbe{}, err
		}
		if len(items) == 0 {
			return targetProbe{}, fmt.Errorf("discover found no IPv4 show_gids RDMA entries for %s", target.Name)
		}
		facts, topology, err := discoverTargetNICFacts(ctx, opts, target, mgmtItems, items)
		if err != nil {
			return targetProbe{}, err
		}
		decision := recommendDiscoveredNetwork(target, facts)
		mgmtItems, items = enrichDiscoveryCandidates(mgmtItems, items, facts, decision)
		// Route collection is best effort: a host without policy routing, or a
		// probe that fails, must leave the planned gateways untouched rather
		// than abort an otherwise usable discovery.
		routes, routeErr := discoverTargetRDMARoutes(ctx, opts, target)
		if routeErr != nil {
			fmt.Fprintf(opts.Output, "WARN discover routes %s: %v; RDMA gateways stay as planned\n", target.Name, routeErr)
			routes = nil
		}
		return targetProbe{mgmt: mgmtItems, items: items, routes: routes, decision: decision, topology: topology}, nil
	})
	if probeErr != nil {
		return nil, probeErr
	}

	for idx := range updated {
		probe := probes[idx]
		updated[idx].PlannedRDMA = append([]spec.RDMARecord(nil), updated[idx].RDMA...)
		mgmtDiscovered[updated[idx].Name] = probe.mgmt
		discovered[updated[idx].Name] = probe.items
		applyDiscoveryDecision(&updated[idx], probe.decision)
		applyRDMARouteFacts(&updated[idx], probe.routes, opts.Output)
		if len(probe.mgmt) > 0 && updated[idx].ManagementIface == "" {
			for _, candidate := range probe.mgmt {
				if candidate.IP == updated[idx].Address {
					updated[idx].ManagementIface = candidate.Iface
					updated[idx].ManagementMAC = candidate.MAC
					break
				}
			}
		}
		updated[idx].Management = append([]discoveredIPv4Address(nil), probe.mgmt...)
		updated[idx].managementTopology = probe.topology
		applyManagementFacts(&updated[idx])
		resolveManagementTopology(&updated[idx], probe.topology)
		fmt.Fprintf(opts.Output, "INFO discover network %s: confidence=%s, %s\n", updated[idx].Name, probe.decision.Confidence, strings.Join(probe.decision.Reasons, "; "))
		fmt.Fprintf(opts.Output, "INFO discover management %s: mgmt_ip=%s\n", updated[idx].Name, updated[idx].Address)
		if updated[idx].ManagementTopologyObserved {
			if updated[idx].ManagementMode == spec.MgmtModeBond {
				fmt.Fprintf(opts.Output, "INFO discover management topology %s: mode=bond target=%s member1=%s/%s member2=%s/%s\n",
					updated[idx].Name, updated[idx].ManagementTargetName,
					updated[idx].ManagementIface1, updated[idx].ManagementMAC1,
					updated[idx].ManagementIface2, updated[idx].ManagementMAC2)
			} else {
				fmt.Fprintf(opts.Output, "INFO discover management topology %s: mode=single target=%s iface=%s/%s\n",
					updated[idx].Name, updated[idx].ManagementTargetName,
					updated[idx].ManagementIface1, updated[idx].ManagementMAC1)
			}
		}
		// The unrecorded-NIC banner is advisory. It is printed inline here and
		// again in the end-of-run summary so it cannot be scrolled past, and
		// --yes does not suppress it.
		printManagementTopologyNotices(opts.Output, updated[idx].ManagementNotices)
		fmt.Fprintf(opts.Output, "INFO discover RDMA %s: %s\n", updated[idx].Name, describeDiscoveredRDMARecords(updated[idx].RDMA, probe.items))
		if !opts.Confirm && !acceptableAutomaticDecision(probe.decision) {
			return nil, fmt.Errorf("discover network classification for %s is %s (%s); --yes cannot accept an uncertain mapping, rerun interactively and select the management/RDMA bindings", updated[idx].Name, probe.decision.Confidence, strings.Join(probe.decision.Reasons, "; "))
		}
		if !opts.Confirm && updated[idx].ManagementTopologyAmbiguous {
			return nil, fmt.Errorf("discover management topology for %s is ambiguous: %s; --yes cannot accept an uncertain mapping, rerun interactively and select the management binding", updated[idx].Name, updated[idx].ManagementTopologyAmbiguity)
		}
	}
	if opts.Confirm {
		reviewed, err := confirmDiscoveredNetwork(opts, updated, mgmtDiscovered, discovered)
		if err != nil {
			return nil, err
		}
		updated = reviewed
	}
	printDiscoverGatewayReminders(opts.Output, updated)
	// The unrecorded-NIC banner is repeated at the end of the run: this is the
	// copy operations staff must not be able to scroll past.
	printManagementTopologySummary(opts.Output, updated)
	if opts.DryRun {
		if strings.TrimSpace(opts.InventoryPath) != "" {
			before, after, err := plannedInventoryRDMASlotChange(opts.InventoryPath, updated)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(opts.Output, "dry-run: inventory RDMA slots: %d -> %d\n", before, after)
		}
		fmt.Fprintf(opts.Output, "dry-run: would update inventory network fields: %s\n", opts.InventoryPath)
		fmt.Fprintln(opts.Output, "dry-run: bundle remains unchanged")
		return updated, nil
	}
	if strings.TrimSpace(opts.InventoryPath) != "" {
		before, after, err := updateDelimitedInventoryRDMAWithChange(opts.InventoryPath, updated)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(opts.Output, "INFO inventory RDMA slots: %d -> %d\n", before, after)
		fmt.Fprintf(opts.Output, "INFO updated inventory network fields: %s\n", opts.InventoryPath)
		fmt.Fprintln(opts.Output, "INFO bundle remains unchanged")
	}
	printDiscoverPlanningWarnings(opts.Output, opts.PlanningWarnings)
	return updated, nil
}

// printManagementTopologySummary is the end-of-run copy of every unrecorded-NIC
// notice. It is emitted on every path that reaches the end of discovery,
// including dry-run, and is never suppressed by --yes.
func printManagementTopologySummary(output io.Writer, targets []Target) {
	var all []ManagementTopologyNotice
	for _, target := range targets {
		all = append(all, target.ManagementNotices...)
	}
	if len(all) == 0 {
		return
	}
	fmt.Fprintln(output)
	fmt.Fprintf(output, "########## DISCOVER SUMMARY: %d UNRECORDED MANAGEMENT NIC(S) NEED OPERATOR REVIEW ##########\n", len(all))
	printManagementTopologyNotices(output, all)
}

// printDiscoverPlanningWarnings reports the planning fields that were still
// missing when discovery started. They did not block the run because discovery
// collects them from the target, but anything discovery could not observe must
// stay visible: apply and plan still require a complete inventory.
func printDiscoverPlanningWarnings(output io.Writer, warnings []string) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintf(output, "WARN discover found %d planning field(s) not filled in; apply and plan still require them\n", len(warnings))
	for _, warning := range warnings {
		fmt.Fprintf(output, "WARN discover planning gap: %s\n", warning)
	}
}

func plannedInventoryRDMASlotChange(path string, targets []Target) (int, int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("read inventory for RDMA preview: %w", err)
	}
	reader := csv.NewReader(bytes.NewReader(data))
	reader.Comma = detectDelimitedInventoryDelimiter(data)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return 0, 0, fmt.Errorf("parse inventory for RDMA preview: %w", err)
	}
	before := inventoryRDMAHeaderSlots(header)
	after := before
	for _, target := range targets {
		if len(target.RDMA) > after {
			after = len(target.RDMA)
		}
	}
	return before, after, nil
}

func discoverTargetManagementInterfaces(ctx context.Context, opts DiscoverOptions, target Target) ([]discoveredIPv4Address, error) {
	command := strings.Join([]string{
		"ip -o -4 route show default 2>/dev/null || true",
		"printf '\\n--ADDR--\\n'",
		"ip -o -4 addr show scope global 2>/dev/null || true",
	}, "; ")
	output, err := runNetworkDiscoveryCommandContext(ctx, opts, target, command)
	if err != nil {
		return nil, fmt.Errorf("discover management IP for %s: %w", target.Name, err)
	}
	return parseManagementIPCandidates(output), nil
}

type discoveredIPv4Address struct {
	Iface  string
	IP     string
	Prefix int
	// Gateway is the next hop of the default route whose dev is this
	// interface. Empty when this interface does not carry the default route.
	Gateway          string
	MAC              string
	Preferred        bool
	Reason           string
	Confidence       string
	MaxSpeedMbps     int
	CurrentSpeedMbps int
	MTU              int
	Model            string
	LinkUp           bool
	LinkKnown        bool
}

func parseManagementIPDiscovery(output string) string {
	return preferredManagementIP(parseManagementIPCandidates(output))
}

func parseManagementIPCandidates(output string) []discoveredIPv4Address {
	defaultIfaces := map[string]bool{}
	// The default route's next hop is the only trustworthy source for the
	// management gateway on the target. It is keyed by interface so a gateway
	// is never attributed to an interface that does not carry that route.
	defaultGateways := map[string]string{}
	var addrs []discoveredIPv4Address
	inAddr := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "--ADDR--" {
			inAddr = true
			continue
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if !inAddr {
			dev := ""
			via := ""
			for idx, field := range fields {
				if field == "dev" && idx+1 < len(fields) {
					dev = fields[idx+1]
				}
				if field == "via" && idx+1 < len(fields) {
					via = fields[idx+1]
				}
			}
			if dev != "" {
				defaultIfaces[dev] = true
				if via != "" && normalizedIPv4(via) != "" {
					defaultGateways[dev] = via
				}
			}
			continue
		}
		if len(fields) < 4 {
			continue
		}
		iface := strings.TrimSuffix(fields[1], ":")
		if shouldIgnoreManagementIface(iface) {
			continue
		}
		ip := ""
		prefix := 0
		for idx, field := range fields {
			if field == "inet" && idx+1 < len(fields) {
				parts := strings.SplitN(fields[idx+1], "/", 2)
				ip = parts[0]
				if len(parts) == 2 {
					prefix, _ = strconv.Atoi(parts[1])
				}
				break
			}
		}
		if !usableDiscoveredIPv4(ip) {
			continue
		}
		addrs = append(addrs, discoveredIPv4Address{Iface: iface, IP: ip, Prefix: prefix, Gateway: defaultGateways[iface], Preferred: defaultIfaces[iface]})
	}
	if len(addrs) > 0 {
		sort.Slice(addrs, func(i, j int) bool {
			if addrs[i].Preferred != addrs[j].Preferred {
				return addrs[i].Preferred
			}
			leftBond := strings.HasPrefix(strings.ToLower(addrs[i].Iface), "bond")
			rightBond := strings.HasPrefix(strings.ToLower(addrs[j].Iface), "bond")
			if leftBond != rightBond {
				return leftBond
			}
			left := ipv4SortKey(addrs[i].IP)
			right := ipv4SortKey(addrs[j].IP)
			if left != right {
				return left < right
			}
			return addrs[i].Iface < addrs[j].Iface
		})
	}
	return addrs
}

func preferredManagementIP(addrs []discoveredIPv4Address) string {
	if len(addrs) == 0 {
		return ""
	}
	return addrs[0].IP
}

func shouldIgnoreManagementIface(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == "lo" {
		return true
	}
	for _, prefix := range []string{"ib", "rdma"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return isVirtualOverlayIface(name)
}

func isVirtualOverlayIface(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{"vxlan.", "cali", "flannel", "docker", "veth", "br-", "virbr", "kube", "ovn", "ovs"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func usableDiscoveredIPv4(value string) bool {
	ip := net.ParseIP(strings.TrimSpace(value))
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return !v4.IsUnspecified() &&
		!v4.IsLoopback() &&
		!v4.IsLinkLocalUnicast() &&
		!v4.IsMulticast() &&
		!v4.Equal(net.IPv4bcast)
}

func discoverTargetRDMAInterfaces(ctx context.Context, opts DiscoverOptions, target Target) ([]discoveredRDMAInterface, error) {
	output, err := runNetworkDiscoveryCommandContext(ctx, opts, target, "show_gids")
	if err != nil {
		return nil, fmt.Errorf("run show_gids on %s: %w", target.Name, err)
	}
	return parseShowGIDs(output), nil
}

func runNetworkDiscoveryCommandContext(ctx context.Context, opts DiscoverOptions, target Target, command string) (string, error) {
	if opts.CommandRunner != nil {
		return opts.CommandRunner(opts.Bundle.Check, target, command)
	}
	return runCommandStreamingContext(ctx, opts.Bundle.Check, target, command, nil, nil)
}

func discoverTargetNICFacts(ctx context.Context, opts DiscoverOptions, target Target, mgmt []discoveredIPv4Address, rdma []discoveredRDMAInterface) ([]nicdetect.Facts, *managementTopologyFacts, error) {
	output, err := runNetworkDiscoveryCommandContext(ctx, opts, target, nicFactDiscoveryCommand())
	if err != nil {
		return nil, nil, fmt.Errorf("discover NIC hardware facts for %s: %w", target.Name, err)
	}
	facts := parseNICFactDiscovery(output)
	topology := parseManagementTopologyFacts(output, facts)
	byName := map[string]int{}
	for idx := range facts {
		byName[strings.ToLower(facts[idx].Name)] = idx
	}
	ensure := func(name string) *nicdetect.Facts {
		key := strings.ToLower(strings.TrimSpace(name))
		if idx, ok := byName[key]; ok {
			return &facts[idx]
		}
		facts = append(facts, nicdetect.Facts{Name: strings.TrimSpace(name)})
		byName[key] = len(facts) - 1
		return &facts[len(facts)-1]
	}
	for _, item := range mgmt {
		fact := ensure(item.Iface)
		fact.Addresses = appendUniqueNICAddress(fact.Addresses, nicdetect.Address{IP: item.IP, Prefix: item.Prefix})
		fact.DefaultRoute = fact.DefaultRoute || item.Preferred
		fact.ControlAddress = fact.ControlAddress || normalizedIPv4(targetControlAddress(target)) == normalizedIPv4(item.IP)
	}
	for _, item := range rdma {
		fact := ensure(item.Name)
		fact.HasRDMA = true
		fact.IBDevice = item.IBDevice
		fact.Addresses = appendUniqueNICAddress(fact.Addresses, nicdetect.Address{IP: item.IP, Prefix: item.Prefix})
	}
	sort.Slice(facts, func(i, j int) bool {
		if facts[i].PCI != facts[j].PCI {
			return facts[i].PCI < facts[j].PCI
		}
		return facts[i].Name < facts[j].Name
	})
	return facts, topology, nil
}

func nicFactDiscoveryCommand() string {
	return `for p in /sys/class/net/*; do
  n=${p##*/}
  [ "$n" = "lo" ] && continue
  mac=$(cat "$p/address" 2>/dev/null || true)
  dev=$(readlink -f "$p/device" 2>/dev/null || true)
  pci=""; driver=""; vendor=""; device=""
  if [ -n "$dev" ]; then
    pci=${dev##*/}
    driver_path=$(readlink -f "$dev/driver" 2>/dev/null || true)
    [ -n "$driver_path" ] && driver=${driver_path##*/}
    vendor=$(cat "$dev/vendor" 2>/dev/null || true)
    device=$(cat "$dev/device" 2>/dev/null || true)
  fi
  current=$(cat "$p/speed" 2>/dev/null || true)
  mtu=$(cat "$p/mtu" 2>/dev/null || true)
  carrier=$(cat "$p/carrier" 2>/dev/null || true)
  oper=$(cat "$p/operstate" 2>/dev/null || true)
  phys=$(cat "$p/phys_port_name" 2>/dev/null || true)
  devport=$(cat "$p/dev_port" 2>/dev/null || true)
  max=$(ethtool "$n" 2>/dev/null | awk '/Supported link modes:/{seen=1} seen{for(i=1;i<=NF;i++){if(match($i,/^[0-9]+base/)){v=substr($i,RSTART,RLENGTH-4)+0;if(v>m)m=v}}} /^Supported pause frame use:/{seen=0} END{print m+0}')
  printf 'NIC|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s\n' "$n" "$mac" "$pci" "$driver" "$vendor" "$device" "$current" "$max" "$mtu" "$carrier" "$oper" "$phys" "$devport"
done; for p in /sys/class/net/*; do
  n=${p##*/}
  [ "$n" = "lo" ] && continue
  # Bond topology comes from sysfs only: an interface IS a bond when it owns a
  # bonding/ directory, and its members are exactly what bonding/slaves lists.
  # The member order of bonding/slaves is kernel-maintained and therefore
  # stable across runs, so mgmt_iface1/mgmt_iface2 never flip.
  slaves=""
  if [ -d "$p/bonding" ]; then
    slaves=$(cat "$p/bonding/slaves" 2>/dev/null || true)
  fi
  master=""
  master_link=$(readlink "$p/master" 2>/dev/null || true)
  if [ -n "$master_link" ]; then
    master=${master_link##*/}
  fi
  if [ -n "$slaves" ] || [ -n "$master" ]; then
    printf 'BOND|%s|%s|%s\n' "$n" "$slaves" "$master"
  fi
done`
}

func parseNICFactDiscovery(output string) []nicdetect.Facts {
	var facts []nicdetect.Facts
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(strings.TrimSpace(line), "|")
		if len(fields) != 14 || fields[0] != "NIC" || strings.TrimSpace(fields[1]) == "" {
			continue
		}
		current, _ := positiveInt(fields[7])
		maximum, _ := positiveInt(fields[8])
		mtu, _ := positiveInt(fields[9])
		devPort, hasDevPort := nonNegativeInt(fields[13])
		linkKnown := strings.TrimSpace(fields[10]) == "0" || strings.TrimSpace(fields[10]) == "1"
		linkUp := strings.TrimSpace(fields[10]) == "1"
		vendor := strings.TrimSpace(fields[5])
		device := strings.TrimSpace(fields[6])
		model := strings.Trim(strings.Join([]string{vendor, device}, ":"), ":")
		facts = append(facts, nicdetect.Facts{
			Name:             strings.TrimSpace(fields[1]),
			MAC:              strings.TrimSpace(fields[2]),
			PCI:              strings.TrimSpace(fields[3]),
			Driver:           strings.TrimSpace(fields[4]),
			VendorID:         vendor,
			DeviceID:         device,
			Model:            model,
			CurrentSpeedMbps: current,
			MaxSpeedMbps:     maximum,
			MTU:              mtu,
			LinkKnown:        linkKnown,
			LinkUp:           linkUp,
			PhysPortName:     strings.TrimSpace(fields[12]),
			DevPort:          devPort,
			HasDevPort:       hasDevPort,
		})
	}
	return facts
}

// managementTopologyFacts is the sysfs bond topology discovery observed on one
// target. It is deliberately separate from nicdetect.Facts: nicdetect has no
// bond concept, and teaching it one is out of scope. Everything here is a
// fact read from /sys/class/net, never an inference from addresses.
type managementTopologyFacts struct {
	// SlavesByBond maps a bond device name to its member interface names, in
	// the order bonding/slaves lists them.
	SlavesByBond map[string][]string
	// MasterByIface maps a member interface name to the bond device it belongs
	// to. It is a cross-check for SlavesByBond, not the primary source.
	MasterByIface map[string]string
	// MACByIface maps an interface name to its own hardware address. Bond
	// member MACs are what the inventory records, never the bond device MAC.
	MACByIface map[string]string
	// PCIByIface is only used as a deterministic tiebreak when a member name
	// is unknown to the NIC facts.
	PCIByIface map[string]string
}

// parseManagementTopologyFacts reads the BOND| lines the same remote command
// emits as the NIC| lines, so no extra SSH round trip is needed.
func parseManagementTopologyFacts(output string, facts []nicdetect.Facts) *managementTopologyFacts {
	topology := &managementTopologyFacts{
		SlavesByBond:  map[string][]string{},
		MasterByIface: map[string]string{},
		MACByIface:    map[string]string{},
		PCIByIface:    map[string]string{},
	}
	for _, fact := range facts {
		name := strings.TrimSpace(fact.Name)
		if name == "" {
			continue
		}
		topology.MACByIface[name] = strings.TrimSpace(fact.MAC)
		topology.PCIByIface[name] = strings.TrimSpace(fact.PCI)
	}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(strings.TrimSpace(line), "|")
		if len(fields) != 4 || fields[0] != "BOND" {
			continue
		}
		name := strings.TrimSpace(fields[1])
		if name == "" {
			continue
		}
		if slaves := strings.Fields(fields[2]); len(slaves) > 0 {
			topology.SlavesByBond[name] = slaves
		}
		if master := strings.TrimSpace(fields[3]); master != "" {
			topology.MasterByIface[name] = master
		}
	}
	return topology
}

func positiveInt(raw string) (int, bool) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return 0, false
	}
	return value, true
}

func nonNegativeInt(raw string) (int, bool) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

func appendUniqueNICAddress(items []nicdetect.Address, candidate nicdetect.Address) []nicdetect.Address {
	for _, item := range items {
		if normalizedIPv4(item.IP) == normalizedIPv4(candidate.IP) {
			return items
		}
	}
	return append(items, candidate)
}

func normalizedIPv4(value string) string {
	ip := net.ParseIP(strings.TrimSpace(value))
	if ip == nil || ip.To4() == nil {
		return ""
	}
	return ip.To4().String()
}

// applyManagementFacts copies the management prefix and gateway observed on the
// target onto the target itself. The gateway is only taken from a candidate
// whose interface is the selected management interface, because the default
// route's next hop belongs to the interface that carries it. Nothing is
// inferred when the facts are absent: an empty value must leave the planned
// inventory value untouched.
func applyManagementFacts(target *Target) {
	iface := strings.TrimSpace(target.ManagementIface)
	if iface == "" {
		return
	}
	for _, candidate := range target.Management {
		if candidate.Iface != iface {
			continue
		}
		if candidate.Prefix > 0 {
			target.ManagementPrefix = candidate.Prefix
		}
		if gateway := strings.TrimSpace(candidate.Gateway); gateway != "" {
			target.ManagementGateway = gateway
		}
		return
	}
}

// bondMemberOrder returns the member interfaces of a bond device in a stable
// order: the kernel-maintained bonding/slaves order first, with PCI address and
// then name as deterministic tiebreaks for any member the kernel listed in an
// order we cannot otherwise pin down. Repeated runs must never flip
// mgmt_iface1 and mgmt_iface2.
func bondMemberOrder(topology *managementTopologyFacts, bond string) []string {
	if topology == nil {
		return nil
	}
	members := append([]string(nil), topology.SlavesByBond[bond]...)
	if len(members) == 0 {
		return nil
	}
	index := map[string]int{}
	for idx, member := range members {
		index[member] = idx
	}
	sort.SliceStable(members, func(i, j int) bool {
		left, right := members[i], members[j]
		if index[left] != index[right] {
			return index[left] < index[right]
		}
		leftPCI, rightPCI := topology.PCIByIface[left], topology.PCIByIface[right]
		if leftPCI != rightPCI {
			return leftPCI < rightPCI
		}
		return left < right
	})
	return members
}

// resolveManagementTopology records the target's ACTUAL management topology into
// the inventory slots, from sysfs facts only.
//
//   - The selected management device owns a bonding/ directory: it IS a bond.
//     Record both member interfaces and their own MACs, mgmt_mode=bond, and
//     mgmt_target_name = the real bond device name.
//   - Otherwise the device is a plain NIC. Record it alone, mgmt_mode=single,
//     and mgmt_target_name = that interface.
//   - Another addressed management-capable NIC never turns a single NIC into a
//     bond. It is reported as a notice for operator review instead.
//
// A topology that cannot be resolved unambiguously (a bond whose member MACs
// could not be read, or a bond that is neither one nor two members) is marked
// ambiguous so --yes still refuses it.
func resolveManagementTopology(target *Target, topology *managementTopologyFacts) {
	target.ManagementMode = ""
	target.ManagementTargetName = ""
	target.ManagementIface1 = ""
	target.ManagementMAC1 = ""
	target.ManagementIface2 = ""
	target.ManagementMAC2 = ""
	target.ManagementTopologyObserved = false
	target.ManagementTopologyAmbiguous = false
	target.ManagementTopologyAmbiguity = ""
	target.ManagementNotices = nil

	device := strings.TrimSpace(target.ManagementIface)
	if device == "" || topology == nil {
		return
	}

	if _, isBond := topology.SlavesByBond[device]; isBond {
		members := bondMemberOrder(topology, device)
		if len(members) != 2 {
			target.ManagementTopologyAmbiguous = true
			target.ManagementTopologyAmbiguity = fmt.Sprintf("bond %s has %d member(s); discover records a two-member management bond", device, len(members))
			return
		}
		first, second := members[0], members[1]
		firstMAC := strings.TrimSpace(topology.MACByIface[first])
		secondMAC := strings.TrimSpace(topology.MACByIface[second])
		if firstMAC == "" || secondMAC == "" {
			target.ManagementTopologyAmbiguous = true
			target.ManagementTopologyAmbiguity = fmt.Sprintf("bond %s member MACs could not be read (member1=%s mac=%q, member2=%s mac=%q)", device, first, firstMAC, second, secondMAC)
			return
		}
		target.ManagementMode = spec.MgmtModeBond
		target.ManagementTargetName = device
		target.ManagementIface1 = first
		target.ManagementMAC1 = firstMAC
		target.ManagementIface2 = second
		target.ManagementMAC2 = secondMAC
		target.ManagementTopologyObserved = true
		return
	}

	// A member of a bond that is not itself the selected device would record a
	// half bond; refuse to guess which bond it belongs to.
	if master, ok := topology.MasterByIface[device]; ok && strings.TrimSpace(master) != "" {
		target.ManagementTopologyAmbiguous = true
		target.ManagementTopologyAmbiguity = fmt.Sprintf("management interface %s is a member of bond %s, but the management address is not on the bond device itself", device, master)
		return
	}

	mac := strings.TrimSpace(topology.MACByIface[device])
	if mac == "" {
		mac = strings.TrimSpace(target.ManagementMAC)
	}
	if mac == "" {
		target.ManagementTopologyAmbiguous = true
		target.ManagementTopologyAmbiguity = fmt.Sprintf("management interface %s has no readable MAC address", device)
		return
	}
	target.ManagementMode = spec.MgmtModeSingle
	target.ManagementTargetName = device
	target.ManagementIface1 = device
	target.ManagementMAC1 = mac
	target.ManagementTopologyObserved = true

	// Any OTHER addressed management-capable NIC is deliberately not recorded.
	// Discover records what IS the management port; inventing a bond from two
	// addressed NICs would misrepresent the machine.
	recordedIP := ""
	for _, candidate := range target.Management {
		if candidate.Iface == device {
			recordedIP = candidate.IP
			break
		}
	}
	seen := map[string]bool{}
	for _, candidate := range target.Management {
		name := strings.TrimSpace(candidate.Iface)
		if name == "" || name == device || seen[name] {
			continue
		}
		seen[name] = true
		target.ManagementNotices = append(target.ManagementNotices, ManagementTopologyNotice{
			Host:          target.Name,
			RecordedIface: device,
			RecordedIP:    recordedIP,
			SkippedIface:  name,
			SkippedIP:     candidate.IP,
			SkippedPrefix: candidate.Prefix,
		})
	}
}

// printManagementTopologyNotices renders the notice that a second addressed
// management-capable NIC was deliberately not recorded. It is a banner, not a
// WARN line in the stream: operations staff must not scroll past it, and --yes
// does not suppress it. It is advisory and never fails the run.
func printManagementTopologyNotices(output io.Writer, notices []ManagementTopologyNotice) {
	for _, notice := range notices {
		recorded := notice.RecordedIface
		if notice.RecordedIP != "" {
			recorded = fmt.Sprintf("%s (%s)", notice.RecordedIface, notice.RecordedIP)
		}
		skipped := notice.SkippedIface
		if notice.SkippedIP != "" {
			if notice.SkippedPrefix > 0 {
				skipped = fmt.Sprintf("%s (%s/%d)", notice.SkippedIface, notice.SkippedIP, notice.SkippedPrefix)
			} else {
				skipped = fmt.Sprintf("%s (%s)", notice.SkippedIface, notice.SkippedIP)
			}
		}
		fmt.Fprintln(output)
		fmt.Fprintln(output, "================================================================================")
		fmt.Fprintln(output, "ATTENTION - OPERATOR REVIEW REQUIRED: UNRECORDED MANAGEMENT NIC")
		fmt.Fprintln(output, "================================================================================")
		fmt.Fprintf(output, "  host:                %s\n", notice.Host)
		fmt.Fprintf(output, "  recorded management: %s\n", recorded)
		fmt.Fprintf(output, "  NOT recorded:        %s\n", skipped)
		fmt.Fprintln(output)
		fmt.Fprintln(output, "  The interface above IS addressed on the target and is management-capable,")
		fmt.Fprintln(output, "  but it was deliberately NOT written into the inventory. Discover records")
		fmt.Fprintln(output, "  only the interface that actually carries the management role; two")
		fmt.Fprintln(output, "  addressed NICs are not a bond and are never invented into one.")
		fmt.Fprintln(output)
		fmt.Fprintln(output, "  Review this machine and decide whether the second NIC must become part of")
		fmt.Fprintln(output, "  the management topology. This notice is advisory and does not fail the run.")
		fmt.Fprintln(output, "================================================================================")
		fmt.Fprintln(output)
	}
}

func recommendDiscoveredNetwork(target Target, facts []nicdetect.Facts) nicdetect.Decision {
	plan := nicdetect.Plan{
		ManagementCount:    1,
		RDMACount:          len(target.RDMA),
		AllowRDMAExpansion: true,
		ManagementHints:    []nicdetect.SlotHint{{Index: 0, IP: target.Address}},
	}
	for idx, item := range target.RDMA {
		prefix, _ := strconv.Atoi(strings.TrimSpace(item.Prefix))
		plan.RDMAHints = append(plan.RDMAHints, nicdetect.SlotHint{Index: idx, Name: item.Name, MAC: item.MAC, IP: item.IP, Prefix: prefix})
	}
	return nicdetect.Recommend(plan, facts)
}

func acceptableAutomaticDecision(decision nicdetect.Decision) bool {
	return (decision.Confidence == nicdetect.ConfidenceExact || decision.Confidence == nicdetect.ConfidenceStrong) && len(decision.Management) == 1 && len(decision.RDMA) > 0
}

func applyDiscoveryDecision(target *Target, decision nicdetect.Decision) {
	if len(decision.Management) == 1 {
		target.ManagementIface = decision.Management[0].NIC.Name
		target.ManagementMAC = decision.Management[0].NIC.MAC
		if address, ok := preferredFactAddress(decision.Management[0].NIC); ok {
			target.Address = address.IP
		}
	}
	if len(decision.RDMA) == 0 {
		return
	}
	records := make([]spec.RDMARecord, 0, len(decision.RDMA))
	for _, binding := range decision.RDMA {
		address, ok := preferredFactAddress(binding.NIC)
		if !ok {
			continue
		}
		record := spec.RDMARecord{Name: binding.NIC.Name, MAC: binding.NIC.MAC, IP: address.IP, Prefix: strconv.Itoa(address.Prefix)}
		if slot := binding.Slot; slot >= 0 && slot < len(target.RDMA) {
			planned := target.RDMA[slot]
			record.Prefix = firstNonEmpty(planned.Prefix, record.Prefix)
			record.Gateway = planned.Gateway
			record.Table = planned.Table
			record.RouteCIDR = planned.RouteCIDR
			record.RailID = planned.RailID
			target.RDMA[slot] = record
			continue
		}
		records = append(records, record)
	}
	if len(records) > 0 {
		target.RDMA = append(target.RDMA, records...)
	}
}

// printDiscoverGatewayReminders reports every slot whose gateway still needs a
// human decision. Discovery now reads gateways from the target's routing
// tables, so an unset gateway means no fact was observed rather than that
// discovery never looked.
func printDiscoverGatewayReminders(output io.Writer, targets []Target) {
	missing := false
	for _, target := range targets {
		for idx, item := range target.RDMA {
			gateway := strings.TrimSpace(item.Gateway)
			if gateway == "" {
				gateway = "(not observed on the target)"
				missing = true
			}
			fmt.Fprintf(output, "WARN discover gateway %s rdma%d iface=%s ip=%s gateway=%s\n", target.Name, idx+1, item.Name, item.IP, gateway)
		}
	}
	if missing {
		fmt.Fprintln(output, "WARN discover could not observe every rdmaN_gateway; fill the remaining slots before apply, which requires them")
	}
}

func preferredFactAddress(fact nicdetect.Facts) (nicdetect.Address, bool) {
	for _, address := range fact.Addresses {
		if normalizedIPv4(address.IP) != "" {
			return address, true
		}
	}
	return nicdetect.Address{}, false
}

func enrichDiscoveryCandidates(mgmt []discoveredIPv4Address, rdma []discoveredRDMAInterface, facts []nicdetect.Facts, decision nicdetect.Decision) ([]discoveredIPv4Address, []discoveredRDMAInterface) {
	factByName := map[string]nicdetect.Facts{}
	for _, fact := range facts {
		factByName[strings.ToLower(fact.Name)] = fact
	}
	mgmtBinding := map[string]nicdetect.Binding{}
	for _, binding := range decision.Management {
		mgmtBinding[strings.ToLower(binding.NIC.Name)] = binding
	}
	rdmaBinding := map[string]nicdetect.Binding{}
	for _, binding := range decision.RDMA {
		rdmaBinding[strings.ToLower(binding.NIC.Name)] = binding
	}
	for idx := range mgmt {
		fact := factByName[strings.ToLower(mgmt[idx].Iface)]
		copyFactToManagementCandidate(&mgmt[idx], fact)
		if binding, ok := mgmtBinding[strings.ToLower(mgmt[idx].Iface)]; ok {
			mgmt[idx].Reason = binding.Reason
			mgmt[idx].Confidence = binding.Confidence
		} else {
			mgmt[idx].Reason = "available IPv4 interface"
			mgmt[idx].Confidence = decision.Confidence
		}
	}
	for idx := range rdma {
		fact := factByName[strings.ToLower(rdma[idx].Name)]
		copyFactToRDMACandidate(&rdma[idx], fact)
		if binding, ok := rdmaBinding[strings.ToLower(rdma[idx].Name)]; ok {
			rdma[idx].Reason = binding.Reason
			rdma[idx].Confidence = binding.Confidence
		} else {
			rdma[idx].Reason = "RDMA-capable candidate"
			rdma[idx].Confidence = decision.Confidence
		}
	}
	return mgmt, rdma
}

func copyFactToManagementCandidate(candidate *discoveredIPv4Address, fact nicdetect.Facts) {
	candidate.MAC = fact.MAC
	candidate.MaxSpeedMbps = fact.MaxSpeedMbps
	candidate.CurrentSpeedMbps = fact.CurrentSpeedMbps
	candidate.MTU = fact.MTU
	candidate.Model = fact.Model
	candidate.LinkUp = fact.LinkUp
	candidate.LinkKnown = fact.LinkKnown
}

func copyFactToRDMACandidate(candidate *discoveredRDMAInterface, fact nicdetect.Facts) {
	candidate.MAC = fact.MAC
	candidate.MaxSpeedMbps = fact.MaxSpeedMbps
	candidate.CurrentSpeedMbps = fact.CurrentSpeedMbps
	candidate.MTU = fact.MTU
	candidate.Model = fact.Model
	candidate.LinkUp = fact.LinkUp
	candidate.LinkKnown = fact.LinkKnown
	for _, address := range fact.Addresses {
		if normalizedIPv4(address.IP) == normalizedIPv4(candidate.IP) {
			candidate.Prefix = address.Prefix
			break
		}
	}
}

func parseShowGIDs(output string) []discoveredRDMAInterface {
	type candidate struct {
		item discoveredRDMAInterface
		rank int
	}
	byName := map[string]candidate{}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || strings.EqualFold(fields[0], "DEV") || strings.HasPrefix(fields[0], "---") {
			continue
		}
		ip := ""
		ipIndex := -1
		for idx, field := range fields {
			if parsed := net.ParseIP(field); parsed != nil && usableDiscoveredIPv4(field) {
				ip = parsed.String()
				ipIndex = idx
				break
			}
		}
		if ip == "" || ipIndex < 0 || len(fields) == 0 {
			continue
		}
		iface := fields[len(fields)-1]
		if shouldIgnoreDiscoveredIface(iface) {
			continue
		}
		version := ""
		if ipIndex+1 < len(fields) {
			version = fields[ipIndex+1]
		}
		rank := 2
		if strings.EqualFold(version, "v1") {
			rank = 1
		}
		current, ok := byName[iface]
		if ok && current.rank <= rank {
			continue
		}
		byName[iface] = candidate{
			item: discoveredRDMAInterface{
				Name:     iface,
				IP:       ip,
				IBDevice: fields[0],
			},
			rank: rank,
		}
	}
	items := make([]discoveredRDMAInterface, 0, len(byName))
	for _, item := range byName {
		items = append(items, item.item)
	}
	sort.Slice(items, func(i, j int) bool {
		left := ipv4SortKey(items[i].IP)
		right := ipv4SortKey(items[j].IP)
		if left != right {
			return left < right
		}
		return items[i].Name < items[j].Name
	})
	return items
}

func shouldIgnoreDiscoveredIface(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == "lo" || name == "bond0" || strings.HasPrefix(name, "bond") {
		return true
	}
	return isVirtualOverlayIface(name)
}

func ipv4SortKey(value string) uint32 {
	ip := net.ParseIP(strings.TrimSpace(value)).To4()
	if ip == nil {
		return 0
	}
	return uint32(ip[0])<<24 | uint32(ip[1])<<16 | uint32(ip[2])<<8 | uint32(ip[3])
}

func describeDiscoveredRDMARecords(records []spec.RDMARecord, candidates []discoveredRDMAInterface) string {
	byName := map[string]discoveredRDMAInterface{}
	for _, item := range candidates {
		byName[item.Name] = item
	}
	parts := make([]string, 0, len(records))
	for idx, record := range records {
		candidate := byName[record.Name]
		parts = append(parts, fmt.Sprintf("rdma%d=%s/%s(%s,%s)", idx+1, record.Name, record.IP, candidate.IBDevice, candidate.Reason))
	}
	return strings.Join(parts, ", ")
}

func prefixString(prefix int) string {
	if prefix <= 0 {
		return ""
	}
	return strconv.Itoa(prefix)
}

func confirmDiscoveredNetwork(opts DiscoverOptions, targets []Target, mgmt map[string][]discoveredIPv4Address, discovered map[string][]discoveredRDMAInterface) ([]Target, error) {
	fmt.Fprintln(opts.Output, "Auto-discovered network inventory:")
	for _, target := range targets {
		fmt.Fprintf(opts.Output, "  %s mgmt_ip=%s\n", target.Name, target.Address)
		for idx, item := range discovered[target.Name] {
			fmt.Fprintf(opts.Output, "  %s rdma%d name=%s ip=%s ib_device=%s\n", target.Name, idx+1, item.Name, item.IP, item.IBDevice)
		}
	}
	if !terminalFile(os.Stdin) || !terminalFile(os.Stdout) {
		return nil, fmt.Errorf("interactive RDMA discovery confirmation requires a terminal; rerun with --yes to accept auto-discovered fields or --dry-run to preview without writing")
	}
	return runNetworkDiscoveryReview(targets, mgmt, discovered)
}

func updateDelimitedInventoryRDMA(path string, targets []Target) error {
	for idx := range targets {
		targets[idx].DeleteUnmatchedRDMA = true
	}
	_, _, err := updateDelimitedInventoryRDMAWithChange(path, targets)
	return err
}

func updateDelimitedInventoryRDMAWithChange(path string, targets []Target) (int, int, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".csv" && ext != ".tsv" && ext != ".txt" {
		return 0, 0, fmt.Errorf("discover inventory write-back supports only .csv/.tsv/.txt, got %s", ext)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("read inventory for RDMA update: %w", err)
	}
	delimiter := detectDelimitedInventoryDelimiter(data)
	reader := csv.NewReader(bytes.NewReader(data))
	reader.Comma = delimiter
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true
	rows, err := reader.ReadAll()
	if err != nil {
		return 0, 0, fmt.Errorf("parse inventory for RDMA update: %w", err)
	}
	if len(rows) == 0 {
		return 0, 0, fmt.Errorf("inventory is empty")
	}
	targetByKey, err := targetIndexByInventoryKey(targets)
	if err != nil {
		return 0, 0, err
	}
	header := append([]string{}, rows[0]...)
	headerIndex := map[string]int{}
	for idx, value := range header {
		headerIndex[canonicalInventoryHeader(value)] = idx
	}
	for _, key := range []string{"mgmt_ip"} {
		if _, ok := headerIndex[key]; ok {
			continue
		}
		headerIndex[key] = len(header)
		header = append(header, key)
	}
	// The management prefix/gateway columns are only added when a fact was
	// actually observed on a target, so an inventory that discover cannot
	// enrich keeps its original shape.
	if anyTargetHasManagementFacts(targets) {
		for _, key := range []string{"mgmt_prefix", "mgmt_gateway"} {
			if _, ok := headerIndex[key]; ok {
				continue
			}
			headerIndex[key] = len(header)
			header = append(header, key)
		}
	}
	// The management topology columns are standard inventory schema columns
	// (mgmt_mode, mgmt_target_name, mgmt_iface1/2, mgmt_mac1/2). They are only
	// appended when discovery actually resolved a topology, so an inventory
	// discover cannot enrich keeps its original header shape.
	if anyTargetHasManagementTopology(targets) {
		for _, key := range []string{"mgmt_mode", "mgmt_target_name", "mgmt_iface1", "mgmt_mac1", "mgmt_iface2", "mgmt_mac2"} {
			if _, ok := headerIndex[key]; ok {
				continue
			}
			headerIndex[key] = len(header)
			header = append(header, key)
		}
	}
	beforeSlots := inventoryRDMAHeaderSlots(header)
	maxRDMA := 0
	for _, target := range targets {
		if len(target.RDMA) > maxRDMA {
			maxRDMA = len(target.RDMA)
		}
	}
	fieldLayout := inventoryRDMAFieldLayout(header)
	for idx := 1; idx <= maxRDMA; idx++ {
		for _, field := range fieldLayout {
			key := fmt.Sprintf("rdma%d_%s", idx, field)
			if _, ok := headerIndex[key]; ok {
				continue
			}
			headerIndex[key] = len(header)
			header = append(header, key)
		}
	}
	rows[0] = header
	matchedTargets := map[int]int{}
	for rowIdx := 1; rowIdx < len(rows); rowIdx++ {
		row := rows[rowIdx]
		if len(row) < len(header) {
			row = append(row, make([]string, len(header)-len(row))...)
		}
		targetIndex, ok := targetIndexForInventoryRow(row, headerIndex, targetByKey)
		if !ok {
			rows[rowIdx] = row
			continue
		}
		if previousRow, exists := matchedTargets[targetIndex]; exists {
			return 0, 0, fmt.Errorf("inventory conflict: target %s matches multiple rows (%d and %d); remove the duplicate row before discover write-back", targets[targetIndex].Name, previousRow+1, rowIdx+1)
		}
		matchedTargets[targetIndex] = rowIdx
		writeTargetInventoryFields(row, headerIndex, targets[targetIndex])
		rows[rowIdx] = row
	}
	for targetIndex, target := range targets {
		if _, ok := matchedTargets[targetIndex]; ok {
			continue
		}
		row := make([]string, len(header))
		writeNewTargetIdentity(row, headerIndex, target)
		writeTargetInventoryFields(row, headerIndex, target)
		rows = append(rows, row)
	}
	var out bytes.Buffer
	writer := csv.NewWriter(&out)
	writer.Comma = delimiter
	if err := writer.WriteAll(rows); err != nil {
		return 0, 0, fmt.Errorf("encode inventory RDMA update: %w", err)
	}
	if err := atomicWriteInventory(path, out.Bytes()); err != nil {
		return 0, 0, err
	}
	afterSlots := beforeSlots
	if maxRDMA > afterSlots {
		afterSlots = maxRDMA
	}
	return beforeSlots, afterSlots, nil
}

// anyTargetHasManagementFacts reports whether discovery observed a management
// prefix or gateway on at least one target. Without an observed fact there is
// nothing to write back, and the inventory header must stay as it was.
func anyTargetHasManagementFacts(targets []Target) bool {
	for _, target := range targets {
		if target.ManagementPrefix > 0 || strings.TrimSpace(target.ManagementGateway) != "" {
			return true
		}
	}
	return false
}

// anyTargetHasManagementTopology reports whether discovery resolved a real
// management topology on at least one target. Without an observed topology
// there is nothing to write back and the inventory header must stay as it was.
func anyTargetHasManagementTopology(targets []Target) bool {
	for _, target := range targets {
		if target.ManagementTopologyObserved {
			return true
		}
	}
	return false
}

func inventoryRDMAHeaderSlots(header []string) int {
	maxSlot := 0
	for _, raw := range header {
		slot, ok := inventoryRDMASlot(canonicalInventoryHeader(raw))
		if ok && slot > maxSlot {
			maxSlot = slot
		}
	}
	return maxSlot
}

func inventoryRDMAFieldLayout(header []string) []string {
	fields := []string{"name", "ip"}
	seen := map[string]bool{"name": true, "ip": true}
	firstSlot := 0
	for _, raw := range header {
		key := canonicalInventoryHeader(raw)
		slot, field, ok := inventoryRDMAField(key)
		if !ok {
			continue
		}
		if firstSlot == 0 {
			firstSlot = slot
		}
		if slot != firstSlot || seen[field] {
			continue
		}
		if isSupportedInventoryRDMAField(field) {
			fields = append(fields, field)
			seen[field] = true
		}
	}
	return fields
}

func inventoryRDMAField(key string) (int, string, bool) {
	slot, ok := inventoryRDMASlot(key)
	if !ok {
		return 0, "", false
	}
	prefix := fmt.Sprintf("rdma%d_", slot)
	field := strings.TrimPrefix(key, prefix)
	return slot, field, field != "" && field != key
}

// sweepInventoryTemps removes temporary inventories left behind by an
// interrupted write-back. Entries owned by a live process are kept.
func sweepInventoryTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), ".envinit-inventory-") {
			continue
		}
		if stagingOwnerAlive(entry.Name(), ".envinit-inventory-") {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}

func isSupportedInventoryRDMAField(field string) bool {
	switch field {
	case "name", "ip", "prefix", "gateway", "mac", "table", "route_cidr", "rail_id", "rail":
		return true
	default:
		return false
	}
}

func atomicWriteInventory(path string, data []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat inventory before write-back: %w", err)
	}
	// The temporary inventory has to sit next to the file it replaces so the
	// rename stays atomic; leftovers from a killed write-back are swept first.
	sweepInventoryTemps(filepath.Dir(path))
	temp, err := os.CreateTemp(filepath.Dir(path), fmt.Sprintf(".envinit-inventory-%d-", os.Getpid()))
	if err != nil {
		return fmt.Errorf("create temporary inventory: %w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(info.Mode().Perm()); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set temporary inventory permissions: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write temporary inventory: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync temporary inventory: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temporary inventory: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace inventory atomically: %w", err)
	}
	return nil
}

func targetIndexByInventoryKey(targets []Target) (map[string]int, error) {
	out := map[string]int{}
	for idx, target := range targets {
		keys := []string{target.InventoryIdentity, target.Input}
		if !target.ExplicitIdentity && target.InventoryMatched {
			keys = append(keys, target.Name, target.Address, target.ExpectedHostname, target.DiscoveredHostname)
		} else if !target.ExplicitIdentity {
			// A bare SSH endpoint whose remote hostname did not match inventory is
			// intentionally a new row. Do not let a newly discovered management IP
			// redirect write-back into an unrelated existing row.
			keys = []string{target.InventoryIdentity, target.DiscoveredHostname, target.Name}
		}
		for _, key := range keys {
			key = strings.ToLower(strings.TrimSpace(key))
			if key == "" {
				continue
			}
			if existing, ok := out[key]; ok && existing != idx {
				return nil, fmt.Errorf("discover target conflict: %q matches both %s and %s", key, targets[existing].Name, target.Name)
			}
			out[key] = idx
		}
	}
	return out, nil
}

func writeNewTargetIdentity(row []string, headerIndex map[string]int, target Target) {
	hostID := firstNonEmpty(target.InventoryIdentity, target.Input, target.Name, target.ExpectedHostname, target.Address)
	hostname := firstNonEmpty(target.DiscoveredHostname, target.ExpectedHostname, target.Name, target.Input)
	setFirstExistingInventoryField(row, headerIndex, []string{"host_id", "host", "node_id", "asset_tag"}, hostID)
	setFirstExistingInventoryField(row, headerIndex, []string{"hostname", "node", "machine"}, hostname)
}

func writeTargetInventoryFields(row []string, headerIndex map[string]int, target Target) {
	managementIP := strings.TrimSpace(target.Address)
	if parsed := net.ParseIP(managementIP); parsed != nil && parsed.To4() != nil {
		row[headerIndex["mgmt_ip"]] = managementIP
	}
	if !target.ExplicitIdentity {
		setFirstExistingInventoryField(row, headerIndex, []string{"hostname", "node", "machine"}, firstNonEmpty(target.DiscoveredHostname, target.ExpectedHostname, target.Name))
	}
	// An observed fact overwrites the inventory value; an unobserved one leaves
	// the planned value alone, so a human-confirmed plan is never blanked.
	if target.ManagementPrefix > 0 {
		setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_prefix"}, strconv.Itoa(target.ManagementPrefix))
	}
	if strings.TrimSpace(target.ManagementGateway) != "" {
		setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_gateway"}, target.ManagementGateway)
	}
	// mgmt_iface1/mgmt_mac1 are written here as well as by
	// writeManagementTopologyFields, because a target whose topology could not
	// be resolved must still record the interface that carries management.
	writeManagementTopologyFields(row, headerIndex, target)
	if target.DeleteUnmatchedRDMA || !target.PreserveUnmatchedRDMA {
		for key, column := range headerIndex {
			slot, ok := inventoryRDMASlot(key)
			if ok && slot > len(target.RDMA) && column < len(row) {
				row[column] = ""
			}
		}
	}
	for idx, item := range target.RDMA {
		values := map[string]string{
			"name":       item.Name,
			"ip":         item.IP,
			"prefix":     item.Prefix,
			"gateway":    item.Gateway,
			"mac":        item.MAC,
			"table":      item.Table,
			"route_cidr": item.RouteCIDR,
			"rail_id":    item.RailID,
			"rail":       item.RailID,
		}
		for field, value := range values {
			column, ok := headerIndex[fmt.Sprintf("rdma%d_%s", idx+1, field)]
			if ok && column < len(row) && strings.TrimSpace(value) != "" {
				row[column] = strings.TrimSpace(value)
			}
		}
	}
}

// writeManagementTopologyFields records the target's actual management topology.
//
// Discover records what IS on the machine, so a resolved topology overwrites the
// inventory slots. This is the one authorized exception to "never blank a
// non-empty value": when the observed mode is single, a pre-existing
// mgmt_iface2/mgmt_mac2 pair is CLEARED, because a stale bond pair left in the
// CSV would make spec.ResolveMachine reject the row or derive the wrong mode.
//
// Nothing is written when no topology was observed; an unresolved target keeps
// whatever the operator planned.
func writeManagementTopologyFields(row []string, headerIndex map[string]int, target Target) {
	if !target.ManagementTopologyObserved {
		// No topology was resolved, so keep the historical behavior: record the
		// interface that carries management and leave every other slot alone.
		setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_iface1", "mgmt_port1"}, target.ManagementIface)
		setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_mac1", "mgmt_port1_mac"}, target.ManagementMAC)
		return
	}
	setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_mode", "management_mode"}, target.ManagementMode)
	setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_target_name", "management_target_name"}, target.ManagementTargetName)
	setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_iface1", "mgmt_port1"}, target.ManagementIface1)
	setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_mac1", "mgmt_port1_mac"}, target.ManagementMAC1)
	// The second slot is written verbatim, empty included: a single-mode machine
	// must not keep a stale bond member.
	setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_iface2", "mgmt_port2"}, target.ManagementIface2)
	setFirstExistingInventoryField(row, headerIndex, []string{"mgmt_mac2", "mgmt_port2_mac"}, target.ManagementMAC2)
}

func inventoryRDMASlot(key string) (int, bool) {
	if !strings.HasPrefix(key, "rdma") {
		return 0, false
	}
	rest := strings.TrimPrefix(key, "rdma")
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 || end >= len(rest) || rest[end] != '_' {
		return 0, false
	}
	slot, err := strconv.Atoi(rest[:end])
	return slot, err == nil && slot > 0
}

func setFirstExistingInventoryField(row []string, headerIndex map[string]int, keys []string, value string) {
	value = strings.TrimSpace(value)
	for _, key := range keys {
		idx, ok := headerIndex[key]
		if ok && idx < len(row) {
			row[idx] = value
			return
		}
	}
}

func detectDelimitedInventoryDelimiter(data []byte) rune {
	firstLine := string(data)
	if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	best := ','
	bestCount := -1
	for _, candidate := range []rune{',', '\t', ';'} {
		count := strings.Count(firstLine, string(candidate))
		if count > bestCount {
			best = candidate
			bestCount = count
		}
	}
	return best
}

func canonicalInventoryHeader(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	replacer := strings.NewReplacer("-", "_", " ", "_", "/", "_", ".", "_", "(", "", ")", "")
	raw = replacer.Replace(raw)
	return strings.Trim(raw, "_")
}

func targetIndexForInventoryRow(row []string, headerIndex map[string]int, targets map[string]int) (int, bool) {
	for _, header := range []string{"host_id", "host", "hostname", "node", "machine", "mgmt_ip", "bond_ip", "management_ip"} {
		idx, ok := headerIndex[header]
		if !ok || idx >= len(row) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(row[idx]))
		if key == "" {
			continue
		}
		if targetIndex, ok := targets[key]; ok {
			return targetIndex, true
		}
	}
	return 0, false
}

func terminalFile(file *os.File) bool {
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

// discoveredRDMARoute is the routing fact discovery observed for one RDMA
// interface. Gateway and Table are only set when a route whose dev is that very
// interface exists, so an empty value always means "not observed" and never
// overwrites a human-confirmed planning value.
type discoveredRDMARoute struct {
	Iface   string
	IP      string
	Gateway string
	Table   string
	Source  string
}

// rdmaRouteDiscoveryCommand collects every routing fact in one round trip.
// `ip route show table all` dumps the main table and every policy table, so a
// second SSH call is not needed to read a policy table discovered from
// `ip rule show`. `route -n` is a cross-check for hosts without iproute2.
func rdmaRouteDiscoveryCommand() string {
	return strings.Join([]string{
		"ip -o -4 rule show 2>/dev/null || true",
		"printf '\\n--RULES--\\n'",
		"ip -o -4 route show table all 2>/dev/null || true",
		"printf '\\n--ROUTES--\\n'",
		"route -n 2>/dev/null || true",
	}, "; ")
}

func discoverTargetRDMARoutes(ctx context.Context, opts DiscoverOptions, target Target) ([]discoveredRDMARoute, error) {
	output, err := runNetworkDiscoveryCommandContext(ctx, opts, target, rdmaRouteDiscoveryCommand())
	if err != nil {
		return nil, fmt.Errorf("discover RDMA routes for %s: %w", target.Name, err)
	}
	return parseRDMARouteDiscovery(output), nil
}

// ipRoute is one parsed `ip -o -4 route show` line.
type ipRoute struct {
	Prefix  string
	Via     string
	Dev     string
	Table   string
	Src     string
	OnLink  bool
	Default bool
}

// ipRule is one parsed `ip -o -4 rule show` line.
type ipRule struct {
	From string
	Oif  string
	// Table is the numeric table id; named tables (main/local/default) are
	// skipped because no RDMA policy route can live in them.
	Table string
}

func parseIPRules(section string) []ipRule {
	var rules []ipRule
	for _, line := range strings.Split(section, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		rule := ipRule{}
		for idx, field := range fields {
			switch field {
			case "from":
				if idx+1 < len(fields) {
					rule.From = fields[idx+1]
				}
			case "oif":
				if idx+1 < len(fields) {
					rule.Oif = fields[idx+1]
				}
			case "lookup", "table":
				if idx+1 < len(fields) && isNumericTableID(fields[idx+1]) {
					rule.Table = fields[idx+1]
				}
			}
		}
		if rule.Table == "" {
			continue
		}
		rules = append(rules, rule)
	}
	return rules
}

func isNumericTableID(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parseIPRoutes(section string) []ipRoute {
	var routes []ipRoute
	for _, line := range strings.Split(section, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		route := ipRoute{Prefix: fields[0], Default: fields[0] == "default"}
		for idx, field := range fields {
			switch field {
			case "via":
				if idx+1 < len(fields) && normalizedIPv4(fields[idx+1]) != "" {
					route.Via = fields[idx+1]
				}
			case "dev":
				if idx+1 < len(fields) {
					route.Dev = fields[idx+1]
				}
			case "table":
				if idx+1 < len(fields) && isNumericTableID(fields[idx+1]) {
					route.Table = fields[idx+1]
				}
			case "src":
				if idx+1 < len(fields) {
					route.Src = fields[idx+1]
				}
			}
		}
		if route.Table == "" {
			// `ip route show table all` omits the table token for the main table.
			route.Table = "main"
		}
		if route.Dev == "" {
			continue
		}
		routes = append(routes, route)
	}
	return routes
}

// legacyRoute is one parsed `route -n` row.
type legacyRoute struct {
	Destination string
	Gateway     string
	Flags       string
	Iface       string
}

func parseLegacyRoutes(section string) []legacyRoute {
	var routes []legacyRoute
	for _, line := range strings.Split(section, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 8 {
			continue
		}
		if strings.EqualFold(fields[0], "Destination") {
			continue
		}
		routes = append(routes, legacyRoute{
			Destination: fields[0],
			Gateway:     fields[1],
			Flags:       fields[3],
			Iface:       fields[7],
		})
	}
	return routes
}

// parseRDMARouteDiscovery resolves a per-interface gateway and routing table
// from the combined discovery output. The chain is strictly fact-based:
//
//  1. policy routing: a rule matching the slot IP or the slot interface selects
//     a table, and that table's `default via` on the slot interface is used;
//  2. a main-table route for the slot's own subnet with an explicit `via` on
//     the slot interface;
//  3. the main-table default route, but only when its dev is the slot
//     interface;
//  4. `route -n`, ignoring on-link rows (no `G` flag) whose Gateway column
//     holds the host's own address.
//
// A route whose dev is a different interface is never used: filling the
// management default gateway into an RDMA slot would be a fabricated fact.
func parseRDMARouteDiscovery(output string) []discoveredRDMARoute {
	sections := map[string]string{}
	current := "rules"
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case "--RULES--":
			current = "routes"
			continue
		case "--ROUTES--":
			current = "legacy"
			continue
		}
		sections[current] += line + "\n"
	}
	rules := parseIPRules(sections["rules"])
	routes := parseIPRoutes(sections["routes"])
	legacy := parseLegacyRoutes(sections["legacy"])

	byIface := map[string]*discoveredRDMARoute{}
	add := func(iface, ip, gateway, table, source string) {
		if strings.TrimSpace(iface) == "" || strings.TrimSpace(gateway) == "" {
			return
		}
		key := strings.ToLower(iface)
		if existing, ok := byIface[key]; ok {
			// Policy routing outranks the main-table fallbacks.
			if existing.Source == "policy-rule" {
				return
			}
			if source != "policy-rule" {
				return
			}
		}
		byIface[key] = &discoveredRDMARoute{Iface: iface, IP: ip, Gateway: gateway, Table: table, Source: source}
	}

	for _, rule := range rules {
		for _, route := range routes {
			if route.Table != rule.Table || route.Via == "" {
				continue
			}
			if !route.Default {
				continue
			}
			if rule.Oif != "" && rule.Oif != route.Dev {
				continue
			}
			add(route.Dev, rule.From, route.Via, rule.Table, "policy-rule")
		}
	}

	for _, route := range routes {
		if route.Table != "main" || route.Via == "" {
			continue
		}
		if route.Default {
			add(route.Dev, "", route.Via, "", "main-default")
			continue
		}
		if _, _, err := net.ParseCIDR(route.Prefix); err != nil {
			continue
		}
		add(route.Dev, "", route.Via, "", "main-subnet")
	}

	for _, route := range legacy {
		// An on-link row repeats the host's own address in the Gateway column and
		// carries no `G` flag. That is not a next hop.
		if !strings.Contains(route.Flags, "G") {
			continue
		}
		if normalizedIPv4(route.Gateway) == "" {
			continue
		}
		source := "route-n"
		if route.Destination == "0.0.0.0" {
			source = "route-n-default"
		}
		add(route.Iface, "", route.Gateway, "", source)
	}

	out := make([]discoveredRDMARoute, 0, len(byIface))
	for _, item := range byIface {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Iface < out[j].Iface })
	return out
}

// applyRDMARouteFacts writes observed gateways and tables onto the target's
// RDMA slots. Only a slot whose interface carries a matching route is touched,
// and a discovered fact overwrites the existing value while an absent fact
// leaves it alone.
func applyRDMARouteFacts(target *Target, routes []discoveredRDMARoute, output io.Writer) {
	if len(routes) == 0 {
		return
	}
	byIface := map[string]discoveredRDMARoute{}
	for _, route := range routes {
		byIface[strings.ToLower(strings.TrimSpace(route.Iface))] = route
	}
	for idx := range target.RDMA {
		slot := &target.RDMA[idx]
		route, ok := byIface[strings.ToLower(strings.TrimSpace(slot.Name))]
		if !ok {
			continue
		}
		if strings.TrimSpace(route.Gateway) != "" && route.Gateway != strings.TrimSpace(slot.Gateway) {
			if previous := strings.TrimSpace(slot.Gateway); previous != "" {
				fmt.Fprintf(output, "INFO discover gateway %s rdma%d: %s -> %s (%s)\n", target.Name, idx+1, previous, route.Gateway, route.Source)
			} else {
				fmt.Fprintf(output, "INFO discover gateway %s rdma%d: %s (%s)\n", target.Name, idx+1, route.Gateway, route.Source)
			}
			slot.Gateway = route.Gateway
		}
		if strings.TrimSpace(route.Table) != "" && route.Table != strings.TrimSpace(slot.Table) {
			if previous := strings.TrimSpace(slot.Table); previous != "" {
				fmt.Fprintf(output, "INFO discover table %s rdma%d: %s -> %s (ip rule)\n", target.Name, idx+1, previous, route.Table)
			}
			slot.Table = route.Table
		}
	}
}

// rdmaRouteFactFor returns the observed route for one interface name.
func rdmaRouteFactFor(routes []discoveredRDMARoute, iface string) (discoveredRDMARoute, bool) {
	key := strings.ToLower(strings.TrimSpace(iface))
	for _, route := range routes {
		if strings.ToLower(strings.TrimSpace(route.Iface)) == key {
			return route, true
		}
	}
	return discoveredRDMARoute{}, false
}
