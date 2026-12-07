package checker

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"envinit/internal/spec"
)

func collectNICCounterSnapshots(opts Options, targets []Target, phase string) (map[string]nicCounterSnapshot, []string) {
	snapshots := map[string]nicCounterSnapshot{}
	var failures []string
	for _, target := range targets {
		interfaces := targetCounterInterfaces(opts.Bundle, target)
		if len(interfaces) == 0 {
			fmt.Fprintf(opts.Output, "WARN nic-counters %s %s: no RDMA interfaces configured; continuing\n", phase, target.Name)
			continue
		}
		command := nicCounterCommand(interfaces)
		if opts.DryRun {
			fmt.Fprintf(opts.Output, "dry-run nic-counters %s %s: %s\n", phase, target.Name, command)
			continue
		}
		output, err := runCheckCommand(opts, target, command)
		if err != nil {
			message := fmt.Sprintf("nic-counters %s %s: %v", phase, target.Name, err)
			failures = append(failures, message)
			fmt.Fprintf(opts.Output, "FAIL %s\n", message)
			continue
		}
		snapshots[targetKey(target)] = parseNICCounterOutput(output)
	}
	return snapshots, failures
}

func targetCounterInterfaces(bundle spec.Bundle, target Target) []string {
	maxItems := targetRDMAInterfaceCount(bundle, target)
	interfaces := make([]string, 0, maxItems)
	seen := map[string]bool{}
	for idx := 0; idx < maxItems; idx++ {
		name := targetRDMAInterfaceName(bundle, target, idx)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		interfaces = append(interfaces, name)
	}
	return interfaces
}

func targetRDMAInterfaceCount(bundle spec.Bundle, target Target) int {
	if len(target.RDMA) > 0 {
		return len(target.RDMA)
	}
	if !target.LegacySchema {
		return 0
	}
	return len(bundle.Defaults.RDMAInterfaces)
}

func targetRDMAInterfaceName(bundle spec.Bundle, target Target, index int) string {
	if index >= 0 && index < len(target.RDMA) {
		if name := strings.TrimSpace(target.RDMA[index].Name); name != "" {
			return name
		}
	}
	if target.LegacySchema && index >= 0 && index < len(bundle.Defaults.RDMAInterfaces) {
		return strings.TrimSpace(bundle.Defaults.RDMAInterfaces[index].Name)
	}
	return ""
}

func resolveBandwidthGroups(opts Options, targets []Target) (resolvedRDMAGroups, error) {
	out := resolvedRDMAGroups{}
	for _, target := range targets {
		groupCount := targetRDMAInterfaceCount(opts.Bundle, target)
		if groupCount == 0 && len(opts.Bundle.Check.Bandwidth.RDMAGroups) > 0 {
			groupCount = len(opts.Bundle.Check.Bandwidth.RDMAGroups)
		}
		if groupCount == 0 {
			return nil, fmt.Errorf("resolve rdma groups for %s: inventory and bundle defaults contain no RDMA interfaces", target.Name)
		}
		groups := make([]spec.CheckRDMAGroup, groupCount)
		copy(groups, opts.Bundle.Check.Bandwidth.RDMAGroups)
		for idx := range groups {
			iface := targetRDMAInterfaceName(opts.Bundle, target, idx)
			iface = strings.TrimSpace(iface)
			if iface == "" {
				if strings.TrimSpace(groups[idx].IBDevice) == "" {
					return nil, fmt.Errorf("resolve rdma group for %s rdma%d: inventory is missing rdma%d_name", target.Name, idx+1, idx+1)
				}
				continue
			}
			if opts.DryRun && !opts.RunXCCL && strings.TrimSpace(opts.Bundle.Check.Bandwidth.MmapDevice) == "" {
				if strings.TrimSpace(groups[idx].IBDevice) == "" {
					groups[idx].IBDevice = fmt.Sprintf("<resolve-ib-device:%s>", iface)
				}
				continue
			}
			if opts.DryRun && !opts.RunXCCL && strings.TrimSpace(groups[idx].IBDevice) != "" && len(groups[idx].XPUOffsets) > 0 {
				continue
			}
			device, err := resolveIBDeviceForInterface(opts, target, iface)
			if err != nil {
				return nil, err
			}
			configured := strings.TrimSpace(groups[idx].IBDevice)
			groups[idx].IBDevice = device
			if opts.DryRun {
				fmt.Fprintf(opts.Output, "dry-run discovery rdma group: %s rdma%d iface=%s ib_device=%s\n", target.Name, idx+1, iface, device)
			} else if configured != "" && configured != device {
				fmt.Fprintf(opts.Output, "WARN rdma group resolve: %s rdma%d iface=%s configured_ib_device=%s actual_ib_device=%s; using actual device\n", target.Name, idx+1, iface, configured, device)
			} else {
				fmt.Fprintf(opts.Output, "INFO rdma group resolve: %s rdma%d iface=%s ib_device=%s\n", target.Name, idx+1, iface, device)
			}
		}
		out[targetKey(target)] = groups
	}
	return out, nil
}

