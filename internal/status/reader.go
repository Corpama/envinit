package status

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"envinit/internal/stateeval"
)

// The capability adapters internal/status supplies to internal/stateeval.
//
// internal/stateeval performs no I/O at all: every observation a shared
// judgement makes goes through one of the narrow capability interfaces that
// package declares. internal/runner implements them against the machine apply
// mutates; this file implements them for `env_init status`, which may only ever
// read.
//
// Three rules every adapter below obeys:
//
//   - Read-only. Nothing here creates, writes, renames or removes a file, takes
//     a lock, or changes a service or an interface. The only commands that may
//     run are the read-only queries the interfaces specify —
//     `ip -j -4 address show dev <name>`, `sysctl -n <key>` and
//     `systemctl is-active --quiet <service>` (the last one through the existing
//     serviceActive helper) — plus exec.LookPath, which executes nothing.
//     runReadOnlyQuery refuses any other argv.
//   - absent is not unreadable. Where an interface distinguishes a missing file
//     from a file that exists and cannot be read, observeStateFile keeps them
//     apart; where an interface says there is no absent case, none is invented.
//   - Root discipline. An interface that says "below the alternate root" or
//     "resolve the path against your own alternate root" resolves through
//     env.path; an interface that says "already-resolved path" is handed the
//     path verbatim and never re-resolved, because re-resolving would read the
//     inspected root's path on the live filesystem (or the other way round).
//
// stateeval.Reader is deliberately NOT implemented here. Nothing in the
// repository implements it and nothing consumes it — the converged judgements
// each take a narrower capability — and status needs none of its methods, so
// adding an implementor would only create a second, unused way to observe the
// machine. The omission is a decision, not an oversight.

// Compile-time proof that every adapter satisfies the interface it exists for.
// A signature drift in internal/stateeval breaks this file instead of failing
// silently at a call site in the rewiring wave.
var (
	_ stateeval.BackendSystemQuery    = backendSystemQuery{}
	_ stateeval.FileContentReader     = fileContentReader{}
	_ stateeval.SysfsMACReader        = sysfsMACReader{}
	_ stateeval.ProcessProbe          = processSignalProbe{}
	_ stateeval.KernelBootStateSource = kernelBootStateSource{}
	_ stateeval.BootConfigProbe       = bootConfigProbe{}
	_ stateeval.GrubConfigSource      = grubConfigSource{}
	_ stateeval.MachineFacts          = hostMachineFacts{}
	_ stateeval.LocalAddressSource    = hostLocalAddresses{}
	_ stateeval.PlannedPathReader     = plannedPathReader{}
	_ stateeval.NetworkStateSource    = networkStateSource{}
	_ stateeval.SysctlConfSource      = sysctlConfSource{}
	_ stateeval.SysctlOwnershipSource = sysctlOwnershipSource{}
	_ stateeval.SysctlRuntimeSource   = sysctlRuntimeSource{}
	_ stateeval.SysfsObserver         = sysfsObserver{}
	_ stateeval.InterfaceState        = interfaceState{}
	_ stateeval.SymlinkReader         = symlinkReader{}
	_ stateeval.AddressQuery          = addressQuery{}
)

// ------------------------------------------------------------- read helper ---

// observeStateFile reads one already-resolved path and classifies the result
// the way every stateeval.Result consumer expects: a file that does not exist is
// absent, a file that exists but cannot be read is unreadable and carries the
// raw read error.
//
// This deliberately does not go through env.readFile: that helper keeps only
// the error text and drops the error value, while the shared judgements return
// Result.Err verbatim ("aborts the run with the raw read error"), so a
// reconstructed error would lose its identity (fs.ErrPermission and friends).
func observeStateFile(path string) stateeval.Result {
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		return stateeval.Result{Outcome: stateeval.OutcomeOK, Data: data}
	case errors.Is(err, fs.ErrNotExist):
		return stateeval.Result{Outcome: stateeval.OutcomeAbsent}
	default:
		return stateeval.Result{Outcome: stateeval.OutcomeUnreadable, Err: err}
	}
}

// ------------------------------------------------------ BackendSystemQuery ---

// backendSystemQuery is status's stateeval.BackendSystemQuery: it resolves an
// executable on PATH and asks systemd whether a service is active. Both are
// read-only queries; neither starts, stops or reconfigures anything.
type backendSystemQuery struct{}

func (backendSystemQuery) CommandAvailable(name string) bool {
	_, err := lookPath(name)
	return err == nil
}

// ServiceIsActive reports whether `systemctl is-active --quiet <service>` exited
// zero. It reuses status's serviceActive, which resolves systemctl on PATH
// itself; stateeval only ever calls this after CommandAvailable("systemctl")
// reported true, so that extra resolution never changes the answer.
func (backendSystemQuery) ServiceIsActive(service string) bool { return serviceActive(service) }

