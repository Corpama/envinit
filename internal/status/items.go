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
		b.blocker(name+"-held", "internal/runner/execution_lock.go:34-38",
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

type applyProgress struct {
	Version             int      `json:"version"`
	HostID              string   `json:"host_id"`
	ConfigurationSHA256 string   `json:"configuration_sha256"`
	ResolvedNICs        []string `json:"resolved_nics,omitempty"`
	CompletedStages     []string `json:"completed_stages"`
	CurrentStage        string   `json:"current_stage,omitempty"`
	Status              string   `json:"status,omitempty"`
	LastError           string   `json:"last_error,omitempty"`
	UpdatedAt           string   `json:"updated_at"`
}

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
		b.blocker("progress-parse", "internal/runner/apply_progress.go:124-126",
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
		b.note("apply does not fail on a fingerprint mismatch: it silently discards the saved progress and starts from software (internal/runner/apply_progress.go:127-130). This is not a blocker; --restart is what discards it on purpose.")
	}
	if saved.Version != 1 {
		b.note(fmt.Sprintf("saved version %d differs from the current version 1; apply ignores the record (internal/runner/apply_progress.go:127-130)", saved.Version))
	}
	if e.haveMachine {
		hostID := strings.TrimSpace(e.machine.HostID)
		if hostID == "" {
			hostID = strings.TrimSpace(e.machine.Hostname)
		}
		if saved.HostID != hostID {
			b.note("saved host_id differs from the resolved target; apply ignores the record (internal/runner/apply_progress.go:127-130)")
		}
	}
	if len(saved.ResolvedNICs) > 0 {
		b.note("resolved_nics is NOT compared: the comparison needs fingerprintNICs() -> discoverNetDevices(), which status never runs (internal/runner/apply_progress.go:131-142, :275-296)")
	}
	return b.done()
}

// ------------------------------------------------------------- operations ---

type operationState struct {
	Version        int             `json:"version"`
	ID             string          `json:"id"`
	Fingerprint    string          `json:"fingerprint"`
	Input          json.RawMessage `json:"input,omitempty"`
	Status         string          `json:"status"`
	UpdatedAt      time.Time       `json:"updated_at"`
	Error          string          `json:"error,omitempty"`
	Attempts       int             `json:"attempts,omitempty"`
	FirstSuccessAt *time.Time      `json:"first_success_at,omitempty"`
}

func operationOutcome(status string) string {
	switch strings.TrimSpace(status) {
	case "success", "verified", "unverified":
		return "success"
	case "failed", "unknown":
		return "failed"
	case "running":
		return "interrupted"
	default:
		return "unknown"
	}
}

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
			b.blocker("operation-unreadable", "internal/runner/operation_state.go:88-90", readErr.Error())
			continue
		}
		var state operationState
		if unmarshalErr := json.Unmarshal(raw, &state); unmarshalErr != nil {
			corrupt = append(corrupt, full)
			// apply prints the operation id it was asked to run; status can only
			// name the file, so the stem is used and the difference is noted.
			b.blocker("operation-parse", "internal/runner/operation_state.go:91-93",
				fmt.Sprintf("operation %s has unreadable state: %v", strings.TrimSuffix(name, ".json"), unmarshalErr))
			continue
		}
		stem := strings.TrimSuffix(name, ".json")
		sum := sha256.Sum256([]byte(state.ID))
		if state.Version != 1 || hex.EncodeToString(sum[:]) != stem {
			corrupt = append(corrupt, full)
			b.blocker("operation-identity", "internal/runner/operation_state.go:94-96",
				fmt.Sprintf("operation %s state identity mismatch in %s", state.ID, full))
			continue
		}
		counts[operationOutcome(state.Status)]++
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
			"a corrupt or identity-mismatched record has no apply flag; apply itself only suggests deleting the file (internal/runner/operation_state.go:202). "+
				"reset-state operations clears the whole directory, so inspect it first with --dry-run.")
		b.note("apply hard-fails when it reaches an unreadable or identity-mismatched record (internal/runner/operation_state.go:88-96)")
		b.note("apply compares the recorded id with the id it was asked to run; status can only verify sha256(record.id) == file name, which catches a rename but not a wrong-but-consistent id")
	} else if counts["success"] > 0 {
		b.note("a success record whose stored input still matches makes apply skip that operation; --rerun-recorded reruns it (internal/runner/operation_state.go:180-206)")
	}
	return b.done()
}

// ----------------------------------------------------- network transaction ---

