package status

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// The twelve gates from design §4.3. None of them has a reset-state target:
// reset-state can only delete records and stop timers, it cannot clear an
// externally created bond, a name already taken by an unowned port or a sysctl
// key somebody edited by hand. Every gate below therefore reports
// reset_state_target == null, remedy.kind == "manual" and the exact note
// ManualSiteNote, and TestOutOfListGatesUseManualSiteRemedy asserts it.
const approximationLabel = "近似，非 apply 的实际判定"

func newGate(id, source, relatedItem string) Gate {
	return Gate{
		ID:          id,
		Source:      source,
		RelatedItem: relatedItem,
		Blocking:    BlockingUnknown,
		Remedy:      siteRemedy("", ""),
	}
}

func (e *env) collectGates() []Gate {
	gates := []Gate{
		e.gateSysctlOwnedEdits(),
		e.gateSysctlRetiredRuntime(),
		e.gateSysctlOwnershipVersion(),
		e.gateKernelBootState(),
	}
	gates = append(gates, e.topologyGates()...)
	return gates
}

// ------------------------------------------------- file-shaped §4.3 gates ---

// gateSysctlOwnedEdits evaluates internal/runner/sysctl_ownership.go:138-145.
func (e *env) gateSysctlOwnedEdits() Gate {
	g := newGate("sysctl-owned-edits", "internal/runner/sysctl_ownership.go:138-145 (error at :142)", "sysctl-ownership")
	g.Message = "owned sysctl %s has external edits"

	ownership, r := e.readSysctlOwnership()
	if !r.present {
		g.Blocking = BlockingNo
		g.Message = "no ownership record; apply degrades to legacyOwnershipMissing and this loop never runs (internal/runner/sysctl_ownership.go:109-115)"
		return g
	}
	if !r.readable || ownership == nil {
		g.Blocking = BlockingUnknown
		g.Message = "the ownership record cannot be parsed here: " + r.readError
		return g
	}
	if tx, tr := e.readSysctlTransaction(); tr.present && tx != nil && tx.Version != 0 {
		g.Blocking = BlockingNo
		g.Message = "an unfinished sysctl transaction exists, so apply returns before reaching this loop (internal/runner/sysctl_ownership.go:94-100)"
		return g
	}
	existing, err := os.ReadFile(e.path(sysctlConfFile))
	if err != nil {
		g.Blocking = BlockingUnknown
		g.Message = "cannot read " + e.path(sysctlConfFile) + ": " + err.Error()
		return g
	}
	fileLines := strings.Split(strings.ReplaceAll(string(existing), "\r\n", "\n"), "\n")
	for _, key := range sortedKeys(ownership.Entries) {
		entry := ownership.Entries[key]
		for _, line := range fileLines {
			k, v, ok := parseSysctlLine(line)
			if ok && k == key && normalizedSysctlValue(v) != entry.Value {
				g.Blocking = BlockingYes
				g.Message = fmt.Sprintf("owned sysctl %s has external edits", key)
				g.Remedy = siteRemedy("", "restore the key in "+sysctlConfFile+" (or accept that ownership evidence is lost); deleting the record does not undo the external edit")
				return g
			}
		}
	}
	g.Blocking = BlockingNo
	g.Message = "no owned sysctl key differs from /etc/sysctl.conf"
	return g
}

