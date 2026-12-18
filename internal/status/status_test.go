package status

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"envinit/internal/spec"
	"envinit/internal/stateeval"
)

// The tests below run against a temporary --root. That is deliberate: it keeps
// them off the developer's real /var/lib/envinit, and it exercises the
// offlineRoot paths (no lock determination, no live interface checks).

func collectAt(t *testing.T, root string, opts Options) *Report {
	t.Helper()
	if opts.Root == "" {
		opts.Root = root
	}
	if opts.Version == "" {
		opts.Version = "v0.0.0-test"
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Unix(1766000000, 0).UTC() }
	}
	report, err := Collect(opts, io.Discard)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return report
}

func writeState(t *testing.T, root, systemPath, content string) string {
	t.Helper()
	full := filepath.Join(root, strings.TrimPrefix(systemPath, "/"))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", systemPath, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", systemPath, err)
	}
	return full
}

func itemByName(t *testing.T, r *Report, name string) Item {
	t.Helper()
	for _, item := range r.Items {
		if item.Name == name {
			return item
		}
	}
	t.Fatalf("item %q not found", name)
	return Item{}
}

func gateByID(t *testing.T, r *Report, id string) Gate {
	t.Helper()
	for _, gate := range r.Gates {
		if gate.ID == id {
			return gate
		}
	}
	t.Fatalf("gate %q not found", id)
	return Gate{}
}

func renderBoth(t *testing.T, r *Report) (string, string) {
	t.Helper()
	var text, raw bytes.Buffer
	if err := r.WriteText(&text); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if err := r.WriteJSON(&raw); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	return text.String(), raw.String()
}

// --------------------------------------------------------------- shape ------

func TestReportShape(t *testing.T) {
	report := collectAt(t, t.TempDir(), Options{})

	if report.SchemaVersion != SchemaVersion {
		t.Fatalf("schema version = %d, want %d", report.SchemaVersion, SchemaVersion)
	}
	// §4.2 lists 20 numbered entries, but entry (18) covers two independent
	// reset-state targets (rollback-timer and rollback-snapshot), so status
	// emits 21 items. This is a deliberate, reported deviation from the doc.
	if len(report.Items) != 21 {
		t.Fatalf("items = %d, want 21", len(report.Items))
	}
	if len(report.Gates) != 12 {
		t.Fatalf("gates = %d, want 12", len(report.Gates))
	}

	seenItems := map[string]bool{}
	for _, item := range report.Items {
		if seenItems[item.Name] {
			t.Fatalf("duplicate item name %q", item.Name)
		}
		seenItems[item.Name] = true
		if item.Blocking != BlockingYes && item.Blocking != BlockingNo && item.Blocking != BlockingUnknown {
			t.Fatalf("item %q has invalid blocking %q", item.Name, item.Blocking)
		}
		if item.Blockers == nil {
			t.Fatalf("item %q must emit an empty blockers array, not null", item.Name)
		}
	}
	seenGates := map[string]bool{}
	for _, gate := range report.Gates {
		if seenGates[gate.ID] {
			t.Fatalf("duplicate gate id %q", gate.ID)
		}
		seenGates[gate.ID] = true
	}

	if report.Summary.Total != len(report.Items) {
		t.Fatalf("summary.total = %d, want %d", report.Summary.Total, len(report.Items))
	}
	if report.Summary.Gates != len(report.Gates) {
		t.Fatalf("summary.gates = %d, want %d", report.Summary.Gates, len(report.Gates))
	}
}

func TestLockItemsAreNotResetStateTargets(t *testing.T) {
	report := collectAt(t, t.TempDir(), Options{})
	for _, name := range []string{"apply.lock", "envinit-routes.lock"} {
		item := itemByName(t, report, name)
		if item.Remedy.ResetStateTarget != nil {
			t.Fatalf("%s must not carry a reset-state target, got %q", name, *item.Remedy.ResetStateTarget)
		}
		if item.Remedy.Kind != RemedyManual {
			t.Fatalf("%s remedy kind = %q, want %q", name, item.Remedy.Kind, RemedyManual)
		}
		if !strings.Contains(item.Remedy.Note, ManualSiteNote) {
			t.Fatalf("%s remedy note must contain the manual-site text: %q", name, item.Remedy.Note)
		}
		if item.Summary["method"] != "skipped" {
			t.Fatalf("%s under a non-default root must not determine occupancy, method = %v", name, item.Summary["method"])
		}
		if item.Blocking != BlockingUnknown {
			t.Fatalf("%s blocking = %q, want unknown under a non-default root", name, item.Blocking)
		}
	}
}

// ------------------------------------------------------- reset-state --------

// The registry lives in internal/runner, which this package must not import.
// The contract is therefore checked against the source text, so a rename or a
// removed target fails here instead of silently inventing a name.
func TestResetStateTargetsMatchTheRunnerRegistry(t *testing.T) {
	path := filepath.Join("..", "runner", "reset_state_targets.go")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	re := regexp.MustCompile(`"([a-z0-9-]+)":\s*resetState\w+Target\(\)`)
	matches := re.FindAllStringSubmatch(string(raw), -1)
	registry := map[string]bool{}
	for _, match := range matches {
		registry[match[1]] = true
	}
	if len(registry) != 17 {
		t.Fatalf("registry has %d targets, want 17: %v", len(registry), sortedStrings(registry))
	}
	if len(resetStateTargets) != 17 {
		t.Fatalf("status knows %d targets, want 17", len(resetStateTargets))
	}
	for _, name := range resetStateTargets {
		if !registry[name] {
			t.Fatalf("status target %q is not in the runner registry", name)
		}
	}
	for name := range registry {
		if !validResetStateTarget(name) {
			t.Fatalf("runner registry target %q is unknown to status", name)
		}
	}

	report := collectAt(t, t.TempDir(), Options{})
	emitted := 0
	for _, item := range report.Items {
		if item.Remedy.ResetStateTarget == nil {
			continue
		}
		emitted++
		if !registry[*item.Remedy.ResetStateTarget] {
			t.Fatalf("item %q emits unknown target %q", item.Name, *item.Remedy.ResetStateTarget)
		}
	}
	for _, gate := range report.Gates {
		if gate.Remedy.ResetStateTarget != nil {
			t.Fatalf("gate %q must not emit a target, got %q", gate.ID, *gate.Remedy.ResetStateTarget)
		}
	}
	if emitted == 0 {
		t.Fatal("no item emitted a reset-state target; the report would be useless")
	}
}