type ownedRouteObject struct {
	Device    string `json:"device"`
	IP        string `json:"ip"`
	Gateway   string `json:"gateway"`
	RouteCIDR string `json:"route_cidr"`
	Table     int    `json:"table"`
	Priority  int    `json:"priority"`
}

type ownedNetworkLink struct {
	Name     string `json:"name"`
	Role     string `json:"role"`
	MAC      string `json:"mac,omitempty"`
	Master   string `json:"master,omitempty"`
	Bond     bool   `json:"bond,omitempty"`
	BondMode string `json:"bond_mode,omitempty"`
	Address  string `json:"address,omitempty"`
	Gateway  string `json:"gateway,omitempty"`
	MTU      int    `json:"mtu,omitempty"`
	UUID     string `json:"uuid,omitempty"`
}

type networkTopology struct {
	Backend string             `json:"backend"`
	Links   []ownedNetworkLink `json:"links,omitempty"`
}

type networkManifest struct {
	Version  int                         `json:"version"`
	Files    map[string]string           `json:"files"`
	Roles    map[string]string           `json:"roles"`
	Runtime  map[string]ownedRouteObject `json:"runtime,omitempty"`
	Topology networkTopology             `json:"topology,omitempty"`
}

type networkAction struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type networkTransaction struct {
	Version      int               `json:"version"`
	Fingerprint  string            `json:"fingerprint"`
	Phase        string            `json:"phase"`
	Old          networkManifest   `json:"old"`
	Next         *networkManifest  `json:"next,omitempty"`
	Writes       map[string]string `json:"writes"`
	Retired      map[string]bool   `json:"retired"`
	Adopted      map[string]string `json:"adopted,omitempty"`
	Topology     networkTopology   `json:"topology"`
	PlannedFiles map[string]string `json:"planned_files,omitempty"`
	RestoreFiles map[string]string `json:"restore_files,omitempty"`
	Actions      []networkAction   `json:"actions,omitempty"`
}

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
				b.blocker("network-manifest-version", "internal/runner/network_transaction.go:214-216",
					fmt.Sprintf("unsupported network manifest version %d", manifest.Version))
			}
		} else if mr.present && mr.readError != "" {
			b.blocker("network-manifest-parse", "internal/runner/network_transaction.go:210-212", mr.readError)
		}
		b.item.Fingerprint.Note = "no record"
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(networkTxFile) + ": " + r.readError)
		return b.done()
	}
	if tx == nil {
		b.blocker("network-transaction-parse", "internal/runner/network_transaction.go:199-201",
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
			b.blocker("network-transaction-fingerprint", "internal/runner/network_transaction.go:202-204",
				fmt.Sprintf("unfinished network transaction has a different configuration; resume its original inventory/bundle before changing targets (%s)", networkTxFile))
			b.item.Remedy = resetStateRemedy("network-transaction",
				"reset-state network-transaction 默认先把 tx.RestoreFiles 写回磁盘（--no-restore 关闭），写回失败时保留 network-transaction.json 并返回 4。")
		}
	}

	switch tx.Phase {
	case "prepared", "retired", "files-written", "awaiting-runtime":
	default:
		b.blocker("network-transaction-phase", "internal/runner/network_transaction.go:231-235",
			fmt.Sprintf("unknown network transaction phase %q", tx.Phase))
	}
	if tx.Phase == "awaiting-runtime" && e.haveBundle && e.bundle.ApplyNetworkImmediately() {
		b.note("phase awaiting-runtime falls back to prepared because apply_network_immediately is set; this is not a blocker (internal/runner/network_transaction.go:239-241)")
	}

	// Ownership-path whitelist and external-edit gates.
	for path := range tx.Old.Files {
		if !ownedNetworkPath(path) && path != managementUdevFile && path != rdmaUdevFile {
			b.blocker("network-ownership-path", "internal/runner/network_transaction.go:244-246",
				fmt.Sprintf("invalid network ownership path %s", path))
		}
	}
	for path := range tx.Writes {
		if !ownedNetworkPath(path) && path != managementUdevFile && path != rdmaUdevFile {
			b.blocker("network-pending-path", "internal/runner/network_transaction.go:263-265",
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
					b.blocker("network-old-file-edits", "internal/runner/network_transaction.go:243-261",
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
					b.blocker("network-pending-file-edits", "internal/runner/network_transaction.go:262-280",
						fmt.Sprintf("pending network file %s has external edits", path))
				} else {
					b.note(fmt.Sprintf("warning (network_ownership=warn): pending network file %s has external edits", path))
				}
			}
		}
	}
	b.note("the \"network target %s exists without ownership\" gate (internal/runner/network_transaction.go:297-304 and :436-441) needs the rendered planned file content, which status does not compute; it is therefore not decided here")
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
		b.blocker("network-ownership-parse", "internal/runner/network_ownership.go:43-45", r.readError)
		return b.done()
	}
	// reconcileNetworkFiles() starts from a.networkTransaction.Old whenever a
	// transaction exists, and only falls back to network-files.json otherwise
	// (internal/runner/network_ownership.go:40-54).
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
		b.blocker("network-ownership-version", "internal/runner/network_ownership.go:46-48",
			fmt.Sprintf("unsupported network ownership manifest version %d", owned.Version))
		return b.done()
	}
	if !e.haveBundle || !e.haveMachine {
		b.unknown("the stale-file external-edit gate needs the planned file set, which requires --inventory and --bundle")
		return b.done()
	}

	next, missing := e.plannedOwnedPaths()
	if missing != "" {
		b.unknown("the planned file set could not be computed: " + missing)
		return b.done()
	}
	enforce := e.bundle.Defaults.EffectiveNetworkOwnership() == "enforce"
	b.item.Summary["network_ownership"] = e.bundle.Defaults.EffectiveNetworkOwnership()
	for _, p := range sortedKeys(owned.Files) {
		digest := owned.Files[p]
		if p == managementUdevFile || p == rdmaUdevFile {
			continue
		}
		if next[p] {
			continue
		}
		if !ownedNetworkPath(p) {
			b.blocker("network-owned-path", "internal/runner/network_ownership.go:105-107",
				fmt.Sprintf("invalid owned network path %s", p))
			continue
		}
		role := owned.Roles[p]
		if role == "mgmt" && !e.configureManagementNetwork() {
			continue
		}
		if role != "mgmt" && role != "rdma" {
			b.blocker("network-owned-role", "internal/runner/network_ownership.go:118-120",
				fmt.Sprintf("missing ownership role for %s", p))
			continue
		}
		data, err := os.ReadFile(e.path(p))
		if err != nil {
			continue
		}
		if contentDigest(data) != digest && (tx == nil || contentDigest(data) != tx.Writes[p]) {
			if enforce {
				b.blocker("network-stale-edits", "internal/runner/network_ownership.go:129-134",
					fmt.Sprintf("stale network file %s has external edits; review before network reload", p))
			} else {
				b.note(fmt.Sprintf("warning (network_ownership=warn): stale network file %s has external edits; the current content is backed up before envinit retires it", p))
			}
		}
	}
	b.note("reconcileNetworkFiles() also moves files to backup and rewrites the manifest; status reuses only its read-and-compare part and never calls it (internal/runner/network_ownership.go:36-178)")
	return b.done()
}

