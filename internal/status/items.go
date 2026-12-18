package status

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"envinit/internal/stateeval"
)

// itemBuilder accumulates one item's observation.
type itemBuilder struct {
	item Item
	// unknownReason, when set, forces blocking == "unknown" even with no
	// blocker. An item is never downgraded from "cannot decide" to "no".
	unknownReason string
}

func newItem(name, path, kind string) *itemBuilder {
	return &itemBuilder{item: Item{
		Name:        name,
		Path:        path,
		Kind:        kind,
		Summary:     map[string]any{},
		Fingerprint: ItemFingerprint{Match: MatchNA},
		Blockers:    []Blocker{},
		Blocking:    BlockingNo,
	}}
}

func (b *itemBuilder) blocker(gate, source, message string) {
	b.item.Blockers = append(b.item.Blockers, Blocker{Gate: gate, Source: source, Message: message})
}

func (b *itemBuilder) note(text string) {
	b.item.Notes = append(b.item.Notes, text)
}

func (b *itemBuilder) unknown(reason string) {
	if b.unknownReason == "" {
		b.unknownReason = reason
	}
}

func (b *itemBuilder) done() Item {
	switch {
	case len(b.item.Blockers) > 0:
		b.item.Blocking = BlockingYes
	case b.unknownReason != "":
		b.item.Blocking = BlockingUnknown
		b.note("blocking is unknown: " + b.unknownReason)
	default:
		b.item.Blocking = BlockingNo
	}
	return b.item
}

// collectItems returns the state items from design §4.2.
func (e *env) collectItems() []Item {
	items := []Item{
		e.itemApplyLock(),
		e.itemRoutesLock(),
		e.itemProgress(),
		e.itemOperations(),
		e.itemNetworkTransaction(),
		e.itemNetworkOwnership(),
		e.itemNetworkDeferred(),
		e.itemNetworkRestoreTodo(),
		e.itemNetworkSentinel(),
		e.itemProbe(),
		e.itemBindings(),
		e.itemKernelBoot(),
		e.itemSysctlTransaction(),
		e.itemSysctlOwnership(),
		e.itemPostBoot(),
		e.itemMST(),
		e.itemSelectedInterfaces(),
		e.itemRollbackTimer(),
		e.itemRollbackSnapshot(),
		e.itemNetworkWorker(),
		e.itemTmpJournal(),
	}
	return items
}

// ------------------------------------------------------------------ locks ---

func (e *env) lockItem(name, systemPath string) Item {
	b := newItem(name, systemPath, "lock")
	state := e.observeLock(systemPath)
	b.item.Exists = state.Exists
	b.item.Readable = state.Holder != nil
	if !b.item.Readable && state.Exists {
		b.item.ReadError = "no readable holder record"
	}
	b.item.Summary["held"] = state.Held
	b.item.Summary["method"] = state.Method
	b.item.Summary["detail"] = state.Detail
	if state.Holder != nil {
		b.item.Summary["holder"] = map[string]any{
			"pid":     state.Holder.PID,
			"stage":   state.Holder.Stage,
			"since":   state.Holder.StartedAt.UTC().Format(time.RFC3339),
			"version": state.Holder.Version,
		}
		b.item.Summary["holder_text"] = state.HolderText
	}
	if state.Heuristic {
		b.item.Summary["heuristic"] = true
	}
	switch state.Held {
	case BlockingYes:
		b.blocker(name+"-held", "internal/runner/execution_lock.go:27-31",
			fmt.Sprintf("another envinit operation holds %s%s", e.path(systemPath), state.HolderText))
	case BlockingUnknown:
		b.unknown(state.Detail)
	}
	b.note("flock is released by the kernel when the holder exits; deleting the file does not release it. " +
		systemPath + " is NOT a reset-state target.")
	b.item.Remedy = Remedy{
		Kind:             RemedyManual,
		Command:          "",
		ResetStateTarget: nil,
		HasCLI:           false,
		Note: ManualSiteNote + "。flock 不能被删除释放：等待持有进程结束；status 只报告 pid/stage/since/version，不建议也不执行 kill。" +
			"`env_init reset-state apply-lock` 与 `reset-state routes-lock` 都会返回 2，因为这两把锁都不是 target。",
	}
	return b.done()
}

func (e *env) itemApplyLock() Item  { return e.lockItem("apply.lock", applyLockFile) }
func (e *env) itemRoutesLock() Item { return e.lockItem("envinit-routes.lock", routesLockFile) }

// --------------------------------------------------------------- progress ---

func (e *env) itemProgress() Item {
	b := newItem("progress", applyProgressFile, "file")
	r := e.readFile(applyProgressFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	b.item.Fingerprint = ItemFingerprint{
		Field:     "configuration_sha256",
		Algorithm: "applyConfigurationFingerprint",
		Match:     MatchNA,
	}
	b.item.Remedy = flagRemedy(e.applyCommand("--stages all --restart"), "progress",
		"--restart requires --stages all and is rejected by plan (cmd/envinit/main.go). It also clears operations. "+
			"Alternatively `env_init reset-state progress` clears only the progress record.")

	if !r.present {
		b.item.Fingerprint.Note = "no record"
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(applyProgressFile) + ": " + r.readError)
		return b.done()
	}
	var saved applyProgress
	if err := json.Unmarshal(r.data, &saved); err != nil {
		b.blocker("progress-parse", "internal/runner/apply_progress.go:107-109",
			fmt.Sprintf("parse apply progress %s: %v; use --restart to discard it", e.path(applyProgressFile), err))
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = "record is unparseable"
		return b.done()
	}
	b.item.Summary["version"] = saved.Version
	b.item.Summary["host_id"] = saved.HostID
	b.item.Summary["completed_stages"] = saved.CompletedStages
	b.item.Summary["current_stage"] = saved.CurrentStage
	b.item.Summary["status"] = saved.Status
	b.item.Summary["last_error"] = saved.LastError
	b.item.Summary["updated_at"] = saved.UpdatedAt
	b.item.Summary["resolved_nics"] = saved.ResolvedNICs

	b.item.Fingerprint.Recorded = saved.ConfigurationSHA256
	if !e.haveBundle {
		b.item.Fingerprint.Current = ""
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = e.fpReason
		b.unknown("fingerprint comparison needs --inventory and --bundle")
		return b.done()
	}
	b.item.Fingerprint.Current = e.fpApply
	if saved.ConfigurationSHA256 == e.fpApply {
		b.item.Fingerprint.Match = MatchMatch
	} else {
		b.item.Fingerprint.Match = MatchMismatch
		b.note("apply does not fail on a fingerprint mismatch: it silently discards the saved progress and starts from software (internal/runner/apply_progress.go:110-113). This is not a blocker; --restart is what discards it on purpose.")
	}
	if saved.Version != 1 {
		b.note(fmt.Sprintf("saved version %d differs from the current version 1; apply ignores the record (internal/runner/apply_progress.go:110-113)", saved.Version))
	}
	if e.haveMachine {
		hostID := strings.TrimSpace(e.machine.HostID)
		if hostID == "" {
			hostID = strings.TrimSpace(e.machine.Hostname)
		}
		if saved.HostID != hostID {
			b.note("saved host_id differs from the resolved target; apply ignores the record (internal/runner/apply_progress.go:110-113)")
		}
	}
	if len(saved.ResolvedNICs) > 0 {
		b.note("resolved_nics is NOT compared: the comparison needs fingerprintNICs() -> discoverNetDevices(), which status never runs (internal/runner/apply_progress.go:114-125, :249-270)")
	}
	return b.done()
}

