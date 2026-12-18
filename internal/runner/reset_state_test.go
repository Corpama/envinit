package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// --------------------------------------------------------------- fixtures ---

// resetStateTestEnv builds an environment whose root is a temporary directory,
// so no test ever touches the live system. The lock primitive is the real one
// on purpose: acquiring it creates a file, which is exactly what the --dry-run
// test needs to be able to detect.
func resetStateTestEnv(t *testing.T) (resetStateEnv, string) {
	t.Helper()
	root := t.TempDir()
	env := resetStateEnv{
		root:         root,
		geteuid:      func() int { return 0 },
		lockPath:     filepath.Join(root, "var/lib/envinit/apply.lock"),
		acquireLock:  acquireExecutionLock,
		describeLock: describeLockHolder,
		workerAlive:  func() (bool, string) { return false, "inactive" },
		timerActive:  func() (bool, string) { return true, "active" },
		stopTimer:    func() error { return nil },
	}
	return env, root
}

func runResetStateForTest(env resetStateEnv, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runResetState(args, &stdout, &stderr, env)
	return code, stdout.String(), stderr.String()
}

func resetStatePathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func writeResetStateFile(t *testing.T, root, systemPath, content string) {
	t.Helper()
	target := resolveTargetPath(root, systemPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// seedResetStateFixture creates every file the 17 targets can clear, plus one
// artifact that must survive (tmp-journal artifacts and non-JSON files in the
// operations directory).
func seedResetStateFixture(t *testing.T, root string) {
	t.Helper()

	writeResetStateFile(t, root, applyProgressFile, `{"version":1,"host_id":"host-a","configuration_sha256":"deadbeefdeadbeef","completed_stages":["hostname","network"],"current_stage":"sysctl","status":"running","resolved_nics":["xgbe1"],"updated_at":"2026-01-02T03:04:05Z"}`)
	writeResetStateFile(t, root, filepath.Join(operationsDir, "vendor-install.json"), `{"version":1,"id":"vendor-install","fingerprint":"abc","status":"success","updated_at":"2026-01-02T03:04:05Z"}`)
	writeResetStateFile(t, root, filepath.Join(operationsDir, "keep-me.txt"), "not an operation record\n")
	writeResetStateFile(t, root, probeRecoveryFile, `{"version":1,"interface":"xgbe1","mac":"aa:bb:cc:dd:ee:ff","restore_down":true}`)
	writeResetStateFile(t, root, networkManifestFile, `{"version":2,"files":{"/etc/netplan/00-kunlun-xgbe1.yaml":"d1"},"roles":{"/etc/netplan/00-kunlun-xgbe1.yaml":"rdma"},"runtime":{}}`)
	writeResetStateFile(t, root, networkDeferredFile, `{"version":1,"fingerprint":"fp","completed_at":"2026-01-02T03:04:05Z","files":{},"roles":{},"runtime":{}}`)
	writeResetStateFile(t, root, resetStateBindingsFile, `{"version":1,"configuration_sha256":"fp","bindings":[]}`)
	writeResetStateFile(t, root, kernelBuildStateFile, `{"version":1,"fingerprint":"fp"}`)
	writeResetStateFile(t, root, sysctlTransactionFile, `{"version":1,"desired_digest":"dd","before":"","content":"","old":{"version":1,"entries":{}},"next":{"version":1,"entries":{}}}`)
	writeResetStateFile(t, root, sysctlOwnershipFile, `{"version":1,"entries":{"net.ipv4.ip_forward":{"value":"1","original_runtime":"0"}},"unowned":{}}`)
	writeResetStateFile(t, root, resetStatePostBootFile, "physical-fingerprint\n")
	writeResetStateFile(t, root, mstSelectionFile, `{"schema_version":1,"rdma_interfaces":["xgbe1"],"mlxconfig_devices":[]}`)
	writeResetStateFile(t, root, rdmaSelectedFile, "xgbe1\nxgbe2\n")
	writeResetStateFile(t, root, tempJournalFile, "1234\t/etc/.envinit-atomic-abc\n")
	writeResetStateFile(t, root, "/etc/.envinit-atomic-abc", "leftover artifact\n")

	writeResetStateFile(t, root, filepath.Join(networkRollbackDirPath, networkRollbackState), `{"version":1}`)
	writeResetStateFile(t, root, filepath.Join(networkRollbackDirPath, networkRollbackScript), "#!/bin/sh\n")
	writeResetStateFile(t, root, filepath.Join(networkRollbackDirPath, "files", "netplan.yaml"), "captured\n")

	writeResetStateFile(t, root, networkWorkerRequest, `{"version":1}`)
	writeResetStateFile(t, root, networkWorkerResult, `{"version":1}`)
	writeResetStateFile(t, root, networkWorkerLog, "worker log\n")

	writeResetStateFile(t, root, networkChangingSentinel, "network apply\n")
	writeResetStateFile(t, root, networkRestoreTodoFile, `{"version":1,"pending":["stale"]}`)
	writeResetStateFile(t, root, networkTransactionFile, `{"version":1,"fingerprint":"fp","phase":"retired","writes":{},"retired":{},"restore_files":{"/usr/local/sbin/kunlun-config_rt_xgbe1.sh":"#!/bin/sh\nip route add original\n"}}`)
}

// ------------------------------------------------------------- tree snapshot ---

type resetStateFileState struct {
	Mode string
	Size int64
	Hash string
}

func snapshotResetStateTree(t *testing.T, root string) map[string]resetStateFileState {
	t.Helper()
	out := map[string]resetStateFileState{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		state := resetStateFileState{Mode: info.Mode().String(), Size: info.Size()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			link, linkErr := os.Readlink(path)
			if linkErr != nil {
				return linkErr
			}
			state.Hash = "link:" + link
		case info.Mode().IsRegular():
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			sum := sha256.Sum256(data)
			state.Hash = hex.EncodeToString(sum[:])
		}
		out[rel] = state
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return out
}

func diffResetStateTrees(before, after map[string]resetStateFileState) []string {
	var diffs []string
	for path, state := range before {
		current, ok := after[path]
		if !ok {
			diffs = append(diffs, "removed: "+path)
			continue
		}
		if current != state {
			diffs = append(diffs, "changed: "+path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			diffs = append(diffs, "created: "+path)
		}
	}
	sort.Strings(diffs)
	return diffs
}

// ------------------------------------------------------------------- tests ---

func TestResetStateTargetNamesAreTheAgreedContract(t *testing.T) {
	want := []string{
		"bindings",
		"kernel-boot",
		"mst",
		"network-deferred",
		"network-ownership",
		"network-transaction",
		"network-worker",
		"operations",
		"post-boot",
		"probe",
		"progress",
		"rollback-snapshot",
		"rollback-timer",
		"selected-interfaces",
		"sysctl-ownership",
		"sysctl-transaction",
		"tmp-journal",
	}
	got := resetStateTargetNames()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("target registry drifted from the agreed contract:\n got: %v\nwant: %v", got, want)
	}
	if len(got) != 17 {
		t.Fatalf("expected 17 targets, got %d", len(got))
	}
}

// The load-bearing read-only guarantee: --dry-run must not create, modify or
// delete a single byte, and must not even create the apply lock.
func TestResetStateDryRunWritesAndDeletesNothing(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)

	stopped := false
	env.stopTimer = func() error { stopped = true; return nil }

	before := snapshotResetStateTree(t, root)

	targets := strings.Join(resetStateTargetNames(), ",")
	code, stdout, stderr := runResetStateForTest(env, targets, "--dry-run")
	if code != resetStateExitOK {
		t.Fatalf("dry-run exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitOK, stdout, stderr)
	}

	after := snapshotResetStateTree(t, root)
	if diffs := diffResetStateTrees(before, after); len(diffs) > 0 {
		t.Fatalf("--dry-run modified the filesystem:\n%s", strings.Join(diffs, "\n"))
	}
	if stopped {
		t.Fatal("--dry-run stopped the rollback timer")
	}
	if _, err := os.Stat(env.lockPath); !os.IsNotExist(err) {
		t.Fatalf("--dry-run created the apply lock %s (stat err = %v)", env.lockPath, err)
	}
	if !strings.Contains(stdout, "dry-run: nothing was created, modified or removed") {
		t.Fatalf("dry-run did not print its closing guarantee:\n%s", stdout)
	}
	// The read-only path still has to describe what it would do.
	if !strings.Contains(stdout, "== network-transaction ==") {
		t.Fatalf("dry-run did not print the target plan:\n%s", stdout)
	}
	if !strings.Contains(stdout, "will restore: /usr/local/sbin/kunlun-config_rt_xgbe1.sh") {
		t.Fatalf("dry-run did not describe the write-back scope:\n%s", stdout)
	}
}

func TestResetStateDryRunIsAllowedWithoutRoot(t *testing.T) {
	env, _ := resetStateTestEnv(t)
	env.geteuid = func() int { return 1000 }
	code, _, stderr := runResetStateForTest(env, "progress", "--dry-run")
	if code != resetStateExitOK {
		t.Fatalf("unprivileged dry-run exit = %d, want %d\nstderr:\n%s", code, resetStateExitOK, stderr)
	}
}

func TestResetStateExecuteRequiresRoot(t *testing.T) {
	env, _ := resetStateTestEnv(t)
	env.geteuid = func() int { return 1000 }
	code, _, stderr := runResetStateForTest(env, "progress")
	if code != resetStateExitConfigError {
		t.Fatalf("unprivileged execute exit = %d, want %d\nstderr:\n%s", code, resetStateExitConfigError, stderr)
	}
	if !strings.Contains(stderr, "must be run as root") {
		t.Fatalf("missing root refusal:\n%s", stderr)
	}
}

func TestResetStateRejectsMissingAndUnknownTargets(t *testing.T) {
	env, _ := resetStateTestEnv(t)

	code, _, stderr := runResetStateForTest(env)
	if code != resetStateExitConfigError {
		t.Fatalf("missing target exit = %d, want %d", code, resetStateExitConfigError)
	}
	if !strings.Contains(stderr, "requires at least one target") {
		t.Fatalf("missing-target message absent:\n%s", stderr)
	}

	for _, name := range []string{"apply-lock", "routes-lock", "all", "network"} {
		code, _, stderr := runResetStateForTest(env, name)
		if code != resetStateExitConfigError {
			t.Fatalf("unknown target %q exit = %d, want %d", name, code, resetStateExitConfigError)
		}
		if !strings.Contains(stderr, "unknown target") {
			t.Fatalf("unknown-target message absent for %q:\n%s", name, stderr)
		}
	}
}

// There is no confirmation layer at all, so a --yes switch must not exist.
func TestResetStateHasNoConfirmationFlag(t *testing.T) {
	env, _ := resetStateTestEnv(t)
	for _, flagName := range []string{"--yes", "--force", "--confirm", "--interactive"} {
		code, _, stderr := runResetStateForTest(env, "progress", flagName)
		if code != resetStateExitConfigError {
			t.Fatalf("%s was accepted (exit %d); reset-state must have no confirmation flag", flagName, code)
		}
		if !strings.Contains(stderr, "flag provided but not defined") {
			t.Fatalf("unexpected error for %s:\n%s", flagName, stderr)
		}
	}
}

func TestResetStateFlagsMayFollowTargets(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)
	code, stdout, stderr := runResetStateForTest(env, "progress", "--dry-run")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitOK, stdout, stderr)
	}
}