// ------------------------------------------------------- FileContentReader ---

// fileContentReader is status's stateeval.FileContentReader. The interface takes
// an already-resolved path, so this must not resolve it again: the caller
// (stateeval) resolved it against the alternate root itself.
type fileContentReader struct{}

func (fileContentReader) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// ---------------------------------------------------------- SysfsMACReader ---

// sysfsMACReader is status's stateeval.SysfsMACReader. netDir is already
// resolved by stateeval.ReadMAC, so the existing readSysfsInterfaceMAC is
// called with it verbatim.
type sysfsMACReader struct{}

func (sysfsMACReader) InterfaceMAC(netDir string, name string) (string, bool) {
	return readSysfsInterfaceMAC(netDir, name)
}

// ------------------------------------------------------------ ProcessProbe ---

// processSignalProbe is status's stateeval.ProcessProbe. Signal 0 never
// delivers anything to the target; it only asks the kernel whether the process
// exists and whether this process may signal it.
//
// status's existing processAlive collapses the four outcomes into a bool, which
// cannot express the classification the interface requires, so the probe is
// spelled out here; stateeval.ProcessAlive consumes it and applies the same
// rule processAlive applies.
type processSignalProbe struct{}

func (processSignalProbe) SignalZero(pid int) stateeval.ProcessSignalResult {
	process, err := os.FindProcess(pid)
	if err != nil {
		return stateeval.ProcessSignalNoHandle
	}
	err = process.Signal(syscall.Signal(0))
	switch {
	case err == nil:
		return stateeval.ProcessSignalAccepted
	case errors.Is(err, syscall.EPERM):
		return stateeval.ProcessSignalPermissionDenied
	default:
		return stateeval.ProcessSignalFailed
	}
}

// --------------------------------------------------- KernelBootStateSource ---

// kernelBootStateSource is status's stateeval.KernelBootStateSource: the kernel
// boot record below the alternate root.
type kernelBootStateSource struct{ env *env }

func (s kernelBootStateSource) KernelBootStateContent() stateeval.Result {
	return observeStateFile(s.env.path(kernelBootFile))
}

// -------------------------------------------------------- BootConfigProbe ---

// bootConfigProbe is status's stateeval.BootConfigProbe.
//
// LookPath resolves on the running system's PATH and executes nothing.
// PathExists and GlobBelowRoot take a *system* path and resolve it below the
// alternate root; GlobBelowRoot returns the matches as they exist on disk, still
// prefixed with the root.
type bootConfigProbe struct{ env *env }

func (p bootConfigProbe) LookPath(name string) (string, error) { return lookPath(name) }

func (p bootConfigProbe) PathExists(systemPath string) bool { return p.env.pathExists(systemPath) }

func (p bootConfigProbe) GlobBelowRoot(systemPattern string) ([]string, error) {
	return filepath.Glob(p.env.path(systemPattern))
}

// ------------------------------------------------------- GrubConfigSource ---

// grubConfigSource is status's stateeval.GrubConfigSource: the GRUB
// configuration file below the alternate root.
//
// Every read failure — a missing file included — is returned as an error,
// because the interface has no absent case: apply treats an unreadable
// /etc/default/grub as a hard failure whose text names the file.
type grubConfigSource struct{ env *env }

func (g grubConfigSource) GrubConfigContent() ([]byte, error) {
	return os.ReadFile(g.env.path(grubConfigFile))
}

// ------------------------------------------------------------ MachineFacts ---

// hostMachineFacts is status's stateeval.MachineFacts. Both methods observe the
// live host and take no root: matching a machine from the running system is
// what the interface describes, and status refuses to auto-match at all under
// an offline --root before it ever asks (see env.matchMachine).
type hostMachineFacts struct{}

func (hostMachineFacts) Hostname() (string, error) { return os.Hostname() }

func (hostMachineFacts) LocalIPv4s() []string { return localIPv4s() }

// ------------------------------------------------------ LocalAddressSource ---

// hostLocalAddresses is status's stateeval.LocalAddressSource. It enumerates
// the live host's interfaces and their addresses and does nothing else; an
// interface whose addresses cannot be listed carries its own error instead of
// failing the whole listing.
//
// status's existing localIPv4s inlines the same enumeration and keeps only the
// IPv4 addresses, so it cannot supply the per-interface shape this interface
// requires; stateeval.LocalIPv4s(hostLocalAddresses{}) is the converged form.
type hostLocalAddresses struct{}