// ------------------------------------------------------------- operations ---

func (e *env) itemOperations() Item {
	b := newItem("operations", operationsDir, "dir")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "fingerprint",
		Algorithm: "sha256(json(input))",
		Match:     MatchNA,
		Note:      "the fingerprint field is written but never read by any gate (see docs/operation-record-fingerprint-bugfix.md)",
	}
	b.item.Remedy = flagRemedy(e.applyCommand("--stages all --restart"), "operations",
		"--restart clears every record; a single record can also be rerun with --rerun-recorded, but only when it is a success record. "+
			"Alternatively `env_init reset-state operations` clears the whole directory.")

	dir := e.path(operationsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		b.item.Summary["files"] = 0
		return b.done()
	}
	if err != nil {
		b.item.Exists = true
		b.item.ReadError = err.Error()
		b.unknown("cannot read " + dir + ": " + err.Error())
		return b.done()
	}
	b.item.Exists = true

	counts := map[string]int{"success": 0, "failed": 0, "interrupted": 0, "unknown": 0}
	var corrupt []string
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		full := filepath.Join(dir, name)
		raw, readErr := os.ReadFile(full)
		if readErr != nil {
			corrupt = append(corrupt, full)
			// apply returns the raw read error here; it has no wrapper.
			b.blocker("operation-unreadable", "internal/runner/operation_state.go:69-71", readErr.Error())
			continue
		}
		var state operationState
		if unmarshalErr := json.Unmarshal(raw, &state); unmarshalErr != nil {
			corrupt = append(corrupt, full)
			// apply prints the operation id it was asked to run; status can only
			// name the file, so the stem is used and the difference is noted.
			b.blocker("operation-parse", "internal/runner/operation_state.go:72-74",
				fmt.Sprintf("operation %s has unreadable state: %v", strings.TrimSuffix(name, ".json"), unmarshalErr))
			continue
		}
		stem := strings.TrimSuffix(name, ".json")
		sum := sha256.Sum256([]byte(state.ID))
		if state.Version != 1 || hex.EncodeToString(sum[:]) != stem {
			corrupt = append(corrupt, full)
			b.blocker("operation-identity", "internal/runner/operation_state.go:75-77",
				fmt.Sprintf("operation %s state identity mismatch in %s", state.ID, full))
			continue
		}
		counts[stateeval.OperationOutcome(state.Status)]++
	}
	b.item.Readable = true
	b.item.Summary["files"] = len(names)
	b.item.Summary["success"] = counts["success"]
	b.item.Summary["failed"] = counts["failed"]
	b.item.Summary["interrupted"] = counts["interrupted"]
	b.item.Summary["unknown"] = counts["unknown"]
	b.item.Summary["corrupt"] = len(corrupt)

	if len(corrupt) > 0 {
		b.item.Remedy = resetStateRemedy("operations",
			"a corrupt or identity-mismatched record has no apply flag; apply itself only suggests deleting the file (internal/runner/operation_state.go:183). "+
				"reset-state operations clears the whole directory, so inspect it first with --dry-run.")
		b.note("apply hard-fails when it reaches an unreadable or identity-mismatched record (internal/runner/operation_state.go:69-77)")
		b.note("apply compares the recorded id with the id it was asked to run; status can only verify sha256(record.id) == file name, which catches a rename but not a wrong-but-consistent id")
	} else if counts["success"] > 0 {
		b.note("a success record whose stored input still matches makes apply skip that operation; --rerun-recorded reruns it (internal/runner/operation_state.go:161-187)")
	}
	return b.done()
}

// ----------------------------------------------------- network transaction ---

func (e *env) readNetworkTransaction() (*networkTransaction, readResult) {
	r := e.readFile(networkTxFile)
	if !r.present || !r.readable {
		return nil, r
	}
	var tx networkTransaction
	if err := json.Unmarshal(r.data, &tx); err != nil {
		return nil, readResult{present: true, readable: true, data: r.data, readError: err.Error()}
	}
	return &tx, r
}

func (e *env) itemNetworkTransaction() Item {
	b := newItem("network-transaction", networkTxFile, "file")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "fingerprint",
		Algorithm: "applyConfigurationFingerprint (ApplyNetworkImmediately=nil variant)",
		Match:     MatchNA,
	}
	b.item.Remedy = resetStateRemedy("network-transaction",
		"reset-state network-transaction 默认把 tx.RestoreFiles 写回磁盘（--no-restore 关闭）；写回失败时保留 network-transaction.json 并返回 4。")

	tx, r := e.readNetworkTransaction()
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError

	if !r.present {
		// beginNetworkTransaction still validates the committed manifest.
		if manifest, mr := e.readManifest(); manifest != nil {
			b.item.Summary["manifest_version"] = manifest.Version
			if manifest.Version != 1 && manifest.Version != 2 {
				b.blocker("network-manifest-version", "internal/stateeval/owned_topology.go:156-158",
					fmt.Sprintf("unsupported network manifest version %d", manifest.Version))
			}
		} else if mr.present && mr.readError != "" {
			b.blocker("network-manifest-parse", "internal/stateeval/owned_topology.go:153-155", mr.readError)
		}
		b.item.Fingerprint.Note = "no record"
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(networkTxFile) + ": " + r.readError)
		return b.done()
	}
	if tx == nil {
		b.blocker("network-transaction-parse", "internal/stateeval/owned_topology.go:133-135",
			fmt.Sprintf("read network transaction: %v", r.readError))
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = "record is unparseable"
		return b.done()
	}

	b.item.Summary["version"] = tx.Version
	b.item.Summary["phase"] = tx.Phase
	b.item.Summary["writes"] = len(tx.Writes)
	b.item.Summary["retired"] = len(tx.Retired)
	b.item.Summary["restore_files"] = len(tx.RestoreFiles)
	b.item.Summary["actions"] = len(tx.Actions)

	b.item.Fingerprint.Recorded = tx.Fingerprint
	if !e.haveBundle {
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = e.fpReason
		b.unknown("fingerprint comparison needs --inventory and --bundle")
	} else {
		b.item.Fingerprint.Current = e.fpNetworkTx
		if tx.Fingerprint == e.fpNetworkTx {
			b.item.Fingerprint.Match = MatchMatch
		} else {
			b.item.Fingerprint.Match = MatchMismatch
		}
		// apply tests version and fingerprint in one condition, so both produce
		// the same message.
		if tx.Version != 1 || tx.Fingerprint != e.fpNetworkTx {
			b.blocker("network-transaction-fingerprint", "internal/stateeval/owned_topology.go:136-138",
				fmt.Sprintf("unfinished network transaction has a different configuration; resume its original inventory/bundle before changing targets (%s)", networkTxFile))
			b.item.Remedy = resetStateRemedy("network-transaction",
				"reset-state network-transaction 默认先把 tx.RestoreFiles 写回磁盘（--no-restore 关闭），写回失败时保留 network-transaction.json 并返回 4。")
		}
	}

	switch tx.Phase {
	case "prepared", "retired", "files-written", "awaiting-runtime":
	default:
		b.blocker("network-transaction-phase", "internal/runner/network_transaction.go:211-215",
			fmt.Sprintf("unknown network transaction phase %q", tx.Phase))
	}
	if tx.Phase == "awaiting-runtime" && e.haveBundle && e.bundle.ApplyNetworkImmediately() {
		b.note("phase awaiting-runtime falls back to prepared because apply_network_immediately is set; this is not a blocker (internal/runner/network_transaction.go:219-221)")
	}

	// Ownership-path whitelist and external-edit gates.
	for path := range tx.Old.Files {
		if !ownedNetworkPath(path) && path != managementUdevFile && path != rdmaUdevFile {
			b.blocker("network-ownership-path", "internal/runner/network_transaction.go:223-226",
				fmt.Sprintf("invalid network ownership path %s", path))
		}
	}
	for path := range tx.Writes {
		if !ownedNetworkPath(path) && path != managementUdevFile && path != rdmaUdevFile {
			b.blocker("network-pending-path", "internal/runner/network_transaction.go:242-245",
				fmt.Sprintf("invalid pending network path %s", path))
		}
	}

	if !e.haveBundle {
		b.unknown("external-edit gates need defaults.network_ownership from the bundle")
	} else {
		enforce := e.bundle.Defaults.EffectiveNetworkOwnership() == "enforce"
		b.item.Summary["network_ownership"] = e.bundle.Defaults.EffectiveNetworkOwnership()
		for _, path := range sortedKeys(tx.Old.Files) {
			digest := tx.Old.Files[path]
			data, err := os.ReadFile(e.path(path))
			if err != nil {
				continue
			}
			actual := contentDigest(data)
			if actual != digest && actual != tx.Writes[path] && actual != tx.PlannedFiles[path] && actual != tx.Adopted[path] {
				if enforce {
					b.blocker("network-old-file-edits", "internal/runner/network_transaction.go:223-241",
						fmt.Sprintf("network file %s has external edits; review before changing network", path))
				} else {
					b.note(fmt.Sprintf("warning (network_ownership=warn): network file %s has external edits; the current content is backed up before envinit replaces it", path))
				}
			}
		}
		for _, path := range sortedKeys(tx.Writes) {
			digest := tx.Writes[path]
			data, err := os.ReadFile(e.path(path))
			if err != nil {
				continue
			}
			actual := contentDigest(data)
			if actual != digest && actual != tx.Old.Files[path] && actual != tx.PlannedFiles[path] && actual != tx.Adopted[path] {
				if enforce {
					b.blocker("network-pending-file-edits", "internal/runner/network_transaction.go:242-260",
						fmt.Sprintf("pending network file %s has external edits", path))
				} else {
					b.note(fmt.Sprintf("warning (network_ownership=warn): pending network file %s has external edits", path))
				}
			}
		}
	}
	b.note("the \"network target %s exists without ownership\" gate (internal/runner/network_transaction.go:275-288 and :409-424) needs the rendered planned file content, which status does not compute; it is therefore not decided here")
	return b.done()
}