func TestResetStateAcceptsSeparatorsAndDuplicates(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)
	code, stdout, stderr := runResetStateForTest(env, "progress,probe;bindings|progress")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitOK, stdout, stderr)
	}
	if got := strings.Count(stdout, "== progress =="); got != 1 {
		t.Fatalf("duplicate target was not collapsed (%d sections)", got)
	}
	if !strings.Contains(stdout, "summary: cleared=3 already-absent=0 failed=0") {
		t.Fatalf("unexpected summary:\n%s", stdout)
	}
}

func TestResetStateAlreadyAbsentIsSuccess(t *testing.T) {
	env, _ := resetStateTestEnv(t)
	code, stdout, stderr := runResetStateForTest(env, "progress", "mst")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, resetStateExitOK, stderr)
	}
	if !strings.Contains(stdout, "summary: cleared=0 already-absent=2 failed=0") {
		t.Fatalf("unexpected summary:\n%s", stdout)
	}
}

func TestResetStateRefusesWhileApplyLockIsHeld(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)

	release, err := acquireExecutionLockWithHolder(env.lockPath, executionLockHolder{PID: os.Getpid(), Version: "test", Stage: "network"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	code, _, stderr := runResetStateForTest(env, "progress")
	if code != resetStateExitManualIntervention {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, resetStateExitManualIntervention, stderr)
	}
	if !strings.Contains(stderr, "another envinit operation holds") {
		t.Fatalf("missing lock-holder refusal:\n%s", stderr)
	}
	if !resetStatePathExists(resolveTargetPath(root, applyProgressFile)) {
		t.Fatal("progress was cleared while the apply lock was held")
	}
}