func (hostLocalAddresses) Interfaces() ([]stateeval.HostInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]stateeval.HostInterface, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		out = append(out, stateeval.HostInterface{Name: iface.Name, Addrs: addrs, Err: err})
	}
	return out, nil
}

// ------------------------------------------------------- PlannedPathReader ---

// plannedPathReader is status's stateeval.PlannedPathReader. The interface
// requires implementations to resolve the path against their own alternate root,
// so the path is a system path and is resolved here. A path that does not exist
// is as fatal as one that cannot be read: both are the raw read error.
type plannedPathReader struct{ env *env }

func (p plannedPathReader) ReadPlannedPath(path string) ([]byte, error) {
	return os.ReadFile(p.env.path(path))
}

// ------------------------------------------------------ NetworkStateSource ---

// networkStateSource is status's stateeval.NetworkStateSource: the two files
// below the alternate root that decide where the previous network state comes
// from. Each method reads its file exactly once, and absent stays distinct from
// unreadable — an unreadable transaction must never be mistaken for "no
// transaction".
type networkStateSource struct{ env *env }

func (s networkStateSource) NetworkTransactionContent() stateeval.Result {
	return observeStateFile(s.env.path(networkTxFile))
}

func (s networkStateSource) NetworkManifestContent() stateeval.Result {
	return observeStateFile(s.env.path(networkManifestPath))
}

// ------------------------------------------------------------- sysctl trio ---

// sysctlConfSource is status's stateeval.SysctlConfSource: the persisted sysctl
// configuration below the alternate root. A missing file is absent (apply treats
// it as empty content); a file that exists and cannot be read is unreadable.
type sysctlConfSource struct{ env *env }

func (s sysctlConfSource) SysctlConfContent() stateeval.Result {
	return observeStateFile(s.env.path(sysctlConfFile))
}

// sysctlOwnershipSource is status's stateeval.SysctlOwnershipSource: the
// ownership record below the alternate root. A missing record is absent (apply
// keeps its defaults); one that exists and cannot be read is unreadable.
type sysctlOwnershipSource struct{ env *env }

func (s sysctlOwnershipSource) SysctlOwnershipContent() stateeval.Result {
	return observeStateFile(s.env.path(sysctlOwnerFile))
}

// sysctlRuntimeSource is status's stateeval.SysctlRuntimeSource: the live value
// of one sysctl key, as the unnormalised stdout of `sysctl -n <key>`.
//
// The interface has no absent case: a key that cannot be read — a key the kernel
// does not have included — is unreadable, and must never be reported as an empty
// value. Under an offline --root there is no such thing as the inspected
// machine's live value, and running the query anyway would silently report this
// host's value for the inspected root, so the read is refused with an
// unreadable result naming the reason.
type sysctlRuntimeSource struct {
	env *env
	// run executes the query. nil means the real read-only query; tests inject
	// a recording fake so no command runs.
	run queryRunner
}

func (s sysctlRuntimeSource) SysctlRuntimeValue(key string) stateeval.Result {
	if s.env != nil && s.env.offlineRoot {
		return stateeval.Result{Outcome: stateeval.OutcomeUnreadable, Err: offlineRootQueryError("sysctl -n "+key, s.env.root)}
	}
	run := s.run
	if run == nil {
		run = runReadOnlyQuery
	}
	out, err := run("sysctl", sysctlRuntimeArgs(key)...)
	if err != nil {
		return stateeval.Result{Outcome: stateeval.OutcomeUnreadable, Err: err}
	}
	return stateeval.Result{Outcome: stateeval.OutcomeOK, Data: out}
}

// ------------------------------------------------------------ SysfsObserver ---

// sysfsObserver is status's stateeval.SysfsObserver. Every path it receives is
// already resolved by the shared judgements (stateeval.LocalInterfaceIndex
// resolves the directory against the root itself), so none of them is resolved
// again here.
//
// A path that does not exist is absent; a path that exists and cannot be read is
// unreadable. Stat follows symlinks the way os.Stat does and reports every stat
// failure as SysfsMissing, because the sysfs judgements deliberately do not
// distinguish "absent" from "stat failed".
type sysfsObserver struct{}

func (sysfsObserver) ReadDir(path string) stateeval.Result {
	entries, err := os.ReadDir(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return stateeval.Result{Outcome: stateeval.OutcomeAbsent}
		}
		return stateeval.Result{Outcome: stateeval.OutcomeUnreadable, Err: err}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return stateeval.Result{Outcome: stateeval.OutcomeOK, Names: names}
}

func (sysfsObserver) ReadFile(path string) stateeval.Result { return observeStateFile(path) }

