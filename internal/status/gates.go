package status

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"envinit/internal/stateeval"
)

// The twelve gates from design §4.3. None of them has a reset-state target:
// reset-state can only delete records and stop timers, it cannot clear an
// externally created bond, a name already taken by an unowned port or a sysctl
// key somebody edited by hand. Every gate below therefore reports
// reset_state_target == null, remedy.kind == "manual" and the exact note
// ManualSiteNote, and TestOutOfListGatesUseManualSiteRemedy asserts it.
//
// The label is what the eight topology gates carry instead of a verdict. The
// comparison itself is the one apply runs (internal/stateeval.TopologyPreflight);
// what still differs is where the actual link state comes from, because status
// never probes a NIC. It therefore never claims that its verdict is the verdict
// apply would reach.
const approximationLabel = "比较逻辑与 apply 共用（internal/stateeval.TopologyPreflight），但实际链路状态来源不同：status 不探测网卡，只按 sysfs 与只读查询推导，因此结论不等于 apply 的实际判定"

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

// observedSysctlConf replays an observation of /etc/sysctl.conf the gate already
// made, so the shared judgement judges that same observation instead of reading
// the file a second time.
type observedSysctlConf struct{ result stateeval.Result }

func (o observedSysctlConf) SysctlConfContent() stateeval.Result { return o.result }

// observedSysctlOwnership replays an observation of the ownership record.
type observedSysctlOwnership struct{ result stateeval.Result }

func (o observedSysctlOwnership) SysctlOwnershipContent() stateeval.Result { return o.result }

var (
	_ stateeval.SysctlConfSource      = observedSysctlConf{}
	_ stateeval.SysctlOwnershipSource = observedSysctlOwnership{}
)

// readOwnershipRecord observes the sysctl ownership record once and decodes it
// the way apply does: into a value already seeded with version 1 and an empty
// entry map, so a record that does not carry a field keeps apply's default
// instead of the Go zero value.
func (e *env) readOwnershipRecord() (sysctlOwnership, stateeval.Result, error) {
	raw := sysctlOwnershipSource{env: e}.SysctlOwnershipContent()
	ownership := sysctlOwnership{Version: 1, Entries: map[string]ownedSysctl{}}
	err := stateeval.ReadSysctlOwnership(observedSysctlOwnership{result: raw}, &ownership)
	return ownership, raw, err
}

// gateSysctlOwnedEdits reports the verdict of the shared owned-edits judgement.
func (e *env) gateSysctlOwnedEdits() Gate {
	g := newGate("sysctl-owned-edits", "internal/stateeval/sysctl_gates.go:98-113", "sysctl-ownership")
	g.Message = "owned sysctl %s has external edits"

	// apply reads the persisted configuration before it looks at the unfinished
	// transaction, so an unreadable file is reported before anything else.
	conf := sysctlConfSource{env: e}.SysctlConfContent()
	if conf.Unreadable() {
		g.Blocking = BlockingUnknown
		g.Message = "cannot read " + e.path(sysctlConfFile) + ": " + resultReason(conf)
		return g
	}

	ownership, raw, err := e.readOwnershipRecord()
	if raw.Absent() {
		g.Blocking = BlockingNo
		g.Message = "no ownership record; apply degrades to legacyOwnershipMissing and this loop never runs (internal/runner/sysctl_ownership.go:131-143)"
		return g
	}
	if err != nil {
		g.Blocking = BlockingUnknown
		g.Message = "the ownership record cannot be parsed here: " + err.Error()
		return g
	}

	tx, tr := e.readSysctlTransaction()
	if tr.present && tx == nil {
		// apply aborts while reading the transaction, before it reaches this
		// judgement, so no verdict can be reported for it.
		g.Blocking = BlockingUnknown
		g.Message = "the sysctl transaction cannot be parsed here: " + tr.readError
		return g
	}
	if tx != nil && tx.Version != 0 {
		g.Blocking = BlockingNo
		g.Message = "an unfinished sysctl transaction exists, so apply returns before reaching this loop (internal/runner/sysctl_ownership.go:119-130)"
		return g
	}

	var edit *stateeval.SysctlExternalEditError
	switch err := stateeval.OwnedSysctlExternalEdit(observedSysctlConf{result: conf}, ownership.Entries); {
	case errors.As(err, &edit):
		g.Blocking = BlockingYes
		g.Message = edit.Error()
		g.Remedy = siteRemedy("", "restore the key in "+sysctlConfFile+" (or accept that ownership evidence is lost); deleting the record does not undo the external edit")
	case err != nil:
		g.Blocking = BlockingUnknown
		g.Message = "cannot read " + e.path(sysctlConfFile) + ": " + err.Error()
	default:
		g.Blocking = BlockingNo
		g.Message = "no owned sysctl key differs from /etc/sysctl.conf"
	}
	return g
}