func TestResetStateClearsEveryFileTarget(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)

	// Only the file-backed targets are asserted here; rollback-timer and
	// network-worker have dedicated tests.
	targets := []string{
		"progress", "operations", "probe", "network-ownership", "network-deferred",
		"bindings", "kernel-boot", "sysctl-transaction", "sysctl-ownership",
		"post-boot", "mst", "selected-interfaces", "rollback-snapshot", "tmp-journal",
	}
	code, stdout, stderr := runResetStateForTest(env, strings.Join(targets, ","))
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitOK, stdout, stderr)
	}
	if !strings.Contains(stdout, "summary: cleared=14 already-absent=0 failed=0") {
		t.Fatalf("unexpected summary:\n%s", stdout)
	}

	gone := []string{
		applyProgressFile, probeRecoveryFile, networkManifestFile, networkDeferredFile,
		resetStateBindingsFile, kernelBuildStateFile, sysctlTransactionFile,
		sysctlOwnershipFile, resetStatePostBootFile, mstSelectionFile,
		rdmaSelectedFile, tempJournalFile,
		filepath.Join(operationsDir, "vendor-install.json"),
		networkRollbackDirPath,
	}
	for _, path := range gone {
		if _, err := os.Stat(resolveTargetPath(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s survived reset-state (stat err = %v)", path, err)
		}
	}

	// tmp-journal clears the journal only: the artifacts it names stay behind.
	if !resetStatePathExists(resolveTargetPath(root, "/etc/.envinit-atomic-abc")) {
		t.Fatal("tmp-journal removed a temp artifact; sweeping belongs to sweepTempArtifacts")
	}
	// operations clears JSON records only.
	if !resetStatePathExists(resolveTargetPath(root, filepath.Join(operationsDir, "keep-me.txt"))) {
		t.Fatal("operations removed a non-JSON file")
	}
}

