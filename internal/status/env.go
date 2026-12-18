package status

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"envinit/internal/bundle"
	"envinit/internal/inventory"
	"envinit/internal/spec"
	"envinit/internal/stateeval"
)

// State paths and record shapes are declared in stateeval.go as aliases of
// internal/stateeval, the single definition shared with internal/runner.

// requiredKernelCmdline is the kernel parameter list internal/runner uses
// (internal/runner/stage_kernel.go:15). internal/stateeval does not own it — it
// is neither a path nor a record shape — so it stays a local vocabulary list.
var requiredKernelCmdline = []string{"rw", "biosdevname=0", "iommu=pt", "mitigations=off", "nokaslr"}

// env is the resolved observation context.
type env struct {
	root    string
	version string

	bundlePath    string
	inventoryPath string

	bundle     spec.Bundle
	haveBundle bool

	record      spec.MachineRecord
	machine     spec.MachineConfig
	haveMachine bool

	hostSource   string
	resolveError string

	ifaceByMAC map[string]string
	localMACs  []string

	fpApply     string
	fpNetworkTx string
	fpReason    string

	warnings []string

	// offlineRoot is true when --root points somewhere other than the live
	// filesystem. Lock occupancy and live-interface gates are then undecidable.
	offlineRoot bool
}

func newEnv(opts Options, root string, stderr io.Writer) (*env, error) {
	e := &env{
		root:          root,
		version:       opts.Version,
		bundlePath:    opts.BundlePath,
		inventoryPath: opts.InventoryPath,
		ifaceByMAC:    map[string]string{},
		offlineRoot:   root != "/",
	}

	if strings.TrimSpace(opts.BundlePath) == "" && strings.TrimSpace(opts.InventoryPath) == "" {
		e.fpReason = "--inventory/--bundle not given, cannot recompute the current configuration fingerprint"
		return e, nil
	}
	if strings.TrimSpace(opts.BundlePath) == "" {
		return nil, configErrorf("--bundle is required when --inventory is given")
	}
	if strings.TrimSpace(opts.InventoryPath) == "" {
		return nil, configErrorf("--inventory is required when --bundle is given")
	}

	b, err := bundle.Load(opts.BundlePath)
	if err != nil {
		return nil, configErrorf("read bundle: %w", err)
	}
	records, err := inventory.Load(opts.InventoryPath, opts.Sheet)
	if err != nil {
		return nil, configErrorf("read inventory: %w", err)
	}
	advisories, err := inventory.ValidateRecordsWithAdvisories(b, records)
	if err != nil {
		return nil, configErrorf("validate inventory: %w", err)
	}
	for _, advisory := range advisories {
		fmt.Fprintf(stderr, "WARN planning advisory: %s\n", advisory)
	}
	e.bundle = b
	e.haveBundle = true

	e.ifaceByMAC, e.localMACs, err = localInterfaceIndex(root)
	if err != nil {
		return nil, configErrorf("read local interfaces: %w", err)
	}

	record, err := e.matchMachine(records, opts.Host)
	if err != nil {
		// The design requires reporting "cannot determine the target machine"
		// as a configuration error, not crashing and not guessing.
		return nil, configErrorf("%w", err)
	}
	e.record = record
	if strings.TrimSpace(opts.Host) != "" {
		e.hostSource = "flag"
	} else {
		e.hostSource = "auto"
	}

	machine, err := spec.ResolveMachine(b, record, e.ifaceByMAC)
	if err != nil {
		return nil, configErrorf("resolve machine %q: %w", record.Hostname, err)
	}
	e.machine = machine
	e.haveMachine = true

	// Both digests come from internal/stateeval: variant A is
	// ApplyConfigurationFingerprint (internal/stateeval/fingerprint.go:33),
	// variant B is NetworkTransactionFingerprint
	// (internal/stateeval/fingerprint.go:62), which nils
	// defaults.apply_network_immediately on its own copy of the bundle, so the
	// caller's bundle is never modified.
	//
	// source is the matched inventory record, not the resolved machine:
	// runner's App sets applySourceRecord/hasApplySourceRecord in New() and uses
	// it whenever it is present, so using the resolved MachineConfig here would
	// produce a different digest than apply.
	fpA, err := stateeval.ApplyConfigurationFingerprint(b, record)
	if err != nil {
		return nil, configErrorf("compute configuration fingerprint: %w", err)
	}
	e.fpApply = fpA

	fpB, err := stateeval.NetworkTransactionFingerprint(b, record)
	if err != nil {
		return nil, configErrorf("compute network transaction fingerprint: %w", err)
	}
	e.fpNetworkTx = fpB
	return e, nil
}