func TestResetStateRemediesAreWellFormed(t *testing.T) {
	report := collectAt(t, t.TempDir(), Options{})
	for _, item := range report.Items {
		remedy := item.Remedy
		if remedy.ResetStateTarget == nil {
			if remedy.Kind == RemedyResetState {
				t.Fatalf("item %q claims a reset-state remedy without a target", item.Name)
			}
			continue
		}
		want := "env_init reset-state " + *remedy.ResetStateTarget
		if remedy.Kind == RemedyResetState {
			if remedy.Command != want {
				t.Fatalf("item %q command = %q, want %q", item.Name, remedy.Command, want)
			}
			if remedy.DryRun != want+" --dry-run" {
				t.Fatalf("item %q dry_run = %q, want %q", item.Name, remedy.DryRun, want+" --dry-run")
			}
			if !remedy.HasCLI {
				t.Fatalf("item %q reset-state remedy must report has_cli", item.Name)
			}
		}
		if !strings.Contains(remedy.Note, "reset-state") && remedy.Kind == RemedyResetState {
			t.Fatalf("item %q note must explain the reset-state contract: %q", item.Name, remedy.Note)
		}
	}
}

// ------------------------------------------------------------- gates --------

func TestOutOfListGatesUseManualSiteRemedy(t *testing.T) {
	report := collectAt(t, t.TempDir(), Options{})

	wantIDs := []string{
		"sysctl-owned-edits",
		"sysctl-retired-runtime",
		"sysctl-ownership-version",
		"kernel-boot-state",
		"topology-backend-switch",
		"topology-external-master",
		"topology-unmanaged-address",
		"topology-unmanaged-member",
		"topology-target-master",
		"topology-target-address",
		"topology-name-occupied",
		"topology-bond-unowned",
	}
	got := make([]string, 0, len(report.Gates))
	for _, gate := range report.Gates {
		got = append(got, gate.ID)
	}
	sort.Strings(got)
	want := append([]string(nil), wantIDs...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("gate ids = %v, want %v", got, want)
	}

	for _, gate := range report.Gates {
		if gate.Remedy.ResetStateTarget != nil {
			t.Fatalf("gate %q must have a null reset_state_target", gate.ID)
		}
		if gate.Remedy.Kind != RemedyManual {
			t.Fatalf("gate %q remedy kind = %q, want manual", gate.ID, gate.Remedy.Kind)
		}
		if gate.Remedy.HasCLI {
			t.Fatalf("gate %q must not claim a CLI exit", gate.ID)
		}
		if !strings.Contains(gate.Remedy.Note, ManualSiteNote) {
			t.Fatalf("gate %q note must contain %q, got %q", gate.ID, ManualSiteNote, gate.Remedy.Note)
		}
		if gate.Source == "" {
			t.Fatalf("gate %q must cite its source", gate.ID)
		}
	}

	for _, id := range wantIDs[4:] {
		gate := gateByID(t, report, id)
		if !gate.Approximation {
			t.Fatalf("topology gate %q must be marked as an approximation", id)
		}
		if !strings.Contains(gate.ApproximationNote, approximationLabel) {
			t.Fatalf("topology gate %q must carry the approximation label, got %q", id, gate.ApproximationNote)
		}
		if gate.Blocking != BlockingUnknown {
			t.Fatalf("topology gate %q blocking = %q, want unknown", id, gate.Blocking)
		}
	}
}

// ---------------------------------------------------------- exit codes ------

func TestExitCodeTable(t *testing.T) {
	cases := []struct {
		name   string
		items  []Item
		gates  []Gate
		strict bool
		want   int
	}{
		{"nothing", nil, nil, false, 0},
		{"nothing strict", nil, nil, true, 0},
		{"blocking item", []Item{{Blocking: BlockingYes}}, nil, false, 1},
		{"blocking gate", nil, []Gate{{Blocking: BlockingYes}}, false, 1},
		{"unknown item", []Item{{Blocking: BlockingUnknown}}, nil, false, 0},
		{"unknown item strict", []Item{{Blocking: BlockingUnknown}}, nil, true, 1},
		{"unknown gate", nil, []Gate{{Blocking: BlockingUnknown}}, false, 0},
		{"unknown gate strict", nil, []Gate{{Blocking: BlockingUnknown}}, true, 1},
		{"blocking beats unknown", []Item{{Blocking: BlockingYes}, {Blocking: BlockingUnknown}}, nil, false, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := &Report{Items: tc.items, Gates: tc.gates}
			report.finalize(tc.strict)
			if report.ExitCode != tc.want {
				t.Fatalf("exit code = %d, want %d", report.ExitCode, tc.want)
			}
		})
	}
}