// ------------------------------------------------------ network ownership ---

func (e *env) readManifest() (*networkManifest, readResult) {
	r := e.readFile(networkManifestPath)
	if !r.present || !r.readable {
		return nil, r
	}
	var manifest networkManifest
	if err := json.Unmarshal(r.data, &manifest); err != nil {
		return nil, readResult{present: true, readable: true, data: r.data, readError: err.Error()}
	}
	return &manifest, r
}

func (e *env) itemNetworkOwnership() Item {
	b := newItem("network-ownership", networkManifestPath, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("network-ownership",
		"reset-state network-ownership 只删除 network-files.json；它与 network-transaction 是两个独立 target，需要分别清除。")

	manifest, r := e.readManifest()
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(networkManifestPath) + ": " + r.readError)
		return b.done()
	}
	if manifest == nil {
		b.blocker("network-ownership-parse", "internal/runner/network_ownership.go:27-29", r.readError)
		return b.done()
	}
	// reconcileNetworkFiles() starts from a.networkTransaction.Old whenever a
	// transaction exists, and only falls back to network-files.json otherwise
	// (internal/runner/network_ownership.go:24-38).
	owned := *manifest
	ownedSource := networkManifestPath
	tx, txRead := e.readNetworkTransaction()
	if txRead.present && tx != nil {
		owned = tx.Old
		ownedSource = networkTxFile + " (old)"
	}
	b.item.Summary["ownership_source"] = ownedSource
	b.item.Summary["version"] = owned.Version
	b.item.Summary["files"] = len(owned.Files)
	b.item.Summary["roles"] = len(owned.Roles)
	b.item.Summary["runtime"] = len(owned.Runtime)
	b.item.Summary["topology_links"] = len(owned.Topology.Links)
	b.item.Summary["topology_backend"] = owned.Topology.Backend

	if owned.Version != 1 && owned.Version != 2 {
		b.blocker("network-ownership-version", "internal/runner/network_ownership.go:30-32",
			fmt.Sprintf("unsupported network ownership manifest version %d", owned.Version))
		return b.done()
	}
	if !e.haveBundle || !e.haveMachine {
		b.unknown("the stale-file external-edit gate needs the planned file set, which requires --inventory and --bundle")
		return b.done()
	}

	// The planned owned file set and the read of every planned path are the
	// shared judgements: internal/stateeval builds the ordered set and reads it
	// through the status-side PlannedPathReader.
	next, readErr := stateeval.ReadPlannedOwnedPaths(plannedPathReader{env: e}, e.plannedOwnedPaths())
	if readErr != nil {
		// reconcileNetworkFiles returns the raw read error and abandons the
		// reconciliation, so the planned set is genuinely undecidable rather
		// than merely empty. status reports that as unknown instead of aborting.
		b.unknown("the planned file set could not be computed: " + readErr.Error())
		return b.done()
	}
	enforce := e.bundle.Defaults.EffectiveNetworkOwnership() == "enforce"
	b.item.Summary["network_ownership"] = e.bundle.Defaults.EffectiveNetworkOwnership()
	for _, p := range sortedKeys(owned.Files) {
		digest := owned.Files[p]
		if p == managementUdevFile || p == rdmaUdevFile {
			continue
		}
		if _, planned := next[p]; planned {
			continue
		}
		if !ownedNetworkPath(p) {
			b.blocker("network-owned-path", "internal/runner/network_ownership.go:77-79",
				fmt.Sprintf("invalid owned network path %s", p))
			continue
		}
		role := owned.Roles[p]
		if role == "mgmt" && !e.configureManagementNetwork() {
			continue
		}
		if role != "mgmt" && role != "rdma" {
			b.blocker("network-owned-role", "internal/runner/network_ownership.go:90-92",
				fmt.Sprintf("missing ownership role for %s", p))
			continue
		}
		data, err := os.ReadFile(e.path(p))
		if err != nil {
			continue
		}
		if contentDigest(data) != digest && (tx == nil || contentDigest(data) != tx.Writes[p]) {
			if enforce {
				b.blocker("network-stale-edits", "internal/runner/network_ownership.go:101-106",
					fmt.Sprintf("stale network file %s has external edits; review before network reload", p))
			} else {
				b.note(fmt.Sprintf("warning (network_ownership=warn): stale network file %s has external edits; the current content is backed up before envinit retires it", p))
			}
		}
	}
	b.note("reconcileNetworkFiles() also moves files to backup and rewrites the manifest; status reuses only its read-and-compare part and never calls it (internal/runner/network_ownership.go:20-150)")
	return b.done()
}

