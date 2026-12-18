package status

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"envinit/internal/bundle"
	"envinit/internal/inventory"
	"envinit/internal/spec"
)

// State paths, kept identical to internal/runner. They are duplicated here on
// purpose: this package must not import runner's unexported constants, and the
// write scope for this task forbids editing internal/runner.
const (
	applyLockFile          = "/var/lib/envinit/apply.lock"
	routesLockFile         = "/run/lock/envinit-routes.lock"
	applyProgressFile      = "/var/lib/envinit/apply-progress.json"
	operationsDir          = "/var/lib/envinit/operations"
	networkTxFile          = "/var/lib/envinit/network-transaction.json"
	networkManifestPath    = "/var/lib/envinit/network-files.json"
	networkDeferred        = "/var/lib/envinit/network-deferred.json"
	networkRestoreTodoPath = "/var/lib/envinit/network-restore-todo.json"
	networkSentinel        = "/run/envinit-network-changing"
	probeRecoveryFile      = "/var/lib/envinit/rdma-probe.json"
	nicBindingsFile        = "/var/lib/envinit/nic-bindings.json"
	kernelBootFile         = "/var/lib/envinit/kernel-boot-config.json"
	sysctlTxFile           = "/var/lib/envinit/sysctl-transaction.json"
	sysctlOwnerFile        = "/var/lib/envinit/sysctl-ownership.json"
	postBootFile           = "/var/lib/envinit/post-boot-physical.sha256"
	mstSelectionFile       = "/var/lib/envinit/mst-devices.json"
	selectedIfacesFile     = "/var/lib/envinit/selected_interfaces"
	legacySelectedFile     = "/etc/rdma/rdma_conf/selected_interfaces"
	rollbackDir            = "/var/lib/envinit/network-rollback"
	rollbackSnapshot       = "/var/lib/envinit/network-rollback/snapshot.json"
	rollbackScript         = "/var/lib/envinit/network-rollback/rollback.sh"
	workerRequestFile      = "/var/lib/envinit/network-worker.json"
	workerResultFile       = "/var/lib/envinit/network-worker-result.json"
	workerLogFile          = "/var/lib/envinit/network-worker.log"
	tempJournalFile        = "/var/lib/envinit/tmp-journal"

	sysctlConfFile = "/etc/sysctl.conf"
	grubConfigFile = "/etc/default/grub"

	rollbackTimerUnit  = "envinit-network-rollback.timer"
	rollbackService    = "envinit-network-rollback.service"
	networkWorkerUnit  = "envinit-network-apply"
	netplanDir         = "/etc/netplan"
	networkScriptsDir  = "/etc/sysconfig/network-scripts"
	localSbinDir       = "/usr/local/sbin"
	routeDir           = "/etc/networkd-dispatcher/routable.d"
	nmDispatcherFile   = "/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes"
	managementUdevFile = "/etc/udev/rules.d/70-kunlun-management-net.rules"
	rdmaUdevFile       = "/etc/udev/rules.d/71-kunlun-rdma-net.rules"
)

// requiredKernelCmdline mirrors internal/runner/stage_kernel.go.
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

	fpA, err := applyFingerprint(b, record)
	if err != nil {
		return nil, configErrorf("compute configuration fingerprint: %w", err)
	}
	e.fpApply = fpA

	// Variant B: internal/runner/network_transaction.go:189-195 nils
	// ApplyNetworkImmediately on a copy of the App before hashing.
	networkBundle := b
	networkBundle.Defaults.ApplyNetworkImmediately = nil
	fpB, err := applyFingerprint(networkBundle, record)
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