func TestCollectReturnsConfigErrorForUnreadableInputs(t *testing.T) {
	dir := t.TempDir()

	if _, err := Collect(Options{Root: dir}, io.Discard); err != nil {
		t.Fatalf("no inventory and no bundle must be allowed, got %v", err)
	}

	_, err := Collect(Options{Root: dir, BundlePath: filepath.Join(dir, "missing.json")}, io.Discard)
	var cfg *ConfigError
	if !errors.As(err, &cfg) {
		t.Fatalf("bundle without inventory must be a config error, got %v", err)
	}

	_, err = Collect(Options{Root: dir, InventoryPath: filepath.Join(dir, "missing.csv")}, io.Discard)
	if !errors.As(err, &cfg) {
		t.Fatalf("inventory without bundle must be a config error, got %v", err)
	}

	bundlePath := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(bundlePath, []byte(`{"platform":{"os_family":"kylin","package_manager":"yum","network_backend":"auto"},"defaults":{"configure_management_network":false,"rdma_mode":"off"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Collect(Options{Root: dir, BundlePath: bundlePath, InventoryPath: filepath.Join(dir, "missing.csv")}, io.Discard)
	if !errors.As(err, &cfg) {
		t.Fatalf("unreadable inventory must be a config error, got %v", err)
	}
}

// -------------------------------------------------------- fingerprints ------

func TestFingerprintVariantsDifferWhenApplyNetworkImmediatelyIsSet(t *testing.T) {
	record := spec.MachineRecord{Hostname: "node-01", FromInventory: true}

	withFlag := spec.Bundle{}
	enabled := true
	withFlag.Defaults.ApplyNetworkImmediately = &enabled

	fpA, err := stateeval.ApplyConfigurationFingerprint(withFlag, record)
	if err != nil {
		t.Fatalf("variant A: %v", err)
	}
	fpB, err := stateeval.NetworkTransactionFingerprint(withFlag, record)
	if err != nil {
		t.Fatalf("variant B: %v", err)
	}
	if fpA == fpB {
		t.Fatal("variant A and variant B must differ when apply_network_immediately is set")
	}
	// The shared variant B must leave the caller's bundle untouched.
	if withFlag.Defaults.ApplyNetworkImmediately == nil {
		t.Fatal("NetworkTransactionFingerprint modified the caller's bundle")
	}

	unset := spec.Bundle{}
	fpA2, err := stateeval.ApplyConfigurationFingerprint(unset, record)
	if err != nil {
		t.Fatalf("variant A (unset): %v", err)
	}
	fpB2, err := stateeval.NetworkTransactionFingerprint(unset, record)
	if err != nil {
		t.Fatalf("variant B (unset): %v", err)
	}
	if fpA2 != fpB2 {
		t.Fatal("variant A and variant B must be identical when apply_network_immediately is unset")
	}

	other, err := stateeval.ApplyConfigurationFingerprint(withFlag, spec.MachineRecord{Hostname: "node-02", FromInventory: true})
	if err != nil {
		t.Fatalf("other record: %v", err)
	}
	if other == fpA {
		t.Fatal("the fingerprint must depend on the matched inventory record")
	}
}

// ------------------------------------------------------------ read-only -----

type fileFact struct {
	size    int64
	mode    fs.FileMode
	modTime time.Time
}

func snapshotRoot(t *testing.T, root string) map[string]fileFact {
	t.Helper()
	out := map[string]fileFact{}
	err := filepath.Walk(root, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		out[rel] = fileFact{size: info.Size(), mode: info.Mode(), modTime: info.ModTime()}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func TestCollectNeverWritesToTheObservedRoot(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, applyProgressFile, `{"version":1,"host_id":"node-01","configuration_sha256":"abc","completed_stages":["hostname"],"updated_at":"2026-12-01T00:00:00Z"}`)
	writeState(t, root, networkTxFile, `{"version":1,"fingerprint":"abc","phase":"prepared","old":{"version":1},"writes":{},"retired":{}}`)
	writeState(t, root, networkManifestPath, `{"version":1,"files":{},"roles":{}}`)
	writeState(t, root, kernelBootFile, `{`)
	writeState(t, root, probeRecoveryFile, `{"version":1,"interface":"lo","mac":"00:00:00:00:00:00","restore_down":false}`)
	writeState(t, root, tempJournalFile, "999999\t/tmp/envinit-test-artifact\n")
	writeState(t, root, operationsDir+"/not-a-hash.json", `{"version":1,"id":"op-1","status":"success"}`)
	writeState(t, root, applyLockFile, `{"pid":999999,"started_at":"2026-12-01T00:00:00Z","version":"v0","stage":"network"}`)

	before := snapshotRoot(t, root)
	report := collectAt(t, root, Options{})
	after := snapshotRoot(t, root)

	if len(before) != len(after) {
		t.Fatalf("file set changed: before %d entries, after %d entries", len(before), len(after))
	}
	for path, fact := range before {
		got, ok := after[path]
		if !ok {
			t.Fatalf("path %q disappeared", path)
		}
		if got != fact {
			t.Fatalf("path %q changed: %+v -> %+v", path, fact, got)
		}
	}
	if report.Summary.Present == 0 {
		t.Fatal("the fixture must produce at least one present item")
	}
}

func TestCorruptOperationRecordIsReportedWithApplyMessage(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, operationsDir+"/not-a-hash.json", `{"version":1,"id":"op-1","status":"success"}`)

	report := collectAt(t, root, Options{})
	item := itemByName(t, report, "operations")
	if item.Blocking != BlockingYes {
		t.Fatalf("blocking = %q, want yes", item.Blocking)
	}
	if len(item.Blockers) != 1 {
		t.Fatalf("blockers = %d, want 1: %+v", len(item.Blockers), item.Blockers)
	}
	blocker := item.Blockers[0]
	if blocker.Source != "internal/runner/operation_state.go:75-77" {
		t.Fatalf("source = %q", blocker.Source)
	}
	want := "operation op-1 state identity mismatch in " + filepath.Join(root, "var/lib/envinit/operations/not-a-hash.json")
	if blocker.Message != want {
		t.Fatalf("message = %q, want %q", blocker.Message, want)
	}
	if item.Summary["corrupt"] != 1 {
		t.Fatalf("corrupt = %v, want 1", item.Summary["corrupt"])
	}
	if item.Remedy.Kind != RemedyResetState || item.Remedy.ResetStateTarget == nil || *item.Remedy.ResetStateTarget != "operations" {
		t.Fatalf("remedy = %+v, want reset-state operations", item.Remedy)
	}
	if report.ExitCode != 1 {
		t.Fatalf("exit code = %d, want 1", report.ExitCode)
	}
}

func TestUnparseableOperationRecordUsesApplyFormat(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, operationsDir+"/deadbeef.json", `{"version":1,`)

	report := collectAt(t, root, Options{})
	item := itemByName(t, report, "operations")
	if item.Blocking != BlockingYes {
		t.Fatalf("blocking = %q, want yes", item.Blocking)
	}
	blocker := item.Blockers[0]
	if blocker.Source != "internal/runner/operation_state.go:72-74" {
		t.Fatalf("source = %q", blocker.Source)
	}
	if !strings.HasPrefix(blocker.Message, "operation deadbeef has unreadable state: ") {
		t.Fatalf("message = %q", blocker.Message)
	}
}

// --------------------------------------------------------- kernel boot -----

// apply resolves the boot-config generator before it opens the kernel-boot
// record, so on a host without grub tooling the record must never be reported
// as a blocker. The expectation is derived from the shared judgement apply uses,
// so the test is honest on both a grub-less and a grub-equipped machine.
func TestKernelBootRecordFollowsApplyOrdering(t *testing.T) {
	root := t.TempDir()
	// A cmdline that already satisfies apply, so changed == false and the
	// record is the thing that decides.
	writeState(t, root, grubConfigFile, `GRUB_CMDLINE_LINUX="rw biosdevname=0 iommu=pt mitigations=off nokaslr"`+"\n")
	writeState(t, root, kernelBootFile, "{")

	e, err := newEnv(Options{Root: root}, root, io.Discard)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}
	_, _, bootErr := e.detectBootConfigCommand()

	report := collectAt(t, root, Options{})
	item := itemByName(t, report, "kernel-boot")
	gate := gateByID(t, report, "kernel-boot-state")

	if item.Summary["grub_cmdline_needs_change"] != false {
		t.Fatalf("grub_cmdline_needs_change = %v, want false", item.Summary["grub_cmdline_needs_change"])
	}

	if bootErr != nil {
		// apply returns before it ever opens the record.
		if item.Blocking == BlockingYes || gate.Blocking == BlockingYes {
			t.Fatalf("apply fails earlier (%v), so nothing here may block: item=%q gate=%q",
				bootErr, item.Blocking, gate.Blocking)
		}
		if item.Blocking != BlockingUnknown || gate.Blocking != BlockingUnknown {
			t.Fatalf("want unknown on both, got item=%q gate=%q", item.Blocking, gate.Blocking)
		}
		return
	}

	if item.Blocking != BlockingYes {
		t.Fatalf("item blocking = %q, want yes", item.Blocking)
	}
	if len(item.Blockers) != 1 {
		t.Fatalf("blockers = %d, want 1: %+v", len(item.Blockers), item.Blockers)
	}
	if item.Blockers[0].Source != "internal/stateeval/kernel_boot.go:66-69" {
		t.Fatalf("source = %q", item.Blockers[0].Source)
	}
	if !strings.HasPrefix(item.Blockers[0].Message, "needs attention: invalid kernel boot configuration state: ") {
		t.Fatalf("message = %q", item.Blockers[0].Message)
	}
	if gate.Blocking != BlockingYes {
		t.Fatalf("gate blocking = %q, want yes", gate.Blocking)
	}
}

// When apply has to rewrite the grub cmdline it regenerates unconditionally and
// never compares the recorded fingerprint, so status must not report a mismatch.
func TestKernelBootFingerprintIsNeverComparedWhenGrubChanges(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, grubConfigFile, `GRUB_CMDLINE_LINUX="quiet"`+"\n")
	writeState(t, root, kernelBootFile, `{"version":1,"fingerprint":"deadbeef"}`)

	report := collectAt(t, root, Options{})
	item := itemByName(t, report, "kernel-boot")

	if item.Summary["grub_cmdline_needs_change"] != true {
		t.Fatalf("grub_cmdline_needs_change = %v, want true", item.Summary["grub_cmdline_needs_change"])
	}
	if item.Fingerprint.Recorded != "deadbeef" {
		t.Fatalf("recorded = %q, want deadbeef", item.Fingerprint.Recorded)
	}
	if item.Fingerprint.Match == MatchMismatch || item.Fingerprint.Match == MatchMatch {
		t.Fatalf("match = %q: apply never compares here", item.Fingerprint.Match)
	}
	if item.Fingerprint.Current != "" {
		t.Fatalf("current = %q, want empty: no comparison happens", item.Fingerprint.Current)
	}
}

// -------------------------------------------------------------- render ------

func TestRenderTextAndJSON(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, operationsDir+"/not-a-hash.json", `{"version":1,"id":"op-1","status":"success"}`)
	report := collectAt(t, root, Options{})

	text, raw := renderBoth(t, report)
	for _, want := range []string{
		"env_init status",
		"fingerprints",
		"BLOCKING (1)",
		"OUT-OF-LIST GATES (12)",
		"summary:",
		"exit code: 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text output is missing %q:\n%s", want, text)
		}
	}

	var decoded Report
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("json output does not round-trip: %v", err)
	}
	if decoded.SchemaVersion != SchemaVersion {
		t.Fatalf("json schema_version = %d", decoded.SchemaVersion)
	}
	if len(decoded.Items) != len(report.Items) || len(decoded.Gates) != len(report.Gates) {
		t.Fatalf("json lost entries: %d items / %d gates", len(decoded.Items), len(decoded.Gates))
	}
	if !strings.HasSuffix(raw, "\n") {
		t.Fatal("json output must end with a newline")
	}
}

func TestOutputNeverMentionsTheRemovedAbandonFlag(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, networkTxFile, `{"version":1,"fingerprint":"abc","phase":"prepared","old":{"version":1},"writes":{},"retired":{}}`)
	writeState(t, root, networkSentinel, "network apply\n")
	writeState(t, root, networkRestoreTodoPath, `{"version":1,"updated_at":"2026-12-01T00:00:00Z","reason":"automatic restore did not complete","pending":["/usr/local/sbin/x.sh: permission denied"]}`)
	writeState(t, root, operationsDir+"/not-a-hash.json", `{"version":1,"id":"op-1","status":"success"}`)

	report := collectAt(t, root, Options{})
	text, raw := renderBoth(t, report)
	for _, out := range []string{text, raw} {
		if strings.Contains(out, "abandon-network-change") {
			t.Fatalf("status must never mention the removed --abandon-network-change flag:\n%s", out)
		}
	}
	if !strings.Contains(text, "env_init reset-state network-transaction") {
		t.Fatalf("the network-transaction remedy must point at reset-state:\n%s", text)
	}
}

// ---------------------------------------------------------------- locks -----

// The device numbers are copied from the kernel's own printf: MAJOR and MINOR
// use %02x, INODE uses %lu. Parsing the device in base 10 would drop "fd" and
// silently mis-compare "1b", so this fixture deliberately uses both.
func TestParseProcLocks(t *testing.T) {
	data := strings.Join([]string{
		"1: FLOCK  ADVISORY  WRITE 4242 fd:1b:12345 0 EOF",
		"2: POSIX  ADVISORY  WRITE 1111 fd:1b:999 0 EOF",
		"3: FLOCK  ADVISORY  READ  2222 fd:1b:12345 0 EOF",
		"4: -> FLOCK  ADVISORY  WRITE 3333 fd:1b:12345 0 EOF",
		"5: FLOCK  ADVISORY  WRITE 4444 0 EOF",
		"garbage line",
		"",
	}, "\n")

	entries := parseProcLocks(data)
	// The identity-less line and the garbage line are dropped; the blocked
	// waiter is kept but flagged, because it is not a holder.
	if len(entries) != 4 {
		t.Fatalf("parsed %d entries, want 4: %+v", len(entries), entries)
	}

	var granted, blocked int
	for _, entry := range entries {
		if !entry.parsed {
			t.Fatalf("every returned entry must be marked parsed: %+v", entry)
		}
		if entry.blocked {
			blocked++
			if entry.pid != 3333 {
				t.Fatalf("blocked pid = %d, want 3333", entry.pid)
			}
			continue
		}
		granted++
	}
	if granted != 3 || blocked != 1 {
		t.Fatalf("granted = %d, blocked = %d, want 3 and 1", granted, blocked)
	}

	// 0xfd = 253, 0x1b = 27: the device must be read as hexadecimal.
	pid, held := writeFlockHolder(entries, 0xfd, 0x1b, 12345)
	if !held || pid != 4242 {
		t.Fatalf("writeFlockHolder = (%d, %v), want (4242, true)", pid, held)
	}
	if _, held := writeFlockHolder(entries, 253, 27, 12345); !held {
		t.Fatal("writeFlockHolder must accept the same identity in decimal")
	}

	// A READ flock is not an exclusive holder, a POSIX lock is not the flock
	// apply takes, and an inode nobody locked matches nothing.
	for _, tc := range []struct{ major, minor, inode uint64 }{
		{0xfd, 0x1b, 999},   // POSIX entry only
		{0xfd, 0x1b, 12346}, // no such inode
		{0xfd, 0x1c, 12345}, // different minor
	} {
		if pid, held := writeFlockHolder(entries, tc.major, tc.minor, tc.inode); held {
			t.Fatalf("writeFlockHolder(%d:%d:%d) = (%d, true), want not held", tc.major, tc.minor, tc.inode, pid)
		}
	}

	// Only a blocked waiter on an otherwise unlocked inode must not count.
	waiterOnly := parseProcLocks("1: -> FLOCK  ADVISORY  WRITE 3333 fd:1b:777 0 EOF\n")
	if len(waiterOnly) != 1 {
		t.Fatalf("waiter-only parse = %d entries, want 1", len(waiterOnly))
	}
	if pid, held := writeFlockHolder(waiterOnly, 0xfd, 0x1b, 777); held {
		t.Fatalf("a blocked waiter must not be reported as the holder (pid %d)", pid)
	}
}

func sortedStrings(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// ------------------------------------------------- rewired judgement paths ---
//
// The symbols below used to be hand-written copies of internal/runner's
// judgements. They now call internal/stateeval through the adapters in
// reader.go, so these tests assert behaviour rather than a second
// implementation, and each one fails if the call is pointed back at a local
// copy or the adapter wiring is broken.

func TestMatchMachineRefusesToAutoMatchUnderAnOfflineRoot(t *testing.T) {
	records := []spec.MachineRecord{
		{Hostname: "node-01", FromInventory: true},
		{Hostname: "node-02", FromInventory: true},
	}
	e := &env{root: t.TempDir(), offlineRoot: true}

	// The status-only guard: under --root status inspects another machine's
	// state directory, so auto-matching this host would describe the wrong
	// machine. apply has no such mode and no such guard. The refusal must be
	// the --root refusal itself, not the generic "could not auto-match"
	// verdict the shared judgement returns when nothing matched.
	got, err := e.matchMachine(records, "")
	if err == nil {
		t.Fatalf("matchMachine auto-matched %q under an offline --root; status must refuse and ask for --host", got.Hostname)
	}
	if !strings.Contains(err.Error(), "cannot auto-match the current machine under --root") {
		t.Fatalf("error = %v, want the status-only --root refusal", err)
	}
	if !strings.Contains(err.Error(), "--host") {
		t.Fatalf("error = %v, want it to tell the operator to pass --host", err)
	}

	// An explicitly named host is still resolved, by the shared judgement.
	named, err := e.matchMachine(records, "node-02")
	if err != nil {
		t.Fatalf("matchMachine(--host): %v", err)
	}
	if named.Hostname != "node-02" {
		t.Fatalf("record = %q, want node-02", named.Hostname)
	}
	if _, err := e.matchMachine(records, "no-such-host"); err == nil {
		t.Fatal("an unknown --host must be an error")
	}

	// A live root takes the auto-match path of the shared judgement.
	live := &env{root: "/", offlineRoot: false}
	if _, err := live.matchMachine(records, ""); err == nil {
		t.Fatal("auto-matching against a two-record inventory with no matching host must fail")
	}
}

func TestLocalIPv4sAgreesWithAnIndependentEnumeration(t *testing.T) {
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Skipf("cannot enumerate interfaces: %v", err)
	}
	var want []string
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
			want = append(want, ipNet.IP.String())
		}
	}
	sort.Strings(want)

	if got := localIPv4s(); !reflect.DeepEqual(got, want) {
		t.Fatalf("localIPv4s() = %v, want %v", got, want)
	}
	if got := stateeval.LocalIPv4s(hostLocalAddresses{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("stateeval.LocalIPv4s(hostLocalAddresses{}) = %v, want %v", got, want)
	}
}

func TestReadSysfsInterfaceMACPrefersThePermanentAddress(t *testing.T) {
	root := t.TempDir()
	netDir := filepath.Join(root, "sys/class/net")

	// An enslaved NIC exposes its permanent address under bonding_slave; the
	// ordinary address file may instead carry the bond's runtime MAC.
	makeFile(t, filepath.Join(netDir, "slave", "bonding_slave", "perm_hwaddr"), "aa:bb:cc:dd:ee:03\n")
	makeFile(t, filepath.Join(netDir, "slave", "address"), "aa:bb:cc:dd:ee:98\n")
	makeFile(t, filepath.Join(netDir, "perm", "perm_address"), "aa:bb:cc:dd:ee:02\n")
	makeFile(t, filepath.Join(netDir, "perm", "address"), "aa:bb:cc:dd:ee:99\n")
	makeFile(t, filepath.Join(netDir, "plain", "address"), "AA:BB:CC:DD:EE:01\n")
	makeFile(t, filepath.Join(netDir, "garbage", "address"), "not-a-mac\n")
	makeFile(t, filepath.Join(netDir, "bond0", "address"), "aa:bb:cc:dd:ee:07\n")
	makeFile(t, filepath.Join(netDir, "bond0", "bonding", "slaves"), "slave\n")

	cases := []struct {
		name string
		mac  string
		ok   bool
	}{
		{"slave", "aa:bb:cc:dd:ee:03", true},
		{"perm", "aa:bb:cc:dd:ee:02", true},
		{"plain", "aa:bb:cc:dd:ee:01", true},
		{"garbage", "", false},
		{"absent", "", false},
	}
	for _, tc := range cases {
		mac, ok := readSysfsInterfaceMAC(netDir, tc.name)
		if mac != tc.mac || ok != tc.ok {
			t.Errorf("readSysfsInterfaceMAC(%q) = %q, %t; want %q, %t", tc.name, mac, ok, tc.mac, tc.ok)
		}
	}

	// The index the shared judgement builds must skip the aggregate so its
	// runtime MAC cannot shadow a member's permanent one.
	byMAC, macs, err := localInterfaceIndex(root)
	if err != nil {
		t.Fatalf("localInterfaceIndex: %v", err)
	}
	if byMAC["aa:bb:cc:dd:ee:07"] != "" {
		t.Fatalf("index = %v, want the bond excluded", byMAC)
	}
	if byMAC["aa:bb:cc:dd:ee:03"] != "slave" || byMAC["aa:bb:cc:dd:ee:01"] != "plain" {
		t.Fatalf("index = %v, want the permanent addresses of the physical NICs", byMAC)
	}
	if !sort.StringsAreSorted(macs) {
		t.Fatalf("macs = %v, want a sorted slice", macs)
	}

	// readMAC resolves the directory against the root itself.
	e := &env{root: root, offlineRoot: true}
	if mac, err := e.readMAC("plain"); err != nil || mac != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("readMAC(plain) = %q, %v; want aa:bb:cc:dd:ee:01, nil", mac, err)
	}
	if _, err := e.readMAC("absent"); err == nil {
		t.Fatal("readMAC of an interface with no readable address must be an error")
	}
	if !e.interfaceExists("plain") || e.interfaceExists("absent") {
		t.Fatal("interfaceExists must report a directory below the root and nothing else")
	}
}

func TestInterfaceAddressesRefusesAnOfflineRootAndTheGateStaysUnknown(t *testing.T) {
	e := &env{root: t.TempDir(), offlineRoot: true}

	addrs, err := e.interfaceAddresses("eth0")
	if err == nil {
		t.Fatalf("interfaceAddresses under an offline --root = %v, nil; it must refuse instead of describing this host", addrs)
	}
	if !strings.Contains(err.Error(), e.root) {
		t.Fatalf("error = %v, want the refusal to name the alternate root", err)
	}

	// The refusal must never become "no finding": the gate stays unknown.
	report := collectAt(t, e.root, Options{})
	gate := gateByID(t, report, "topology-unmanaged-address")
	if gate.Blocking != BlockingUnknown {
		t.Fatalf("gate blocking = %q, want unknown", gate.Blocking)
	}
}

func TestRewiredPureJudgementsBehaveLikeTheSharedOnes(t *testing.T) {
	if got := contentDigest(nil); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("contentDigest(empty) = %q, want the sha256 of no bytes", got)
	}
	if got, want := ifcfgPath("eth0"), "/etc/sysconfig/network-scripts/ifcfg-eth0"; got != want {
		t.Fatalf("ifcfgPath(eth0) = %q, want %q", got, want)
	}

	owned := []string{
		"/etc/netplan/00-kunlun-bond.yaml",
		"/etc/netplan/10-kunlun-eth0.yaml",
		"/etc/sysconfig/network-scripts/ifcfg-eth0",
		"/etc/sysconfig/network-scripts/route-eth0",
		"/etc/sysconfig/network-scripts/rule-eth0",
		"/usr/local/sbin/kunlun-config_rt_eth0.sh",
		"/etc/networkd-dispatcher/routable.d/config_rt_eth0.sh",
		"/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes",
	}
	for _, path := range owned {
		if !ownedNetworkPath(path) {
			t.Errorf("ownedNetworkPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{
		"/etc/netplan/99-other.yaml",
		"/etc/sysconfig/network-scripts/other-eth0",
		"/usr/local/sbin/config_rt_eth0.sh",
		"/etc/networkd-dispatcher/routable.d/kunlun-config_rt_eth0.sh",
		"/etc/NetworkManager/dispatcher.d/90-other",
	} {
		if ownedNetworkPath(path) {
			t.Errorf("ownedNetworkPath(%q) = true, want false", path)
		}
	}

	if key, value, ok := parseSysctlLine("net.ipv4.ip_forward = 1"); !ok || key != "net.ipv4.ip_forward" || value != "1" {
		t.Fatalf("parseSysctlLine = %q, %q, %t", key, value, ok)
	}
	if _, _, ok := parseSysctlLine("# comment"); ok {
		t.Fatal("a comment line is not a setting")
	}
	if got := normalizedSysctlValue("1  2\n"); got != "1 2" {
		t.Fatalf("normalizedSysctlValue = %q, want %q", got, "1 2")
	}
	if got := sysctlInterface("net.ipv4.conf.eth0.rp_filter"); got != "eth0" {
		t.Fatalf("sysctlInterface = %q, want eth0", got)
	}
	if got := sysctlInterface("net.ipv4.ip_forward"); got != "" {
		t.Fatalf("sysctlInterface of a non-per-interface key = %q, want empty", got)
	}

	dir := t.TempDir()
	path := makeFile(t, filepath.Join(dir, "attribute"), "  eth0 eth1 \n")
	if got := readOptionalTrim(path); got != "eth0 eth1" {
		t.Fatalf("readOptionalTrim = %q, want %q", got, "eth0 eth1")
	}
	if got := readOptionalTrim(filepath.Join(dir, "absent")); got != "" {
		t.Fatalf("readOptionalTrim(absent) = %q, want empty", got)
	}
}

// ------------------------------------------------- converged judgements -----

// The per-status counts come from the shared outcome judgement, so the legacy
// statuses apply still writes have to land in the buckets apply uses.
func TestOperationCountsFollowTheSharedOutcome(t *testing.T) {
	root := t.TempDir()
	for id, status := range map[string]string{
		"op-success":    "success",
		"op-verified":   "verified",
		"op-unverified": "unverified",
		"op-failed":     "failed",
		"op-unknown":    "unknown",
		"op-running":    "running",
		"op-bogus":      "bogus",
	} {
		writeState(t, root, operationsDir+"/"+contentDigest([]byte(id))+".json",
			`{"version":1,"id":"`+id+`","status":"`+status+`"}`)
	}

	report := collectAt(t, root, Options{})
	item := itemByName(t, report, "operations")
	for key, want := range map[string]int{
		"files":       7,
		"success":     3,
		"failed":      2,
		"interrupted": 1,
		"unknown":     1,
		"corrupt":     0,
	} {
		if got := item.Summary[key]; got != want {
			t.Fatalf("summary[%q] = %v, want %d", key, got, want)
		}
	}
}

// The binding notes are produced by the shared review and plan judgements, so a
// duplicated physical NIC and a target outside the plan must both be reported.
func TestBindingsNotesFollowTheSharedJudgements(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, nicBindingsFile, `{"version":1,"configuration_sha256":"abc","bindings":[`+
		`{"kind":"mgmt","name":"eth0","mac":"aa:bb:cc:dd:ee:ff"},`+
		`{"kind":"mgmt","name":"eth1","mac":"AA:BB:CC:DD:EE:FF"}]}`)

	duplicate := &env{
		root:        root,
		offlineRoot: true,
		haveBundle:  true,
		haveMachine: true,
		machine:     spec.MachineConfig{MgmtIfaces: []string{"eth0", "eth1"}},
	}
	notes := strings.Join(duplicate.itemBindings().Notes, "\n")
	if !strings.Contains(notes, "uses the same physical NIC") {
		t.Fatalf("a duplicated MAC must be reported by the shared review judgement: %q", notes)
	}

	offPlan := &env{
		root:        root,
		offlineRoot: true,
		haveBundle:  true,
		haveMachine: true,
		machine:     spec.MachineConfig{MgmtIfaces: []string{"eth9"}},
	}
	item := offPlan.itemBindings()
	notes = strings.Join(item.Notes, "\n")
	if !strings.Contains(notes, "saved target mgmt/eth0 is not part of the current plan") {
		t.Fatalf("a target outside the plan must be reported by the shared plan judgement: %q", notes)
	}
	if item.Summary["plan_match"] == "yes" {
		t.Fatalf("plan_match = %v, want anything but yes", item.Summary["plan_match"])
	}
}

// A planned owned path that cannot be read is undecidable rather than empty, so
// the item stays unknown and carries the read error the shared reader returns.
func TestNetworkOwnershipPlannedPathReadFailureStaysUnknown(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, networkManifestPath, `{"version":1,"files":{},"roles":{}}`)

	b := spec.Bundle{}
	b.Platform.NetworkBackend = "netplan"
	e := &env{
		root:        root,
		offlineRoot: true,
		haveBundle:  true,
		haveMachine: true,
		bundle:      b,
		machine:     spec.MachineConfig{RDMA: []spec.RDMAConfig{{Name: "eth1"}}},
	}

	item := e.itemNetworkOwnership()
	if item.Blocking != BlockingUnknown {
		t.Fatalf("blocking = %q, want unknown", item.Blocking)
	}
	notes := strings.Join(item.Notes, "\n")
	if !strings.Contains(notes, "the planned file set could not be computed: ") {
		t.Fatalf("the planned read failure must be reported: %q", notes)
	}
	if strings.Contains(notes, "cannot read planned target") {
		t.Fatalf("the shared reader returns the raw read error, not the old formatted wording: %q", notes)
	}
}

// The journal counts classify a pid through the shared process judgement.
func TestTmpJournalCountsUseTheSharedProcessJudgement(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, tempJournalFile,
		strconv.Itoa(os.Getpid())+"\t/tmp/envinit-test-artifact\nnot-a-pid\t/tmp/other\n")

	report := collectAt(t, root, Options{})
	item := itemByName(t, report, "tmp-journal")
	for key, want := range map[string]int{
		"entries":     2,
		"owner_alive": 1,
		"owner_gone":  0,
		"malformed":   1,
	} {
		if got := item.Summary[key]; got != want {
			t.Fatalf("summary[%q] = %v, want %d", key, got, want)
		}
	}
}

// ------------------------------------------- converged topology preflight ----

// topologyPreflightEnv builds an env whose previous topology comes from a
// recorded transaction and whose sysfs view is written below root: the recorded
// rdma0 link currently lives on eth9, and with withMaster it is enslaved to
// bond0.
func topologyPreflightEnv(t *testing.T, root string, oldBackend string, withMaster bool) *env {
	t.Helper()
	writeState(t, root, networkTxFile, `{"version":1,"fingerprint":"fp","phase":"prepared","old":{"version":1,"topology":{"backend":"`+
		oldBackend+`","links":[`+
		`{"name":"mgmt0","role":"mgmt","mac":"aa:bb:cc:dd:ee:01"},`+
		`{"name":"rdma0","role":"rdma","mac":"aa:bb:cc:dd:ee:02"}]}},"writes":{},"retired":{}}`)
	writeState(t, root, "/sys/class/net/eth9/address", "aa:bb:cc:dd:ee:02\n")
	if withMaster {
		if err := os.Symlink("../bond0", filepath.Join(root, "sys", "class", "net", "eth9", "master")); err != nil {
			t.Fatalf("symlink master: %v", err)
		}
	}

	applyNow := true
	configureMgmt := false
	return &env{
		root:        root,
		offlineRoot: true,
		bundle: spec.Bundle{
			Defaults: spec.Defaults{
				ApplyNetworkImmediately:    &applyNow,
				ConfigureManagementNetwork: &configureMgmt,
			},
			Platform: spec.PlatformConfig{NetworkBackend: "network"},
		},
		haveBundle:  true,
		machine:     spec.MachineConfig{RDMA: []spec.RDMAConfig{{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"}}},
		haveMachine: true,
		fpNetworkTx: "fp",
	}
}

const topologyGateTemplatePrefix = "apply 的报错模板（status 未代入参数）："

// The shared comparison returns on the first gate that fires, so status reports
// exactly one finding even when a later gate would fire too.
func TestTopologyPreflightReportsOnlyTheFirstViolation(t *testing.T) {
	// The same fixture without a backend switch makes the external-master gate
	// the first one to fire, which proves the fixture does make it fire.
	withoutSwitch := topologyPreflightEnv(t, t.TempDir(), "network", true)
	findings, _ := withoutSwitch.approximateTopologyPreflight()
	if len(findings) != 1 || findings["topology-external-master"] != "interface eth9 has external master bond0" {
		t.Fatalf("external-master-only findings = %v", findings)
	}

	// With a backend switch both gates are true of this machine; apply returns
	// on the first one, and so does status.
	e := topologyPreflightEnv(t, t.TempDir(), "networkmanager", true)
	findings, _ = e.approximateTopologyPreflight()
	if len(findings) != 1 {
		t.Fatalf("findings = %v, want exactly one", findings)
	}
	if got := findings["topology-backend-switch"]; got != "cannot switch network backend while preserving management network" {
		t.Fatalf("first finding = %q", got)
	}
	if _, ok := findings["topology-external-master"]; ok {
		t.Fatalf("the second gate must not be reported: %v", findings)
	}

	gates := e.topologyGates()
	for _, gate := range gates {
		if gate.ID == "topology-backend-switch" {
			if gate.Message != "cannot switch network backend while preserving management network" {
				t.Fatalf("backend-switch message = %q", gate.Message)
			}
			continue
		}
		if !strings.HasPrefix(gate.Message, topologyGateTemplatePrefix) {
			t.Fatalf("gate %q must keep apply's bare template, got %q", gate.ID, gate.Message)
		}
	}
}

// Under --root there is no inspected-machine address to read, so the read-only
// query is refused and the shared comparison aborts. Status must report that it
// cannot decide instead of finding nothing.
func TestTopologyPreflightReportsUnknownWhenTheLiveQueryIsRefused(t *testing.T) {
	e := topologyPreflightEnv(t, t.TempDir(), "network", false)

	findings, note := e.approximateTopologyPreflight()
	if len(findings) != 0 {
		t.Fatalf("findings = %v, want none: the comparison aborted", findings)
	}
	if !strings.Contains(note, "ip -j -4 address show dev eth9") || !strings.Contains(note, "refusing") {
		t.Fatalf("note must explain the refused live query, got %q", note)
	}

	for _, gate := range e.topologyGates() {
		if !strings.HasPrefix(gate.Message, topologyGateTemplatePrefix) {
			t.Fatalf("gate %q must not claim a finding, got %q", gate.ID, gate.Message)
		}
		if gate.Blocking != BlockingUnknown {
			t.Fatalf("gate %q blocking = %q, want unknown", gate.ID, gate.Blocking)
		}
		if !strings.Contains(gate.ApproximationNote, approximationLabel) {
			t.Fatalf("gate %q must still carry the approximation label", gate.ID)
		}
	}
}

// A recorded transaction that belongs to another configuration is refused by
// apply, so status cannot compare against it either.
func TestTopologyPreflightRefusesATransactionFromAnotherConfiguration(t *testing.T) {
	root := t.TempDir()
	e := topologyPreflightEnv(t, root, "network", false)
	writeState(t, root, networkTxFile, `{"version":1,"fingerprint":"other","phase":"prepared","old":{"version":1,"topology":{"backend":"network","links":[]}},"writes":{},"retired":{}}`)

	findings, note := e.approximateTopologyPreflight()
	if len(findings) != 0 {
		t.Fatalf("findings = %v, want none", findings)
	}
	if !strings.Contains(note, "unfinished network transaction has a different configuration") {
		t.Fatalf("note = %q", note)
	}
}

func TestApproximationLabelNamesTheActualStateSource(t *testing.T) {
	if strings.Contains(approximationLabel, "近似，非 apply 的实际判定") {
		t.Fatalf("the label still claims the comparison itself is a copy: %q", approximationLabel)
	}
	for _, want := range []string{"共用", "不探测", "来源不同", "不等于 apply"} {
		if !strings.Contains(approximationLabel, want) {
			t.Fatalf("label %q must contain %q", approximationLabel, want)
		}
	}
}

// --------------------------------------------- converged sysctl judgements ---

func TestSysctlOwnershipVersionAcceptsARecordWithoutTheVersionField(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, sysctlOwnerFile, `{"entries":{}}`)
	e, err := newEnv(Options{Root: root}, root, io.Discard)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}

	gate := e.gateSysctlOwnershipVersion()
	if gate.Blocking != BlockingNo {
		t.Fatalf("blocking = %q, want no: apply decodes into a record seeded with version 1", gate.Blocking)
	}

	writeState(t, root, sysctlOwnerFile, `{"version":2,"entries":{}}`)
	gate = e.gateSysctlOwnershipVersion()
	if gate.Blocking != BlockingYes {
		t.Fatalf("blocking = %q, want yes", gate.Blocking)
	}
	if gate.Message != "unsupported sysctl ownership version 2" {
		t.Fatalf("message = %q", gate.Message)
	}
}

func TestSysctlOwnedEditsTreatsAMissingConfAsEmpty(t *testing.T) {
	root := t.TempDir()
	writeState(t, root, sysctlOwnerFile, `{"version":1,"entries":{"net.ipv4.ip_forward":{"value":"1"}}}`)
	e, err := newEnv(Options{Root: root}, root, io.Discard)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}

	gate := e.gateSysctlOwnedEdits()
	if gate.Blocking != BlockingNo {
		t.Fatalf("blocking = %q, want no: apply treats a missing configuration as empty", gate.Blocking)
	}

	writeState(t, root, sysctlConfFile, "net.ipv4.ip_forward = 0\n")
	gate = e.gateSysctlOwnedEdits()
	if gate.Blocking != BlockingYes {
		t.Fatalf("blocking = %q, want yes", gate.Blocking)
	}
	if gate.Message != "owned sysctl net.ipv4.ip_forward has external edits" {
		t.Fatalf("message = %q", gate.Message)
	}
}