// gateSysctlRetiredRuntime evaluates internal/runner/sysctl_ownership.go:272-274.
func (e *env) gateSysctlRetiredRuntime() Gate {
	g := newGate("sysctl-retired-runtime", "internal/runner/sysctl_ownership.go:272-274 (error at :273)", "sysctl-transaction")
	g.Message = "retired sysctl %s runtime changed externally"

	tx, r := e.readSysctlTransaction()
	if !r.present {
		g.Blocking = BlockingNo
		g.Message = "no prepared sysctl transaction, so applyOwnedSysctl() returns \"missing prepared sysctl transaction\" before this loop (internal/runner/sysctl_ownership.go:230-232)"
		return g
	}
	if !r.readable || tx == nil {
		g.Blocking = BlockingUnknown
		g.Message = "the sysctl transaction cannot be parsed here: " + r.readError
		return g
	}
	if tx.Version != 1 {
		g.Blocking = BlockingNo
		g.Message = "the sysctl transaction is not version 1, so apply fails earlier at internal/runner/sysctl_ownership.go:230-232"
		return g
	}
	if e.offlineRoot {
		g.Blocking = BlockingUnknown
		g.Message = "--root is not the live filesystem; live sysctl values are not read"
		return g
	}
	byMAC, _, err := localInterfaceIndex(e.root)
	if err != nil {
		g.Blocking = BlockingUnknown
		g.Message = "cannot index local interfaces: " + err.Error()
		return g
	}
	for _, key := range sortedKeys(tx.Old.Entries) {
		old := tx.Old.Entries[key]
		next, exists := tx.Next.Entries[key]
		if exists && next.MAC == old.MAC {
			continue
		}
		actualKey := key
		if iface := sysctlInterface(key); iface != "" {
			if old.MAC == "" {
				continue
			}
			name := byMAC[strings.ToLower(old.MAC)]
			if name == "" {
				continue
			}
			actualKey = strings.Replace(key, ".conf."+iface+".", ".conf."+name+".", 1)
		}
		if _, wanted := tx.Next.Entries[actualKey]; wanted {
			continue
		}
		if old.OriginalRuntime == "" {
			continue
		}
		current, err := sysctlRuntime(actualKey)
		if err != nil {
			g.Blocking = BlockingUnknown
			g.Message = "cannot read the live value of " + actualKey + ": " + err.Error()
			return g
		}
		if current == old.OriginalRuntime {
			continue
		}
		if current != old.Value {
			g.Blocking = BlockingYes
			g.Message = fmt.Sprintf("retired sysctl %s runtime changed externally", actualKey)
			g.Remedy = siteRemedy("", "the externally changed runtime value is still live; deleting sysctl-transaction.json only discards the transaction")
			return g
		}
	}
	g.Blocking = BlockingNo
	g.Message = "no retired sysctl key has an externally changed runtime value"
	return g
}

// gateSysctlOwnershipVersion evaluates internal/runner/sysctl_ownership.go:130-132.
func (e *env) gateSysctlOwnershipVersion() Gate {
	g := newGate("sysctl-ownership-version", "internal/runner/sysctl_ownership.go:130-132 (error at :131)", "sysctl-ownership")
	g.Message = "unsupported sysctl ownership version %d"

	ownership, r := e.readSysctlOwnership()
	if !r.present {
		g.Blocking = BlockingNo
		g.Message = "no ownership record; apply takes the legacyOwnershipMissing path and never reaches the version check"
		return g
	}
	if !r.readable || ownership == nil {
		g.Blocking = BlockingUnknown
		g.Message = "the ownership record cannot be parsed here: " + r.readError
		return g
	}
	if ownership.Version != 1 {
		g.Blocking = BlockingYes
		g.Message = fmt.Sprintf("unsupported sysctl ownership version %d", ownership.Version)
		g.Remedy = siteRemedy("", "deleting sysctl-ownership.json does clear this gate, but it also triggers legacyOwnershipMissing and changes retirement semantics, so it is not offered as the remedy")
		return g
	}
	g.Blocking = BlockingNo
	g.Message = "ownership version is 1"
	return g
}

// gateKernelBootState evaluates internal/runner/stage_kernel.go:56-58.
func (e *env) gateKernelBootState() Gate {
	g := newGate("kernel-boot-state", "internal/runner/stage_kernel.go:56-58 (error at :57)", "kernel-boot")
	g.Message = "needs attention: invalid kernel boot configuration state: %w"

	r := e.readFile(kernelBootFile)
	if !r.present {
		g.Blocking = BlockingNo
		g.Message = "no kernel boot configuration state; apply regenerates the boot configuration"
		return g
	}

	// apply reaches this record only after ensureGrubCmdline() and
	// detectBootConfigCommand() both succeed (internal/runner/stage_kernel.go:27-42).
	changed, grubErr := ensureGrubCmdline(e.path(grubConfigFile), requiredKernelCmdline)
	if grubErr != nil {
		g.Blocking = BlockingUnknown
		g.Message = "cannot decide: apply fails on the grub file first: " + grubErr.Error()
		return g
	}
	if _, _, bootErr := e.detectBootConfigCommand(); bootErr != nil {
		g.Blocking = BlockingUnknown
		g.Message = "cannot decide: apply fails while resolving the boot configuration generator, before reading this record: " + bootErr.Error()
		return g
	}

	if !r.readable {
		if changed {
			g.Blocking = BlockingNo
			g.Message = "the record is unreadable, but the grub cmdline needs a change, so apply regenerates without reading it"
			return g
		}
		g.Blocking = BlockingYes
		g.Message = r.readError
		g.Remedy = siteRemedy("", "apply returns the raw read error of "+kernelBootFile+" (internal/runner/stage_kernel.go:63-65); make the file readable or remove it after inspecting the half-finished kernel stage")
		return g
	}
	var state kernelBuildState
	if err := json.Unmarshal(r.data, &state); err == nil {
		g.Blocking = BlockingNo
		g.Message = "the kernel boot configuration state parses"
		return g
	} else {
		if changed {
			g.Blocking = BlockingNo
			g.Message = "the record is unparseable, but the grub cmdline also needs a change, so apply regenerates without reading it"
			return g
		}
		g.Blocking = BlockingYes
		g.Message = fmt.Sprintf("needs attention: invalid kernel boot configuration state: %v", err)
		g.Remedy = siteRemedy("", "deleting kernel-boot-config.json does clear this gate, but the gate is reported as a site problem because the record is the evidence of a half-finished kernel stage")
		return g
	}
}