func TestResetStateSelectedInterfacesLeavesCompatSymlinkDangling(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)

	link := resolveTargetPath(root, "/etc/rdma/rdma_conf/selected_interfaces")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(resolveTargetPath(root, rdmaSelectedFile), link); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runResetStateForTest(env, "selected-interfaces")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, resetStateExitOK, stderr)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("the compat symlink was removed: %v", err)
	}
	if _, err := os.Stat(link); !os.IsNotExist(err) {
		t.Fatalf("the compat symlink still resolves; expected it to dangle (err = %v)", err)
	}
	if !strings.Contains(stderr, "悬空") {
		t.Fatalf("missing dangling-symlink warning:\n%s", stderr)
	}
}

func TestResetStateNetworkTransactionRestoresThenClears(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)

	code, stdout, stderr := runResetStateForTest(env, "network-transaction")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitOK, stdout, stderr)
	}

	script := resolveTargetPath(root, "/usr/local/sbin/kunlun-config_rt_xgbe1.sh")
	data, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "ip route add original") {
		t.Fatalf("tx.RestoreFiles was not written back: %q", data)
	}
	for _, path := range []string{networkTransactionFile, networkChangingSentinel, networkRestoreTodoFile} {
		if _, err := os.Stat(resolveTargetPath(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s survived (stat err = %v)", path, err)
		}
	}
}

