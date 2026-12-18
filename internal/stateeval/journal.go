package stateeval

// Temp journal judgements: whether the process that created a temporary
// artifact is still running, which decides whether the artifact may be swept.
//
// Nothing in this file touches the machine: the probe is injected.

// ProcessSignalResult classifies what a signal-0 probe of a pid observed.
//
// Signal 0 never delivers anything to the target; it only asks the kernel
// whether the process exists and whether the caller may signal it.
type ProcessSignalResult int

const (
	// ProcessSignalNoHandle means no handle for the pid could be obtained at
	// all, which is treated as "the process is gone".
	ProcessSignalNoHandle ProcessSignalResult = iota
	// ProcessSignalAccepted means signal 0 was accepted, so the process is
	// alive.
	ProcessSignalAccepted
	// ProcessSignalPermissionDenied means the process exists but belongs to
	// another user. That must not be read as "dead": removing another user's
	// temporary artifact would corrupt a live run.
	ProcessSignalPermissionDenied
	// ProcessSignalFailed means the probe failed for any other reason, which is
	// treated as "the process is gone".
	ProcessSignalFailed
)

// ProcessProbe observes whether a pid still exists.
type ProcessProbe interface {
	// SignalZero probes pid with signal 0 and classifies the outcome. It must
	// never deliver a signal that can affect the target.
	SignalZero(pid int) ProcessSignalResult
}

// ProcessAlive reports whether pid still exists.
//
// A process that exists but belongs to another user counts as alive, because a
// permission error proves the process is there.
func ProcessAlive(probe ProcessProbe, pid int) bool {
	switch probe.SignalZero(pid) {
	case ProcessSignalAccepted, ProcessSignalPermissionDenied:
		return true
	default:
		return false
	}
}