// ---------------------------------------------------------- topology gates ---

func (e *env) topologyGates() []Gate {
	defs := []struct {
		id      string
		source  string
		message string
	}{
		{"topology-backend-switch", "internal/runner/network_topology.go:167-172 (error at :170)", "cannot switch network backend while preserving management network"},
		{"topology-external-master", "internal/runner/network_topology.go:190-192 (error at :191)", "interface %s has external master %s"},
		{"topology-unmanaged-address", "internal/runner/network_topology.go:197-200 (error at :199)", "interface %s has unmanaged address %s; cannot retire its topology"},
		{"topology-unmanaged-member", "internal/runner/network_topology.go:216", "bond %s contains unmanaged member %s"},
		{"topology-target-master", "internal/runner/network_topology.go:240", "target physical port %s has unmanaged master %s"},
		{"topology-target-address", "internal/runner/network_topology.go:249", "target physical port %s has unmanaged address %s"},
		{"topology-name-occupied", "internal/runner/network_topology.go:272", "target interface name %s is occupied by unowned physical port %s; free the name before changing the network"},
		{"topology-bond-unowned", "internal/runner/network_topology.go:283", "bond target %s exists without topology ownership"},
	}

	approx, note := e.approximateTopologyPreflight()
	gates := make([]Gate, 0, len(defs))
	for _, def := range defs {
		g := newGate(def.id, def.source, "network-transaction")
		// Until a finding is substituted this is apply's format string, not a
		// message; printing it bare would read like a broken render.
		g.Message = "apply 的报错模板（status 未代入参数）：" + def.message
		g.Approximation = true
		g.ApproximationNote = approximationLabel + "。" + note
		// The design forbids downgrading an undecidable gate to "no": these
		// gates need operator-confirmed NIC bindings, which status never has.
		g.Blocking = BlockingUnknown
		if finding, ok := approx[def.id]; ok {
			g.Message = finding
		}
		gates = append(gates, g)
	}
	return gates
}