// plannedOwnedPaths resolves the backend decisions and the backup target lists
// this observation needs and hands them to internal/stateeval, which owns the
// judgement of which network files a run claims ownership of. The resolution
// order matches runner's: the NetworkManager query only runs when the ifcfg
// branch is taken, and the route scripts are only resolved when the RDMA mode
// asks for IP and route configuration.
//
// It only reads; it never renders or writes.
func (e *env) plannedOwnedPaths() []string {
	usesIfcfg := stateeval.UsesIfcfgNetwork(backendSystemQuery{}, e.bundle.Platform.NetworkBackend)
	in := stateeval.PlannedOwnedPathsInput{
		UsesIfcfgNetwork:     usesIfcfg,
		RDMAConfigureIPRoute: e.bundle.RDMAConfigureIPRoute(),
		IfcfgTargets:         e.ifcfgBackupTargets(),
		NetplanTargets:       e.netplanBackupTargets(),
	}
	if usesIfcfg {
		in.UsesNetworkManager = stateeval.UsesNetworkManager(backendSystemQuery{}, e.bundle.Platform.NetworkBackend)
	}
	if e.bundle.RDMAConfigureIPRoute() {
		for _, item := range e.machine.RDMA {
			in.RouteScriptPaths = append(in.RouteScriptPaths, stateeval.RouteScriptPathFor(item.Name, usesIfcfg))
		}
	}
	return stateeval.PlannedOwnedPaths(in)
}

// networkBackupInput resolves the bundle and record state both backup target
// lists depend on and hands it to internal/stateeval in neutral form.
func (e *env) networkBackupInput() stateeval.NetworkBackupInput {
	rdmaInterfaces := make([]string, 0, len(e.machine.RDMA))
	for _, item := range e.machine.RDMA {
		rdmaInterfaces = append(rdmaInterfaces, item.Name)
	}
	return stateeval.NetworkBackupInput{
		ConfigureManagementNetwork: stateeval.ConfigureManagementNetwork(e.bundle, e.machine),
		RDMAConfigureIPRoute:       e.bundle.RDMAConfigureIPRoute(),
		MgmtIfaces:                 e.machine.MgmtIfaces,
		MgmtBondName:               e.machine.MgmtBondName,
		RDMAInterfaces:             rdmaInterfaces,
	}
}

func (e *env) netplanBackupTargets() []string {
	return stateeval.NetplanBackupTargets(e.networkBackupInput())
}

func (e *env) ifcfgBackupTargets() []string {
	return stateeval.IfcfgBackupTargets(e.networkBackupInput())
}

// ------------------------------------------------------ network deferred ---

func (e *env) itemNetworkDeferred() Item {
	b := newItem("network-deferred", networkDeferred, "file")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "fingerprint",
		Algorithm: "applyConfigurationFingerprint (ApplyNetworkImmediately=nil variant)",
		Match:     MatchNA,
	}
	b.item.Remedy = resetStateRemedy("network-deferred",
		"WARNING: 删除后下一次 apply 会失去对这些文件的归属，envinit 自己写的文件会被误判为外部内容（internal/runner/network_restore.go:126-158）。")

	r := e.readFile(networkDeferred)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present || !r.readable {
		if r.present {
			b.unknown("cannot read " + e.path(networkDeferred) + ": " + r.readError)
		}
		return b.done()
	}
	var record deferredNetworkRecord
	if err := json.Unmarshal(r.data, &record); err != nil {
		b.note(fmt.Sprintf("apply only logs this: ignore unreadable deferred network record %s: %v (internal/runner/network_restore.go:132-135)", networkDeferred, err))
		return b.done()
	}
	b.item.Summary["version"] = record.Version
	b.item.Summary["completed_at"] = record.CompletedAt.UTC().Format(time.RFC3339)
	b.item.Summary["files"] = len(record.Files)
	b.item.Summary["roles"] = len(record.Roles)
	if record.Version != 1 {
		b.note("version is not 1; apply ignores the record without failing (internal/runner/network_restore.go:136-138)")
	}
	b.item.Fingerprint.Recorded = record.Fingerprint
	if !e.haveBundle {
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = e.fpReason
	} else {
		b.item.Fingerprint.Current = e.fpNetworkTx
		if record.Fingerprint == e.fpNetworkTx {
			b.item.Fingerprint.Match = MatchMatch
		} else {
			b.item.Fingerprint.Match = MatchMismatch
		}
	}
	b.note("this record never blocks apply; a mismatch only means the next apply will not adopt these files as owned")
	return b.done()
}

// ------------------------------------------------- restore todo / sentinel ---

func (e *env) readRestoreTodo() (*networkRestoreTodo, readResult) {
	r := e.readFile(networkRestoreTodoPath)
	if !r.present || !r.readable {
		return nil, r
	}
	var todo networkRestoreTodo
	if err := json.Unmarshal(r.data, &todo); err != nil {
		return nil, readResult{present: true, readable: true, data: r.data, readError: err.Error()}
	}
	return &todo, r
}

func (e *env) itemNetworkRestoreTodo() Item {
	b := newItem("network-restore-todo", networkRestoreTodoPath, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("network-transaction",
		"reset-state network-transaction 同时清除 network-transaction.json、/run/envinit-network-changing 与 network-restore-todo.json；默认先把 tx.RestoreFiles 写回磁盘（--no-restore 关闭），写回失败时保留记录并返回 4。")

	todo, r := e.readRestoreTodo()
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(networkRestoreTodoPath) + ": " + r.readError)
		return b.done()
	}
	if todo == nil {
		// apply only tests pathExists() on this record (network_restore.go:87-88);
		// it never parses it, so an unparseable record is not a gate of its own.
		b.unknown("the record exists but cannot be parsed here (" + r.readError + "); apply only checks that the path exists, then re-runs restoreSuspendedNetworkFiles()")
		return b.done()
	}
	b.item.Summary["version"] = todo.Version
	b.item.Summary["updated_at"] = todo.UpdatedAt.UTC().Format(time.RFC3339)
	b.item.Summary["reason"] = todo.Reason
	b.item.Summary["pending"] = todo.Pending
	if len(todo.Pending) > 0 {
		// These entries were produced by a previous run; the next apply retries
		// the restore and only fails again if the paths are still unwritable.
		// status cannot know that without writing, so the verdict stays unknown.
		b.item.Summary["previous_apply_message"] = fmt.Sprintf(
			"restore incomplete; these items need manual inspection: %s (recorded in %s)",
			strings.Join(todo.Pending, "; "), networkRestoreTodoPath)
		b.unknown("a previous automatic restore already failed on these paths; the next apply re-runs restoreSuspendedNetworkFiles() (internal/runner/network_restore.go:93-95) and only fails again if they are still unwritable")
		b.item.Remedy = resetStateRemedy("network-transaction",
			"自动恢复已经失败过一次；reset-state network-transaction 会重试写回 tx.RestoreFiles，失败时保留记录并返回 4。先修好 pending 里列出的路径再执行。")
	} else {
		b.unknown("the record exists with an empty pending list; whether recoverInterruptedNetworkChange() succeeds depends on the suspended route replay scripts, which status does not rewrite")
	}
	return b.done()
}

func (e *env) itemNetworkSentinel() Item {
	b := newItem("network-changing-sentinel", networkSentinel, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("network-transaction",
		"reset-state network-transaction 会同时清除哨兵、network-restore-todo.json 与 network-transaction.json，并默认先把 tx.RestoreFiles 写回磁盘。")

	r := e.readFile(networkSentinel)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		return b.done()
	}
	b.item.Summary["content"] = strings.TrimSpace(string(r.data))
	if todo, tr := e.readRestoreTodo(); tr.present && todo != nil && len(todo.Pending) > 0 {
		b.item.Summary["previous_apply_message"] = fmt.Sprintf(
			"restore incomplete; these items need manual inspection: %s (recorded in %s)",
			strings.Join(todo.Pending, "; "), networkRestoreTodoPath)
		b.unknown("the sentinel triggers recoverInterruptedNetworkChange(), and the pending-work record shows a previous restore failure; the retry outcome is not decided here")
		return b.done()
	}
	b.unknown("the sentinel triggers recoverInterruptedNetworkChange(), whose outcome depends on rewriting the suspended route replay scripts; status never rewrites them")
	return b.done()
}