func resolveIBDeviceForInterface(opts Options, target Target, iface string) (string, error) {
	command := resolveIBDeviceCommand(iface)
	output, err := runDiscoveryCommand(opts, target, command)
	if err != nil {
		return "", fmt.Errorf("resolve ib device for %s %s: %w", target.Name, iface, err)
	}
	devices := parseResolvedIBDevices(output)
	if len(devices) == 0 {
		return "", fmt.Errorf("resolve ib device for %s %s: no infiniband device found under /sys/class/net/%s/device/infiniband", target.Name, iface, iface)
	}
	if len(devices) > 1 {
		return "", fmt.Errorf("resolve ib device for %s %s: multiple infiniband devices found: %s", target.Name, iface, strings.Join(devices, ", "))
	}
	return devices[0], nil
}

// runDiscoveryCommand runs a read-only environment-probe command bounded by
// probeTargetPhaseTimeout so a hung xpu-smi/ethtool/sysfs read fails fast with
// a clear timeout instead of stalling until the slower SSH keepalive fires.
func runDiscoveryCommand(opts Options, target Target, command string) (string, error) {
	if opts.CommandRunner != nil {
		return opts.CommandRunner(opts.Bundle.Check, target, command)
	}
	baseCtx := checkContext(opts)
	ctx, cancel := context.WithTimeout(baseCtx, probeTargetPhaseTimeout)
	defer cancel()
	output, err := runCommandStreamingContext(ctx, opts.Bundle.Check, target, command, nil, nil)
	if err != nil && ctx.Err() == context.DeadlineExceeded && baseCtx.Err() == nil {
		return output, fmt.Errorf("probe command on %s exceeded %s and was aborted: %s", target.Name, probeTargetPhaseTimeout, strings.TrimSpace(err.Error()))
	}
	return output, err
}

func resolveIBDeviceCommand(iface string) string {
	quoted := shellQuote(iface)
	return fmt.Sprintf("for d in /sys/class/net/%s/device/infiniband/*; do [ -e \"$d\" ] || continue; basename \"$d\"; done", quoted)
}

func parseResolvedIBDevices(output string) []string {
	seen := map[string]bool{}
	var devices []string
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		devices = append(devices, line)
	}
	sort.Strings(devices)
	return devices
}

// nicCounterCommand collects every counter of every RDMA interface plus the FEC
// statistics that only appear with --include-statistics. Nothing is filtered
// here: classification happens against the whitelist during comparison.
func nicCounterCommand(interfaces []string) string {
	quoted := make([]string, 0, len(interfaces))
	for _, name := range interfaces {
		quoted = append(quoted, shellQuote(name))
	}
	return fmt.Sprintf("for i in %s; do echo __envinit_iface=$i; d=$(ethtool -i \"$i\" 2>/dev/null | sed -n 's/^driver:[[:space:]]*//p'); echo \"__envinit_driver=$i:$d\"; ip -br link show \"$i\" 2>/dev/null || true; ethtool -S \"$i\" 2>/dev/null || true; echo __envinit_fec=$i; ethtool --include-statistics --show-fec \"$i\" 2>/dev/null || true; done", strings.Join(quoted, " "))
}