// plannedOwnedPaths replicates the file set reconcileNetworkFiles will own.
// It only reads; it never renders or writes.
func (e *env) plannedOwnedPaths() (map[string]bool, string) {
	paths := []string{}
	if e.usesIfcfgNetwork() {
		paths = append(paths, e.ifcfgBackupTargets()...)
		if e.usesNetworkManager() && e.bundle.RDMAConfigureIPRoute() {
			paths = append(paths, nmDispatcherFile)
		}
	} else {
		paths = append(paths, e.netplanBackupTargets()...)
	}
	if e.bundle.RDMAConfigureIPRoute() {
		for _, item := range e.machine.RDMA {
			paths = append(paths, e.routeScriptPath(item.Name))
		}
	}
	out := map[string]bool{}
	for _, p := range paths {
		if _, err := os.ReadFile(e.path(p)); err != nil {
			// reconcileNetworkFiles returns the raw error here, so the planned
			// set is genuinely undecidable rather than merely empty.
			return nil, fmt.Sprintf("cannot read planned target %s: %v", p, err)
		}
		out[p] = true
	}
	return out, ""
}

func (e *env) netplanBackupTargets() []string {
	targets := []string{}
	if e.configureManagementNetwork() {
		targets = append(targets, filepath.Join(netplanDir, "00-kunlun-bond.yaml"))
	}
	if !e.bundle.RDMAConfigureIPRoute() {
		return targets
	}
	for _, item := range e.machine.RDMA {
		targets = append(targets, filepath.Join(netplanDir, fmt.Sprintf("10-kunlun-%s.yaml", item.Name)))
	}
	return targets
}