// ------------------------------------------------------------------ probe ---

func (e *env) itemProbe() Item {
	b := newItem("probe", probeRecoveryFile, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("probe",
		"apply 自己的提示是 \"fix the interface and delete "+probeRecoveryFile+"\"；reset-state probe 只删除记录，不检查网卡状态，先确认网卡已恢复再执行。")

	if runtime.GOOS != "linux" {
		b.note("this platform does not run probe recovery at all (internal/runner/probe_recovery_other.go); the record is reported but apply would ignore it")
	}
	r := e.readFile(probeRecoveryFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(probeRecoveryFile) + ": " + r.readError)
		return b.done()
	}
	var state probeRecovery
	if err := json.Unmarshal(r.data, &state); err != nil {
		b.blocker("probe-parse", "internal/runner/probe_recovery_linux.go:28-30",
			fmt.Sprintf("manual intervention required: invalid RDMA probe recovery state %s: %v", e.path(probeRecoveryFile), err))
		return b.done()
	}
	b.item.Summary["version"] = state.Version
	b.item.Summary["interface"] = state.Interface
	b.item.Summary["mac"] = state.MAC
	b.item.Summary["restore_down"] = state.RestoreDown

	if state.Version != 1 || state.Interface == "" || state.MAC == "" {
		b.blocker("probe-identity", "internal/runner/probe_recovery_linux.go:31-33",
			fmt.Sprintf("manual intervention required: invalid RDMA probe recovery identity in %s", e.path(probeRecoveryFile)))
		return b.done()
	}
	if e.offlineRoot {
		b.unknown("--root is not the live filesystem; the live interface checks are not performed")
		return b.done()
	}
	iface, err := net.InterfaceByName(state.Interface)
	if err != nil {
		b.blocker("probe-interface-missing", "internal/runner/probe_recovery_linux.go:34-37",
			fmt.Sprintf("manual intervention required: cannot recover probe interface %s: %v", state.Interface, err))
		return b.done()
	}
	if !strings.EqualFold(iface.HardwareAddr.String(), state.MAC) {
		b.blocker("probe-mac-mismatch", "internal/runner/probe_recovery_linux.go:38-40",
			fmt.Sprintf("manual intervention required: probe recovery MAC mismatch for %s", state.Interface))
		return b.done()
	}
	if state.RestoreDown && iface.Flags&net.FlagUp != 0 {
		b.unknown("the interface is up and restore_down is set, so apply additionally runs `ip -j address show` and refuses on an external master or a non link-local address (internal/runner/probe_recovery_linux.go:41-62); status does not evaluate those two conditions")
		return b.done()
	}
	b.note("the read-only precheck passes; apply would bring the interface down and remove the record")
	return b.done()
}

// --------------------------------------------------------------- bindings ---

func (e *env) itemBindings() Item {
	b := newItem("bindings", nicBindingsFile, "file")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "configuration_sha256",
		Algorithm: "applyConfigurationFingerprint",
		Match:     MatchNA,
	}
	b.item.Remedy = resetStateRemedy("bindings",
		"清除等价于\"从未确认过\"：下一次 apply 必然进入交互式网卡确认 TUI。")

	r := e.readFile(nicBindingsFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		b.note("no saved confirmation: the next apply enters the interactive NIC review")
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(nicBindingsFile) + ": " + r.readError)
		return b.done()
	}
	var state bindingState
	if err := json.Unmarshal(r.data, &state); err != nil {
		b.blocker("bindings-parse", "internal/runner/binding_state.go:25-27",
			fmt.Sprintf("cannot read saved NIC bindings: %v", err))
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = "record is unparseable"
		return b.done()
	}
	b.item.Summary["version"] = state.Version
	b.item.Summary["bindings"] = len(state.Bindings)
	b.item.Fingerprint.Recorded = state.Fingerprint
	if !e.haveBundle {
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = e.fpReason
	} else {
		b.item.Fingerprint.Current = e.fpApply
		if state.Fingerprint == e.fpApply {
			b.item.Fingerprint.Match = MatchMatch
		} else {
			b.item.Fingerprint.Match = MatchMismatch
			b.note("saved NIC bindings invalidated by configuration change; apply forces a new manual review (internal/runner/binding_state.go:28-31)")
		}
	}
	if state.Version != 1 {
		b.note(fmt.Sprintf("saved version %d is not 1; apply discards the confirmation and forces a new manual review (internal/runner/binding_state.go:28-31)", state.Version))
	}
	if err := stateeval.ValidateReviewBindings(state.Bindings); err != nil {
		b.note(fmt.Sprintf("saved NIC bindings invalidated because the physical mapping is incomplete or duplicated: %v (internal/stateeval/bindings.go:40-53)", err))
	}
	if e.haveMachine {
		if err := stateeval.SavedBindingsMatchPlan(e.machine, state.Bindings); err != nil {
			b.note(fmt.Sprintf("saved NIC bindings invalidated: %v (internal/stateeval/bindings.go:61-102)", err))
		} else {
			b.item.Summary["plan_match"] = "yes"
		}
	} else {
		b.item.Summary["plan_match"] = "unknown"
	}
	b.unknown("\"saved MAC still present on this host\" needs NIC discovery (netDeviceByMAC -> discoverNetDevices), which status never performs (internal/runner/binding_state.go:40-56)")
	return b.done()
}

// ------------------------------------------------------------ kernel boot ---

// ensureGrubCmdline is the package-level entry the kernel-boot item and the
// kernel-boot gate both call. The judgement itself lives in
// internal/stateeval.EnsureGrubCmdline; the returned content is discarded,
// because status only ever reports whether apply would have to rewrite the
// file.
//
// The signature is kept so a caller that already resolved the path below the
// alternate root keeps working.
func ensureGrubCmdline(path string, required []string) (bool, error) {
	changed, _, err := stateeval.EnsureGrubCmdline(grubPathSource{path: path}, required)
	return changed, err
}

// grubPathSource is the path-based stateeval.GrubConfigSource the wrapper above
// reads through. Every read failure — a missing file included — is an error,
// because the interface has no absent case.
type grubPathSource struct{ path string }

func (g grubPathSource) GrubConfigContent() ([]byte, error) { return os.ReadFile(g.path) }

// containsString forwards to the shared judgement. It exists only because
// gates.go calls it from a lane this wave does not own; the decision is
// stateeval.ContainsString.
func containsString(items []string, value string) bool {
	return stateeval.ContainsString(items, value)
}