var fecStatPattern = regexp.MustCompile(`(?i)\b(corrected_blocks|uncorrectable_blocks|corrected_bits)\s*:\s*([0-9]+)`)

func parseNICCounterOutput(output string) nicCounterSnapshot {
	snapshot := nicCounterSnapshot{
		Interfaces: map[string]map[string]int64{},
		FEC:        map[string]map[string]int64{},
		Drivers:    map[string]string{},
	}
	currentInterface := ""
	inFEC := false
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "__envinit_iface=") {
			currentInterface = strings.TrimSpace(strings.TrimPrefix(line, "__envinit_iface="))
			inFEC = false
			if currentInterface != "" && snapshot.Interfaces[currentInterface] == nil {
				snapshot.Interfaces[currentInterface] = map[string]int64{}
			}
			continue
		}
		if strings.HasPrefix(line, "__envinit_fec=") {
			currentInterface = strings.TrimSpace(strings.TrimPrefix(line, "__envinit_fec="))
			inFEC = true
			if currentInterface != "" && snapshot.FEC[currentInterface] == nil {
				snapshot.FEC[currentInterface] = map[string]int64{}
			}
			continue
		}
		if strings.HasPrefix(line, "__envinit_driver=") {
			parts := strings.SplitN(strings.TrimPrefix(line, "__envinit_driver="), ":", 2)
			if len(parts) == 2 {
				snapshot.Drivers[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
			}
			continue
		}
		if currentInterface == "" {
			continue
		}
		if inFEC {
			// Per-lane statistics are summed so before/after stay comparable.
			for _, match := range fecStatPattern.FindAllStringSubmatch(line, -1) {
				value, err := strconv.ParseInt(match[2], 10, 64)
				if err != nil {
					continue
				}
				snapshot.FEC[currentInterface][strings.ToLower(match[1])] += value
			}
			continue
		}
		name, value, ok := parseNICCounterLine(line)
		if !ok {
			continue
		}
		snapshot.Interfaces[currentInterface][name] = value
	}
	return snapshot
}

func parseNICCounterLine(line string) (string, int64, bool) {
	idx := strings.Index(line, ":")
	if idx < 0 {
		return "", 0, false
	}
	name := strings.TrimSpace(line[:idx])
	fields := strings.Fields(strings.TrimSpace(line[idx+1:]))
	if name == "" || len(fields) == 0 {
		return "", 0, false
	}
	value, err := strconv.ParseInt(strings.Trim(fields[0], ","), 10, 64)
	if err != nil {
		return "", 0, false
	}
	return name, value, true
}

// compareNICCounterSnapshots classifies counter deltas against the whitelist.
// Whitelisted deltas can only warn; only missing data is a failure.
func compareNICCounterSnapshots(opts Options, targets []Target, before map[string]nicCounterSnapshot, after map[string]nicCounterSnapshot) []string {
	if opts.DryRun {
		return nil
	}
	whitelist := opts.counterWhitelist()
	var failures []string
	var rows []nicCounterRow
	unrecognized := map[string]bool{}
	for _, target := range targets {
		targetBefore, beforeOK := before[targetKey(target)]
		targetAfter, afterOK := after[targetKey(target)]
		if !beforeOK || !afterOK {
			failures = append(failures, fmt.Sprintf("nic-counters %s: no counter snapshot was collected; counters cannot be judged", target.Name))
			continue
		}
		for _, iface := range targetCounterInterfaces(opts.Bundle, target) {
			beforeCounters := targetBefore.Interfaces[iface]
			afterCounters := targetAfter.Interfaces[iface]
			driver := firstNonEmpty(targetAfter.Drivers[iface], targetBefore.Drivers[iface], "unknown")
			if len(beforeCounters) == 0 || len(afterCounters) == 0 {
				failures = append(failures, fmt.Sprintf("nic-counters %s %s: no counter data collected from ethtool -S (driver=%s); missing data is not the same as clean counters", target.Name, iface, driver))
				continue
			}
			for _, name := range unionCounterNames(beforeCounters, afterCounters) {
				if beforeCounters[name] == 0 && afterCounters[name] == 0 {
					continue
				}
				row, ok := counterRow(whitelist, name, beforeCounters[name], afterCounters[name], unrecognized)
				if !ok {
					continue
				}
				row.Node = target.Name
				row.Iface = iface
				rows = append(rows, row)
				if row.State == resultStateWarn {
					opts.warnf("nic-counters %s %s: %s %s (%d -> %d)", target.Name, iface, name, row.Status, row.Before, row.After)
				}
			}
			rows = append(rows, fecCounterRows(opts, whitelist, target.Name, iface, driver, targetBefore.FEC[iface], targetAfter.FEC[iface], unrecognized)...)
		}
	}
	printNICCounterTable(opts.Output, rows)
	printUnrecognizedCounters(opts.Output, "nic-counters", unrecognized)
	return failures
}

