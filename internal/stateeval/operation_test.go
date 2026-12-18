package stateeval

import "testing"

func TestOperationOutcome(t *testing.T) {
	tests := []struct {
		name   string
		status string
		want   string
	}{
		{"current success", "success", OperationOutcomeSuccess},
		{"legacy verified", "verified", OperationOutcomeSuccess},
		{"legacy unverified", "unverified", OperationOutcomeSuccess},
		{"current failed", "failed", OperationOutcomeFailed},
		{"legacy unknown", "unknown", OperationOutcomeFailed},
		{"running is interrupted", "running", OperationOutcomeInterrupted},
		{"status is trimmed", "  success  ", OperationOutcomeSuccess},
		{"empty status", "", OperationOutcomeUnknown},
		{"whitespace status", "   ", OperationOutcomeUnknown},
		{"unrecognized status", "weird", OperationOutcomeUnknown},
		{"status comparison is case sensitive", "Success", OperationOutcomeUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := OperationOutcome(tc.status); got != tc.want {
				t.Fatalf("OperationOutcome(%q) = %q, want %q", tc.status, got, tc.want)
			}
		})
	}
}

// The decision reads the status field of a record and nothing else.
func TestOperationOutcomeReadsOnlyTheStatus(t *testing.T) {
	full := OperationState{
		Version:         1,
		ID:              "install-ofed",
		Fingerprint:     "abc",
		CompletionCheck: "ofed_info -s",
		Status:          "verified",
		Verification:    "failed",
		Error:           "boom",
		Attempts:        3,
	}
	if got := OperationOutcome(full.Status); got != OperationOutcomeSuccess {
		t.Fatalf("OperationOutcome = %q, want %q", got, OperationOutcomeSuccess)
	}
}