func (e *env) ifcfgBackupTargets() []string {
	targets := []string{}
	if e.configureManagementNetwork() {
		if len(e.machine.MgmtIfaces) == 1 {
			targets = append(targets, ifcfgPath(e.machine.MgmtIfaces[0]))
		} else {
			targets = append(targets, ifcfgPath(e.machine.MgmtBondName))
			for _, iface := range e.machine.MgmtIfaces {
				targets = append(targets, ifcfgPath(iface))
			}
		}
	}
	if !e.bundle.RDMAConfigureIPRoute() {
		return targets
	}
	for _, item := range e.machine.RDMA {
		targets = append(targets, ifcfgPath(item.Name), ifcfgRoutePath(item.Name), ifcfgRulePath(item.Name))
	}
	return targets
}

func ifcfgRoutePath(iface string) string {
	return filepath.Join(networkScriptsDir, "route-"+iface)
}

func ifcfgRulePath(iface string) string {
	return filepath.Join(networkScriptsDir, "rule-"+iface)
}

// ------------------------------------------------------ network deferred ---

type deferredNetworkRecord struct {
	Version     int                         `json:"version"`
	Fingerprint string                      `json:"fingerprint"`
	CompletedAt time.Time                   `json:"completed_at"`
	Files       map[string]string           `json:"files"`
	Roles       map[string]string           `json:"roles"`
	Runtime     map[string]ownedRouteObject `json:"runtime,omitempty"`
}

func (e *env) itemNetworkDeferred() Item {
	b := newItem("network-deferred", networkDeferred, "file")
	b.item.Fingerprint = ItemFingerprint{
		Field:     "fingerprint",
		Algorithm: "applyConfigurationFingerprint (ApplyNetworkImmediately=nil variant)",
		Match:     MatchNA,
	}
	b.item.Remedy = resetStateRemedy("network-deferred",
		"WARNING: 删除后下一次 apply 会失去对这些文件的归属，envinit 自己写的文件会被误判为外部内容（internal/runner/network_restore.go:142-174）。")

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
		b.note(fmt.Sprintf("apply only logs this: ignore unreadable deferred network record %s: %v (internal/runner/network_restore.go:147-151)", networkDeferred, err))
		return b.done()
	}
	b.item.Summary["version"] = record.Version
	b.item.Summary["completed_at"] = record.CompletedAt.UTC().Format(time.RFC3339)
	b.item.Summary["files"] = len(record.Files)
	b.item.Summary["roles"] = len(record.Roles)
	if record.Version != 1 {
		b.note("version is not 1; apply ignores the record without failing (internal/runner/network_restore.go:152-154)")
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

type networkRestoreTodo struct {
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	Reason    string    `json:"reason"`
	Pending   []string  `json:"pending"`
}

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
		// apply only tests pathExists() on this record (network_restore.go:103-104);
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
		b.unknown("a previous automatic restore already failed on these paths; the next apply re-runs restoreSuspendedNetworkFiles() (internal/runner/network_restore.go:109-111) and only fails again if they are still unwritable")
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

type probeRecovery struct {
	Version     int    `json:"version"`
	Interface   string `json:"interface"`
	MAC         string `json:"mac"`
	RestoreDown bool   `json:"restore_down"`
}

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
		b.blocker("probe-parse", "internal/runner/probe_recovery_linux.go:35-37",
			fmt.Sprintf("manual intervention required: invalid RDMA probe recovery state %s: %v", e.path(probeRecoveryFile), err))
		return b.done()
	}
	b.item.Summary["version"] = state.Version
	b.item.Summary["interface"] = state.Interface
	b.item.Summary["mac"] = state.MAC
	b.item.Summary["restore_down"] = state.RestoreDown

	if state.Version != 1 || state.Interface == "" || state.MAC == "" {
		b.blocker("probe-identity", "internal/runner/probe_recovery_linux.go:38-40",
			fmt.Sprintf("manual intervention required: invalid RDMA probe recovery identity in %s", e.path(probeRecoveryFile)))
		return b.done()
	}
	if e.offlineRoot {
		b.unknown("--root is not the live filesystem; the live interface checks are not performed")
		return b.done()
	}
	iface, err := net.InterfaceByName(state.Interface)
	if err != nil {
		b.blocker("probe-interface-missing", "internal/runner/probe_recovery_linux.go:41-44",
			fmt.Sprintf("manual intervention required: cannot recover probe interface %s: %v", state.Interface, err))
		return b.done()
	}
	if !strings.EqualFold(iface.HardwareAddr.String(), state.MAC) {
		b.blocker("probe-mac-mismatch", "internal/runner/probe_recovery_linux.go:45-47",
			fmt.Sprintf("manual intervention required: probe recovery MAC mismatch for %s", state.Interface))
		return b.done()
	}
	if state.RestoreDown && iface.Flags&net.FlagUp != 0 {
		b.unknown("the interface is up and restore_down is set, so apply additionally runs `ip -j address show` and refuses on an external master or a non link-local address (internal/runner/probe_recovery_linux.go:59-68); status does not evaluate those two conditions")
		return b.done()
	}
	b.note("the read-only precheck passes; apply would bring the interface down and remove the record")
	return b.done()
}