func (e *env) target(opts Options) Target {
	t := Target{
		Inventory:  opts.InventoryPath,
		Bundle:     opts.BundlePath,
		Sheet:      opts.Sheet,
		HostSource: e.hostSource,
		Resolved:   e.haveMachine,
	}
	if e.haveMachine {
		t.HostID = strings.TrimSpace(e.machine.HostID)
		if t.HostID == "" {
			t.HostID = strings.TrimSpace(e.machine.Hostname)
		}
		t.Hostname = e.machine.Hostname
	}
	t.ResolveError = e.resolveError
	return t
}

func (e *env) fingerprints() Fingerprints {
	available := e.haveBundle && e.fpApply != ""
	reason := ""
	if !available {
		reason = e.fpReason
		if reason == "" {
			reason = "configuration not loaded"
		}
	}
	return Fingerprints{
		Apply: Fingerprint{
			Value:     e.fpApply,
			Available: available,
			Reason:    reason,
			UsedBy:    []string{"progress", "bindings"},
		},
		NetworkTransaction: Fingerprint{
			Value:     e.fpNetworkTx,
			Available: available,
			Reason:    reason,
			UsedBy:    []string{"network-transaction", "network-deferred"},
		},
	}
}

// ------------------------------------------------------------------ paths ---

// path maps a system path into the alternate root this run observes. The
// mapping is internal/stateeval/filepaths.go:22 (ResolveTargetPath).
func (e *env) path(systemPath string) string { return stateeval.ResolveTargetPath(e.root, systemPath) }

func (e *env) pathExists(systemPath string) bool {
	_, err := os.Stat(e.path(systemPath))
	return err == nil
}

type readResult struct {
	data      []byte
	present   bool
	readable  bool
	readError string
}

// readFile is status's own observation of a state file. It deliberately keeps
// only the error text, and is NOT used to feed a stateeval.Result: the shared
// judgements return Result.Err verbatim, so the read paths that go through
// stateeval use observeStateFile (reader.go) instead, which carries the error
// value.
func (e *env) readFile(systemPath string) readResult {
	path := e.path(systemPath)
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return readResult{}
	case err != nil:
		return readResult{present: true, readError: err.Error()}
	default:
		return readResult{data: data, present: true, readable: true}
	}
}

func (e *env) statFile(systemPath string) (exists bool, size int64, mode string, err error) {
	info, statErr := os.Stat(e.path(systemPath))
	if errors.Is(statErr, fs.ErrNotExist) {
		return false, 0, "", nil
	}
	if statErr != nil {
		return false, 0, "", statErr
	}
	return true, info.Size(), info.Mode().String(), nil
}

// ------------------------------------------------------- machine matching ---

// matchMachine selects the inventory record this run is about.
//
// The judgement is internal/stateeval/machine_select.go:96 (SelectMachine):
// a non-blank host short-circuits to a MatchesRecord lookup, otherwise the
// record is auto-matched from live host state in the fixed order hostname,
// local IPv4 addresses, local MAC addresses. status supplies the host facts
// through the hostMachineFacts adapter and the MAC index it already built.
//
// The --root guard below is status-only and stays. status can inspect another
// machine's state directory offline; auto-matching from this host's hostname
// and addresses would then describe the wrong machine. apply has no such mode,
// so internal/runner has no such guard. An explicitly named host is still
// resolved, exactly as before.
func (e *env) matchMachine(records []spec.MachineRecord, host string) (spec.MachineRecord, error) {
	if strings.TrimSpace(host) == "" && e.offlineRoot {
		return spec.MachineRecord{}, errors.New("cannot auto-match the current machine under --root; pass --host with a hostname/mgmt_ip from the inventory")
	}
	return stateeval.SelectMachine(records, host, e.localMACs, hostMachineFacts{})
}

// localIPv4s is the IPv4 observation the hostMachineFacts adapter hands to the
// shared judgements. The judgement is internal/stateeval/machine_select.go:60
// (LocalIPv4s); the enumeration itself is the hostLocalAddresses adapter.
func localIPv4s() []string { return stateeval.LocalIPv4s(hostLocalAddresses{}) }

