package status

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Lock occupancy is decided without ever taking a lock.
//
// Taking `flock(LOCK_EX|LOCK_NB)` and releasing it would block a concurrent
// apply for the duration of the probe, and `LOCK_SH` conflicts with `LOCK_EX`
// just the same, so neither is acceptable for a read-only diagnostic. Instead
// /proc/locks is parsed and matched by device + inode.
//
// /proc/locks could not be verified on the development host (macOS), so the
// parser is defensive: any line it cannot understand is skipped rather than
// reported as "free", and an unreadable /proc/locks degrades to the pid
// heuristic, which is labelled as such in the output.

type lockHolder struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	Version   string    `json:"version,omitempty"`
	Stage     string    `json:"stage,omitempty"`
}

type lockState struct {
	Exists     bool   `json:"exists"`
	Held       string `json:"held"` // yes | no | unknown
	Method     string `json:"method"`
	Detail     string `json:"detail"`
	Holder     *lockHolder
	HolderText string
	Heuristic  bool
}

// procLockEntry is one parsed /proc/locks line.
type procLockEntry struct {
	kind    string // FLOCK | POSIX | OFDLCK | ...
	mode    string // WRITE | READ
	pid     int
	major   uint64
	minor   uint64
	inode   uint64
	blocked bool // a "-> " line: this process is waiting, it is not the holder
	parsed  bool
}