func (e *env) itemKernelBoot() Item {
	b := newItem("kernel-boot", kernelBootFile, "file")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "fingerprint",
		Algorithm: `sha256(grub content + "\x00" + command + "\x00" + fmt.Sprint(args))`,
		Match:     MatchNA,
		Note:      "unrelated to applyConfigurationFingerprint",
	}
	b.item.Remedy = resetStateRemedy("kernel-boot",
		"指纹不符时无需清除，apply 会重新生成 boot 配置；只有记录损坏才需要清除。")

	r := e.readFile(kernelBootFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError

	changed, grubErr := ensureGrubCmdline(e.path(grubConfigFile), requiredKernelCmdline)
	if grubErr != nil {
		b.note(fmt.Sprintf("apply's kernel stage fails before touching this record: %v (internal/runner/stage_kernel.go:19-22)", grubErr))
	}
	b.item.Summary["grub_cmdline_needs_change"] = changed

	// apply resolves the boot-config generator and re-reads the grub file before
	// it ever opens this record (internal/runner/stage_kernel.go:31-45), so a
	// failure there hides whatever is wrong with the record itself.
	command, args, bootErr := e.detectBootConfigCommand()
	if bootErr != nil {
		b.note("apply's kernel stage fails before reading this record: " + bootErr.Error() + " (internal/runner/stage_kernel.go:31-34)")
	}
	b.item.Summary["boot_command_detected"] = bootErr == nil

	if !r.present {
		return b.done()
	}

	// The record is observed first and judged second: reporting what it holds
	// is an observation, not a verdict, so it stays useful even when apply
	// never gets far enough to read it.
	var state kernelBuildState
	var parseErr error
	parsed := false
	if r.readable {
		if parseErr = json.Unmarshal(r.data, &state); parseErr == nil {
			parsed = true
			b.item.Summary["version"] = state.Version
			b.item.Fingerprint.Recorded = state.Fingerprint
		}
	}

	if grubErr != nil || bootErr != nil {
		// The record is never opened by apply, so its state cannot decide anything.
		b.unknown("apply fails earlier in the kernel stage, so this record is never read")
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = "record not reached by apply"
		return b.done()
	}
	if !r.readable {
		if !changed {
			// apply returns the raw read error when the cmdline needs no change.
			b.blocker("kernel-boot-unreadable", "internal/stateeval/kernel_boot.go:63-64", r.readError)
		} else {
			b.note("the record is unreadable, but the grub cmdline needs a change, so apply regenerates without reading it (internal/stateeval/kernel_boot.go:56-58)")
		}
		return b.done()
	}
	if !parsed {
		if !changed {
			b.blocker("kernel-boot-parse", "internal/stateeval/kernel_boot.go:66-69",
				fmt.Sprintf("needs attention: invalid kernel boot configuration state: %v", parseErr))
		} else {
			b.note("the record is unparseable, but the grub cmdline also needs a change, so apply regenerates the boot configuration without reading this file (internal/stateeval/kernel_boot.go:56-58)")
		}
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = "record is unparseable"
		return b.done()
	}

	if changed {
		// apply rewrites /etc/default/grub and then regenerates unconditionally
		// (internal/runner/stage_kernel.go:23-26, :56-58), so the recorded
		// fingerprint is never compared. Reporting a mismatch here would invent
		// a difference apply does not make.
		b.item.Fingerprint.Match = MatchNA
		b.item.Fingerprint.Note = "apply rewrites the grub cmdline and regenerates the boot configuration, so the recorded fingerprint is never compared"
		return b.done()
	}

	onDisk, err := os.ReadFile(e.path(grubConfigFile))
	if err != nil {
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = "cannot recompute: " + err.Error()
		return b.done()
	}
	sum := sha256.Sum256(append(append([]byte{}, onDisk...), []byte("\x00"+command+"\x00"+fmt.Sprint(args))...))
	current := hex.EncodeToString(sum[:])
	b.item.Fingerprint.Current = current
	b.item.Summary["boot_command"] = command
	b.item.Summary["boot_args"] = fmt.Sprint(args)
	if state.Version == 1 && state.Fingerprint == current {
		b.item.Fingerprint.Match = MatchMatch
		b.note("apply skips regenerating the boot configuration (internal/runner/stage_kernel.go:49-52)")
	} else {
		b.item.Fingerprint.Match = MatchMismatch
		b.note("a mismatch is not a blocker: apply regenerates the boot configuration (internal/stateeval/kernel_boot.go:70-73)")
	}
	return b.done()
}

// detectBootConfigCommand is the package-level entry the kernel-boot item and
// the kernel-boot gate both call; the judgement itself is
// stateeval.DetectBootConfigCommand, observed through the status-side
// BootConfigProbe. exec.LookPath and path checks only; nothing is executed.
func (e *env) detectBootConfigCommand() (string, []string, error) {
	command, err := stateeval.DetectBootConfigCommand(bootConfigProbe{env: e}, e.root)
	if err != nil {
		return "", nil, err
	}
	return command.Command, command.Args, nil
}

func (e *env) detectGrubOutputPath() (string, error) {
	return stateeval.DetectGrubOutputPath(bootConfigProbe{env: e}, e.root)
}

// -------------------------------------------------------------- sysctl ---

func (e *env) readSysctlOwnership() (*sysctlOwnership, readResult) {
	r := e.readFile(sysctlOwnerFile)
	if !r.present || !r.readable {
		return nil, r
	}
	var ownership sysctlOwnership
	if err := json.Unmarshal(r.data, &ownership); err != nil {
		return nil, readResult{present: true, readable: true, data: r.data, readError: err.Error()}
	}
	return &ownership, r
}

func (e *env) readSysctlTransaction() (*sysctlTransaction, readResult) {
	r := e.readFile(sysctlTxFile)
	if !r.present || !r.readable {
		return nil, r
	}
	var tx sysctlTransaction
	if err := json.Unmarshal(r.data, &tx); err != nil {
		return nil, readResult{present: true, readable: true, data: r.data, readError: err.Error()}
	}
	return &tx, r
}

func (e *env) itemSysctlTransaction() Item {
	b := newItem("sysctl-transaction", sysctlTxFile, "file")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "desired_digest",
		Algorithm: "contentDigest(json{Values, Identities})",
		Match:     MatchNA,
		Note:      "unrelated to applyConfigurationFingerprint; Identities depends on the live MAC of each interface",
	}
	b.item.Remedy = resetStateRemedy("sysctl-transaction",
		"清除只是丢弃事务；被外部改动的运行时值仍然存在，需要重新 prepare。")

	tx, r := e.readSysctlTransaction()
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(sysctlTxFile) + ": " + r.readError)
		return b.done()
	}
	if tx == nil {
		b.blocker("sysctl-transaction-parse", "internal/runner/sysctl_ownership.go:119-121 (readSysctlState :25-27)",
			fmt.Sprintf("read %s: %v", sysctlTxFile, r.readError))
		return b.done()
	}
	b.item.Summary["version"] = tx.Version
	b.item.Summary["old_entries"] = len(tx.Old.Entries)
	b.item.Summary["next_entries"] = len(tx.Next.Entries)
	b.item.Fingerprint.Recorded = tx.DesiredDigest

	if tx.Version == 0 {
		b.note("version 0 means no prepared transaction; apply prepares a new one")
		return b.done()
	}
	if tx.Version != 1 {
		b.blocker("sysctl-transaction-version", "internal/runner/sysctl_ownership.go:122-125",
			"unfinished sysctl transaction has different targets or physical bindings; resume original configuration")
		return b.done()
	}

	existing, err := os.ReadFile(e.path(sysctlConfFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.unknown("cannot read " + e.path(sysctlConfFile) + ": " + err.Error())
		return b.done()
	}
	if string(existing) != tx.Before && string(existing) != tx.Content {
		b.blocker("sysctl-transaction-conf-changed", "internal/runner/sysctl_ownership.go:126-128",
			fmt.Sprintf("%s changed during unfinished sysctl transaction", sysctlConfFile))
	}
	b.item.Fingerprint.Match = MatchUnknown
	b.item.Fingerprint.Note = "recomputing desired_digest needs the live MAC of every interface; a mismatch therefore does not necessarily mean apply blocks (internal/runner/sysctl_ownership.go:102-111, :88-95)"
	b.note("see gate sysctl-retired-runtime for the retired-key runtime check (internal/stateeval/sysctl_gates.go:209-256)")
	return b.done()
}