// --------------------------------------------------------------- bindings ---

type interfaceBinding struct {
	Kind      string
	Name      string
	GroupName string
	MAC       string
}

type bindingState struct {
	Version     int                `json:"version"`
	Fingerprint string             `json:"configuration_sha256"`
	Bindings    []interfaceBinding `json:"bindings"`
}

func bindingSlotLabel(bindings []interfaceBinding, target int) string {
	if target < 0 || target >= len(bindings) {
		return "-"
	}
	count := 0
	for idx := 0; idx <= target; idx++ {
		if bindings[idx].Kind == bindings[target].Kind {
			count++
		}
	}
	if bindings[target].Kind == "mgmt" && strings.TrimSpace(bindings[target].GroupName) != "" {
		return fmt.Sprintf("%s/m%d", bindings[target].GroupName, count)
	}
	return fmt.Sprintf("%s%d", bindings[target].Kind, count)
}

// validateReviewBindings replicates internal/runner/nic_review.go:786-799.
func validateReviewBindings(bindings []interfaceBinding) error {
	seen := map[string]string{}
	for idx, binding := range bindings {
		if strings.TrimSpace(binding.MAC) == "" {
			return fmt.Errorf("%s %s has no selected NIC", bindingSlotLabel(bindings, idx), binding.Name)
		}
		key := strings.ToLower(strings.TrimSpace(binding.MAC))
		if other := seen[key]; other != "" {
			return fmt.Errorf("%s %s uses the same physical NIC as %s", bindingSlotLabel(bindings, idx), binding.Name, other)
		}
		seen[key] = bindingSlotLabel(bindings, idx) + " " + binding.Name
	}
	return nil
}

// savedBindingsMatchPlan replicates internal/runner/binding_state.go:74-115.
// It reads only the resolved plan, never the host.
func (e *env) savedBindingsMatchPlan(bindings []interfaceBinding) error {
	planMACs := map[string]string{}
	for idx, name := range e.machine.MgmtIfaces {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if idx < len(e.machine.MgmtMACs) {
			planMACs["mgmt/"+name] = strings.ToLower(strings.TrimSpace(e.machine.MgmtMACs[idx]))
		} else {
			planMACs["mgmt/"+name] = ""
		}
	}
	for _, item := range e.machine.RDMA {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		planMACs["rdma/"+name] = strings.ToLower(strings.TrimSpace(item.MAC))
	}
	seen := map[string]bool{}
	for _, binding := range bindings {
		key := binding.Kind + "/" + strings.TrimSpace(binding.Name)
		plannedMAC, ok := planMACs[key]
		if !ok {
			return fmt.Errorf("saved target %s is not part of the current plan", key)
		}
		if seen[key] {
			return fmt.Errorf("saved target %s appears twice", key)
		}
		seen[key] = true
		if plannedMAC != "" && !strings.EqualFold(plannedMAC, binding.MAC) {
			return fmt.Errorf("saved target %s is bound to %s but the plan requires %s", key, binding.MAC, plannedMAC)
		}
	}
	for key := range planMACs {
		if !seen[key] {
			return fmt.Errorf("saved confirmation does not cover planned target %s", key)
		}
	}
	return nil
}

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
		b.blocker("bindings-parse", "internal/runner/binding_state.go:29-31",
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
			b.note("saved NIC bindings invalidated by configuration change; apply forces a new manual review (internal/runner/binding_state.go:32-35)")
		}
	}
	if state.Version != 1 {
		b.note(fmt.Sprintf("saved version %d is not 1; apply discards the confirmation and forces a new manual review (internal/runner/binding_state.go:32-35)", state.Version))
	}
	if err := validateReviewBindings(state.Bindings); err != nil {
		b.note(fmt.Sprintf("saved NIC bindings invalidated because the physical mapping is incomplete or duplicated: %v (internal/runner/binding_state.go:36-39)", err))
	}
	if e.haveMachine {
		if err := e.savedBindingsMatchPlan(state.Bindings); err != nil {
			b.note(fmt.Sprintf("saved NIC bindings invalidated: %v (internal/runner/binding_state.go:40-43)", err))
		} else {
			b.item.Summary["plan_match"] = "yes"
		}
	} else {
		b.item.Summary["plan_match"] = "unknown"
	}
	b.unknown("\"saved MAC still present on this host\" needs NIC discovery (netDeviceByMAC -> discoverNetDevices), which status never performs (internal/runner/binding_state.go:48-60)")
	return b.done()
}