func TestResetStateNetworkTransactionNoRestoreKeepsTheStub(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)

	script := resolveTargetPath(root, "/usr/local/sbin/kunlun-config_rt_xgbe1.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runResetStateForTest(env, "network-transaction", "--no-restore")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, resetStateExitOK, stderr)
	}
	data, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "#!/bin/sh\nexit 0\n" {
		t.Fatalf("--no-restore still wrote back: %q", data)
	}
	for _, path := range []string{networkTransactionFile, networkChangingSentinel, networkRestoreTodoFile} {
		if _, err := os.Stat(resolveTargetPath(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s survived (stat err = %v)", path, err)
		}
	}
}

// Hard constraint: tx.RestoreFiles is the only copy of the suspended scripts,
// so a failed write-back must leave network-transaction.json in place.
func TestResetStateNetworkTransactionKeepsTransactionWhenWriteBackFails(t *testing.T) {
	env, root := resetStateTestEnv(t)

	// Make the write-back impossible for every user, including root: the
	// parent directory of the restore target is a regular file.
	blocked := "/usr/local/sbin/kunlun-config_rt_xgbe1.sh"
	if err := os.MkdirAll(resolveTargetPath(root, "/usr/local"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resolveTargetPath(root, "/usr/local/sbin"), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	app := &App{Root: root, Output: io.Discard}
	tx := networkTransaction{
		Version:      1,
		Phase:        "retired",
		RestoreFiles: map[string]string{blocked: "#!/bin/sh\nip route add original\n"},
	}
	if err := app.writeNetworkState(networkTransactionFile, tx); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(app.targetPath(networkChangingSentinel), []byte("network apply\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	txPath := resolveTargetPath(root, networkTransactionFile)
	before, err := os.ReadFile(txPath)
	if err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runResetStateForTest(env, "network-transaction")
	if code != resetStateExitManualIntervention {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitManualIntervention, stdout, stderr)
	}

	after, err := os.ReadFile(txPath)
	if err != nil {
		t.Fatalf("%s was deleted after a failed write-back: %v", networkTransactionFile, err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("%s was modified after a failed write-back", networkTransactionFile)
	}
	if !resetStatePathExists(resolveTargetPath(root, networkRestoreTodoFile)) {
		t.Fatal("the pending-work record was not written after a failed write-back")
	}
	if !strings.Contains(stderr, "was kept so the restore can be retried") {
		t.Fatalf("missing keep-the-transaction explanation:\n%s", stderr)
	}
}

func TestResetStateNetworkWorkerRefusesWhileUnitRuns(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)
	env.workerAlive = func() (bool, string) { return true, "active" }

	code, stdout, stderr := runResetStateForTest(env, "network-worker", "progress")
	if code != resetStateExitManualIntervention {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitManualIntervention, stdout, stderr)
	}
	if !strings.Contains(stdout, "summary: cleared=1 already-absent=0 failed=1") {
		t.Fatalf("the other target was not still processed:\n%s", stdout)
	}
	for _, path := range []string{networkWorkerRequest, networkWorkerResult, networkWorkerLog} {
		if !resetStatePathExists(resolveTargetPath(root, path)) {
			t.Fatalf("%s was removed while the worker unit was running", path)
		}
	}
	if _, err := os.Stat(resolveTargetPath(root, applyProgressFile)); !os.IsNotExist(err) {
		t.Fatalf("progress was not cleared (stat err = %v)", err)
	}
}

func TestResetStateNetworkWorkerClearsWhenUnitIsDown(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)
	env.workerAlive = func() (bool, string) { return false, "inactive" }

	code, stdout, stderr := runResetStateForTest(env, "network-worker")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitOK, stdout, stderr)
	}
	for _, path := range []string{networkWorkerRequest, networkWorkerResult, networkWorkerLog} {
		if _, err := os.Stat(resolveTargetPath(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s survived (stat err = %v)", path, err)
		}
	}
}