// applyFingerprint replicates internal/runner/apply_progress.go:232-253.
// Source must be the matched inventory record, not the resolved machine:
// runner's App sets applySourceRecord/hasApplySourceRecord in New() and uses it
// whenever it is present, so using the resolved MachineConfig here would
// produce a different digest than apply.
func applyFingerprint(b spec.Bundle, source any) (string, error) {
	applyBundle := b
	applyBundle.Check = spec.CheckConfig{}
	applyBundle.ApplyTimeouts = spec.ApplyTimeouts{}
	applyBundle.StageChecks = nil
	payload := struct {
		Bundle any `json:"bundle"`
		Source any `json:"inventory_record"`
	}{Bundle: applyBundle, Source: source}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode resolved apply configuration: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// ------------------------------------------------------------------ paths ---

func resolveTargetPath(root, systemPath string) string {
	if root == "/" || root == "" {
		return systemPath
	}
	return filepath.Join(root, strings.TrimPrefix(systemPath, "/"))
}

func (e *env) path(systemPath string) string { return resolveTargetPath(e.root, systemPath) }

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
//
// matchMachine is a read-only replica of
// internal/runner/machine_match.go:15-69. runner's copy is unexported and the
// write scope forbids editing internal/runner, so it is duplicated here; the
// ordering (hostname, then local IPv4, then local MAC) must stay identical or
// status would fingerprint a different record than apply.

func (e *env) matchMachine(records []spec.MachineRecord, host string) (spec.MachineRecord, error) {
	if strings.TrimSpace(host) != "" {
		for _, record := range records {
			if matchesRecord(record, host) {
				return record, nil
			}
		}
		return spec.MachineRecord{}, fmt.Errorf("inventory does not contain host %q", host)
	}
	if e.offlineRoot {
		return spec.MachineRecord{}, errors.New("cannot auto-match the current machine under --root; pass --host with a hostname/mgmt_ip from the inventory")
	}

	hostname, _ := os.Hostname()
	localIPs := localIPv4s()

	var hostnameMatches []spec.MachineRecord
	for _, record := range records {
		if hostname != "" && (strings.EqualFold(record.Hostname, hostname) || strings.EqualFold(record.HostID, hostname)) {
			hostnameMatches = append(hostnameMatches, record)
		}
	}
	if len(hostnameMatches) == 1 {
		return hostnameMatches[0], nil
	}

	var ipMatches []spec.MachineRecord
	for _, record := range records {
		if slices.Contains(localIPs, strings.TrimSpace(record.MgmtIP)) {
			ipMatches = append(ipMatches, record)
			continue
		}
		for _, item := range record.RDMA {
			if slices.Contains(localIPs, strings.TrimSpace(item.IP)) {
				ipMatches = append(ipMatches, record)
				break
			}
		}
	}
	if len(ipMatches) == 1 {
		return ipMatches[0], nil
	}

	var macMatches []spec.MachineRecord
	for _, record := range records {
		for _, mac := range recordMACs(record) {
			if slices.Contains(e.localMACs, mac) {
				macMatches = append(macMatches, record)
				break
			}
		}
	}
	if len(macMatches) == 1 {
		return macMatches[0], nil
	}

	return spec.MachineRecord{}, errors.New("failed to auto-match the current machine; specify --host with a hostname/mgmt_ip from the inventory, or add MAC addresses to the inventory")
}

func matchesRecord(record spec.MachineRecord, host string) bool {
	host = strings.TrimSpace(host)
	if strings.EqualFold(strings.TrimSpace(record.HostID), host) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(record.Hostname), host) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(record.MgmtIP), host) {
		return true
	}
	for _, mac := range recordMACs(record) {
		if strings.EqualFold(mac, host) {
			return true
		}
	}
	return false
}

func localIPv4s() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil || ipNet.IP.To4() == nil {
				continue
			}
			out = append(out, ipNet.IP.String())
		}
	}
	sort.Strings(out)
	return out
}

func recordMACs(record spec.MachineRecord) []string {
	out := make([]string, 0, 6)
	for _, raw := range []string{record.MgmtMAC1, record.MgmtMAC2} {
		if mac, err := spec.NormalizeMAC(raw); err == nil && mac != "" {
			out = append(out, mac)
		}
	}
	for _, item := range record.RDMA {
		if mac, err := spec.NormalizeMAC(item.MAC); err == nil && mac != "" {
			out = append(out, mac)
		}
	}
	return out
}

// localInterfaceIndex is a read-only replica of
// internal/runner/file_ops.go:37-66. It only reads sysfs; it never probes,
// brings an interface up or asks for confirmation.
func localInterfaceIndex(root string) (map[string]string, []string, error) {
	dir := resolveTargetPath(root, "/sys/class/net")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]string{}, nil, nil
		}
		return nil, nil, fmt.Errorf("read %s: %w", dir, err)
	}
	ifaceByMAC := map[string]string{}
	localMACs := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if aggregateInterface(dir, name) {
			continue
		}
		mac, ok := readSysfsInterfaceMAC(dir, name)
		if !ok || mac == "" {
			continue
		}
		ifaceByMAC[mac] = name
		localMACs = append(localMACs, mac)
	}
	sort.Strings(localMACs)
	return ifaceByMAC, localMACs, nil
}

func aggregateInterface(netDir, name string) bool {
	for _, marker := range []string{"bonding", "bridge", "team"} {
		if _, err := os.Stat(filepath.Join(netDir, name, marker)); err == nil {
			return true
		}
	}
	return false
}