// approximateTopologyPreflight replicates
// internal/runner/network_topology.go:162-287 with a non-probing binding set.
// It returns the findings per gate id plus a note explaining what limits it.
func (e *env) approximateTopologyPreflight() (map[string]string, string) {
	findings := map[string]string{}

	if !e.haveBundle || !e.haveMachine {
		return findings, "无法判定：需要 --inventory 与 --bundle 才能构造 desiredNetworkTopology()"
	}
	if !e.bundle.ApplyNetworkImmediately() {
		return findings, "apply 在 apply_network_immediately=false 时整段跳过 preflightNetworkTopology()（internal/runner/network_topology.go:164），因此这些闸门不会被触发；仍按设计标 unknown"
	}

	old, writes, ok := e.ownedTopology()
	if !ok {
		return findings, "没有可读的旧拓扑（network-transaction.json / network-files.json 均不可用），因此无法与 next 比较"
	}

	next := e.desiredNetworkTopology(e.nonProbingBindings(), old)

	if !e.configureManagementNetwork() && old.Backend != next.Backend {
		for _, link := range old.Links {
			if link.Role == "mgmt" {
				findings["topology-backend-switch"] = "cannot switch network backend while preserving management network"
				break
			}
		}
	}

	for _, oldLink := range old.Links {
		if oldLink.Role == "mgmt" && !e.configureManagementNetwork() {
			continue
		}
		want, wantOK := topologyLink(next, oldLink.Name)
		if wantOK && reflect.DeepEqual(oldLink, want) && old.Backend == next.Backend {
			continue
		}
		name, err := e.actualOwnedLink(oldLink)
		if err != nil || name == "" {
			continue
		}
		master := e.interfaceMaster(name)
		if master != "" && master != oldLink.Master && master != want.Master {
			findings["topology-external-master"] = fmt.Sprintf("interface %s has external master %s", name, master)
		}
		addresses, err := e.interfaceAddresses(name)
		if err != nil {
			continue
		}
		for _, address := range addresses {
			if address != oldLink.Address && address != want.Address {
				findings["topology-unmanaged-address"] = fmt.Sprintf("interface %s has unmanaged address %s; cannot retire its topology", name, address)
				break
			}
		}
		if oldLink.Bond {
			members := strings.Fields(readOptionalTrim(e.path(filepath.Join("/sys/class/net", name, "bonding/slaves"))))
			for _, member := range members {
				owned := false
				for _, candidate := range old.Links {
					if candidate.Master == oldLink.Name {
						actual, e2 := e.actualOwnedLink(candidate)
						if e2 != nil {
							continue
						}
						owned = owned || actual == member
					}
				}
				if !owned {
					findings["topology-unmanaged-member"] = fmt.Sprintf("bond %s contains unmanaged member %s", name, member)
					break
				}
			}
		}
	}

	for _, want := range next.Links {
		if want.Role == "mgmt" && !e.configureManagementNetwork() {
			continue
		}
		if !want.Bond {
			name, err := e.actualOwnedLink(want)
			if err == nil && name != "" {
				var previous ownedNetworkLink
				for _, oldLink := range old.Links {
					if !oldLink.Bond && strings.EqualFold(oldLink.MAC, want.MAC) {
						previous = oldLink
						break
					}
				}
				master := e.interfaceMaster(name)
				if master != "" && master != previous.Master && !(master == want.Master && len(writes) > 0) {
					findings["topology-target-master"] = fmt.Sprintf("target physical port %s has unmanaged master %s", name, master)
				}
				if previous.Name == "" {
					addresses, err := e.interfaceAddresses(name)
					if err == nil {
						for _, address := range addresses {
							if address != want.Address {
								findings["topology-target-address"] = fmt.Sprintf("target physical port %s has unmanaged address %s", name, address)
								break
							}
						}
					}
				}
			}
		}
		if !want.Bond && e.interfaceExists(want.Name) {
			mac, err := e.readMAC(want.Name)
			if err == nil && !strings.EqualFold(mac, want.MAC) {
				owned := false
				for _, oldLink := range old.Links {
					if !oldLink.Bond && oldLink.Name == want.Name && strings.EqualFold(oldLink.MAC, mac) {
						owned = true
						break
					}
				}
				if !owned {
					findings["topology-name-occupied"] = fmt.Sprintf("target interface name %s is occupied by unowned physical port %s; free the name before changing the network", want.Name, mac)
				}
			}
		}
		if !e.interfaceExists(want.Name) {
			continue
		}
		if want.Bond {
			oldLink, owned := topologyLink(old, want.Name)
			prepared := writes[ifcfgPath(want.Name)] != "" || writes[filepath.Join(netplanDir, "00-kunlun-bond.yaml")] != ""
			if (!owned || !oldLink.Bond) && !prepared {
				findings["topology-bond-unowned"] = fmt.Sprintf("bond target %s exists without topology ownership", want.Name)
			}
		}
	}

	return findings, "next 拓扑由非探测的绑定（a.Machine.MgmtIfaces/MgmtMACs 与 a.Machine.RDMA）构造，与 apply 实际使用的已确认绑定可能不同；" +
		"apply 的 preflightNetworkTopology() 遇到第一个失败就返回，因此这些发现里只有最先命中的那条是 apply 真正会打印的；" +
		"另外 apply 在 beginNetworkTransaction() 里还会 adoptDeferredNetworkRecord() 与 migrateLegacyNetworkTopology()，status 不做这两步"
}

// ownedTopology resolves the topology and pending writes apply would start
// from: the recorded transaction when present, otherwise the committed manifest
// (which beginNetworkTransaction() loads into tx.Old).
func (e *env) ownedTopology() (networkTopology, map[string]string, bool) {
	if tx, r := e.readNetworkTransaction(); r.present && tx != nil {
		return tx.Old.Topology, tx.Writes, true
	}
	if manifest, r := e.readManifest(); r.present && manifest != nil {
		return manifest.Topology, map[string]string{}, true
	}
	return networkTopology{}, nil, false
}