func TestResetStateRollbackTimerStopsOnlyWhenArmed(t *testing.T) {
	env, _ := resetStateTestEnv(t)
	stopped := 0
	env.stopTimer = func() error { stopped++; return nil }

	env.timerActive = func() (bool, string) { return false, "inactive" }
	code, stdout, _ := runResetStateForTest(env, "rollback-timer")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d", code, resetStateExitOK)
	}
	if stopped != 0 {
		t.Fatalf("an inactive timer was stopped %d time(s)", stopped)
	}
	if !strings.Contains(stdout, "rollback-timer: already absent") {
		t.Fatalf("unexpected output:\n%s", stdout)
	}

	env.timerActive = func() (bool, string) { return true, "active" }
	code, stdout, _ = runResetStateForTest(env, "rollback-timer")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d", code, resetStateExitOK)
	}
	if stopped != 1 {
		t.Fatalf("the armed timer was stopped %d time(s), want 1", stopped)
	}
	if !strings.Contains(stdout, "rollback-timer: cleared") {
		t.Fatalf("unexpected output:\n%s", stdout)
	}
}

func TestResetStatePartialFailureReturnsFour(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)
	env.stopTimer = func() error { return errResetStateTestFailure }

	code, stdout, stderr := runResetStateForTest(env, "rollback-timer", "progress")
	if code != resetStateExitManualIntervention {
		t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, resetStateExitManualIntervention, stdout, stderr)
	}
	if !strings.Contains(stdout, "summary: cleared=1 already-absent=0 failed=1") {
		t.Fatalf("unexpected summary:\n%s", stdout)
	}
	if !strings.Contains(stderr, "failed: rollback-timer") {
		t.Fatalf("per-item failure was not reported:\n%s", stderr)
	}
	if _, err := os.Stat(resolveTargetPath(root, applyProgressFile)); !os.IsNotExist(err) {
		t.Fatalf("progress was not cleared despite the other target failing (stat err = %v)", err)
	}
}

func TestResetStateReportsCorruptStateWithoutFailing(t *testing.T) {
	env, root := resetStateTestEnv(t)
	writeResetStateFile(t, root, applyProgressFile, "{not json")

	code, stdout, stderr := runResetStateForTest(env, "progress")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, resetStateExitOK, stderr)
	}
	if !strings.Contains(stdout, "unparseable") {
		t.Fatalf("a corrupt state file was not reported:\n%s", stdout)
	}
	if _, err := os.Stat(resolveTargetPath(root, applyProgressFile)); !os.IsNotExist(err) {
		t.Fatalf("corrupt progress survived (stat err = %v)", err)
	}
}

func TestResetStateHighRiskTargetsWarnWithoutConfirming(t *testing.T) {
	env, _ := resetStateTestEnv(t)
	_, _, stderr := runResetStateForTest(env, "network-ownership", "sysctl-ownership", "--dry-run")
	for _, want := range []string{
		"DANGER:",
		"ATTENTION - IRREVERSIBLE:",
		"本命令不会等待确认，执行即生效",
	} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("high-risk warning text %q missing:\n%s", want, stderr)
		}
	}
}

func TestResetStateOptionalFlagsNeverChangeWhatIsCleared(t *testing.T) {
	env, root := resetStateTestEnv(t)
	seedResetStateFixture(t, root)

	code, stdout, stderr := runResetStateForTest(env, "progress",
		"--inventory", "/nonexistent/inventory.json",
		"--host", "some-host",
		"--sheet", "/nonexistent/sheet.csv",
		"--bundle", "/nonexistent/bundle.json")
	if code != resetStateExitOK {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, resetStateExitOK, stderr)
	}
	if !strings.Contains(stdout, "does not affect reset-state") {
		t.Fatalf("optional flags were not reported as inert:\n%s", stdout)
	}
	if !strings.Contains(stdout, "could not be read") {
		t.Fatalf("unreadable --bundle was not reported as inert:\n%s", stdout)
	}
	if _, err := os.Stat(resolveTargetPath(root, applyProgressFile)); !os.IsNotExist(err) {
		t.Fatalf("progress survived (stat err = %v)", err)
	}
}

var errResetStateTestFailure = &resetStateTestError{}

type resetStateTestError struct{}

func (*resetStateTestError) Error() string { return "injected failure" }
