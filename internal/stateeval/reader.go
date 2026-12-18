package stateeval

// This file defines the shared vocabulary for every read a judgement function
// performs. It contains no implementation: internal/runner and internal/status
// each supply their own reader, and tests supply a fake.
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

// Reader is the set of reads the converged judgement functions need.
//
// Every method must be side-effect free: no writes, no deletions, no service
// actions, no state changes of any kind. A Reader is how a judgement observes
// the machine, never how it changes it.
type Reader interface {
	// ReadFile returns the content of a regular file.
	ReadFile(path string) Result
	// ReadDir returns the entry names of a directory, without "." and "..".
	ReadDir(path string) Result
	// Stat reports whether a path exists. Data and Names are unused.
	Stat(path string) Result
	// ReadLink returns a symlink's target in Data.
	ReadLink(path string) Result
	// Run executes a read-only query command and returns its stdout in Data.
	// Implementations must refuse anything that is not a read-only query.
	Run(name string, args ...string) Result
}