// counterRow classifies one counter delta. It returns false for names that are
// not in the whitelist, which are ignored and only listed as unrecognized.
func counterRow(whitelist *counterWhitelist, name string, beforeValue, afterValue int64, unrecognized map[string]bool) (nicCounterRow, bool) {
	class := whitelist.classify(name)
	if class == counterClassIgnore {
		unrecognized[name] = true
		return nicCounterRow{}, false
	}
	delta := afterValue - beforeValue
	row := nicCounterRow{Counter: name, Before: beforeValue, After: afterValue, Delta: delta}
	switch {
	case delta < 0:
		row.Status = "RESET"
		row.State = resultStateWarn
	case delta == 0:
		row.Status = "SAME"
		row.State = resultStatePass
	case class == counterClassWarn:
		row.Status = "WARN"
		row.State = resultStateWarn
	default:
		row.Status = "PASS"
		row.State = resultStatePass
	}
	row.Failure = row.State == resultStateFail
	return row, true
}

func fecCounterRows(opts Options, whitelist *counterWhitelist, node, iface, driver string, before, after map[string]int64, unrecognized map[string]bool) []nicCounterRow {
	if len(before) == 0 || len(after) == 0 {
		opts.warnf("nic-counters %s %s: FEC statistics were not collected (ethtool --include-statistics --show-fec returned no statistics; driver=%s)", node, iface, driver)
		return nil
	}
	var rows []nicCounterRow
	for _, key := range unionCounterNames(before, after) {
		if before[key] == 0 && after[key] == 0 {
			continue
		}
		row, ok := counterRow(whitelist, key, before[key], after[key], unrecognized)
		if !ok {
			continue
		}
		row.Node = node
		row.Iface = iface
		row.Counter = "fec." + key
		rows = append(rows, row)
		if row.State == resultStateWarn {
			opts.warnf("nic-counters %s %s: fec.%s %s (%d -> %d)", node, iface, key, row.Status, row.Before, row.After)
		}
	}
	return rows
}

func printUnrecognizedCounters(output io.Writer, label string, unrecognized map[string]bool) {
	names := sortedUnrecognized(unrecognized)
	if len(names) == 0 {
		return
	}
	const limit = 40
	shown := names
	suffix := ""
	if len(names) > limit {
		shown = names[:limit]
		suffix = fmt.Sprintf(" ... and %d more", len(names)-limit)
	}
	fmt.Fprintf(output, "INFO %s: %d unrecognized counter name(s) ignored (not in the whitelist): %s%s\n", label, len(names), strings.Join(shown, ", "), suffix)
}