// nonProbingBindings mirrors internal/runner/describe.go:446-456.
func (e *env) nonProbingBindings() []interfaceBinding {
	var bindings []interfaceBinding
	for i, name := range e.machine.MgmtIfaces {
		mac := ""
		if i < len(e.machine.MgmtMACs) {
			mac = e.machine.MgmtMACs[i]
		}
		bindings = append(bindings, interfaceBinding{Kind: "mgmt", Name: name, MAC: mac})
	}
	for _, item := range e.machine.RDMA {
		bindings = append(bindings, interfaceBinding{Kind: "rdma", Name: item.Name, MAC: item.MAC})
	}
	return bindings
}

func topologyLink(t networkTopology, name string) (ownedNetworkLink, bool) {
	for _, link := range t.Links {
		if link.Name == name {
			return link, true
		}
	}
	return ownedNetworkLink{}, false
}

// networkProfileUUID replicates internal/runner/network_topology.go:35-38.
func networkProfileUUID(name string) string {
	h := contentDigest([]byte("envinit/network/" + name))
	return h[:8] + "-" + h[8:12] + "-5" + h[13:16] + "-a" + h[17:20] + "-" + h[20:32]
}

// desiredNetworkTopology replicates internal/runner/network_topology.go:40-88.
func (e *env) desiredNetworkTopology(bindings []interfaceBinding, old networkTopology) networkTopology {
	t := networkTopology{Backend: e.networkBackend()}
	if !e.configureManagementNetwork() {
		for _, link := range old.Links {
			if link.Role == "mgmt" {
				t.Links = append(t.Links, link)
			}
		}
	}
	for _, b := range bindings {
		if b.Kind == "mgmt" && !e.configureManagementNetwork() {
			continue
		}
		link := ownedNetworkLink{Name: b.Name, Role: b.Kind, MAC: b.MAC}
		if b.Kind == "mgmt" {
			link.MTU = e.machine.MgmtMTU
			if len(e.machine.MgmtIfaces) > 1 {
				link.Master = e.machine.MgmtBondName
			} else {
				link.Address = fmt.Sprintf("%s/%d", e.machine.MgmtIP, e.machine.MgmtPrefix)
				link.Gateway = e.machine.MgmtGateway
			}
		} else if e.bundle.RDMAConfigureIPRoute() {
			for _, item := range e.machine.RDMA {
				if item.Name == b.Name {
					link.Address = fmt.Sprintf("%s/%d", item.IP, item.Prefix)
					link.MTU = e.machine.RDMAMTU
				}
			}
		}
		if t.Backend == "networkmanager" && (link.Role == "mgmt" || e.bundle.RDMAConfigureIPRoute()) {
			link.UUID = networkProfileUUID(link.Name)
		}
		t.Links = append(t.Links, link)
	}
	if e.configureManagementNetwork() && len(e.machine.MgmtIfaces) > 1 {
		link := ownedNetworkLink{
			Name: e.machine.MgmtBondName, Role: "mgmt", Bond: true, BondMode: e.machine.BondMode, MTU: e.machine.MgmtMTU,
			Address: fmt.Sprintf("%s/%d", e.machine.MgmtIP, e.machine.MgmtPrefix), Gateway: e.machine.MgmtGateway,
		}
		if t.Backend == "networkmanager" {
			link.UUID = networkProfileUUID(link.Name)
		}
		t.Links = append(t.Links, link)
		for i := range t.Links {
			if t.Links[i].Role == "mgmt" && !t.Links[i].Bond && containsString(e.machine.MgmtIfaces, t.Links[i].Name) {
				t.Links[i].Master = e.machine.MgmtBondName
			}
		}
	}
	sort.Slice(t.Links, func(i, j int) bool { return t.Links[i].Name < t.Links[j].Name })
	return t
}

// actualOwnedLink replicates internal/runner/network_topology.go:101-119.
func (e *env) actualOwnedLink(link ownedNetworkLink) (string, error) {
	if link.Bond {
		if !e.interfaceExists(link.Name) {
			return "", nil
		}
		if !e.pathExists(filepath.Join("/sys/class/net", link.Name, "bonding")) {
			return "", fmt.Errorf("owned bond %s is occupied by a different device", link.Name)
		}
		return link.Name, nil
	}
	if link.MAC == "" {
		return "", fmt.Errorf("missing physical identity for owned link %s", link.Name)
	}
	byMAC, _, err := localInterfaceIndex(e.root)
	if err != nil {
		return "", err
	}
	return byMAC[strings.ToLower(strings.TrimSpace(link.MAC))], nil
}