func (sysfsObserver) Stat(path string) stateeval.SysfsPathKind {
	info, err := os.Stat(path)
	if err != nil {
		return stateeval.SysfsMissing
	}
	if info.IsDir() {
		return stateeval.SysfsDirectory
	}
	return stateeval.SysfsExisting
}

// ------------------------------------------------------------ InterfaceState ---

// interfaceState is status's stateeval.InterfaceState.
//
// InterfaceExists and PathExists take an already-resolved path and must not
// resolve it again. InterfaceIndex takes the alternate root instead, because the
// walker that builds the index resolves the directory itself and reports the
// resolved path in its error; it therefore uses the root it is handed, not the
// env's.
type interfaceState struct{ env *env }

func (s interfaceState) InterfaceExists(netDir string, name string) bool {
	info, err := os.Stat(filepath.Join(netDir, name))
	return err == nil && info.IsDir()
}

func (s interfaceState) PathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (s interfaceState) InterfaceIndex(root string) (map[string]string, error) {
	byMAC, _, err := localInterfaceIndex(root)
	return byMAC, err
}

// ------------------------------------------------------------ SymlinkReader ---

// symlinkReader is status's stateeval.SymlinkReader: the target of the symlink
// at an already-resolved path. A path that is not a symlink, or does not exist,
// is an error.
type symlinkReader struct{}

func (symlinkReader) ReadLink(path string) (string, error) { return os.Readlink(path) }

// ------------------------------------------------------------- AddressQuery ---

// addressQuery is status's stateeval.AddressQuery: the raw stdout of
// `ip -j -4 address show dev <name>` and nothing else. stateeval decodes it
// itself, so this must not parse or reformat the output.
//
// The query has no root parameter and always describes the running system. Under
// an offline --root there is no inspected-machine address to report, and running
// the query anyway would mix this host's live addresses into an observation of
// another root, so it is refused with an error.
type addressQuery struct {
	env *env
	// run executes the query. nil means the real read-only query; tests inject
	// a recording fake so no command runs.
	run queryRunner
}

func (q addressQuery) QueryAddresses(name string) (string, error) {
	if q.env != nil && q.env.offlineRoot {
		return "", offlineRootQueryError("ip -j -4 address show dev "+name, q.env.root)
	}
	run := q.run
	if run == nil {
		run = runReadOnlyQuery
	}
	out, err := run("ip", ipAddressQueryArgs(name)...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ------------------------------------------------------ read-only execution ---

// queryRunner executes one read-only query command and returns its raw stdout.
type queryRunner func(name string, args ...string) ([]byte, error)

// ipAddressQueryArgs builds the argv of the only ip(8) query status may run.
func ipAddressQueryArgs(name string) []string {
	return []string{"-j", "-4", "address", "show", "dev", name}
}

// sysctlRuntimeArgs builds the argv of the only sysctl query status may run.
func sysctlRuntimeArgs(key string) []string { return []string{"-n", key} }

// allowedReadOnlyQuery reports whether (name, args) is one of the two query
// commands these adapters may execute. Everything else is refused, so a future
// caller cannot turn an adapter into an arbitrary command runner.
//
// `systemctl is-active --quiet <service>` is not in this list because it is run
// through status's existing serviceActive helper, which already runs exactly
// that argv.
func allowedReadOnlyQuery(name string, args []string) bool {
	switch name {
	case "ip":
		return len(args) == 6 &&
			args[0] == "-j" && args[1] == "-4" &&
			args[2] == "address" && args[3] == "show" &&
			args[4] == "dev" && queryOperandAllowed(args[5])
	case "sysctl":
		return len(args) == 2 && args[0] == "-n" && queryOperandAllowed(args[1])
	default:
		return false
	}
}

// queryOperandAllowed rejects an empty operand and one that could be mistaken
// for a flag or a path. The operand is always a single argv element and no
// shell is involved; this only keeps a stray value from changing what the
// command means.
func queryOperandAllowed(operand string) bool {
	if operand == "" || operand[0] == '-' {
		return false
	}
	return !strings.ContainsAny(operand, "/\x00\n\t ")
}

// runReadOnlyQuery runs one allowed read-only query and returns its raw stdout.
// It is the only place in this file that executes a command.
func runReadOnlyQuery(name string, args ...string) ([]byte, error) {
	if !allowedReadOnlyQuery(name, args) {
		return nil, fmt.Errorf("refusing to run %q: not one of the read-only queries status may run", name)
	}
	if _, err := lookPath(name); err != nil {
		return nil, fmt.Errorf("%s command not available", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

// offlineRootQueryError explains why a live query is refused under --root.
func offlineRootQueryError(command string, root string) error {
	return fmt.Errorf("%s is a live query and --root %s is not the live filesystem; refusing to read this host in place of the inspected root", command, root)
}
