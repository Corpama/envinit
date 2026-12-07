package checker

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Temporary check artifacts live in a dedicated directory under the envinit
// state root instead of the shared system temp directory: the check stages
// private key material, and an interrupted run must leave a predictable
// location that the next start can sweep.

// envinitStateRoot is the base for check-owned state.
const envinitStateRoot = "/var/lib/envinit"

func stateRootWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	probe, err := os.CreateTemp(dir, ".probe-")
	if err != nil {
		return false
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return true
}

// xcclStagingRoot returns a private directory for the XCCL staging area,
// falling back to the operator's home when the system location is not
// writable.
func xcclStagingRoot() string {
	base := filepath.Join(envinitStateRoot, "tmp", "xccl")
	if stateRootWritable(base) {
		return base
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		fallback := filepath.Join(home, ".envinit", "tmp", "xccl")
		if stateRootWritable(fallback) {
			return fallback
		}
	}
	return os.TempDir()
}

// sweepXCCLStaging removes staging directories left behind by a killed run.
// Directories owned by a live process are kept.
func sweepXCCLStaging(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "xccl-") {
			continue
		}
		if stagingOwnerAlive(entry.Name(), "xccl-") {
			continue
		}
		_ = os.RemoveAll(filepath.Join(base, entry.Name()))
	}
}

// stagingOwnerAlive reports whether the process that created the staging
// directory is still running.
func stagingOwnerAlive(name, prefix string) bool {
	rest := strings.TrimPrefix(name, prefix)
	pidText, _, found := strings.Cut(rest, "-")
	if !found {
		return false
	}
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	// A permission error means the process exists but belongs to another user.
	return errors.Is(err, syscall.EPERM)
}
