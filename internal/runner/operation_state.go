package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const operationsDir = "/var/lib/envinit/operations"

// Recorded statuses. Older state files used verified/unverified/unknown; they
// are mapped onto success/failed at read time, so no migration is required.
const (
	operationStatusRunning = "running"
	operationStatusSuccess = "success"
	operationStatusFailed  = "failed"

	operationOutcomeSuccess     = "success"
	operationOutcomeFailed      = "failed"
	operationOutcomeInterrupted = "interrupted"
	operationOutcomeUnknown     = "unknown"
)

type operationState struct {
	Version         int             `json:"version"`
	ID              string          `json:"id"`
	Fingerprint     string          `json:"fingerprint"`
	Input           json.RawMessage `json:"input,omitempty"`
	CompletionCheck string          `json:"completion_check,omitempty"`
	Status          string          `json:"status"`
	Verification    string          `json:"verification,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
	Error           string          `json:"error,omitempty"`
	Attempts        int             `json:"attempts,omitempty"`
	FirstSuccessAt  *time.Time      `json:"first_success_at,omitempty"`
}

// outcome normalizes legacy and current statuses onto the three decisions the
// runner cares about: it succeeded, it failed, or it was interrupted.
func (s operationState) outcome() string {
	switch strings.TrimSpace(s.Status) {
	case operationStatusSuccess, "verified", "unverified":
		return operationOutcomeSuccess
	case operationStatusFailed, "unknown":
		return operationOutcomeFailed
	case operationStatusRunning:
		return operationOutcomeInterrupted
	default:
		return operationOutcomeUnknown
	}
}

type recordedOperation struct {
	ID    string
	Input any
	// LogCheck is executed and its result printed, but it never participates in
	// the skip/rerun decision.
	LogCheck string
	// SkipHints are printed when a previously successful operation is skipped.
	SkipHints []string
	// AlwaysRun bypasses the record mechanism entirely.
	AlwaysRun bool
	// AuditOnly keeps writing records but never skips a previously successful
	// operation, because a live probe is the authority for that decision.
	AuditOnly bool
}

func (a *App) operationStatePath(id string) string {
	key := sha256.Sum256([]byte(id))
	return a.targetPath(filepath.Join(operationsDir, hex.EncodeToString(key[:])+".json"))
}

func (a *App) loadOperationState(path, id string) (operationState, error) {
	var state operationState
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return operationState{}, fmt.Errorf("operation %s has unreadable state: %w", id, err)
	}
	if state.Version != 1 || state.ID != id {
		return operationState{}, fmt.Errorf("operation %s state identity mismatch in %s", id, path)
	}
	return state, nil
}

// executeRecordedOp records non-idempotent operations so a rerun knows whether
// the last attempt succeeded, failed, or was interrupted. A successful record
// skips the operation; a failed or interrupted record reruns it.
func (a *App) executeRecordedOp(op recordedOperation, run func() error) error {
	if a.DryRun {
		a.logf("dry-run: recorded operation %s", op.ID)
		return run()
	}
	if op.AlwaysRun {
		a.logf("operation %s is configured to run on every apply", op.ID)
		return run()
	}
	data, err := json.Marshal(op.Input)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	path := a.operationStatePath(op.ID)
	previous, err := a.loadOperationState(path, op.ID)
	if err != nil {
		return err
	}
	previousOutcome := previous.outcome()

	if previousOutcome == operationOutcomeSuccess && !op.AuditOnly {
		if a.RerunRecorded {
			a.logf("operation %s succeeded earlier; --rerun-recorded forces a rerun", op.ID)
		} else {
			a.logf("operation %s already succeeded in an earlier run; skipping", op.ID)
			for _, hint := range op.SkipHints {
				a.logf("%s", hint)
			}
			a.logf("to run it again: add --rerun-recorded, or delete %s and rerun", path)
			a.logRecordedCheck(op.ID, op.LogCheck)
			return nil
		}
	}

	attempts := previous.Attempts + 1
	if previous.ID != "" && previousOutcome != operationOutcomeSuccess {
		switch previousOutcome {
		case operationOutcomeFailed:
			a.logf("operation %s failed in the last run; rerunning (attempt %d)", op.ID, attempts)
			if strings.TrimSpace(previous.Error) != "" {
				a.logf("last failure: %s", previous.Error)
			}
		case operationOutcomeInterrupted:
			a.logf("operation %s was interrupted in the last run; rerunning (attempt %d)", op.ID, attempts)
		default:
			a.logf("operation %s has an unrecognized status %q; rerunning (attempt %d)", op.ID, previous.Status, attempts)
		}
	}

	state := operationState{
		Version:         1,
		ID:              op.ID,
		Fingerprint:     hex.EncodeToString(sum[:]),
		Input:           append(json.RawMessage(nil), data...),
		CompletionCheck: op.LogCheck,
		Status:          operationStatusRunning,
		UpdatedAt:       time.Now().UTC(),
		Error:           previous.Error,
		Attempts:        attempts,
		FirstSuccessAt:  previous.FirstSuccessAt,
	}
	if err := saveOperationState(path, state); err != nil {
		return err
	}
	if err := run(); err != nil {
		if a.interrupted() {
			// A signal is not an operation failure: keep the record marked as
			// interrupted so the next run replays it.
			state.Status = operationStatusRunning
			state.Error = "interrupted: " + err.Error()
		} else {
			state.Status, state.Error = operationStatusFailed, err.Error()
		}
		if saveErr := saveOperationState(path, state); saveErr != nil {
			return fmt.Errorf("%w; saving operation state: %v", err, saveErr)
		}
		return err
	}
	state.Status = operationStatusSuccess
	if state.FirstSuccessAt == nil {
		now := time.Now().UTC()
		state.FirstSuccessAt = &now
	}
	if err := saveOperationState(path, state); err != nil {
		return err
	}
	a.logRecordedCheck(op.ID, op.LogCheck)
	return nil
}

// logRecordedCheck runs the configured completion check for information only.
// The decision is taken from the install command exit status alone.
func (a *App) logRecordedCheck(id, check string) {
	if strings.TrimSpace(check) == "" {
		return
	}
	if _, err := a.captureCmd("", nil, "bash", "-lc", check); err != nil {
		a.logf("note: the configured check for %s did not pass (%v); it is informational only and does not change the decision", id, err)
		return
	}
	a.logf("note: the configured check for %s passed (informational only)", id)
}

func (a *App) clearOperationStates() error {
	dir := a.targetPath(operationsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read operation records %s: %w", dir, err)
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove operation record %s: %w", entry.Name(), err)
		}
		removed++
	}
	if removed > 0 {
		a.logf("cleared %d recorded operation state file(s) because --restart was requested", removed)
	}
	return nil
}

func saveOperationState(path string, state operationState) error {
	state.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0o600)
}