// parseProcLocks parses /proc/locks.
//
// The kernel prints one line per lock (fs/locks.c, lock_get_status):
//
//	<n>: <TYPE> <KIND> <MODE> <pid> <MAJOR:MINOR:INODE> <start> <end>
//
// MAJOR and MINOR are printed with %02x, i.e. hexadecimal, while INODE is
// printed with %lu, i.e. decimal; parsing the device in base 10 would silently
// miss every device number that contains a-f and mis-compare the rest. A
// blocked request is printed on its own line with a leading "-> ". A lock whose
// inode is gone prints no identity at all, so it can never be matched to a path
// and is dropped here. Every other line that does not match is dropped too,
// rather than being read as "free".
func parseProcLocks(data string) []procLockEntry {
	var out []procLockEntry
	scanner := bufio.NewScanner(strings.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if idx := strings.Index(line, ":"); idx >= 0 {
			line = strings.TrimSpace(line[idx+1:])
		}
		entry := procLockEntry{}
		if rest, ok := strings.CutPrefix(line, "->"); ok {
			entry.blocked = true
			line = strings.TrimSpace(rest)
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		entry.kind = fields[0]
		entry.mode = fields[2]
		pid, err := strconv.Atoi(fields[3])
		if err != nil {
			continue
		}
		entry.pid = pid
		if len(fields) < 5 {
			continue
		}
		parts := strings.Split(fields[4], ":")
		if len(parts) != 3 {
			continue
		}
		major, err1 := strconv.ParseUint(parts[0], 16, 64)
		minor, err2 := strconv.ParseUint(parts[1], 16, 64)
		inode, err3 := strconv.ParseUint(parts[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		entry.major, entry.minor, entry.inode = major, minor, inode
		entry.parsed = true
		out = append(out, entry)
	}
	return out
}

// writeFlockHolder returns the pid of the process that holds a granted WRITE
// FLOCK on the given identity. A blocked "-> " request is a waiter, never the
// holder: the granted line for the same inode is printed separately.
func writeFlockHolder(entries []procLockEntry, major, minor, inode uint64) (int, bool) {
	for _, entry := range entries {
		if !entry.parsed || entry.blocked {
			continue
		}
		if entry.kind != "FLOCK" || entry.mode != "WRITE" {
			continue
		}
		if entry.major == major && entry.minor == minor && entry.inode == inode {
			return entry.pid, true
		}
	}
	return 0, false
}

// fileIdentity returns the device major/minor and inode of a path.
func fileIdentity(path string) (major, minor, inode uint64, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, fmt.Errorf("stat %s: unsupported file info", path)
	}
	dev := uint64(stat.Dev)
	return uint64(unix.Major(dev)), uint64(unix.Minor(dev)), uint64(stat.Ino), nil
}

// procLocksHeld reports whether /proc/locks records a WRITE FLOCK on path.
func procLocksHeld(path string) (held bool, pid int, available bool, err error) {
	data, readErr := os.ReadFile("/proc/locks")
	if readErr != nil {
		return false, 0, false, readErr
	}
	major, minor, inode, idErr := fileIdentity(path)
	if idErr != nil {
		return false, 0, true, idErr
	}
	pid, held = writeFlockHolder(parseProcLocks(string(data)), major, minor, inode)
	return held, pid, true, nil
}

// processAlive replicates internal/runner/temp_journal.go:122-132. It only
// sends signal 0, which never delivers anything.
func processAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

func (e *env) readLockHolder(systemPath string) (*lockHolder, string) {
	data, err := os.ReadFile(e.path(systemPath))
	if err != nil {
		return nil, ""
	}
	var holder lockHolder
	if err := json.Unmarshal(data, &holder); err != nil || holder.PID == 0 {
		return nil, ""
	}
	stage := holder.Stage
	if stage == "" {
		stage = "unknown stage"
	}
	text := fmt.Sprintf(" (holder pid=%d stage=%s since=%s version=%s)",
		holder.PID, stage, holder.StartedAt.Format(time.RFC3339), holder.Version)
	return &holder, text
}

// observeLock decides occupancy for one lock path without acquiring anything.
func (e *env) observeLock(systemPath string) lockState {
	state := lockState{Method: "none", Held: BlockingUnknown}
	path := e.path(systemPath)

	exists, _, _, statErr := e.statFile(systemPath)
	state.Exists = exists && statErr == nil
	if statErr != nil {
		state.Detail = "stat failed: " + statErr.Error()
	}
	holder, holderText := e.readLockHolder(systemPath)
	state.Holder = holder
	state.HolderText = holderText

	if e.offlineRoot {
		state.Method = "skipped"
		state.Detail = "--root is not the live filesystem; /proc/locks matches this host's inodes, so occupancy is not determined"
		return state
	}
	if !state.Exists {
		// No inode to match: nothing can hold the lock, and apply would create
		// the file itself.
		state.Method = "stat"
		state.Held = BlockingNo
		state.Detail = "lock file absent; nothing holds it"
		return state
	}

	held, pid, available, err := procLocksHeld(path)
	switch {
	case err != nil && !available:
		// /proc/locks unreadable: fall back to the pid heuristic.
		state.Method = "heuristic"
		state.Heuristic = true
		if holder == nil {
			state.Held = BlockingUnknown
			state.Detail = "/proc/locks is unavailable and the lock file carries no holder record; occupancy not determined (heuristic)"
			return state
		}
		if processAlive(holder.PID) {
			state.Held = BlockingYes
			state.Detail = fmt.Sprintf("heuristic: holder pid=%d is alive (no /proc/locks); this is not authoritative", holder.PID)
		} else {
			state.Held = BlockingNo
			state.Detail = fmt.Sprintf("heuristic: recorded holder pid=%d is gone (no /proc/locks); this is not authoritative", holder.PID)
		}
		return state
	case err != nil:
		state.Method = "proc-locks"
		state.Held = BlockingUnknown
		state.Detail = "cannot match " + systemPath + " in /proc/locks: " + err.Error()
		return state
	case !available:
		state.Method = "skipped"
		state.Held = BlockingUnknown
		state.Detail = "/proc/locks is unavailable"
		return state
	}

	state.Method = "proc-locks"
	if held {
		state.Held = BlockingYes
		state.Detail = fmt.Sprintf("/proc/locks records a WRITE FLOCK on this inode (pid=%d)", pid)
	} else {
		state.Held = BlockingNo
		state.Detail = "/proc/locks records no WRITE FLOCK on this inode"
	}
	return state
}
