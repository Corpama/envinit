package checker

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSweepStagingKeepsLiveOwnersAndRemovesDeadOnes(t *testing.T) {
	base := t.TempDir()
	live := filepath.Join(base, fmt.Sprintf("check-report-%d-abc", os.Getpid()))
	dead := filepath.Join(base, "check-report-2147483646-abc")
	foreign := filepath.Join(base, "unrelated")
	for _, dir := range []string{live, dead, foreign} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	sweepCheckReportStaging(base)

	if _, err := os.Stat(live); err != nil {
		t.Fatalf("staging directory of a live process must be kept: %v", err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatalf("staging directory of a dead process must be removed, stat err=%v", err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("unrelated directory must not be touched: %v", err)
	}
}
