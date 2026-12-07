package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

type executionLockHolder struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	Version   string    `json:"version,omitempty"`
	Stage     string    `json:"stage,omitempty"`
}

// The descriptor owns the lock; a crash releases it without deleting the inode.
func acquireExecutionLock(path string) (func(), error) {
	return acquireExecutionLockWithHolder(path, executionLockHolder{})
}

func acquireExecutionLockWithHolder(path string, holder executionLockHolder) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, fmt.Errorf("another envinit operation holds %s%s", path, describeLockHolder(path))
		}
		return nil, fmt.Errorf("cannot lock %s; the filesystem may not support flock: %w", path, err)
	}
	release := func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN); _ = f.Close() }
	if holder.PID != 0 {
		if err := writeLockHolder(f, holder); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

func writeLockHolder(f *os.File, holder executionLockHolder) error {
	if holder.StartedAt.IsZero() {
		holder.StartedAt = time.Now().UTC()
	}
	data, err := json.Marshal(holder)
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.WriteAt(append(data, '\n'), 0); err != nil {
		return err
	}
	return f.Sync()
}

// updateLockHolderStage records the running stage so a concurrent invocation can
// report what the lock owner is doing.
func updateLockHolderStage(path, stage string) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	var holder executionLockHolder
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &holder)
	}
	if holder.PID == 0 {
		return
	}
	holder.Stage = stage
	_ = writeLockHolder(f, holder)
}

func describeLockHolder(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var holder executionLockHolder
	if err := json.Unmarshal(data, &holder); err != nil || holder.PID == 0 {
		return ""
	}
	stage := holder.Stage
	if stage == "" {
		stage = "unknown stage"
	}
	return fmt.Sprintf(" (holder pid=%d stage=%s since=%s version=%s)",
		holder.PID, stage, holder.StartedAt.Format(time.RFC3339), holder.Version)
}