// localInterfaceIndex is the interface index the interfaceState adapter hands
// to the shared judgements. The judgement is internal/stateeval/sysfs.go:122
// (LocalInterfaceIndex); status observes sysfs through sysfsObserver.
func localInterfaceIndex(root string) (map[string]string, []string, error) {
	return stateeval.LocalInterfaceIndex(sysfsObserver{}, root)
}

// readSysfsInterfaceMAC is the read the sysfsMACReader adapter hands to the
// shared judgements. The judgement is internal/stateeval/sysfs.go:86
// (ReadSysfsInterfaceMAC); netDir is already resolved and is never re-resolved.
func readSysfsInterfaceMAC(netDir, name string) (string, bool) {
	return stateeval.ReadSysfsInterfaceMAC(sysfsObserver{}, netDir, name)
}

// ------------------------------------------------------------- utilities ---

// contentDigest is internal/stateeval/fingerprint.go:16 (ContentDigest), the
// only digest definition in the repository.
func contentDigest(data []byte) string { return stateeval.ContentDigest(data) }

// shortDigest is status's own display truncation; nothing in internal/runner
// defines it.
func shortDigest(value string) string {
	if len(value) <= 12 {
		return value
	}
	return value[:4] + "…" + value[len(value)-4:]
}

// normalizedSysctlValue / parseSysctlLine / sysctlInterface are the pure sysctl
// text judgements of internal/stateeval/sysctl.go:11,
// internal/stateeval/sysctl.go:29 and internal/stateeval/sysctl.go:16.
func normalizedSysctlValue(value string) string { return stateeval.NormalizedSysctlValue(value) }

func parseSysctlLine(line string) (string, string, bool) { return stateeval.ParseSysctlLine(line) }

func sysctlInterface(key string) string { return stateeval.SysctlInterface(key) }

// readOptionalTrim is internal/stateeval/bindings_io.go:40
// (ReadOptionalTrim), observed through the fileContentReader adapter. The path
// is already resolved by the caller.
func readOptionalTrim(path string) string {
	return stateeval.ReadOptionalTrim(fileContentReader{}, path)
}

// ownedNetworkPath is internal/stateeval/filepaths.go:108 (OwnedNetworkPath).
func ownedNetworkPath(p string) bool { return stateeval.OwnedNetworkPath(p) }

// interfaceExists is internal/stateeval/sysfs.go:156 (InterfaceExists).
func (e *env) interfaceExists(iface string) bool {
	return stateeval.InterfaceExists(sysfsObserver{}, e.root, iface)
}

// interfaceMaster is internal/stateeval/topology_probe.go:71 (InterfaceMaster).
func (e *env) interfaceMaster(name string) string {
	return stateeval.InterfaceMaster(symlinkReader{}, e.root, name)
}

// readMAC is internal/stateeval/bindings_io.go:54 (ReadMAC); the sysfs read
// itself is the sysfsMACReader adapter.
func (e *env) readMAC(iface string) (string, error) {
	return stateeval.ReadMAC(sysfsMACReader{}, e.root, iface)
}

// configureManagementNetwork is internal/stateeval/summary.go:14
// (ConfigureManagementNetwork).
func (e *env) configureManagementNetwork() bool {
	return stateeval.ConfigureManagementNetwork(e.bundle, e.machine)
}

// networkBackend / usesIfcfgNetwork / usesNetworkManager / routeScriptPath are
// internal/stateeval/backend_detect.go:85, internal/stateeval/backend_detect.go:99,
// internal/stateeval/backend_detect.go:105 and
// internal/stateeval/backend_detect.go:115. The machine is only ever asked
// through the backendSystemQuery adapter, whose only commands are
// `systemctl is-active --quiet <service>` and a PATH lookup.
func (e *env) networkBackend() string {
	return stateeval.NetworkBackend(backendSystemQuery{}, e.bundle.Platform.NetworkBackend)
}

func (e *env) usesIfcfgNetwork() bool {
	return stateeval.UsesIfcfgNetwork(backendSystemQuery{}, e.bundle.Platform.NetworkBackend)
}

func (e *env) usesNetworkManager() bool {
	return stateeval.UsesNetworkManager(backendSystemQuery{}, e.bundle.Platform.NetworkBackend)
}

func (e *env) routeScriptPath(iface string) string {
	return stateeval.RouteScriptPath(backendSystemQuery{}, e.bundle.Platform.NetworkBackend, iface)
}

// ifcfgPath is internal/stateeval/render.go:10 (IfcfgPath).
func ifcfgPath(iface string) string { return stateeval.IfcfgPath(iface) }
