package stateeval

import "testing"

// The temp journal judgement below decides whether a temporary artifact may be
// swept, which depends on whether the process that created it is still alive.
// The probe is injected, so no test signals anything.

type fakeProcessProbe struct {
	result   ProcessSignalResult
	pid      int
	calls    int
	observed []int
}

func (f *fakeProcessProbe) SignalZero(pid int) ProcessSignalResult {
	f.calls++
	f.pid = pid
	f.observed = append(f.observed, pid)
	return f.result
}

func TestProcessAlive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result ProcessSignalResult
		want   bool
	}{
		{name: "an accepted signal 0 means the process is alive", result: ProcessSignalAccepted, want: true},
		{name: "a permission error means the process exists", result: ProcessSignalPermissionDenied, want: true},
		{name: "any other signal error means the process is gone", result: ProcessSignalFailed, want: false},
		{name: "no handle at all means the process is gone", result: ProcessSignalNoHandle, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &fakeProcessProbe{result: tc.result}
			if got := ProcessAlive(probe, 4242); got != tc.want {
				t.Fatalf("expected %t, got %t", tc.want, got)
			}
			if probe.calls != 1 {
				t.Fatalf("the pid must be probed exactly once, got %d", probe.calls)
			}
			if probe.pid != 4242 {
				t.Fatalf("expected pid 4242 to be probed, got %d", probe.pid)
			}
		})
	}
}