// ------------------------------------------------------------ kernel boot ---

type kernelBuildState struct {
	Version     int    `json:"version"`
	Fingerprint string `json:"fingerprint"`
}

// ensureGrubCmdline replicates internal/runner/render_config.go:587-631. It
// only reads; the returned content is discarded.
func ensureGrubCmdline(path string, required []string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read grub config: %w", err)
	}
	lines := strings.Split(string(data), "\n")
	changed := false
	found := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "GRUB_CMDLINE_LINUX=") {
			continue
		}
		found = true
		value := strings.TrimPrefix(trimmed, "GRUB_CMDLINE_LINUX=")
		unquoted, unquoteErr := strconv.Unquote(value)
		if unquoteErr != nil {
			unquoted = strings.Trim(value, `"`)
		}
		tokens := strings.Fields(unquoted)
		filtered := make([]string, 0, len(tokens))
		for _, token := range tokens {
			if token == "quiet" {
				changed = true
				continue
			}
			filtered = append(filtered, token)
		}
		for _, token := range required {
			if !containsString(filtered, token) {
				filtered = append(filtered, token)
				changed = true
			}
		}
	}
	if !found {
		changed = true
	}
	return changed, nil
}

func containsString(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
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
		b.note(fmt.Sprintf("apply's kernel stage fails before touching this record: %v (internal/runner/stage_kernel.go:27-29)", grubErr))
	}
	b.item.Summary["grub_cmdline_needs_change"] = changed

	// apply resolves the boot-config generator and re-reads the grub file before
	// it ever opens this record (internal/runner/stage_kernel.go:39-49), so a
	// failure there hides whatever is wrong with the record itself.
	command, args, bootErr := e.detectBootConfigCommand()
	if bootErr != nil {
		b.note("apply's kernel stage fails before reading this record: " + bootErr.Error() + " (internal/runner/stage_kernel.go:39-42)")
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
			b.blocker("kernel-boot-unreadable", "internal/runner/stage_kernel.go:63-65", r.readError)
		} else {
			b.note("the record is unreadable, but the grub cmdline needs a change, so apply regenerates without reading it (internal/runner/stage_kernel.go:53-65)")
		}
		return b.done()
	}
	if !parsed {
		if !changed {
			b.blocker("kernel-boot-parse", "internal/runner/stage_kernel.go:56-58",
				fmt.Sprintf("needs attention: invalid kernel boot configuration state: %v", parseErr))
		} else {
			b.note("the record is unparseable, but the grub cmdline also needs a change, so apply regenerates the boot configuration without reading this file (internal/runner/stage_kernel.go:53-65)")
		}
		b.item.Fingerprint.Match = MatchUnknown
		b.item.Fingerprint.Note = "record is unparseable"
		return b.done()
	}

	if changed {
		// apply rewrites /etc/default/grub and then regenerates unconditionally
		// (internal/runner/stage_kernel.go:31-34, :66-70), so the recorded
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
		b.note("apply skips regenerating the boot configuration (internal/runner/stage_kernel.go:59-62)")
	} else {
		b.item.Fingerprint.Match = MatchMismatch
		b.note("a mismatch is not a blocker: apply regenerates the boot configuration (internal/runner/stage_kernel.go:59-70)")
	}
	return b.done()
}

// detectBootConfigCommand replicates internal/runner/stage_kernel.go:87-127.
// exec.LookPath and path checks only; nothing is executed.
func (e *env) detectBootConfigCommand() (string, []string, error) {
	if _, err := lookPath("update-grub"); err == nil {
		return "update-grub", nil, nil
	}
	if _, err := lookPath("grub2-mkconfig"); err != nil {
		return "", nil, errors.New("neither update-grub nor grub2-mkconfig found")
	}
	output, err := e.detectGrubOutputPath()
	if err != nil {
		return "", nil, err
	}
	return "grub2-mkconfig", []string{"-o", output}, nil
}