func unionCounterNames(before map[string]int64, after map[string]int64) []string {
	seen := map[string]bool{}
	names := make([]string, 0, len(before)+len(after))
	for name := range before {
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	for name := range after {
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func printNICCounterTable(output io.Writer, rows []nicCounterRow) {
	if controller, ok := output.(*checkTUIController); ok {
		var summary strings.Builder
		printNICCounterTable(&summary, rows)
		controller.AppendCounterSummary("nic", summary.String())
		return
	}
	if len(rows) == 0 {
		fmt.Fprintln(output, "PASS nic-counters no whitelisted counter changed")
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		left := rows[i]
		right := rows[j]
		if left.State != right.State {
			return stateOrder(left.State) < stateOrder(right.State)
		}
		for _, pair := range [][2]string{
			{left.Node, right.Node},
			{left.Iface, right.Iface},
			{left.Counter, right.Counter},
		} {
			if pair[0] != pair[1] {
				return pair[0] < pair[1]
			}
		}
		return false
	})
	headers := []string{"STATUS", "NODE", "IFACE", "COUNTER", "BEFORE", "AFTER", "DELTA"}
	widths := make([]int, len(headers))
	for idx, header := range headers {
		widths[idx] = len(header)
	}
	tableRows := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells := []string{
			row.Status,
			row.Node,
			row.Iface,
			row.Counter,
			strconv.FormatInt(row.Before, 10),
			strconv.FormatInt(row.After, 10),
			formatSignedInt(row.Delta),
		}
		for idx, cell := range cells {
			if len(cell) > widths[idx] {
				widths[idx] = len(cell)
			}
		}
		tableRows = append(tableRows, cells)
	}

	fmt.Fprintln(output, "NIC counter delta summary:")
	fmt.Fprintln(output, formatTableLine(headers, widths))
	fmt.Fprintln(output, formatTableSeparator(widths))
	for idx, cells := range tableRows {
		fmt.Fprintln(output, colorizeState(rows[idx].State, formatTableLine(cells, widths)))
	}
}

func stateOrder(state string) int {
	switch state {
	case resultStateFail:
		return 0
	case resultStateWarn:
		return 1
	default:
		return 2
	}
}

func collectRDMADeviceCounterSnapshots(opts Options, targets []Target, groupsByTarget resolvedRDMAGroups, phase string) (map[string]rdmaDeviceCounterSnapshot, []string) {
	snapshots := map[string]rdmaDeviceCounterSnapshot{}
	var failures []string
	for _, target := range targets {
		devices := rdmaCounterDevices(groupsByTarget[targetKey(target)])
		if len(devices) == 0 {
			continue
		}
		command := rdmaDeviceCounterCommand(devices)
		if opts.DryRun {
			fmt.Fprintf(opts.Output, "dry-run rdma-device-counters %s %s: %s\n", phase, target.Name, command)
			continue
		}
		output, err := runCheckCommand(opts, target, command)
		if err != nil {
			message := fmt.Sprintf("rdma-device-counters %s %s: %v", phase, target.Name, err)
			failures = append(failures, message)
			fmt.Fprintf(opts.Output, "FAIL %s\n", message)
			continue
		}
		snapshots[targetKey(target)] = rdmaDeviceCounterSnapshot{Devices: parseRDMADeviceCounterOutput(output)}
	}
	return snapshots, failures
}

func rdmaCounterDevices(groups []spec.CheckRDMAGroup) []string {
	seen := map[string]bool{}
	devices := make([]string, 0, len(groups))
	for _, group := range groups {
		device := strings.TrimSpace(group.IBDevice)
		if device == "" || seen[device] {
			continue
		}
		seen[device] = true
		devices = append(devices, device)
	}
	return devices
}

func rdmaDeviceCounterCommand(devices []string) string {
	quoted := make([]string, 0, len(devices))
	for _, device := range devices {
		quoted = append(quoted, shellQuote(device))
	}
	return fmt.Sprintf("for d in %s; do for p in /sys/class/infiniband/$d/ports/*; do [ -d \"$p\" ] || continue; port=${p##*/}; echo __envinit_rdma=$d:$port; for dir in counters hw_counters; do [ -d \"$p/$dir\" ] || continue; for f in \"$p/$dir\"/*; do [ -f \"$f\" ] || continue; v=$(cat \"$f\" 2>/dev/null) || true; case \"$v\" in ''|*[!0-9]*) continue;; esac; echo \"$dir.${f##*/}: $v\"; done; done; done; done", strings.Join(quoted, " "))
}

func parseRDMADeviceCounterOutput(output string) map[string]map[string]map[string]int64 {
	counters := map[string]map[string]map[string]int64{}
	currentDevice := ""
	currentPort := ""
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "__envinit_rdma=") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "__envinit_rdma="))
			parts := strings.SplitN(value, ":", 2)
			currentDevice = strings.TrimSpace(parts[0])
			currentPort = ""
			if len(parts) == 2 {
				currentPort = strings.TrimSpace(parts[1])
			}
			if currentDevice != "" && currentPort != "" {
				if counters[currentDevice] == nil {
					counters[currentDevice] = map[string]map[string]int64{}
				}
				if counters[currentDevice][currentPort] == nil {
					counters[currentDevice][currentPort] = map[string]int64{}
				}
			}
			continue
		}
		if currentDevice == "" || currentPort == "" {
			continue
		}
		name, value, ok := parseNICCounterLine(line)
		if !ok {
			continue
		}
		counters[currentDevice][currentPort][name] = value
	}
	return counters
}

