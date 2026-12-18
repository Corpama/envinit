package runner

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"envinit/internal/bundle"
)

// reset-state exit codes reuse the CLI constants. There is no stage failure
// (1) and no user-canceled (3): the command runs no stages and, by decision,
// never reads stdin, so it can neither fail a stage nor be canceled.
const (
	resetStateExitOK                 = 0
	resetStateExitConfigError        = 2
	resetStateExitManualIntervention = 4
)

// resetStateOptions holds the parsed command line. Only --dry-run and
// --no-restore change behaviour; --bundle/--inventory/--host/--sheet are
// accepted for operator convenience and never influence what is cleared.
//
// There is deliberately no --yes, no --force and no confirmation flag: the
// operator decided that reset-state performs no confirmation at all, so a
// "skip confirmation" switch would be meaningless.
type resetStateOptions struct {
	targets    []string
	dryRun     bool
	noRestore  bool
	bundlePath string
	inventory  string
	host       string
	sheet      string
}

// resetStateEnv carries every side-effecting primitive reset-state needs, so
// tests can exercise all branches without touching the live system or shelling
// out to systemd.
type resetStateEnv struct {
	root string

	geteuid      func() int
	lockPath     string
	acquireLock  func(path string) (func(), error)
	describeLock func(path string) string
	workerAlive  func() (bool, string)
	timerActive  func() (bool, string)
	stopTimer    func() error
}

func defaultResetStateEnv() resetStateEnv {
	return resetStateEnv{
		root:         "/",
		geteuid:      os.Geteuid,
		lockPath:     "/var/lib/envinit/apply.lock",
		acquireLock:  acquireExecutionLock,
		describeLock: describeLockHolder,
		workerAlive:  networkWorkerUnitAlive,
		timerActive:  resetStateTimerActive,
		stopTimer:    resetStateStopTimer,
	}
}

// resetStateRun is the per-invocation context.
type resetStateRun struct {
	opts resetStateOptions
	env  resetStateEnv
	// app is a minimal App used only for path resolution, logging and
	// restoreSuspendedNetworkFiles. DryRun stays false on purpose: the
	// --dry-run path is a separate read-only code path that never calls any
	// mutating App method (see runResetState), so relying on App.DryRun to
	// suppress writes would be unsafe.
	app *App
	out io.Writer
	err io.Writer
}

// RunResetState is the entry point the CLI wires to `env_init reset-state`.
// It returns the process exit code instead of calling os.Exit so the caller
// stays in control.
func RunResetState(args []string, stdout, stderr io.Writer) int {
	return runResetState(args, stdout, stderr, defaultResetStateEnv())
}

// NewResetStateFlagSet exposes the reset-state flag set so the generated usage
// text in cmd/envinit cannot drift away from the accepted parameters.
func NewResetStateFlagSet() *flag.FlagSet {
	fs, _ := newResetStateFlagSet()
	return fs
}

func newResetStateFlagSet() (*flag.FlagSet, *resetStateOptions) {
	fs := flag.NewFlagSet("env_init reset-state", flag.ContinueOnError)
	opts := &resetStateOptions{}
	fs.BoolVar(&opts.dryRun, "dry-run", false, "Print what would be cleared and stop; create, modify and delete nothing")
	fs.BoolVar(&opts.noRestore, "no-restore", false, "network-transaction only: do not write tx.RestoreFiles back to disk")
	fs.StringVar(&opts.bundlePath, "bundle", "", "Optional; only adds read-only hints about which records will disagree with the bundle; never changes what is cleared")
	fs.StringVar(&opts.inventory, "inventory", "", "Accepted for symmetry with plan/apply; never changes what is cleared")
	fs.StringVar(&opts.host, "host", "", "Accepted for symmetry with plan/apply; never changes what is cleared")
	fs.StringVar(&opts.sheet, "sheet", "", "Accepted for symmetry with plan/apply; never changes what is cleared")
	return fs, opts
}