func (e *env) itemSysctlOwnership() Item {
	b := newItem("sysctl-ownership", sysctlOwnerFile, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("sysctl-ownership",
		"WARNING: 清除会触发 legacyOwnershipMissing 降级，把现有键标为 unowned，改变退役语义（internal/runner/sysctl_ownership.go:136-157）。")

	ownership, r := e.readSysctlOwnership()
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		b.note("missing ownership history is not a blocker: apply degrades to \"preserve existing parameters and review retired keys manually\" (internal/runner/sysctl_ownership.go:137-143)")
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(sysctlOwnerFile) + ": " + r.readError)
		return b.done()
	}
	if ownership == nil {
		b.blocker("sysctl-ownership-parse", "internal/stateeval/sysctl_gates.go:134-136",
			fmt.Sprintf("read %s: %v", sysctlOwnerFile, r.readError))
		return b.done()
	}
	b.item.Summary["version"] = ownership.Version
	b.item.Summary["entries"] = len(ownership.Entries)
	b.item.Summary["unowned"] = len(ownership.Unowned)
	b.note("see gates sysctl-ownership-version and sysctl-owned-edits for the two gates that read this record (internal/stateeval/sysctl_gates.go:142-147 and :98-113)")
	return b.done()
}

// ------------------------------------------------------------- post boot ---

func (e *env) itemPostBoot() Item {
	b := newItem("post-boot", postBootFile, "file")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "(whole file)",
		Algorithm: "contentDigest(rendered post-boot script + RDMA name/mac/pci)",
		Match:     MatchUnknown,
		Note:      "recomputing needs post-boot script rendering and interfacePCI(), which falls back to ethtool -i; status does neither",
	}
	b.item.Remedy = resetStateRemedy("post-boot",
		"清除会强制重启一次 kunlun-post-boot.service；它从不构成阻塞。")

	r := e.readFile(postBootFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if r.present && r.readable {
		b.item.Fingerprint.Recorded = strings.TrimSpace(string(r.data))
		b.item.Summary["recorded"] = strings.TrimSpace(string(r.data))
	}
	return b.done()
}

// ------------------------------------------------------------------- mst ---

func (e *env) itemMST() Item {
	b := newItem("mst", mstSelectionFile, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("mst",
		"清除会强制下一次 apply 重新进入 MST Device Review TUI。")

	r := e.readFile(mstSelectionFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		b.note("no saved selection: the next apply enters the MST Device Review")
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(mstSelectionFile) + ": " + r.readError)
		return b.done()
	}
	var selection mstSelection
	if err := json.Unmarshal(r.data, &selection); err != nil {
		b.blocker("mst-parse", "internal/runner/mst_config.go:250-252",
			fmt.Sprintf("parse %s: %v", mstSelectionFile, err))
		return b.done()
	}
	b.item.Summary["schema_version"] = selection.SchemaVersion
	b.item.Summary["devices"] = len(selection.Devices)

	if selection.SchemaVersion < 2 {
		b.blocker("mst-legacy-schema", "internal/runner/mst_config.go:265-267",
			fmt.Sprintf("%s uses legacy schema and cannot be validated against current MST NET/PCI state", mstSelectionFile))
		return b.done()
	}
	if len(selection.Devices) == 0 {
		b.blocker("mst-no-devices", "internal/runner/mst_config.go:268-270",
			fmt.Sprintf("%s does not contain any mlxconfig devices", mstSelectionFile))
		return b.done()
	}
	seen := map[string]bool{}
	for _, device := range selection.Devices {
		path := strings.TrimSpace(device.Path)
		if path == "" {
			b.blocker("mst-empty-path", "internal/runner/mst_config.go:279",
				"persisted MST selection contains an empty device path")
			continue
		}
		if seen[path] {
			b.blocker("mst-duplicate", "internal/runner/mst_config.go:282",
				fmt.Sprintf("persisted MST selection contains duplicate device %s", path))
		}
		seen[path] = true
		if _, err := os.Stat(e.path(path)); err != nil {
			b.blocker("mst-device-unavailable", "internal/runner/mst_config.go:285-287",
				fmt.Sprintf("persisted MST device %s is not available: %v", path, err))
		}
	}
	if len(b.item.Blockers) > 0 {
		return b.done()
	}
	b.unknown("validateMSTSelection also compares each device against the live MST NET/PCI candidate list, which status does not query (internal/runner/mst_config.go:271-274 and :288-300)")
	return b.done()
}

// ------------------------------------------------- selected interfaces ---

func (e *env) itemSelectedInterfaces() Item {
	b := newItem("selected-interfaces", selectedIfacesFile, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("selected-interfaces",
		"仅信息项；它是 persistSelectedRDMAInterfaces() 的产物，从不阻塞 apply。")

	r := e.readFile(selectedIfacesFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if r.present && r.readable {
		b.item.Summary["content"] = strings.TrimSpace(string(r.data))
	}
	target, err := os.Readlink(e.path(legacySelectedFile))
	switch {
	case err == nil:
		b.item.Summary["compat_link"] = target
		if target == selectedIfacesFile {
			b.item.Summary["compat_link_ok"] = true
		} else {
			b.item.Summary["compat_link_ok"] = false
		}
	case errors.Is(err, fs.ErrNotExist):
		b.item.Summary["compat_link"] = "(absent)"
	default:
		b.item.Summary["compat_link"] = "not a symlink"
	}
	return b.done()
}

// -------------------------------------------------------------- rollback ---

func (e *env) itemRollbackTimer() Item {
	b := newItem("rollback-timer", rollbackTimerUnit, "unit")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "a systemd timer carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("rollback-timer",
		"reset-state rollback-timer 的动作就是停掉这个定时器；status 从不执行它（设计 §9.6）。")

	armed, detail, available := timerArmed(rollbackTimerUnit)
	if !available {
		b.item.Summary["armed"] = "unknown"
		b.unknown("systemctl is not available, so the timer state cannot be queried")
		return b.done()
	}
	b.item.Exists = armed
	b.item.Readable = true
	b.item.Summary["armed"] = armed
	b.item.Summary["detail"] = detail
	if e.haveBundle {
		b.item.Summary["deadline_seconds"] = e.bundle.Defaults.EffectiveNetworkRollbackSeconds()
	}
	if armed {
		b.note(fmt.Sprintf("the automatic network rollback is still armed and will restore the previous configuration in %d seconds; this does not block apply, but it will silently undo it (internal/runner/network_rollback.go:89-96)", e.rollbackSeconds()))
		b.note("restore immediately: systemctl start " + rollbackService)
		b.note("cancel it:          systemctl stop " + rollbackTimerUnit)
	}
	return b.done()
}

func (e *env) rollbackSeconds() int {
	if !e.haveBundle {
		return 300
	}
	return e.bundle.Defaults.EffectiveNetworkRollbackSeconds()
}

func (e *env) itemRollbackSnapshot() Item {
	b := newItem("rollback-snapshot", rollbackDir, "dir")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this snapshot carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("rollback-snapshot",
		"仅信息项；下一次网络改动会整目录重写。")

	info, err := os.Stat(e.path(rollbackDir))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return b.done()
	case err != nil:
		b.unknown("cannot stat " + e.path(rollbackDir) + ": " + err.Error())
		return b.done()
	}
	b.item.Exists = true
	b.item.Readable = info.IsDir()
	b.item.Summary["is_dir"] = info.IsDir()
	b.item.Summary["rollback_script"] = e.pathExists(filepath.Join(rollbackDir, stateeval.NetworkRollbackScriptName))
	b.item.Summary["files_dir"] = e.pathExists(filepath.Join(rollbackDir, "files"))

	r := e.readFile(rollbackSnapshot)
	if !r.present || !r.readable {
		if r.present {
			b.item.ReadError = r.readError
		}
		return b.done()
	}
	var snapshot networkRollbackSnapshot
	if err := json.Unmarshal(r.data, &snapshot); err != nil {
		b.item.ReadError = err.Error()
		b.note("snapshot.json is unparseable: " + err.Error())
		return b.done()
	}
	b.item.Summary["version"] = snapshot.Version
	b.item.Summary["created_at"] = snapshot.CreatedAt.UTC().Format(time.RFC3339)
	b.item.Summary["backend"] = snapshot.Backend
	b.item.Summary["deadline_seconds"] = snapshot.Deadline
	b.item.Summary["files"] = len(snapshot.Files)
	b.item.Summary["links"] = len(snapshot.Links)
	b.item.Summary["routes"] = len(snapshot.Routes)
	return b.done()
}