func (e *env) detectGrubOutputPath() (string, error) {
	candidates := []string{}
	if e.pathExists("/sys/firmware/efi") {
		matches, err := filepath.Glob(e.path("/boot/efi/EFI/*/grub.cfg"))
		if err != nil {
			return "", err
		}
		sort.Strings(matches)
		for _, match := range matches {
			candidates = append(candidates, e.relativeToRoot(match))
		}
	}
	candidates = append(candidates, "/boot/grub2/grub.cfg", "/boot/grub/grub.cfg")
	for _, candidate := range candidates {
		if e.pathExists(candidate) {
			return candidate, nil
		}
	}
	if e.pathExists("/boot/loader/entries") {
		return "", fmt.Errorf("this system uses BootLoaderSpec entries under /boot/loader/entries but no grub.cfg was found in %s; install the grub2 tooling or regenerate the boot configuration manually", strings.Join(candidates, ", "))
	}
	return "", fmt.Errorf("cannot determine which boot configuration to regenerate: none of %s exists (uefi=%t)", strings.Join(candidates, ", "), e.pathExists("/sys/firmware/efi"))
}

func (e *env) relativeToRoot(path string) string {
	root := strings.TrimSuffix(e.root, "/")
	if root == "" {
		return path
	}
	return strings.TrimPrefix(path, root)
}

// -------------------------------------------------------------- sysctl ---

type ownedSysctl struct {
	Value           string   `json:"value"`
	OriginalLines   []string `json:"original_lines,omitempty"`
	OriginalRuntime string   `json:"original_runtime,omitempty"`
	MAC             string   `json:"mac,omitempty"`
	LegacyInferred  bool     `json:"legacy_inferred,omitempty"`
}

type sysctlOwnership struct {
	Version int                    `json:"version"`
	Entries map[string]ownedSysctl `json:"entries"`
	Unowned map[string]bool        `json:"unowned,omitempty"`
}

type sysctlTransaction struct {
	Version       int             `json:"version"`
	DesiredDigest string          `json:"desired_digest"`
	Before        string          `json:"before"`
	Content       string          `json:"content"`
	Old           sysctlOwnership `json:"old"`
	Next          sysctlOwnership `json:"next"`
}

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
		b.blocker("sysctl-transaction-parse", "internal/runner/sysctl_ownership.go:91-93 (readSysctlState :48-50)",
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
		b.blocker("sysctl-transaction-version", "internal/runner/sysctl_ownership.go:94-97",
			"unfinished sysctl transaction has different targets or physical bindings; resume original configuration")
		return b.done()
	}

	existing, err := os.ReadFile(e.path(sysctlConfFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.unknown("cannot read " + e.path(sysctlConfFile) + ": " + err.Error())
		return b.done()
	}
	if string(existing) != tx.Before && string(existing) != tx.Content {
		b.blocker("sysctl-transaction-conf-changed", "internal/runner/sysctl_ownership.go:98-100",
			fmt.Sprintf("%s changed during unfinished sysctl transaction", sysctlConfFile))
	}
	b.item.Fingerprint.Match = MatchUnknown
	b.item.Fingerprint.Note = "recomputing desired_digest needs the live MAC of every interface; a mismatch therefore does not necessarily mean apply blocks (internal/runner/sysctl_ownership.go:76-85, :62-69)"
	b.note("see gate sysctl-retired-runtime for the retired-key runtime check (internal/runner/sysctl_ownership.go:272-274)")
	return b.done()
}

