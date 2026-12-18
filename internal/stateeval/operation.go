package stateeval

import "strings"

// Recorded operation statuses. Older state files used verified/unverified/
// unknown; they are mapped onto success/failed at read time, so no migration is
// required.
const (
	OperationStatusRunning = "running"
	OperationStatusSuccess = "success"
	OperationStatusFailed  = "failed"

	OperationOutcomeSuccess     = "success"
	OperationOutcomeFailed      = "failed"
	OperationOutcomeInterrupted = "interrupted"
	OperationOutcomeUnknown     = "unknown"
)

// OperationOutcome normalizes legacy and current statuses onto the three
// decisions the runner cares about: it succeeded, it failed, or it was
// interrupted. An unrecognized status is reported as unknown so the caller
// reruns instead of trusting a record it cannot interpret.
//
// It takes the status string rather than a whole OperationState: the status is
// the only field the decision reads, and both internal/runner (which has the
// decoded record) and internal/status (which reads records one field at a time)
// can supply it.
func OperationOutcome(status string) string {
	switch strings.TrimSpace(status) {
	case OperationStatusSuccess, "verified", "unverified":
		return OperationOutcomeSuccess
	case OperationStatusFailed, "unknown":
		return OperationOutcomeFailed
	case OperationStatusRunning:
		return OperationOutcomeInterrupted
	default:
		return OperationOutcomeUnknown
	}
}
