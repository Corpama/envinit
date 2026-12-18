package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The recovery flag --rerun-recorded only means something for apply. plan is a
// read-only rehearsal that never reads apply progress or recorded operations,
// so accepting it there used to parse the flag and drop it silently. These
// tests pin the loud rejection.
//
// --abandon-network-change used to be the second apply-only recovery flag. It
// was removed together with the reset-state landing: its capability now lives
// in `env_init reset-state network-transaction`, which is not a plan/apply flag
// at all. TestPlanRecoveryRejectsRemovedAbandonNetworkChangeFlag pins that the
// flag is gone rather than silently accepted again.

// planRecoveryBundleJSON is the smallest bundle that passes bundle.Load and
// keeps management/RDMA planning out of the way, so a run reaches the flag
// checks without needing a real machine plan.
const planRecoveryBundleJSON = `{
  "platform": {
    "os_family": "kylin",
    "package_manager": "yum",
    "network_backend": "auto"
  },
  "defaults": {
    "configure_management_network": false,
    "rdma_mode": "off"
  }
}`

const planRecoveryInventoryCSV = "hostname\nplan-recovery-host\n"

// planRecoveryMissingPaths returns paths that do not exist. A run with these
// fails while loading the bundle, which is exactly what the "must not be
// rejected for this reason" cases want: they only assert that the failure is
// not the apply-only rejection, and they must never reach execution.
func planRecoveryMissingPaths(t *testing.T) (bundlePath, inventoryPath string) {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "missing-bundle.json"), filepath.Join(dir, "missing-inventory.csv")
}

// planRecoveryLoadablePaths writes a bundle and inventory that load cleanly, so
// a plan run gets past loadPlanningForExecution and reaches the flag checks.
func planRecoveryLoadablePaths(t *testing.T) (bundlePath, inventoryPath string) {
	t.Helper()
	dir := t.TempDir()
	bundlePath = filepath.Join(dir, "bundle.json")
	inventoryPath = filepath.Join(dir, "inventory.csv")
	if err := os.WriteFile(bundlePath, []byte(planRecoveryBundleJSON), 0o644); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	if err := os.WriteFile(inventoryPath, []byte(planRecoveryInventoryCSV), 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	return bundlePath, inventoryPath
}

func planRecoveryRunArgs(bundlePath, inventoryPath string, extra ...string) []string {
	args := []string{"--inventory", inventoryPath, "--bundle", bundlePath}
	return append(args, extra...)
}

func TestPlanRecoveryRejectsRerunRecordedUnderPlan(t *testing.T) {
	bundlePath, inventoryPath := planRecoveryMissingPaths(t)
	err := run(true, planRecoveryRunArgs(bundlePath, inventoryPath, "--rerun-recorded"))
	if err == nil {
		t.Fatal("expected plan --rerun-recorded to be rejected")
	}
	if !strings.Contains(err.Error(), "supported only by apply, not plan") {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(err.Error(), "--rerun-recorded") {
		t.Fatalf("error must name --rerun-recorded: %v", err)
	}
	if got := exitCode(err); got != exitConfigError {
		t.Fatalf("exit code = %d, want %d", got, exitConfigError)
	}
}

// The removed flag must fail as an undefined flag, not as a silently ignored
// one and not as an apply-only rejection: there is no apply-only path left for
// it, because the flag no longer exists in either mode.
func TestPlanRecoveryRejectsRemovedAbandonNetworkChangeFlag(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		name := "apply"
		if dryRun {
			name = "plan"
		}
		t.Run(name, func(t *testing.T) {
			bundlePath, inventoryPath := planRecoveryMissingPaths(t)
			err := run(dryRun, planRecoveryRunArgs(bundlePath, inventoryPath, "--abandon-network-change"))
			if err == nil {
				t.Fatal("expected --abandon-network-change to be rejected as an undefined flag")
			}
			if !strings.Contains(err.Error(), "not defined") {
				t.Fatalf("error must be an undefined-flag failure: %v", err)
			}
			if strings.Contains(err.Error(), "supported only by apply") {
				t.Fatalf("the removed flag must not be reported as apply-only: %v", err)
			}
			if got := exitCode(err); got != exitConfigError {
				t.Fatalf("exit code = %d, want %d", got, exitConfigError)
			}
		})
	}
}

func TestPlanRecoveryAcceptsPlanWithoutRecoveryFlags(t *testing.T) {
	bundlePath, inventoryPath := planRecoveryMissingPaths(t)
	err := run(true, planRecoveryRunArgs(bundlePath, inventoryPath))
	if err != nil && strings.Contains(err.Error(), "supported only by apply") {
		t.Fatalf("plan without recovery flags must not be rejected as apply-only: %v", err)
	}
}

func TestPlanRecoveryDoesNotRejectApplyRecoveryFlags(t *testing.T) {
	bundlePath, inventoryPath := planRecoveryMissingPaths(t)
	for _, flag := range []string{"--rerun-recorded"} {
		t.Run(flag, func(t *testing.T) {
			err := run(false, planRecoveryRunArgs(bundlePath, inventoryPath, flag))
			if err != nil && strings.Contains(err.Error(), "supported only by apply") {
				t.Fatalf("apply %s must not be rejected as apply-only: %v", flag, err)
			}
		})
	}
}

func TestPlanRecoveryKeepsRestartRejectionUnderPlan(t *testing.T) {
	bundlePath, inventoryPath := planRecoveryLoadablePaths(t)
	err := run(true, planRecoveryRunArgs(bundlePath, inventoryPath, "--restart"))
	if err == nil {
		t.Fatal("expected plan --restart to be rejected")
	}
	if !strings.Contains(err.Error(), "--restart is supported only by apply, not plan") {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := exitCode(err); got != exitConfigError {
		t.Fatalf("exit code = %d, want %d", got, exitConfigError)
	}
}