func runResetState(args []string, stdout, stderr io.Writer, env resetStateEnv) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	fs, opts := newResetStateFlagSet()
	fs.SetOutput(stderr)

	// Go's flag package stops at the first positional argument, so
	// "reset-state network-transaction --dry-run" would otherwise treat
	// --dry-run as a target. Parsing is therefore resumed after each
	// positional argument, which makes flags and targets order-independent.
	var positional []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			// Asking for usage text is a successful request, exactly like the
			// main CLI treats flag.ErrHelp.
			if errors.Is(err, flag.ErrHelp) {
				return resetStateExitOK
			}
			return resetStateExitConfigError
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}

	opts.targets = dedupeResetStateTargets(splitResetStateTargets(positional))
	if len(opts.targets) == 0 {
		fmt.Fprintln(stderr, "error: reset-state requires at least one target")
		fmt.Fprintf(stderr, "known targets: %s\n", strings.Join(resetStateTargetNames(), ", "))
		return resetStateExitConfigError
	}
	for _, name := range opts.targets {
		if _, ok := resetStateTargets[name]; !ok {
			fmt.Fprintf(stderr, "error: unknown target %q\n", name)
			fmt.Fprintf(stderr, "known targets: %s\n", strings.Join(resetStateTargetNames(), ", "))
			return resetStateExitConfigError
		}
	}

	// --dry-run is allowed unprivileged because it is read-only; executing
	// requires root because every state file is root-private and two targets
	// drive systemctl.
	if !opts.dryRun && env.geteuid() != 0 {
		fmt.Fprintln(stderr, "error: reset-state must be run as root; only --dry-run may run unprivileged")
		return resetStateExitConfigError
	}

	r := &resetStateRun{
		opts: *opts,
		env:  env,
		app:  &App{Root: env.root, Output: stdout},
		out:  stdout,
		err:  stderr,
	}

	if opts.dryRun {
		fmt.Fprintf(stdout, "note: --dry-run does not take %s, because acquiring it would create the file; a concurrent envinit run is therefore not detected\n", env.lockPath)
	} else {
		unlock, err := env.acquireLock(env.lockPath)
		if err != nil {
			// acquireExecutionLock already embeds describeLockHolder in its
			// message; the separate lookup only covers injected implementations.
			fmt.Fprintf(stderr, "error: %v\n", err)
			if holder := env.describeLock(env.lockPath); holder != "" && !strings.Contains(err.Error(), strings.TrimSpace(holder)) {
				fmt.Fprintf(stderr, "holder:%s\n", holder)
			}
			return resetStateExitManualIntervention
		}
		defer unlock()
	}

	if opts.noRestore && !containsResetStateTarget(opts.targets, "network-transaction") {
		fmt.Fprintln(stdout, "note: --no-restore only affects the network-transaction target and is ignored here")
	}
	for _, flagName := range []struct{ name, value string }{
		{"--inventory", opts.inventory},
		{"--host", opts.host},
		{"--sheet", opts.sheet},
	} {
		if strings.TrimSpace(flagName.value) != "" {
			fmt.Fprintf(stdout, "note: %s does not affect reset-state; clearing is unconditional\n", flagName.name)
		}
	}

	// Phase 1: read-only inspection. Every plan call is side-effect free, so
	// this phase is safe in both modes and is the only phase --dry-run runs.
	summaries := make([]resetStateSummary, 0, len(opts.targets))
	for _, name := range opts.targets {
		target := resetStateTargets[name]
		summary := target.plan(r)
		summaries = append(summaries, summary)

		fmt.Fprintf(stdout, "== %s ==\n", name)
		for _, line := range summary.lines {
			fmt.Fprintf(stdout, "  %s\n", line)
		}
		if !summary.present {
			fmt.Fprintln(stdout, "  already absent")
		}
		for _, warning := range target.warnings(r) {
			fmt.Fprintln(stderr, warning)
		}
	}

	if strings.TrimSpace(opts.bundlePath) != "" {
		r.printBundleHints()
	}

	if opts.dryRun {
		fmt.Fprintln(stdout, "dry-run: nothing was created, modified or removed")
		return resetStateExitOK
	}

	// Phase 2: mutation. Never reached in --dry-run.
	cleared, absent, failed := 0, 0, 0
	var failures []string
	for idx, name := range opts.targets {
		target := resetStateTargets[name]
		if target.precheck != nil {
			if err := target.precheck(r); err != nil {
				fmt.Fprintf(stderr, "error: %s: %v\n", name, err)
				failures = append(failures, fmt.Sprintf("%s: %v", name, err))
				failed++
				continue
			}
		}
		if !summaries[idx].present {
			fmt.Fprintf(stdout, "%s: already absent\n", name)
			absent++
			continue
		}
		if err := target.apply(r); err != nil {
			fmt.Fprintf(stderr, "error: %s: %v\n", name, err)
			failures = append(failures, fmt.Sprintf("%s: %v", name, err))
			failed++
			continue
		}
		fmt.Fprintf(stdout, "%s: cleared\n", name)
		cleared++
	}

	fmt.Fprintf(stdout, "summary: cleared=%d already-absent=%d failed=%d\n", cleared, absent, failed)
	for _, failure := range failures {
		fmt.Fprintf(stderr, "failed: %s\n", failure)
	}
	if failed > 0 {
		return resetStateExitManualIntervention
	}
	return resetStateExitOK
}

