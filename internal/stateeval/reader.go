package stateeval

// This file defines the shared vocabulary for every read a judgement function
// performs. It contains no implementation and no read interface: each
// judgement declares the narrow capability it needs beside itself, and
// internal/runner, internal/status and the tests each supply their own.
//
// The one rule every implementation must honour: **absent and unreadable are
// different outcomes and must never be collapsed.** A state file that exists
// but cannot be parsed is not the same as a state file that was never written,
// and a judgement that treats them alike will report the wrong verdict.
//
// Lanes adding judgement functions may define additional capability interfaces
// in their own files. They must not edit this file: it is the shared contract.

// Outcome is the result class of one read.
type Outcome int

const (
	// OutcomeOK means the read succeeded and Result.Data / Result.Names are
	// populated.
	OutcomeOK Outcome = iota
	// OutcomeAbsent means the thing does not exist. Not an error.
	OutcomeAbsent
	// OutcomeUnreadable means it exists but could not be read or parsed.
	// Result.Err carries the reason.
	OutcomeUnreadable
)

// String makes an Outcome printable in test failures and status output.
func (o Outcome) String() string {
	switch o {
	case OutcomeOK:
		return "ok"
	case OutcomeAbsent:
		return "absent"
	case OutcomeUnreadable:
		return "unreadable"
	default:
		return "unknown"
	}
}

// Result is the outcome of one read.
//
// Data carries file content, command stdout, or a symlink target depending on
// which method produced it. Names carries directory entries. Err is set only
// when Outcome is OutcomeUnreadable.
type Result struct {
	Outcome Outcome
	Data    []byte
	Names   []string
	Err     error
}

// OK reports whether the read succeeded.
func (r Result) OK() bool { return r.Outcome == OutcomeOK }

// Absent reports whether the thing does not exist.
func (r Result) Absent() bool { return r.Outcome == OutcomeAbsent }

// Unreadable reports whether the thing exists but could not be read.
func (r Result) Unreadable() bool { return r.Outcome == OutcomeUnreadable }