// resultReason renders why an observation was unreadable.
func resultReason(r stateeval.Result) string {
	if r.Err != nil {
		return r.Err.Error()
	}
	return "unreadable"
}

// gateSysctlRetiredRuntime reports the verdict of the shared retired-key
// judgement. Status keeps two guards of its own: it refuses to read live values
// under --root, and it reports "unknown" where apply would abort.
func (e *env) gateSysctlRetiredRuntime() Gate {
	g := newGate("sysctl-retired-runtime", "internal/stateeval/sysctl_gates.go:209-256", "sysctl-transaction")
	g.Message = "retired sysctl %s runtime changed externally"

	tx, r := e.readSysctlTransaction()
	if !r.present {
		g.Blocking = BlockingNo
		g.Message = "no prepared sysctl transaction, so applyOwnedSysctl() returns \"missing prepared sysctl transaction\" before this loop (internal/runner/sysctl_ownership.go:249-255)"
		return g
	}
	if !r.readable || tx == nil {
		g.Blocking = BlockingUnknown
		g.Message = "the sysctl transaction cannot be parsed here: " + r.readError
		return g
	}
	if tx.Version != 1 {
		g.Blocking = BlockingNo
		g.Message = "the sysctl transaction is not version 1, so apply fails earlier at internal/runner/sysctl_ownership.go:249-255"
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

	runtime := sysctlRuntimeSource{env: e}
	for key := range tx.Old.Entries {
		decision := stateeval.RetiredSysctlKey(*tx, key, byMAC, runtime)
		if decision.Action != stateeval.RetiredSysctlAbort {
			continue
		}
		var changed *stateeval.SysctlRuntimeChangedError
		if errors.As(decision.Err, &changed) {
			g.Blocking = BlockingYes
			g.Message = changed.Error()
			g.Remedy = siteRemedy("", "the externally changed runtime value is still live; deleting sysctl-transaction.json only discards the transaction")
			return g
		}
		// The live value could not be read. apply aborts there; status has
		// nothing to abort and reports that it cannot decide.
		g.Blocking = BlockingUnknown
		g.Message = "cannot read the live value of " + decision.ActualKey + ": " + decision.Err.Error()
		return g
	}
	g.Blocking = BlockingNo
	g.Message = "no retired sysctl key has an externally changed runtime value"
	return g
}

// gateSysctlOwnershipVersion reports the verdict of the shared ownership-version
// judgement, over the same seeded decode apply uses.
func (e *env) gateSysctlOwnershipVersion() Gate {
	g := newGate("sysctl-ownership-version", "internal/stateeval/sysctl_gates.go:142-147", "sysctl-ownership")
	g.Message = "unsupported sysctl ownership version %d"

	ownership, raw, err := e.readOwnershipRecord()
	if raw.Absent() {
		g.Blocking = BlockingNo
		g.Message = "no ownership record; apply starts from version 1 and an empty entry map, so the version check passes"
		return g
	}
	if err != nil {
		g.Blocking = BlockingUnknown
		g.Message = "the ownership record cannot be parsed here: " + err.Error()
		return g
	}
	if err := stateeval.CheckSysctlOwnershipVersion(ownership); err != nil {
		g.Blocking = BlockingYes
		g.Message = err.Error()
		g.Remedy = siteRemedy("", "deleting sysctl-ownership.json does clear this gate, but it also triggers legacyOwnershipMissing and changes retirement semantics, so it is not offered as the remedy")
		return g
	}
	g.Blocking = BlockingNo
	g.Message = "ownership version is 1"
	return g
}

// gateKernelBootState reports what the shared kernel boot state judgement says
// about the record, with status's own ordering guards on top.
func (e *env) gateKernelBootState() Gate {
	g := newGate("kernel-boot-state", "internal/stateeval/kernel_boot.go:55-74", "kernel-boot")
	g.Message = "needs attention: invalid kernel boot configuration state: %w"

	r := e.readFile(kernelBootFile)
	if !r.present {
		g.Blocking = BlockingNo
		g.Message = "no kernel boot configuration state; apply regenerates the boot configuration"
		return g
	}

	// apply reaches this record only after the grub cmdline judgement and the
	// boot configuration generator detection both succeed
	// (internal/runner/stage_kernel.go:19-34).
	changed, content, grubErr := stateeval.EnsureGrubCmdline(grubConfigSource{env: e}, requiredKernelCmdline)
	if grubErr != nil {
		g.Blocking = BlockingUnknown
		g.Message = "cannot decide: apply fails on the grub file first: " + grubErr.Error()
		return g
	}
	boot, bootErr := stateeval.DetectBootConfigCommand(bootConfigProbe{env: e}, e.root)
	if bootErr != nil {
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
		g.Remedy = siteRemedy("", "apply returns the raw read error of "+kernelBootFile+" (internal/stateeval/kernel_boot.go:63-64); make the file readable or remove it after inspecting the half-finished kernel stage")
		return g
	}

	// The fingerprint apply compares the record against: the grub file as it is
	// on disk plus the resolved generator and its arguments. The decision value
	// itself is not reported here: apply never blocks on a record that parses,
	// and the kernel-boot item already reports the fingerprint comparison.
	fingerprint := bootFingerprint(content, boot)
	if _, err := stateeval.KernelBootStateDecision(kernelBootStateSource{env: e}, false, fingerprint); err == nil {
		g.Blocking = BlockingNo
		g.Message = "the kernel boot configuration state parses"
		return g
	} else if changed {
		g.Blocking = BlockingNo
		g.Message = "the record is unparseable, but the grub cmdline also needs a change, so apply regenerates without reading it"
		return g
	} else {
		g.Blocking = BlockingYes
		g.Message = err.Error()
		g.Remedy = siteRemedy("", "deleting kernel-boot-config.json does clear this gate, but the gate is reported as a site problem because the record is the evidence of a half-finished kernel stage")
		return g
	}
}

// bootFingerprint is the digest apply keys the kernel boot record by: the grub
// file content, the generator name and its arguments.
func bootFingerprint(content string, boot stateeval.BootConfigCommand) string {
	sum := sha256.Sum256(append(append([]byte{}, content...), []byte("\x00"+boot.Command+"\x00"+fmt.Sprint(boot.Args))...))
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------- topology gates ---

func (e *env) topologyGates() []Gate {
	defs := []struct {
		id      string
		source  string
		message string
	}{
		{stateeval.TopologyGateBackendSwitch, "internal/stateeval/topology_preflight.go:131-137", "cannot switch network backend while preserving management network"},
		{stateeval.TopologyGateExternalMaster, "internal/stateeval/topology_preflight.go:154-157", "interface %s has external master %s"},
		{stateeval.TopologyGateUnmanagedAddress, "internal/stateeval/topology_preflight.go:162-166", "interface %s has unmanaged address %s; cannot retire its topology"},
		{stateeval.TopologyGateUnmanagedMember, "internal/stateeval/topology_preflight.go:167-184", "bond %s contains unmanaged member %s"},
		{stateeval.TopologyGateTargetMaster, "internal/stateeval/topology_preflight.go:203-206", "target physical port %s has unmanaged master %s"},
		{stateeval.TopologyGateTargetAddress, "internal/stateeval/topology_preflight.go:212-216", "target physical port %s has unmanaged address %s"},
		{stateeval.TopologyGateNameOccupied, "internal/stateeval/topology_preflight.go:223-240", "target interface name %s is occupied by unowned physical port %s; free the name before changing the network"},
		{stateeval.TopologyGateBondUnowned, "internal/stateeval/topology_preflight.go:244-250", "bond target %s exists without topology ownership"},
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

// topologyPreflightProbe is status's stateeval.TopologyPreflightProbe. It
// declares no observation of its own: each embedded value is one of the status
// capability adapters in reader.go, so the shared comparison observes the
// machine exactly the way status is allowed to.
type topologyPreflightProbe struct {
	interfaceState
	symlinkReader
	addressQuery
	fileContentReader
	sysfsMACReader
}

var _ stateeval.TopologyPreflightProbe = topologyPreflightProbe{}

func (e *env) topologyPreflightProbe() topologyPreflightProbe {
	return topologyPreflightProbe{
		interfaceState: interfaceState{env: e},
		addressQuery:   addressQuery{env: e},
	}
}

// approximateTopologyPreflight runs the comparison apply runs before it retires
// any live network object, against status's own view of the machine. It returns
// the findings per gate id — at most one, because the shared comparison returns
// on the first gate that fires — plus a note explaining what limits it.
func (e *env) approximateTopologyPreflight() (map[string]string, string) {
	findings := map[string]string{}

	if !e.haveBundle || !e.haveMachine {
		return findings, "无法判定：需要 --inventory 与 --bundle 才能构造 desiredNetworkTopology()"
	}
	if !e.bundle.ApplyNetworkImmediately() {
		return findings, "apply 在 apply_network_immediately=false 时整段跳过 preflightNetworkTopology()（internal/runner/network_topology.go:100-102），因此这些闸门不会被触发；仍按设计标 unknown"
	}

	old, writes, origin, err := e.ownedTopology()
	if err != nil {
		return findings, "无法判定：读取旧拓扑失败（" + err.Error() + "），因此无法与 next 比较；apply 在 beginNetworkTransaction() 里会因此中止"
	}

	next := stateeval.DesiredNetworkTopology(stateeval.DesiredTopologyInput{
		Backend:  e.networkBackend(),
		Bundle:   e.bundle,
		Machine:  e.machine,
		Bindings: e.nonProbingBindings(),
		// status reports on a machine with no open transaction too, so the
		// previous topology is always the one it just resolved.
		Previous:    old,
		HasPrevious: true,
	})

	violation, err := stateeval.TopologyPreflight(stateeval.TopologyPreflightInput{
		Old:                        old,
		Next:                       next,
		Writes:                     writes,
		ConfigureManagementNetwork: stateeval.ConfigureManagementNetwork(e.bundle, e.machine),
		Root:                       e.root,
	}, e.topologyPreflightProbe())
	if err != nil {
		return findings, "无法判定：观察实际链路失败（" + err.Error() + "）；apply 在此处会中止，status 不探测也不猜测"
	}
	if violation != nil {
		findings[violation.Gate] = violation.Message
	}

	return findings, "旧拓扑取自 " + origin.String() + "；next 拓扑由非探测的绑定（a.Machine.MgmtIfaces/MgmtMACs 与 a.Machine.RDMA）构造，与 apply 实际使用的已确认绑定可能不同；" +
		"比较本身与 apply 共用 internal/stateeval.TopologyPreflight，它在第一个命中的闸门就返回，因此 status 也只报最先命中的那一条；" +
		"另外 apply 在 beginNetworkTransaction() 里还会 adoptDeferredNetworkRecord() 与 migrateLegacyNetworkTopology()，status 不做这两步"
}

// ownedTopology resolves the previous network state the way apply's
// beginNetworkTransaction does: the recorded transaction when one exists,
// otherwise the committed manifest. The read order, the "absent is not
// unreadable" classification, the resume fingerprint and the manifest version
// gate are the shared judgement's.
func (e *env) ownedTopology() (networkTopology, map[string]string, stateeval.NetworkStateOrigin, error) {
	tx, origin, err := stateeval.LoadPreviousNetworkState(networkStateSource{env: e}, e.fpNetworkTx)
	if err != nil {
		return networkTopology{}, nil, stateeval.NetworkStateUnknown, err
	}
	return tx.Old.Topology, tx.Writes, origin, nil
}

// nonProbingBindings builds the NIC bindings status can derive without probing
// the host: the planned management interfaces with their planned MACs, then the
// RDMA interfaces. This is not what apply uses — apply resolves and confirms
// the physical NICs first — and it is therefore an input of status's own.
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