func readSysfsInterfaceMAC(netDir, name string) (string, bool) {
	permHWAddr := filepath.Join(netDir, name, "bonding_slave", "perm_hwaddr")
	if data, err := os.ReadFile(permHWAddr); err == nil {
		if mac, err := spec.NormalizeMAC(strings.TrimSpace(string(data))); err == nil && mac != "" {
			return mac, true
		}
	}
	for _, filename := range []string{"perm_address", "address"} {
		data, err := os.ReadFile(filepath.Join(netDir, name, filename))
		if err != nil {
			continue
		}
		if mac, err := spec.NormalizeMAC(strings.TrimSpace(string(data))); err == nil && mac != "" {
			return mac, true
		}
	}
	return "", false
}

// ------------------------------------------------------------- utilities ---

func contentDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func shortDigest(value string) string {
	if len(value) <= 12 {
		return value
	}
	return value[:4] + "…" + value[len(value)-4:]
}

func normalizedSysctlValue(value string) string { return strings.Join(strings.Fields(value), " ") }

func parseSysctlLine(line string) (string, string, bool) {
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

func sysctlInterface(key string) string {
	parts := strings.Split(key, ".")
	if len(parts) == 5 && parts[0] == "net" && (parts[1] == "ipv4" || parts[1] == "ipv6") && parts[2] == "conf" {
		return parts[3]
	}
	return ""
}

func readOptionalTrim(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// ownedNetworkPath replicates internal/runner/network_ownership.go:436-453.
func ownedNetworkPath(p string) bool {
	if p != filepath.Clean(p) {
		return false
	}
	dir, base := filepath.Dir(p), filepath.Base(p)
	switch dir {
	case netplanDir:
		return strings.HasPrefix(base, "00-kunlun-") || strings.HasPrefix(base, "10-kunlun-")
	case networkScriptsDir:
		return strings.HasPrefix(base, "ifcfg-") || strings.HasPrefix(base, "route-") || strings.HasPrefix(base, "rule-")
	case localSbinDir:
		return strings.HasPrefix(base, "kunlun-config_rt_") && strings.HasSuffix(base, ".sh")
	case routeDir:
		return strings.HasPrefix(base, "config_rt_") && strings.HasSuffix(base, ".sh")
	default:
		return p == nmDispatcherFile
	}
}

func (e *env) interfaceExists(iface string) bool {
	info, err := os.Stat(e.path(filepath.Join("/sys/class/net", iface)))
	return err == nil && info.IsDir()
}

func (e *env) interfaceMaster(name string) string {
	p, err := os.Readlink(e.path(filepath.Join("/sys/class/net", name, "master")))
	if err != nil {
		return ""
	}
	return filepath.Base(p)
}

func (e *env) readMAC(iface string) (string, error) {
	mac, ok := readSysfsInterfaceMAC(e.path("/sys/class/net"), iface)
	if !ok {
		return "", fmt.Errorf("read mac for %s", iface)
	}
	return mac, nil
}

// configureManagementNetwork replicates internal/runner/summary.go:27-29.
func (e *env) configureManagementNetwork() bool {
	return e.bundle.ConfigureManagementNetwork() && strings.TrimSpace(e.machine.MgmtIP) != ""
}

// usesIfcfgNetwork / networkBackend replicate internal/runner/platform.go.
// detectIfcfgNetworkBackend only runs `systemctl is-active --quiet`, which is a
// read-only query, and exec.LookPath, which executes nothing.
func (e *env) explicitNetworkBackend() (string, bool) {
	switch strings.ToLower(strings.TrimSpace(e.bundle.Platform.NetworkBackend)) {
	case "networkmanager", "network-manager", "nm":
		return "networkmanager", true
	case "network", "network-scripts":
		return "network", true
	default:
		return "", false
	}
}

func (e *env) networkBackend() string {
	if backend, ok := e.explicitNetworkBackend(); ok {
		return backend
	}
	switch strings.ToLower(strings.TrimSpace(e.bundle.Platform.NetworkBackend)) {
	case "auto", "ifcfg":
		return detectIfcfgNetworkBackend()
	default:
		return ""
	}
}

func (e *env) usesIfcfgNetwork() bool {
	backend := e.networkBackend()
	return backend == "networkmanager" || backend == "network"
}

func (e *env) usesNetworkManager() bool { return e.networkBackend() == "networkmanager" }

func (e *env) routeScriptPath(iface string) string {
	name := fmt.Sprintf("config_rt_%s.sh", iface)
	if e.usesIfcfgNetwork() {
		return filepath.Join(localSbinDir, "kunlun-"+name)
	}
	return filepath.Join(routeDir, name)
}

func ifcfgPath(iface string) string {
	return filepath.Join(networkScriptsDir, "ifcfg-"+iface)
}