func (e *env) itemSysctlOwnership() Item {
	b := newItem("sysctl-ownership", sysctlOwnerFile, "file")
	b.item.Fingerprint = ItemFingerprint{Match: MatchNA, Note: "this record carries no configuration fingerprint"}
	b.item.Remedy = resetStateRemedy("sysctl-ownership",
		"WARNING: 清除会触发 legacyOwnershipMissing 降级，把现有键标为 unowned，改变退役语义（internal/runner/sysctl_ownership.go:109-129）。")

	ownership, r := e.readSysctlOwnership()
	b.item.Exists = r.present
	b.item.Readable = r.readable
	b.item.ReadError = r.readError
	if !r.present {
		b.note("missing ownership history is not a blocker: apply degrades to \"preserve existing parameters and review retired keys manually\" (internal/runner/sysctl_ownership.go:109-115)")
		return b.done()
	}
	if !r.readable {
		b.unknown("cannot read " + e.path(sysctlOwnerFile) + ": " + r.readError)
		return b.done()
	}
	if ownership == nil {
		b.blocker("sysctl-ownership-parse", "internal/runner/sysctl_ownership.go:104-106 (readSysctlState :48-50)",
			fmt.Sprintf("read %s: %v", sysctlOwnerFile, r.readError))
		return b.done()
	}
	b.item.Summary["version"] = ownership.Version
	b.item.Summary["entries"] = len(ownership.Entries)
	b.item.Summary["unowned"] = len(ownership.Unowned)
	b.note("see gates sysctl-ownership-version and sysctl-owned-edits for the two gates that read this record (internal/runner/sysctl_ownership.go:130-132 and :138-145)")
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

type mstDevice struct {
	Path string `json:"mst"`
	PCI  string `json:"pci,omitempty"`
	Net  string `json:"net,omitempty"`
}

type mstSelection struct {
	SchemaVersion  int         `json:"schema_version,omitempty"`
	RDMAInterfaces []string    `json:"rdma_interfaces,omitempty"`
	RDMAMACs       []string    `json:"rdma_macs,omitempty"`
	Devices        []mstDevice `json:"mlxconfig_devices"`
}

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
		b.blocker("mst-parse", "internal/runner/mst_config.go:267-269",
			fmt.Sprintf("parse %s: %v", mstSelectionFile, err))
		return b.done()
	}
	b.item.Summary["schema_version"] = selection.SchemaVersion
	b.item.Summary["devices"] = len(selection.Devices)

	if selection.SchemaVersion < 2 {
		b.blocker("mst-legacy-schema", "internal/runner/mst_config.go:282-284",
			fmt.Sprintf("%s uses legacy schema and cannot be validated against current MST NET/PCI state", mstSelectionFile))
		return b.done()
	}
	if len(selection.Devices) == 0 {
		b.blocker("mst-no-devices", "internal/runner/mst_config.go:285-287",
			fmt.Sprintf("%s does not contain any mlxconfig devices", mstSelectionFile))
		return b.done()
	}
	seen := map[string]bool{}
	for _, device := range selection.Devices {
		path := strings.TrimSpace(device.Path)
		if path == "" {
			b.blocker("mst-empty-path", "internal/runner/mst_config.go:296",
				"persisted MST selection contains an empty device path")
			continue
		}
		if seen[path] {
			b.blocker("mst-duplicate", "internal/runner/mst_config.go:299",
				fmt.Sprintf("persisted MST selection contains duplicate device %s", path))
		}
		seen[path] = true
		if _, err := os.Stat(e.path(path)); err != nil {
			b.blocker("mst-device-unavailable", "internal/runner/mst_config.go:301-303",
				fmt.Sprintf("persisted MST device %s is not available: %v", path, err))
		}
	}
	if len(b.item.Blockers) > 0 {
		return b.done()
	}
	b.unknown("validateMSTSelection also compares each device against the live MST NET/PCI candidate list, which status does not query (internal/runner/mst_config.go:305-320)")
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
		b.note(fmt.Sprintf("the automatic network rollback is still armed and will restore the previous configuration in %d seconds; this does not block apply, but it will silently undo it (internal/runner/network_rollback.go:111-118)", e.rollbackSeconds()))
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

type rollbackFile struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
}

type networkRollbackSnapshot struct {
	Version   int                `json:"version"`
	CreatedAt time.Time          `json:"created_at"`
	Backend   string             `json:"backend"`
	Deadline  int                `json:"deadline_seconds"`
	Files     []rollbackFile     `json:"files"`
	Links     []ownedNetworkLink `json:"links"`
	Routes    []ownedRouteObject `json:"routes"`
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
	b.item.Summary["rollback_script"] = e.pathExists(filepath.Join(rollbackDir, "rollback.sh"))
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
			b.blocker("network-worker-permissions", "internal/runner/network_worker.go:169-175",
				"invalid network worker request permissions")
		}
		if data, err := os.ReadFile(e.path(workerRequestFile)); err == nil {
			summary, hasApp, parseErr := summarizeWorkerRequest(data)
			if parseErr != nil {
				b.blocker("network-worker-parse", "internal/runner/network_worker.go:181-183", parseErr.Error())
			} else {
				for key, value := range summary {
					b.item.Summary[key] = value
				}
				if !hasApp {
					b.blocker("network-worker-missing-app", "internal/runner/network_worker.go:184-186",
						"missing network worker configuration")
				}
			}
		}
	}

	resultRead := e.readFile(workerResultFile)
	b.item.Summary["result_present"] = resultRead.present
	if resultRead.present && resultRead.readable {
		var output struct {
			Error string `json:"error,omitempty"`
		}
		if err := json.Unmarshal(resultRead.data, &output); err != nil {
			// apply returns the raw JSON error here, with no wrapper.
			b.blocker("network-worker-result-parse", "internal/runner/network_worker.go:118-121", err.Error())
			b.note("apply returns the raw JSON error for " + workerResultFile + " (internal/runner/network_worker.go:118-121)")
		} else if output.Error != "" {
			b.blocker("network-worker-failed", "internal/runner/network_worker.go:122-124",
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
			b.blocker("network-worker-no-result", "internal/runner/network_worker.go:81-87",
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
		if processAlive(pid) {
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