func compareRDMADeviceCounterSnapshots(opts Options, targets []Target, groupsByTarget resolvedRDMAGroups, before map[string]rdmaDeviceCounterSnapshot, after map[string]rdmaDeviceCounterSnapshot) []string {
	if opts.DryRun {
		return nil
	}
	whitelist := opts.counterWhitelist()
	var failures []string
	var rows []rdmaDeviceCounterRow
	unrecognized := map[string]bool{}
	for _, target := range targets {
		targetBefore, beforeOK := before[targetKey(target)]
		targetAfter, afterOK := after[targetKey(target)]
		if !beforeOK || !afterOK {
			failures = append(failures, fmt.Sprintf("rdma-device-counters %s: no counter snapshot was collected; counters cannot be judged", target.Name))
			continue
		}
		devices := rdmaCounterDevices(groupsByTarget[targetKey(target)])
		for _, device := range devices {
			ports := unionRDMADevicePorts(targetBefore.Devices[device], targetAfter.Devices[device])
			if len(ports) == 0 {
				failures = append(failures, fmt.Sprintf("rdma-device-counters %s %s: no sysfs counters found; missing data is not the same as clean counters", target.Name, device))
				continue
			}
			for _, port := range ports {
				beforeCounters := targetBefore.Devices[device][port]
				afterCounters := targetAfter.Devices[device][port]
				if len(beforeCounters) == 0 || len(afterCounters) == 0 {
					failures = append(failures, fmt.Sprintf("rdma-device-counters %s %s port %s: no counter data collected; missing data is not the same as clean counters", target.Name, device, port))
					continue
				}
				for _, name := range unionCounterNames(beforeCounters, afterCounters) {
					if beforeCounters[name] == 0 && afterCounters[name] == 0 {
						continue
					}
					row, ok := counterRow(whitelist, name, beforeCounters[name], afterCounters[name], unrecognized)
					if !ok {
						continue
					}
					rows = append(rows, rdmaDeviceCounterRow{
						Status:  row.Status,
						State:   row.State,
						Node:    target.Name,
						Device:  device,
						Port:    port,
						Counter: name,
						Before:  row.Before,
						After:   row.After,
						Delta:   row.Delta,
						Failure: row.Failure,
					})
					if row.State == resultStateWarn {
						opts.warnf("rdma-device-counters %s %s port %s: %s %s (%d -> %d)", target.Name, device, port, name, row.Status, row.Before, row.After)
					}
				}
			}
		}
	}
	printRDMADeviceCounterTable(opts.Output, rows, opts.counterStage)
	printUnrecognizedCounters(opts.Output, "rdma-device-counters", unrecognized)
	return failures
}