// --------------------------------------------------------- network worker ---

func (e *env) itemNetworkWorker() Item {
	b := newItem("network-worker", workerRequestFile, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("network-worker",
		"network-worker.json 在 worker 成功时会被自行删除，network-worker-result.json 在每次 detached 运行开始时被删除；reset-state network-worker 一次清除三个文件。")

	requestInfo, requestErr := os.Lstat(e.path(workerRequestFile))
	requestPresent := requestErr == nil
	b.item.Exists = requestPresent
	b.item.Summary["request_present"] = requestPresent
	if requestPresent {
		b.item.Readable = true
		b.item.Summary["request_size"] = requestInfo.Size()
		b.item.Summary["request_mode"] = requestInfo.Mode().Perm().String()
		if !requestInfo.Mode().IsRegular() || requestInfo.Mode().Perm() != 0o600 {
			b.blocker("network-worker-permissions", "internal/runner/network_worker.go:160-166",
				"invalid network worker request permissions")
		}
		if data, err := os.ReadFile(e.path(workerRequestFile)); err == nil {
			summary, hasApp, parseErr := summarizeWorkerRequest(data)
			if parseErr != nil {
				b.blocker("network-worker-parse", "internal/runner/network_worker.go:171-174", parseErr.Error())
			} else {
				for key, value := range summary {
					b.item.Summary[key] = value
				}
				if !hasApp {
					b.blocker("network-worker-missing-app", "internal/runner/network_worker.go:175-177",
						"missing network worker configuration")
				}
			}
		}
	}

	resultRead := e.readFile(workerResultFile)
	b.item.Summary["result_present"] = resultRead.present
	if resultRead.present && resultRead.readable {
		var output networkWorkerOutput
		if err := json.Unmarshal(resultRead.data, &output); err != nil {
			// apply returns the raw JSON error here, with no wrapper.
			b.blocker("network-worker-result-parse", "internal/runner/network_worker.go:110-112", err.Error())
			b.note("apply returns the raw JSON error for " + workerResultFile + " (internal/runner/network_worker.go:110-112)")
		} else if output.Error != "" {
			b.blocker("network-worker-failed", "internal/runner/network_worker.go:113-115",
				fmt.Sprintf("network worker failed: %s; see %s", output.Error, workerLogFile))
		}
	}

	logExists, logSize, _, logErr := e.statFile(workerLogFile)
	if logErr == nil {
		b.item.Summary["log_present"] = logExists
		b.item.Summary["log_size"] = logSize
	}

	if state, available := unitActiveState(networkWorkerUnit); available {
		b.item.Summary["unit_state"] = state
		alive := state == "active" || state == "activating" || state == "reloading" || state == "deactivating"
		if !alive && requestPresent && !resultRead.present {
			b.blocker("network-worker-no-result", "internal/runner/network_worker.go:72-78",
				fmt.Sprintf("network worker unit %s is %s but no result file %s was written; inspect %s and %s",
					networkWorkerUnit, state, workerResultFile, workerLogFile, "systemctl status "+networkWorkerUnit))
		}
	} else {
		b.item.Summary["unit_state"] = "unknown"
	}

	if len(b.item.Blockers) == 0 && requestPresent {
		b.unknown("a live worker may still be running; status does not wait for it and never takes the apply lock")
	}
	return b.done()
}

// summarizeWorkerRequest extracts only bindings/has_source from the request
// without materialising the embedded App. The request can be very large and
// design §4.2 (19) forbids printing or fully parsing it.
func summarizeWorkerRequest(data []byte) (map[string]any, bool, error) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	tok, err := dec.Token()
	if err != nil {
		return nil, false, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, false, errors.New("network worker request is not a JSON object")
	}
	out := map[string]any{}
	hasApp := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, hasApp, err
		}
		key, _ := keyTok.(string)
		switch key {
		case "bindings":
			var bindings []json.RawMessage
			if err := dec.Decode(&bindings); err != nil {
				return nil, hasApp, err
			}
			out["request_bindings"] = len(bindings)
		case "has_source":
			var hasSource bool
			if err := dec.Decode(&hasSource); err != nil {
				return nil, hasApp, err
			}
			out["request_has_source"] = hasSource
		case "source_record":
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return nil, hasApp, err
			}
			out["request_source_record_bytes"] = len(raw)
		case "app":
			hasApp = true
			if err := skipJSONValue(dec); err != nil {
				return nil, hasApp, err
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return nil, hasApp, err
			}
		}
	}
	return out, hasApp, nil
}

// skipJSONValue consumes one JSON value without building it.
func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if delim != '{' && delim != '[' {
		return nil
	}
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

// ------------------------------------------------------------ tmp journal ---

func (e *env) itemTmpJournal() Item {
	b := newItem("tmp-journal", tempJournalFile, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = automaticRemedy("tmp-journal",
		"WARNING: 下一次 apply 会自动清扫它；手动清除只会让残留临时产物失去被清扫的机会（internal/runner/temp_journal.go:93-117）。"+
			"确实需要手动清除时用 `env_init reset-state tmp-journal`。")

	r := e.readFile(tempJournalFile)
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present || !r.readable {
		if r.present {
			b.unknown("cannot read " + e.path(tempJournalFile) + ": " + r.readError)
		}
		return b.done()
	}
	total, alive, dead, malformed := 0, 0, 0, 0
	for _, line := range strings.Split(string(r.data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		total++
		parts := strings.SplitN(line, "\t", 2)
		pid, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || pid <= 0 || len(parts) != 2 {
			malformed++
			continue
		}
		if stateeval.ProcessAlive(processSignalProbe{}, pid) {
			alive++
		} else {
			dead++
		}
	}
	b.item.Summary["entries"] = total
	b.item.Summary["owner_alive"] = alive
	b.item.Summary["owner_gone"] = dead
	b.item.Summary["malformed"] = malformed
	b.note("status never calls sweepTempArtifacts(); it only counts entries (internal/runner/temp_journal.go:93-117)")
	return b.done()
}
