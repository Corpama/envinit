package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"envinit/internal/spec"
)

// writeSavedNICBindings persists a confirmed binding state so fingerprintNICs()
// can observe it the way a real run would.
func writeSavedNICBindings(t *testing.T, root string, bindings []interfaceBinding) {
	t.Helper()
	path := resolveTargetPath(root, "/var/lib/envinit/nic-bindings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir binding dir: %v", err)
	}
	data, err := json.Marshal(bindingState{Version: 1, Bindings: bindings})
	if err != nil {
		t.Fatalf("encode bindings: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write bindings: %v", err)
	}
}

// A run with no confirmed bindings must not overwrite a saved fingerprint with
// an empty one: that would drop the mapping an earlier run recorded and let a
// later resume lose its NIC-change guard.
func TestSaveApplyProgressPreservesSavedNICsWhenUnavailable(t *testing.T) {
	root := t.TempDir()
	app := newProgressTestApp(root)

	saved := []string{"mgmt/eno1/aa:bb:cc:dd:ee:01/0000:20:00.0"}
	progress := applyProgress{
		Version:             applyProgressVersion,
		HostID:              "node-1",
		ConfigurationSHA256: "fingerprint",
		ResolvedNICs:        saved,
		CompletedStages:     []string{"hostname"},
	}

	// No confirmed bindings and no saved binding file: fingerprintNICs() is nil.
	if current := app.fingerprintNICs(); len(current) != 0 {
		t.Fatalf("test setup: expected no observable fingerprint, got %v", current)
	}
	if err := app.saveApplyProgress(progress); err != nil {
		t.Fatalf("save progress: %v", err)
	}

	got := readApplyProgressForTest(t, root)
	if len(got.ResolvedNICs) != len(saved) || got.ResolvedNICs[0] != saved[0] {
		t.Fatalf("an unavailable fingerprint must preserve the saved value, got %v want %v", got.ResolvedNICs, saved)
	}
}

// An observable fingerprint is still recorded, so a real mapping change is kept.
func TestSaveApplyProgressRecordsObservableNICs(t *testing.T) {
	root := t.TempDir()
	app := newProgressTestApp(root)
	writeSavedNICBindings(t, root, []interfaceBinding{
		{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
	})

	if current := app.fingerprintNICs(); len(current) == 0 {
		t.Fatal("test setup: expected an observable fingerprint from the saved bindings")
	}
	if err := app.saveApplyProgress(applyProgress{
		HostID:              "node-1",
		ConfigurationSHA256: "fingerprint",
		ResolvedNICs:        []string{"stale/value"},
	}); err != nil {
		t.Fatalf("save progress: %v", err)
	}

	got := readApplyProgressForTest(t, root)
	if len(got.ResolvedNICs) == 0 || got.ResolvedNICs[0] == "stale/value" {
		t.Fatalf("an observable fingerprint must replace the saved value, got %v", got.ResolvedNICs)
	}
}

// Split-stage resume: a saved fingerprint must not be discarded just because the
// resuming run cannot observe the mapping. The network stage always revalidates
// on resume, so an unverified fingerprint cannot skip NIC safety.
func TestLoadApplyProgressKeepsProgressWhenNICsUnobservable(t *testing.T) {
	root := t.TempDir()
	app := newProgressTestApp(root)
	fingerprint, err := app.applyConfigurationFingerprint()
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}

	saved := applyProgress{
		Version:             applyProgressVersion,
		HostID:              "node-1",
		ConfigurationSHA256: fingerprint,
		ResolvedNICs:        []string{"mgmt/eno1/aa:bb:cc:dd:ee:01/0000:20:00.0"},
		CompletedStages:     []string{"hostname", "software"},
	}
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatalf("encode saved progress: %v", err)
	}
	path := resolveTargetPath(root, applyProgressFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write saved progress: %v", err)
	}

	// No bindings observable in this run.
	if current := app.fingerprintNICs(); len(current) != 0 {
		t.Fatalf("test setup: expected no observable fingerprint, got %v", current)
	}
	progress, err := app.loadApplyProgress(fingerprint)
	if err != nil {
		t.Fatalf("load progress: %v", err)
	}
	if len(progress.CompletedStages) != 2 {
		t.Fatalf("an unobservable mapping must not discard saved progress, got completed=%v", progress.CompletedStages)
	}
}

// A real mapping change must still invalidate saved progress.
func TestLoadApplyProgressRejectsChangedNICMapping(t *testing.T) {
	root := t.TempDir()
	app := newProgressTestApp(root)
	fingerprint, err := app.applyConfigurationFingerprint()
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}

	saved := applyProgress{
		Version:             applyProgressVersion,
		HostID:              "node-1",
		ConfigurationSHA256: fingerprint,
		ResolvedNICs:        []string{"mgmt/eno1/aa:bb:cc:dd:ee:01/0000:20:00.0"},
		CompletedStages:     []string{"hostname", "software"},
	}
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatalf("encode saved progress: %v", err)
	}
	path := resolveTargetPath(root, applyProgressFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write saved progress: %v", err)
	}

	// A different observable mapping.
	writeSavedNICBindings(t, root, []interfaceBinding{
		{Kind: "mgmt", Name: "eno9", MAC: "aa:bb:cc:dd:ee:99"},
	})

	progress, err := app.loadApplyProgress(fingerprint)
	if err != nil {
		t.Fatalf("load progress: %v", err)
	}
	if len(progress.CompletedStages) != 0 {
		t.Fatalf("a changed NIC mapping must invalidate saved progress, got completed=%v", progress.CompletedStages)
	}
}

// The explicit-mode field must not be consulted for the gate.
func TestManagementInterfacesResolvedUsesStageGate(t *testing.T) {
	app := &App{
		Bundle:  spec.Bundle{},
		Machine: spec.MachineConfig{HostID: "node-1", MgmtIP: "10.0.0.2"},
		Stages:  map[string]bool{"sysctl": true},
	}
	if app.ManagementInterfacesResolved() {
		t.Fatal("sysctl-only run must not report management interfaces as resolved")
	}
	app.Stages = map[string]bool{"network": true}
	if !app.ManagementInterfacesResolved() {
		t.Fatal("network run must report management interfaces as resolved")
	}
	// An empty stage set means "everything", which includes network and udev.
	app.Stages = nil
	if !app.ManagementInterfacesResolved() {
		t.Fatal("an empty stage set must report management interfaces as resolved")
	}
}