func unionRDMADevicePorts(before map[string]map[string]int64, after map[string]map[string]int64) []string {
	seen := map[string]bool{}
	ports := make([]string, 0, len(before)+len(after))
	for port := range before {
		if seen[port] {
			continue
		}
		seen[port] = true
		ports = append(ports, port)
	}
	for port := range after {
		if seen[port] {
			continue
		}
		seen[port] = true
		ports = append(ports, port)
	}
	sort.SliceStable(ports, func(i, j int) bool { return comparePortValues(ports[i], ports[j]) < 0 })
	return ports
}

func printRDMADeviceCounterTable(output io.Writer, rows []rdmaDeviceCounterRow, stage string) {
	if controller, ok := output.(*checkTUIController); ok {
		var summary strings.Builder
		printRDMADeviceCounterTable(&summary, rows, "")
		if stage != "" {
			controller.AppendCounterSummaryForStage(stage, summary.String())
		} else {
			controller.AppendCounterSummary("rdma", summary.String())
		}
		return
	}
	if len(rows) == 0 {
		fmt.Fprintln(output, "PASS rdma-device-counters no whitelisted counter changed")
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		left := rows[i]
		right := rows[j]
		if left.State != right.State {
			return stateOrder(left.State) < stateOrder(right.State)
		}
		if order := compareOrderedStrings(
			[2]string{left.Node, right.Node},
			[2]string{left.Device, right.Device},
		); order != 0 {
			return order < 0
		}
		// The port keeps its place in the key order, but compares numerically.
		if order := comparePortValues(left.Port, right.Port); order != 0 {
			return order < 0
		}
		return left.Counter < right.Counter
	})
	headers := []string{"STATUS", "NODE", "DEVICE", "PORT", "COUNTER", "BEFORE", "AFTER", "DELTA"}
	widths := make([]int, len(headers))
	for idx, header := range headers {
		widths[idx] = len(header)
	}
	tableRows := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells := []string{
			row.Status,
			row.Node,
			row.Device,
			row.Port,
			row.Counter,
			strconv.FormatInt(row.Before, 10),
			strconv.FormatInt(row.After, 10),
			formatSignedInt(row.Delta),
		}
		for idx, cell := range cells {
			if len(cell) > widths[idx] {
				widths[idx] = len(cell)
			}
		}
		tableRows = append(tableRows, cells)
	}
	fmt.Fprintln(output, "RDMA device counter delta summary:")
	fmt.Fprintln(output, formatTableLine(headers, widths))
	fmt.Fprintln(output, formatTableSeparator(widths))
	for idx, cells := range tableRows {
		fmt.Fprintln(output, colorizeState(rows[idx].State, formatTableLine(cells, widths)))
	}
}

func formatTableLine(cells []string, widths []int) string {
	parts := make([]string, 0, len(cells))
	for idx, cell := range cells {
		parts = append(parts, fmt.Sprintf("%-*s", widths[idx], cell))
	}
	return strings.Join(parts, "  ")
}

func formatTableSeparator(widths []int) string {
	parts := make([]string, 0, len(widths))
	for _, width := range widths {
		parts = append(parts, strings.Repeat("-", width))
	}
	return strings.Join(parts, "  ")
}

func formatSignedInt(value int64) string {
	if value > 0 {
		return "+" + strconv.FormatInt(value, 10)
	}
	return strconv.FormatInt(value, 10)
}

func redText(value string) string {
	return "\033[31m" + value + "\033[0m"
}

// preflightCounterTools refuses to start a check when ethtool is missing: the
// counter stage would otherwise report "no data" as if it were clean.
func preflightCounterTools(opts Options, targets []Target) error {
	for _, target := range targets {
		output, err := runCheckCommand(opts, target, "command -v ethtool >/dev/null 2>&1 && echo present || echo missing")
		if err != nil {
			return fmt.Errorf("verify ethtool on %s: %w", target.Name, err)
		}
		if !strings.Contains(output, "present") {
			return fmt.Errorf("ethtool is not installed on %s; install it before running check", target.Name)
		}
	}
	return nil
}
