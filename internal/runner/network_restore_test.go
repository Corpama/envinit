package runner

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"envinit/internal/spec"
)

func restoreApp(t *testing.T) *App {
	t.Helper()
	return &App{Root: t.TempDir(), Output: io.Discard, Bundle: spec.Bundle{Defaults: spec.Defaults{RDMAMode: spec.RDMAModeOff}}}
}

func TestRestoreSuspendedNetworkFilesRestoresScriptsAndClearsMarker(t *testing.T) {
	a := restoreApp(t)
	script := a.routeScriptPath("xgbe1")
	if err := atomicWriteFile(a.targetPath(script), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(a.targetPath(networkChangingSentinel), []byte("network apply\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tx := networkTransaction{Version: 1, RestoreFiles: map[string]string{script: "#!/bin/sh\nip route add original\n"}}
	if err := a.writeNetworkState(networkTransactionFile, tx); err != nil {
		t.Fatal(err)
	}
	if err := a.restoreSuspendedNetworkFiles(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(a.targetPath(script))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "ip route add original") {
		t.Fatalf("route replay script was not restored: %q", data)
	}
	if a.pathExists(networkChangingSentinel) {
		t.Fatal("in-progress marker survived the restore")
	}
	if a.pathExists(networkRestoreTodoFile) {
		t.Fatal("pending-work record written for a successful restore")
	}
}

func TestStartupRecoveryRestoresAndReportsPendingWork(t *testing.T) {
	a := restoreApp(t)
	if err := atomicWriteFile(a.targetPath(networkChangingSentinel), []byte("network apply\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverInterruptedNetworkChange(); err != nil {
		t.Fatal(err)
	}
	if a.pathExists(networkChangingSentinel) {
		t.Fatal("startup recovery left the in-progress marker")
	}
}

func TestDeferredNetworkRecordIsAdoptedByTheNextTransaction(t *testing.T) {
	a := restoreApp(t)
	path := filepath.Join(netplanDir, "10-kunlun-xgbe1.yaml")
	content := []byte("network: {}\n")
	if err := atomicWriteFile(a.targetPath(path), content, 0o600); err != nil {
		t.Fatal(err)
	}
	record := deferredNetworkRecord{
		Version: 1,
		Files:   map[string]string{path: contentDigest(content)},
		Roles:   map[string]string{path: "rdma"},
	}
	if err := a.writeNetworkState(networkDeferredFile, record); err != nil {
		t.Fatal(err)
	}
	disabled := false
	a.Bundle.Defaults.ApplyNetworkImmediately = &disabled
	if err := a.beginNetworkTransaction(); err != nil {
		t.Fatalf("deferred ownership was not adopted: %v", err)
	}
	if a.networkTransaction.Old.Files[path] != contentDigest(content) {
		t.Fatalf("deferred file ownership lost: %#v", a.networkTransaction.Old.Files)
	}
}

func TestRollbackTimerRefusesToChangeNetworkWithoutSystemdRun(t *testing.T) {
	a := restoreApp(t)
	enabled := true
	a.Bundle.Defaults.ApplyNetworkImmediately = &enabled
	a.networkTransaction = &networkTransaction{Version: 1}
	t.Setenv("PATH", t.TempDir())
	if err := a.startNetworkRollbackTimer(); err == nil {
		t.Fatal("network change was allowed without an automatic rollback")
	}
	if a.networkRollbackActive {
		t.Fatal("rollback reported as armed")
	}
}

func TestRollbackSnapshotCapturesFilesLinksAndRoutes(t *testing.T) {
	a := restoreApp(t)
	enabled := true
	a.Bundle.Defaults.ApplyNetworkImmediately = &enabled
	path := filepath.Join(netplanDir, "10-kunlun-xgbe1.yaml")
	if err := atomicWriteFile(a.targetPath(path), []byte("network: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.networkTransaction = &networkTransaction{
		Version: 1,
		Old: networkManifest{
			Files:    map[string]string{path: contentDigest([]byte("network: {}\n"))},
			Topology: networkTopology{Links: []ownedNetworkLink{{Name: "xgbe1", Role: "rdma", MAC: "aa:bb:cc:dd:ee:01", Address: "40.1.1.11/24"}}},
			Runtime:  map[string]ownedRouteObject{"k": {Device: "xgbe1", IP: "40.1.1.11", Gateway: "40.1.1.254", RouteCIDR: "40.1.1.0/24", Table: 101, Priority: 32761}},
		},
	}
	snapshot, err := a.captureNetworkRollbackSnapshot(300)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range snapshot.Files {
		if item.Path == path {
			found = item.Existed
		}
	}
	if !found {
		t.Fatalf("existing managed file was not captured: %+v", snapshot.Files)
	}
	if len(snapshot.Links) != 1 || len(snapshot.Routes) != 1 {
		t.Fatalf("topology was not captured: %+v", snapshot)
	}
	script := renderNetworkRollbackScript("/var/lib/envinit/network-rollback", snapshot)
	for _, want := range []string{
		"cp -p",
		"ip address add '40.1.1.11/24'",
		"ip route replace default via '40.1.1.254' dev 'xgbe1' table 101",
		"netplan apply",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("rollback script is missing %q:\n%s", want, script)
		}
	}
}

func TestNetworkRollbackSecondsBounds(t *testing.T) {
	b := spec.Bundle{Defaults: spec.Defaults{BackupRoot: "/var/lib/envinit/backups", RDMAMode: spec.RDMAModeOff}}
	if got := b.Defaults.EffectiveNetworkRollbackSeconds(); got != 300 {
		t.Fatalf("default rollback delay = %d", got)
	}
	small := 5
	b.Defaults.NetworkRollbackSeconds = &small
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), "network_rollback_seconds") {
		t.Fatalf("out-of-range rollback delay was accepted: %v", err)
	}
}

func TestRestoreTodoIsWrittenWhenARestoreFails(t *testing.T) {
	a := restoreApp(t)
	// A directory in place of the marker cannot be removed, so the restore fails.
	if err := os.MkdirAll(a.targetPath(networkChangingSentinel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.targetPath(filepath.Join(networkChangingSentinel, "child")), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := a.restoreSuspendedNetworkFiles()
	if err == nil {
		t.Fatal("expected an incomplete restore")
	}
	data, readErr := os.ReadFile(a.targetPath(networkRestoreTodoFile))
	if readErr != nil {
		t.Fatalf("pending-work record was not written: %v", readErr)
	}
	var todo networkRestoreTodo
	if err := json.Unmarshal(data, &todo); err != nil {
		t.Fatal(err)
	}
	if len(todo.Pending) == 0 {
		t.Fatalf("pending-work record has no items: %s", data)
	}
}

// An incomplete restore is exactly the interrupted-run case the in-progress
// marker exists to report, so the marker must survive it: clearing it anyway
// would claim the change finished while the transaction and the pending-work
// record still say otherwise.
func TestRestoreKeepsMarkerWhenASuspendedFileCannotBeWritten(t *testing.T) {
	a := restoreApp(t)
	script := a.routeScriptPath("xgbe1")
	// The parent directory of the restore target is a regular file, so the
	// write-back cannot succeed for any user.
	parent := filepath.Dir(script)
	if err := os.MkdirAll(a.targetPath(filepath.Dir(parent)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.targetPath(parent), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(a.targetPath(networkChangingSentinel), []byte("network apply\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tx := networkTransaction{Version: 1, RestoreFiles: map[string]string{script: "#!/bin/sh\nip route add original\n"}}
	if err := a.writeNetworkState(networkTransactionFile, tx); err != nil {
		t.Fatal(err)
	}

	if err := a.restoreSuspendedNetworkFiles(); err == nil {
		t.Fatal("expected an incomplete restore")
	}
	if !a.pathExists(networkChangingSentinel) {
		t.Fatal("the in-progress marker was cleared by an incomplete restore")
	}
	if !a.pathExists(networkRestoreTodoFile) {
		t.Fatal("the pending-work record was not written for an incomplete restore")
	}
	if !a.pathExists(networkTransactionFile) {
		t.Fatal("the transaction was removed by an incomplete restore")
	}
}
