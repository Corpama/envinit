package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"envinit/internal/stateeval"
)

// A temporary artifact has to be created next to the file it will replace:
// renaming across filesystems is not atomic, so /etc and /usr/local/sbin are
// the only safe places for the staged copy. That also means a killed run leaves
// those artifacts behind in system directories, so every artifact is recorded
// in a journal before it is created and the next start sweeps what is left.

// tempArtifactPrefixes lists every temporary name envinit creates next to a
// live file. The sweep only removes entries that match one of them, so a
// foreign file in the same directory is never touched.
var tempArtifactPrefixes = []string{
	".envinit-atomic-",
	".envinit-move-",
	".envinit-dir-",
	".envinit-backup-",
	".envinit-old-",
	".apply-progress-",
}

var tempJournal struct {
	mu      sync.Mutex
	root    string
	enabled bool
}

// enableTempJournal starts recording temporary artifacts for a real run.
func enableTempJournal(root string) {
	tempJournal.mu.Lock()
	defer tempJournal.mu.Unlock()
	tempJournal.root = root
	tempJournal.enabled = true
}

// disableTempJournal stops recording, so previews and unit tests never write a
// journal into the live system.
func disableTempJournal() {
	tempJournal.mu.Lock()
	defer tempJournal.mu.Unlock()
	tempJournal.enabled = false
	tempJournal.root = ""
}

func tempJournalPath(root string) string {
	return resolveTargetPath(root, tempJournalFile)
}

// registerTempArtifact records a temporary path before it is created.
func registerTempArtifact(path string) {
	tempJournal.mu.Lock()
	defer tempJournal.mu.Unlock()
	if !tempJournal.enabled || strings.TrimSpace(path) == "" {
		return
	}
	journal := tempJournalPath(tempJournal.root)
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		return
	}
	file, err := os.OpenFile(journal, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%d\t%s\n", os.Getpid(), path)
}

func isTempArtifact(path string) bool {
	base := filepath.Base(path)
	for _, prefix := range tempArtifactPrefixes {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

// sweepTempArtifacts removes the temporary artifacts an interrupted run left
// behind. Artifacts owned by a process that is still alive are kept, so a
// concurrent operation is never disturbed.
func sweepTempArtifacts(root string) {
	journal := tempJournalPath(root)
	data, err := os.ReadFile(journal)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		pidText, path, found := strings.Cut(line, "\t")
		if !found {
			continue
		}
		path = strings.TrimSpace(path)
		if path == "" || seen[path] || !isTempArtifact(path) {
			continue
		}
		seen[path] = true
		pid, err := strconv.Atoi(strings.TrimSpace(pidText))
		if err == nil && pid > 0 && pid != os.Getpid() && processAlive(pid) {
			continue
		}
		_ = os.RemoveAll(path)
	}
	_ = os.Remove(journal)
}

// processAlive reports whether a pid still exists. A permission error means the
// process exists but belongs to another user, which must not be read as "dead":
// removing another user's temporary artifact would corrupt a live run.
func processAlive(pid int) bool {
	return stateeval.ProcessAlive(processSignalProbe{}, pid)
}

// processSignalProbe probes a pid with signal 0, which never delivers anything
// to the target. The judgement itself lives in internal/stateeval.
type processSignalProbe struct{}

var _ stateeval.ProcessProbe = processSignalProbe{}

func (processSignalProbe) SignalZero(pid int) stateeval.ProcessSignalResult {
	process, err := os.FindProcess(pid)
	if err != nil {
		return stateeval.ProcessSignalNoHandle
	}
	err = process.Signal(syscall.Signal(0))
	switch {
	case err == nil:
		return stateeval.ProcessSignalAccepted
	case errors.Is(err, syscall.EPERM):
		return stateeval.ProcessSignalPermissionDenied
	default:
		return stateeval.ProcessSignalFailed
	}
}