// printBundleHints adds read-only context when --bundle is supplied. It never
// changes what is cleared.
func (r *resetStateRun) printBundleHints() {
	b, err := bundle.Load(r.opts.bundlePath)
	if err != nil {
		fmt.Fprintf(r.out, "note: --bundle %s could not be read (%v); hints are unavailable and nothing changes\n", r.opts.bundlePath, err)
		return
	}
	fmt.Fprintf(r.out, "note: --bundle only adds read-only hints; it does not change what is cleared\n")
	if containsResetStateTarget(r.opts.targets, "network-ownership") || containsResetStateTarget(r.opts.targets, "network-deferred") {
		mode := b.Defaults.EffectiveNetworkOwnership()
		verdict := "the next apply will warn and back up before replacing"
		if mode == "enforce" {
			verdict = "the next apply will REFUSE to replace those files"
		}
		fmt.Fprintf(r.out, "hint: defaults.network_ownership=%s -> after clearing the ownership record, %s\n", mode, verdict)
	}
	if containsResetStateTarget(r.opts.targets, "sysctl-ownership") {
		fmt.Fprintln(r.out, "hint: after clearing sysctl-ownership.json, retired keys can no longer be restored to their original runtime value")
	}
	if containsResetStateTarget(r.opts.targets, "progress") {
		fmt.Fprintln(r.out, "hint: after clearing apply-progress.json, the next apply restarts from the first stage regardless of the bundle fingerprint")
	}
}

// splitResetStateTargets mirrors the separator rule used by --stages and
// --check-stage: commas, semicolons, pipes and whitespace all separate values.
func splitResetStateTargets(raw []string) []string {
	replacer := strings.NewReplacer(",", " ", ";", " ", "|", " ")
	var out []string
	for _, item := range raw {
		out = append(out, strings.Fields(replacer.Replace(item))...)
	}
	return out
}

func dedupeResetStateTargets(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		name := strings.ToLower(strings.TrimSpace(value))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func containsResetStateTarget(targets []string, name string) bool {
	for _, target := range targets {
		if target == name {
			return true
		}
	}
	return false
}

func resetStateTargetNames() []string {
	names := make([]string, 0, len(resetStateTargets))
	for name := range resetStateTargets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func resetStateTimerActive() (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "is-active", networkRollbackUnit+".timer").Output()
	state := strings.TrimSpace(string(out))
	if err != nil && state == "" {
		return false, "unknown"
	}
	switch state {
	case "active", "activating", "reloading", "deactivating":
		return true, state
	default:
		return false, state
	}
}

func resetStateStopTimer() error {
	unit := networkRollbackUnit + ".timer"
	ctx, cancel := context.WithTimeout(context.Background(), probeCommandTimeout)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "systemctl", "stop", unit).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl stop %s: %w: %s", unit, err, strings.TrimSpace(string(out)))
	}
	// A failed unit left behind by an earlier run must not block a later arm.
	_ = exec.Command("systemctl", "reset-failed", unit).Run()
	_ = exec.Command("systemctl", "reset-failed", networkRollbackUnit+".service").Run()
	return nil
}
