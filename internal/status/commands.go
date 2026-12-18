package status

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"envinit/internal/stateeval"
)

// Read-only external commands. Nothing in this file starts, stops, reloads or
// configures anything; every command is a query. Each helper reports whether
// the query was available so the caller can degrade to "unknown" instead of
// guessing.

const queryTimeout = 5 * time.Second

// lookPath only resolves an executable on PATH; it never runs it. Nothing in
// internal/stateeval defines it: it is the observation the bootConfigProbe and
// backendSystemQuery adapters are built on.
func lookPath(name string) (string, error) { return exec.LookPath(name) }

// serviceActive is status's implementation of the BackendSystemQuery
// capability method ServiceIsActive, and it is what
// internal/stateeval/backend_detect.go:55 (ServiceActive) asks once it has
// confirmed that systemctl resolves on PATH.
//
// It is deliberately not re-expressed as a stateeval call: it *is* the adapter
// the shared judgement calls, so delegating would recurse. The decision it
// feeds — "is this service active" — is stateeval's.
func serviceActive(service string) bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	return exec.Command("systemctl", "is-active", "--quiet", service).Run() == nil
}

// unitActiveState returns `systemctl is-active <unit>` output verbatim.
func unitActiveState(unit string) (state string, available bool) {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "is-active", unit).Output()
	state = strings.TrimSpace(string(out))
	if err != nil && state == "" {
		return "", false
	}
	return state, true
}

// timerArmed reports whether the automatic network rollback timer would still
// fire. Only `systemctl is-active` and `systemctl list-timers` are used.
func timerArmed(unit string) (armed bool, detail string, available bool) {
	state, ok := unitActiveState(unit)
	if !ok {
		return false, "", false
	}
	switch state {
	case "active", "activating", "reloading":
		return true, "systemctl is-active " + unit + " = " + state, true
	case "inactive", "failed", "unknown", "":
		return false, "systemctl is-active " + unit + " = " + state, true
	default:
		return false, "systemctl is-active " + unit + " = " + state, true
	}
}

// interfaceAddresses is internal/stateeval/topology_probe.go:87
// (InterfaceAddresses) over the addressQuery adapter: the adapter runs
// `ip -j -4 address show dev <name>` and returns the raw stdout, and stateeval
// decodes it, so the decode-error text now comes from stateeval.
//
// Under an offline --root the adapter refuses to run the query at all, because
// this host's live addresses would describe the wrong machine. The caller must
// treat that refusal as "unknown", never as "no finding"; the topology gates
// already report unknown for an undecidable check.
func (e *env) interfaceAddresses(name string) ([]string, error) {
	return stateeval.InterfaceAddresses(addressQuery{env: e}, name)
}

// sysctlRuntime reads one live sysctl value through the sysctlRuntimeSource
// adapter — the unnormalised stdout of `sysctl -n <key>`, which is what
// internal/stateeval/sysctl_gates.go:209 (RetiredSysctlKey) consumes — and
// normalises it with internal/stateeval/sysctl.go:11 (NormalizedSysctlValue).
//
// The adapter is constructed without an env, so this package-level wrapper
// cannot refuse under an offline --root on its own; the caller that reaches it
// (gate sysctl-retired-runtime) already reports unknown and returns before any
// query when --root is not the live filesystem.
func sysctlRuntime(key string) (string, error) {
	res := sysctlRuntimeSource{}.SysctlRuntimeValue(key)
	if !res.OK() {
		return "", res.Err
	}
	return stateeval.NormalizedSysctlValue(string(res.Data)), nil
}
