package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"envinit/internal/bundle"
	"envinit/internal/checker"
	"envinit/internal/configcli"
	"envinit/internal/inventory"
	"envinit/internal/runner"
	"envinit/internal/spec"
	"envinit/internal/startup"
	"envinit/internal/status"
)

var releaseVersion = "development"

// Exit codes distinguish the kind of failure so automation can react without
// parsing messages.
const (
	exitOK                 = 0
	exitStageFailure       = 1
	exitConfigError        = 2
	exitUserCanceled       = 3
	exitManualIntervention = 4
)

// configError marks a bundle, inventory, or command-line problem.
type configError struct{ err error }

func (e configError) Error() string { return e.err.Error() }
func (e configError) Unwrap() error { return e.err }

func asConfigError(err error) error {
	if err == nil {
		return nil
	}
	return configError{err: err}
}

func exitCode(err error) int {
	var cfg configError
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, runner.ErrConfig), errors.As(err, &cfg):
		return exitConfigError
	case errors.Is(err, runner.ErrUserCanceled), errors.Is(err, runner.ErrInterrupted), errors.Is(err, checker.ErrCanceled):
		return exitUserCanceled
	case errors.Is(err, runner.ErrManualIntervention):
		return exitManualIntervention
	default:
		return exitStageFailure
	}
}

func fail(err error) {
	if err == nil {
		return
	}
	// --help is a successful request for usage text, not a failure: scripts must
	// not see a non-zero exit code for asking a question.
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(exitOK)
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(exitCode(err))
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitConfigError)
	}

	switch os.Args[1] {
	case "--version", "-version":
		fmt.Println("env_init", releaseVersion)
	case "config":
		fail(configcli.Run("env_init", os.Args[2:]))
	case "__network-worker":
		fail(runner.RunNetworkWorker())
	case "plan":
		fail(run(true, os.Args[2:]))
	case "apply":
		fail(run(false, os.Args[2:]))
	case "check":
		fail(runCheck(os.Args[2:]))
	case "discover":
		fail(runDiscover(os.Args[2:]))
	case "prune-backups":
		fail(runPruneBackups(os.Args[2:]))
	case "status":
		os.Exit(runStatus(os.Args[2:]))
	case "reset-state":
		os.Exit(runner.RunResetState(os.Args[2:], os.Stdout, os.Stderr))
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintln(os.Stderr, "unknown subcommand:", os.Args[1])
		usage()
		os.Exit(exitConfigError)
	}
}

func loadPlanning(args []string, bundlePath, inventoryPath, sheet string) (b spec.Bundle, records []spec.MachineRecord, err error) {
	err = startup.Run("env_init", args,
		startup.Step{Label: "读取配置包", Load: func() error { var e error; b, e = bundle.Load(bundlePath); return e }},
		startup.Step{Label: "读取机器规划表", Load: func() error { var e error; records, e = inventory.Load(inventoryPath, sheet); return e }},
		startup.Step{Label: "校验机器规划表", Load: func() error { return inventory.ValidateRecords(b, records) }},
	)
	return
}

// loadPlanningForDiscovery validates structure only: discovery collects the
// missing planning fields from the target and writes them back, so demanding a
// complete plan up front would make discovery impossible. Plan, apply and
// check keep the strict validation.
func loadPlanningForDiscovery(args []string, bundlePath, inventoryPath, sheet string) (b spec.Bundle, records []spec.MachineRecord, warnings []string, err error) {
	err = startup.Run("env_init", args,
		startup.Step{Label: "读取配置包", Load: func() error { var e error; b, e = bundle.Load(bundlePath); return e }},
		startup.Step{Label: "读取机器规划表", Load: func() error { var e error; records, e = inventory.Load(inventoryPath, sheet); return e }},
		startup.Step{Label: "校验机器规划表", Load: func() error {
			var e error
			warnings, e = inventory.ValidateRecordsForDiscovery(b, records)
			return e
		}},
	)
	return
}

// loadPlanningForExecution keeps the strict validation and additionally
// returns non-blocking advisories. Plan and apply use it so a risky inference
// (for example an inferred bond with the default device name) is announced
// before execution instead of being applied silently. Strictness is unchanged:
// collecting advisories never downgrades an error.
func loadPlanningForExecution(args []string, bundlePath, inventoryPath, sheet string) (b spec.Bundle, records []spec.MachineRecord, advisories []string, err error) {
	err = startup.Run("env_init", args,
		startup.Step{Label: "读取配置包", Load: func() error { var e error; b, e = bundle.Load(bundlePath); return e }},
		startup.Step{Label: "读取机器规划表", Load: func() error { var e error; records, e = inventory.Load(inventoryPath, sheet); return e }},
		startup.Step{Label: "校验机器规划表", Load: func() error {
			var e error
			advisories, e = inventory.ValidateRecordsWithAdvisories(b, records)
			return e
		}},
	)
	return
}

// printPlanningAdvisories reports the non-blocking advisories collected for
// plan and apply. They never stop execution.
func printPlanningAdvisories(w io.Writer, advisories []string) {
	if len(advisories) == 0 {
		return
	}
	fmt.Fprintf(w, "WARN planning advisory: %d item(s) resolved by inference and should be confirmed\n", len(advisories))
	for _, advisory := range advisories {
		fmt.Fprintf(w, "WARN planning advisory: %s\n", advisory)
	}
}

type checkOptions struct {
	inventoryPath   string
	bundlePath      string
	hostsRaw        string
	sheet           string
	checkStageRaw   string
	checksRaw       string
	bandwidthMmap   string
	emuKVTransfer   bool
	bandwidthQPs    int
	rdmaPingCount   int
	rdmaPingMTU     int
	rdmaPingTimeout int
	dryRun          bool
	noTUI           bool
	assumeYes       bool
}

func newCheckFlagSet() (*flag.FlagSet, *checkOptions) {
	fs := flag.NewFlagSet("envinit check", flag.ContinueOnError)
	opts := &checkOptions{}
	fs.StringVar(&opts.inventoryPath, "inventory", "", "Path to the inventory file (.csv/.tsv/.txt/.xlsx)")
	fs.StringVar(&opts.bundlePath, "bundle", "", "Path to the offline installation bundle JSON")
	fs.StringVar(&opts.hostsRaw, "hosts", "", "Inventory identities or SSH endpoints; identity=endpoint overrides the control address")
	fs.StringVar(&opts.sheet, "sheet", "", "Worksheet name for .xlsx inventories, defaults to the first sheet")
	fs.StringVar(&opts.checkStageRaw, "check-stage", "all", "Check stages to run, separated by commas, semicolons, pipes, or spaces: bandwidth, rdma-ping, xccl, all")
	fs.StringVar(&opts.checksRaw, "checks", "", "Deprecated alias for --check-stage")
	fs.BoolVar(&opts.emuKVTransfer, "emu-kv-transfer", false, "Enable 8MiB ib_write_bw message size to emulate KV cache transfer")
	fs.StringVar(&opts.bandwidthMmap, "bandwidth-mmap", "", "Enable bandwidth mmap mode; supported value: xdr")
	fs.IntVar(&opts.bandwidthQPs, "bandwidth-qps", 0, "Override ib_write_bw queue pair count (-q); 0 keeps the bundle value")
	fs.IntVar(&opts.rdmaPingCount, "rdma-ping-count", 0, "Override RDMA ping packet count; 0 keeps the bundle value")
	fs.IntVar(&opts.rdmaPingMTU, "rdma-ping-mtu", 0, "Override RDMA ping MTU; payload is calculated as MTU-28 for IPv4; 0 keeps the bundle value")
	fs.IntVar(&opts.rdmaPingTimeout, "rdma-ping-timeout", 0, "Override RDMA ping timeout in seconds; 0 keeps the bundle value")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "Preview check commands without running traffic; XDR mmap performs read-only IB/topology discovery")
	fs.BoolVar(&opts.noTUI, "no-tui", false, "Disable the interactive check TUI and print plain text results")
	fs.BoolVar(&opts.assumeYes, "yes", false, "Accept prompts that would otherwise need an operator, such as the P900 mixed switch-width confirmation")
	fs.SetOutput(os.Stderr)
	return fs, opts
}

func runCheck(args []string) error {
	fs, opts := newCheckFlagSet()
	if err := fs.Parse(args); err != nil {
		return asConfigError(err)
	}
	if strings.TrimSpace(opts.inventoryPath) == "" {
		return asConfigError(fmt.Errorf("--inventory is required"))
	}
	if strings.TrimSpace(opts.bundlePath) == "" {
		return asConfigError(fmt.Errorf("--bundle is required"))
	}
	rawCheckStage := opts.checkStageRaw
	if strings.TrimSpace(opts.checksRaw) != "" {
		rawCheckStage = opts.checksRaw
	}
	runBandwidth, runRDMAPing, runXCCL, err := parseCheckStages(rawCheckStage)
	if err != nil {
		return asConfigError(err)
	}
	b, records, err := loadPlanning(args, opts.bundlePath, opts.inventoryPath, opts.sheet)
	if err != nil {
		return asConfigError(err)
	}
	if err := applyCheckOverrides(&b, checkOverrideOptions{
		emuKVTransfer:   opts.emuKVTransfer,
		bandwidthMmap:   opts.bandwidthMmap,
		bandwidthQPs:    opts.bandwidthQPs,
		rdmaPingCount:   opts.rdmaPingCount,
		rdmaPingMTU:     opts.rdmaPingMTU,
		rdmaPingTimeout: opts.rdmaPingTimeout,
	}); err != nil {
		return asConfigError(err)
	}
	if runXCCL && !b.Check.XCCL.Enabled && !checkStageExplicitlyRequestsXCCL(rawCheckStage) {
		runXCCL = false
	}
	hosts := []string{opts.hostsRaw}
	var bandwidthModes []string
	if strings.TrimSpace(opts.hostsRaw) == "" {
		if opts.noTUI || opts.dryRun || !stdinIsTerminal() || !stdoutIsTerminal() {
			return asConfigError(fmt.Errorf("--hosts is required in non-interactive mode; omit it in an interactive terminal to select hosts in the check setup TUI"))
		}
		selection, err := checker.RunCheckWizard(records, b, runRDMAPing, runBandwidth, runXCCL)
		if err != nil {
			return err
		}
		if selection.Canceled {
			return fmt.Errorf("%w: check setup was canceled", checker.ErrCanceled)
		}
		b = selection.Bundle
		hosts = selection.Hosts
		runRDMAPing = selection.RunPing
		runBandwidth = selection.RunBandwidth
		runXCCL = selection.RunXCCL
		bandwidthModes = selection.BandwidthModes
	}
	return checker.Run(checker.Options{
		Bundle:         b,
		Records:        records,
		Hosts:          hosts,
		RunBandwidth:   runBandwidth,
		RunRDMAPing:    runRDMAPing,
		RunXCCL:        runXCCL,
		BandwidthModes: bandwidthModes,
		DryRun:         opts.dryRun,
		LiveOutput:     stdoutIsTerminal() && !opts.noTUI,
		AssumeYes:      opts.assumeYes,
		Output:         os.Stdout,
	})
}

type pruneOptions struct {
	bundlePath string
	keep       int
	dryRun     bool
}

func newPruneFlagSet() (*flag.FlagSet, *pruneOptions) {
	fs := flag.NewFlagSet("envinit prune-backups", flag.ContinueOnError)
	opts := &pruneOptions{}
	fs.StringVar(&opts.bundlePath, "bundle", "", "Path to the offline installation bundle JSON (provides defaults.backup_root)")
	fs.IntVar(&opts.keep, "keep", 5, "Number of most recent backup sets to keep")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "List the backup sets that would be removed without deleting them")
	fs.SetOutput(os.Stderr)
	return fs, opts
}

func runPruneBackups(args []string) error {
	fs, opts := newPruneFlagSet()
	if err := fs.Parse(args); err != nil {
		return asConfigError(err)
	}
	if strings.TrimSpace(opts.bundlePath) == "" {
		return asConfigError(fmt.Errorf("--bundle is required"))
	}
	if opts.keep < 1 {
		return asConfigError(fmt.Errorf("--keep must be at least 1"))
	}
	b, err := bundle.Load(opts.bundlePath)
	if err != nil {
		return asConfigError(err)
	}
	if !opts.dryRun && os.Geteuid() != 0 {
		return asConfigError(fmt.Errorf("prune-backups must be run as root"))
	}
	app := &runner.App{Bundle: b, Root: "/", DryRun: opts.dryRun, Output: os.Stdout}
	removed, err := app.PruneBackups(opts.keep)
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		fmt.Println("no old backup sets to remove")
	}
	return nil
}

type discoverOptions struct {
	inventoryPath string
	bundlePath    string
	hostsRaw      string
	sheet         string
	yes           bool
	dryRun        bool
}

func newDiscoverFlagSet() (*flag.FlagSet, *discoverOptions) {
	fs := flag.NewFlagSet("envinit discover", flag.ContinueOnError)
	opts := &discoverOptions{}
	fs.StringVar(&opts.inventoryPath, "inventory", "", "Path to the inventory file (.csv/.tsv/.txt/.xlsx)")
	fs.StringVar(&opts.bundlePath, "bundle", "", "Path to the offline installation bundle JSON")
	fs.StringVar(&opts.hostsRaw, "hosts", "", "Inventory identities, SSH endpoints, or identity=endpoint mappings separated by commas or spaces")
	fs.StringVar(&opts.sheet, "sheet", "", "Worksheet name for .xlsx inventories, defaults to the first sheet")
	fs.BoolVar(&opts.yes, "yes", false, "Accept only exact/strong discovered network mappings without interactive confirmation")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "Discover and print planned inventory updates without writing")
	fs.SetOutput(os.Stderr)
	return fs, opts
}

func runDiscover(args []string) error {
	fs, opts := newDiscoverFlagSet()
	if err := fs.Parse(args); err != nil {
		return asConfigError(err)
	}
	if strings.TrimSpace(opts.inventoryPath) == "" {
		return asConfigError(fmt.Errorf("--inventory is required"))
	}
	if strings.TrimSpace(opts.bundlePath) == "" {
		return asConfigError(fmt.Errorf("--bundle is required"))
	}
	if strings.TrimSpace(opts.hostsRaw) == "" {
		return asConfigError(fmt.Errorf("--hosts is required"))
	}
	b, records, planningWarnings, err := loadPlanningForDiscovery(args, opts.bundlePath, opts.inventoryPath, opts.sheet)
	if err != nil {
		return asConfigError(err)
	}
	return checker.DiscoverNetwork(checker.DiscoverOptions{
		Bundle:           b,
		Records:          records,
		Hosts:            []string{opts.hostsRaw},
		InventoryPath:    strings.TrimSpace(opts.inventoryPath),
		Confirm:          !opts.yes,
		DryRun:           opts.dryRun,
		Output:           os.Stdout,
		PlanningWarnings: planningWarnings,
	})
}

// pingPayloadOverheadIPv4 is the IPv4 header overhead the RDMA ping payload has
// to leave room for; it is the lower bound of --rdma-ping-mtu.
const pingPayloadOverheadIPv4 = 28

type checkOverrideOptions struct {
	emuKVTransfer   bool
	bandwidthMmap   string
	bandwidthQPs    int
	rdmaPingCount   int
	rdmaPingMTU     int
	rdmaPingTimeout int
}

func applyCheckOverrides(b *spec.Bundle, opts checkOverrideOptions) error {
	// 0 means "keep the bundle value" for every override, so only negative
	// values are rejected here; the real lower bound of --rdma-ping-mtu is
	// checked where the payload is derived.
	if opts.bandwidthQPs < 0 {
		return fmt.Errorf("--bandwidth-qps must not be negative")
	}
	if opts.rdmaPingCount < 0 {
		return fmt.Errorf("--rdma-ping-count must not be negative")
	}
	if opts.rdmaPingTimeout < 0 {
		return fmt.Errorf("--rdma-ping-timeout must not be negative")
	}
	if opts.rdmaPingMTU < 0 {
		return fmt.Errorf("--rdma-ping-mtu must not be negative")
	}

	b.Check.Bandwidth.MessageSize = 0
	b.Check.Bandwidth.MmapDevice = ""
	if opts.emuKVTransfer {
		b.Check.Bandwidth.MessageSize = 8388608
	}
	switch strings.ToLower(strings.TrimSpace(opts.bandwidthMmap)) {
	case "":
	case "none", "off", "false":
	case "xdr":
		b.Check.Bandwidth.MmapDevice = "/dev/xdrdrv"
	default:
		return fmt.Errorf("--bandwidth-mmap supports only xdr")
	}
	if opts.bandwidthQPs > 0 {
		b.Check.Bandwidth.BandwidthQPs = opts.bandwidthQPs
	}

	if opts.rdmaPingCount > 0 {
		b.Check.RDMAPing.Count = opts.rdmaPingCount
	}
	if opts.rdmaPingTimeout > 0 {
		b.Check.RDMAPing.Timeout = opts.rdmaPingTimeout
	}
	if opts.rdmaPingMTU > 0 {
		if opts.rdmaPingMTU <= pingPayloadOverheadIPv4 {
			return fmt.Errorf("--rdma-ping-mtu must be greater than %d", pingPayloadOverheadIPv4)
		}
		b.Check.RDMAPing.PayloadSize = opts.rdmaPingMTU - 28
		b.Check.RDMAPing.PayloadAuto = false
	}
	return nil
}

// splitListValues is the single list rule shared by every stage-style flag:
// commas, semicolons, pipes, and whitespace all separate values, and empty
// items are dropped. Callers decide what an empty result means, and both
// --stages and --check-stage treat it as an error instead of silently running
// everything.
func splitListValues(raw string) []string {
	normalized := strings.NewReplacer(",", " ", ";", " ", "|", " ").Replace(raw)
	return strings.Fields(normalized)
}

const checkStageValues = "bandwidth, rdma-ping, xccl, all"

func parseCheckStages(raw string) (bool, bool, bool, error) {
	runBandwidth := false
	runRDMAPing := false
	runXCCL := false
	for _, item := range splitListValues(raw) {
		switch strings.ToLower(item) {
		case "all":
			runBandwidth = true
			runRDMAPing = true
			runXCCL = true
		case "bandwidth", "bw", "ib", "ib_write_bw":
			runBandwidth = true
		case "rdma-ping", "rdma_ping", "ping":
			runRDMAPing = true
		case "xccl", "xccl-perf", "xccl_perf", "collective":
			runXCCL = true
		default:
			return false, false, false, fmt.Errorf("unknown check-stage %q; use %s", item, checkStageValues)
		}
	}
	if !runBandwidth && !runRDMAPing && !runXCCL {
		return false, false, false, fmt.Errorf("--check-stage requires at least one value; use %s", checkStageValues)
	}
	return runBandwidth, runRDMAPing, runXCCL, nil
}

func checkStageExplicitlyRequestsXCCL(raw string) bool {
	for _, item := range splitListValues(raw) {
		switch strings.ToLower(item) {
		case "xccl", "xccl-perf", "xccl_perf", "collective":
			return true
		}
	}
	return false
}

// runOptions holds the flags shared by plan and apply. The flag set is built by
// a constructor so the usage text can be generated from the real flags instead
// of a hand-maintained copy that drifts.
type runOptions struct {
	inventoryPath string
	bundlePath    string
	host          string
	sheet         string
	stagesRaw     string
	restart       bool
	rerunRecorded bool
	confirmAll    bool
	plainPlan     bool
}

func newRunFlagSet(name string) (*flag.FlagSet, *runOptions) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	opts := &runOptions{}
	fs.StringVar(&opts.inventoryPath, "inventory", "", "Path to the inventory file (.csv/.tsv/.txt/.xlsx)")
	fs.StringVar(&opts.bundlePath, "bundle", "", "Path to the offline installation bundle JSON")
	fs.StringVar(&opts.host, "host", "", "hostname/mgmt_ip from the inventory (legacy host_id is accepted); auto-detect the current machine when omitted")
	fs.StringVar(&opts.sheet, "sheet", "", "Worksheet name for .xlsx inventories, defaults to the first sheet")
	fs.StringVar(&opts.stagesRaw, "stages", "all", "Stages to run, separated by commas, semicolons, pipes, or spaces: all,"+strings.Join(runner.StageNames(), ","))
	fs.BoolVar(&opts.restart, "restart", false, "Clear saved apply progress and recorded operations, then rerun all stages from the beginning")
	fs.BoolVar(&opts.rerunRecorded, "rerun-recorded", false, "Ignore earlier successful operation records and execute those operations again")
	fs.BoolVar(&opts.confirmAll, "confirm-all", false, "Answer yes to every confirmation prompt (power actions) for unattended runs; without it an unavailable terminal is an error")
	fs.BoolVar(&opts.plainPlan, "plain", false, "Print plan as plain text instead of opening the interactive plan preview")
	fs.SetOutput(os.Stderr)
	return fs, opts
}

func run(dryRun bool, args []string) error {
	normalizedArgs, err := normalizeArgsForStages(args)
	if err != nil {
		return asConfigError(err)
	}

	fs, opts := newRunFlagSet("envinit")
	if err := fs.Parse(normalizedArgs); err != nil {
		return asConfigError(err)
	}
	if strings.TrimSpace(opts.inventoryPath) == "" {
		return asConfigError(fmt.Errorf("--inventory is required"))
	}
	if strings.TrimSpace(opts.bundlePath) == "" {
		return asConfigError(fmt.Errorf("--bundle is required"))
	}
	// plan is a read-only rehearsal: it never reads apply progress or recorded
	// operations, and it never touches an unfinished network change. A
	// state-changing recovery flag under plan could therefore only be parsed and
	// then silently dropped, which makes an operator believe the rehearsal
	// covered that path. Fail loudly instead.
	// This check deliberately runs before loadPlanningForExecution, and so
	// before the --restart checks further down: a flag that can never take effect
	// does not need a loadable bundle/inventory to be rejected, and rejecting it
	// early keeps a typo from being masked by an unrelated load error.
	if dryRun && opts.rerunRecorded {
		return asConfigError(fmt.Errorf("--rerun-recorded is supported only by apply, not plan"))
	}

	b, records, planningAdvisories, err := loadPlanningForExecution(args, opts.bundlePath, opts.inventoryPath, opts.sheet)
	if err != nil {
		return asConfigError(err)
	}
	// Advisories are non-blocking, so they go to stderr: the plan preview on
	// stdout stays machine-parseable.
	printPlanningAdvisories(os.Stderr, planningAdvisories)

	stages, err := parseStages(opts.stagesRaw)
	if err != nil {
		return asConfigError(err)
	}
	if opts.restart && !stages["all"] {
		return asConfigError(fmt.Errorf("--restart can only be used with --stages all"))
	}
	if dryRun && opts.restart {
		return asConfigError(fmt.Errorf("--restart is supported only by apply, not plan"))
	}
	out := io.Writer(os.Stdout)
	var dryRunLog bytes.Buffer
	if dryRun {
		out = &dryRunLog
	}
	app, err := runner.New(b, records, opts.host, "/", dryRun, stages, out)
	if err != nil {
		return asConfigError(err)
	}
	app.Version = releaseVersion
	app.ResumeApply = !dryRun && stages["all"]
	app.ResetApplyProgress = !dryRun && opts.restart
	app.RerunRecorded = !dryRun && opts.rerunRecorded
	app.ConfirmAll = !dryRun && opts.confirmAll
	interactivePlan := dryRun && !opts.plainPlan && stdinIsTerminal() && stdoutIsTerminal()
	if interactivePlan {
		app.InteractiveDryRunReview = true
	}

	if dryRun {
		if err := app.Apply(); err != nil {
			return err
		}
		preview := buildPlanPreview(app, dryRunLog.String())
		if interactivePlan {
			if err := runPlanPreviewTUI(preview); err != nil {
				return err
			}
			return nil
		}
		fmt.Print(renderPlanPreviewPlain(preview))
		return nil
	}

	description, err := app.Describe()
	if err != nil {
		return err
	}
	fmt.Print(description)
	if err := app.Apply(); err != nil {
		return err
	}
	fmt.Println("Initialization completed.")
	return nil
}

func renderPlanPreview(app *runner.App, log string) string {
	return renderPlanPreviewPlain(buildPlanPreview(app, log))
}

type planPreview struct {
	Target     string
	Hostname   string
	Platform   string
	Management string
	RDMA       []string
	Groups     dryRunLogGroups
}

func buildPlanPreview(app *runner.App, log string) planPreview {
	groups := groupDryRunLogByStage(log)
	preview := planPreview{
		Target: app.Machine.HostID,
		Platform: fmt.Sprintf("os_family=%s package_manager=%s network_backend=%s",
			valueOrAuto(app.Bundle.Platform.OSFamily),
			valueOrAuto(app.Bundle.Platform.PackageManager),
			valueOrAuto(app.Bundle.Platform.NetworkBackend),
		),
		Groups: groups,
	}
	if strings.TrimSpace(app.Machine.Hostname) != "" {
		preview.Hostname = app.Machine.Hostname
	}
	if app.Bundle.ConfigureManagementNetwork() && strings.TrimSpace(app.Machine.MgmtIP) != "" {
		members := strings.Join(app.Machine.MgmtIfaces, ",")
		if !app.ManagementInterfacesResolved() {
			// New() skips management interface resolution when neither network
			// nor udev is selected, so an empty member list means "not probed",
			// not "no members". Say so instead of printing members=.
			members = "not resolved (the network and udev stages are not selected; add them to resolve management interfaces)"
		}
		preview.Management = fmt.Sprintf("%s/%d via %s, uplink=%s, members=%s",
			app.Machine.MgmtIP,
			app.Machine.MgmtPrefix,
			app.Machine.MgmtGateway,
			managementPlanName(app.Machine.MgmtBondName, app.Machine.MgmtIfaces),
			members,
		)
	} else {
		preview.Management = "skipped (mgmt_ip is empty or configure_management_network=false)"
	}
	for _, item := range app.Machine.RDMA {
		preview.RDMA = append(preview.RDMA, fmt.Sprintf("%s -> %s/%d via %s table %d", item.Name, item.IP, item.Prefix, item.Gateway, item.Table))
	}
	return preview
}

func renderPlanPreviewPlain(preview planPreview) string {
	var b strings.Builder
	fmt.Fprintln(&b, "Plan preview (dry-run; no changes have been made)")
	fmt.Fprintf(&b, "Target machine: %s\n", preview.Target)
	if preview.Hostname != "" {
		fmt.Fprintf(&b, "Hostname: %s\n", preview.Hostname)
	}
	fmt.Fprintf(&b, "Platform: %s\n", preview.Platform)
	fmt.Fprintf(&b, "Management network: %s\n", preview.Management)
	for _, item := range preview.RDMA {
		fmt.Fprintf(&b, "RDMA: %s\n", item)
	}
	if len(preview.Groups.Prelude) > 0 {
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "Preflight")
		for _, line := range preview.Groups.Prelude {
			fmt.Fprintf(&b, "  - %s\n", line)
		}
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Stages")
	for _, stage := range preview.Groups.Order {
		fmt.Fprintf(&b, "  - %s (%d actions)\n", stage, len(preview.Groups.ByStage[stage]))
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Stage details")
	for _, stage := range preview.Groups.Order {
		fmt.Fprintf(&b, "[%s]\n", stage)
		actions := preview.Groups.ByStage[stage]
		if len(actions) == 0 {
			fmt.Fprintln(&b, "  - no actions")
			continue
		}
		for _, line := range actions {
			fmt.Fprintf(&b, "  - %s\n", line)
		}
	}
	return b.String()
}

type planStageView struct {
	Name    string
	Actions []string
}

type planPreviewModel struct {
	preview planPreview
	stages  []planStageView
	width   int
	height  int
	stage   int
	scroll  int
}

func runPlanPreviewTUI(preview planPreview) error {
	_, err := tea.NewProgram(
		newPlanPreviewModel(preview),
		tea.WithInput(os.Stdin),
		tea.WithOutput(os.Stdout),
		tea.WithAltScreen(),
	).Run()
	return err
}

func newPlanPreviewModel(preview planPreview) planPreviewModel {
	return planPreviewModel{
		preview: preview,
		stages:  planStageViews(preview.Groups),
		width:   100,
		height:  30,
	}
}

func planStageViews(groups dryRunLogGroups) []planStageView {
	stages := []planStageView{}
	if len(groups.Prelude) > 0 {
		stages = append(stages, planStageView{Name: "preflight", Actions: groups.Prelude})
	}
	for _, stage := range groups.Order {
		actions := groups.ByStage[stage]
		if len(actions) == 0 {
			actions = []string{"no actions"}
		}
		stages = append(stages, planStageView{Name: stage, Actions: actions})
	}
	if len(stages) == 0 {
		stages = append(stages, planStageView{Name: "plan", Actions: []string{"no actions"}})
	}
	return stages
}

func (model planPreviewModel) Init() tea.Cmd {
	return nil
}

func (model planPreviewModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		model.width = msg.Width
		model.height = msg.Height
		model.clampScroll()
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q", "Q", "esc":
			return model, tea.Quit
		case "up", "k":
			model.moveStage(-1)
		case "down", "j":
			model.moveStage(1)
		case "pgup", "b":
			model.scroll -= model.pageSize()
			model.clampScroll()
		case "pgdown", "f", " ":
			model.scroll += model.pageSize()
			model.clampScroll()
		case "home":
			model.scroll = 0
		case "end":
			model.scroll = len(model.currentActions())
			model.clampScroll()
		}
	}
	return model, nil
}

func (model planPreviewModel) View() string {
	width := maxInt(model.width, 60)
	height := maxInt(model.height, 18)
	sidebarWidth := 26
	if width < 90 {
		sidebarWidth = 20
	}
	detailWidth := maxInt(width-sidebarWidth-4, 30)

	title := lipgloss.NewStyle().Bold(true).Render("Plan Preview")
	lines := []string{
		title + " (dry-run; no changes have been made)",
		fmt.Sprintf("Target: %s", emptyAsDash(model.preview.Target)),
	}
	if model.preview.Hostname != "" {
		lines = append(lines, fmt.Sprintf("Hostname: %s", model.preview.Hostname))
	}
	lines = append(lines,
		fmt.Sprintf("Platform: %s", model.preview.Platform),
		fmt.Sprintf("Management: %s", model.preview.Management),
	)
	for _, item := range model.preview.RDMA {
		lines = append(lines, fmt.Sprintf("RDMA: %s", item))
	}
	lines = append(lines, "")

	bodyHeight := maxInt(height-len(lines)-3, 8)
	left := model.renderPlanStageList(sidebarWidth, bodyHeight)
	right := model.renderPlanStageDetails(detailWidth, bodyHeight)
	for idx := 0; idx < bodyHeight; idx++ {
		lines = append(lines, fmt.Sprintf("%-*s  %s", sidebarWidth, left[idx], right[idx]))
	}
	lines = append(lines, "")
	lines = append(lines, "Keys: Up/Down stage | PgUp/PgDn scroll | q/Esc close | --plain for text output")
	return strings.Join(lines, "\n")
}

func (model planPreviewModel) renderPlanStageList(width int, height int) []string {
	lines := make([]string, 0, height)
	lines = append(lines, truncateText("Stages", width))
	for idx, stage := range model.stages {
		prefix := "  "
		if idx == model.stage {
			prefix = "> "
		}
		line := fmt.Sprintf("%s%s (%d)", prefix, stage.Name, len(stage.Actions))
		lines = append(lines, truncateText(line, width))
		if len(lines) == height {
			return lines
		}
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return lines
}

func (model planPreviewModel) renderPlanStageDetails(width int, height int) []string {
	stage := model.stages[model.stage]
	actions := stage.Actions
	total := len(actions)
	start := model.scroll
	end := minInt(start+height-2, total)
	lines := []string{
		truncateText(fmt.Sprintf("[%s] %d action(s)", stage.Name, total), width),
		truncateText(strings.Repeat("-", minInt(width, 32)), width),
	}
	for _, action := range actions[start:end] {
		lines = append(lines, truncateText("- "+action, width))
	}
	if end < total && len(lines) < height {
		lines = append(lines, truncateText(fmt.Sprintf("... %d more action(s)", total-end), width))
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return lines
}

func (model *planPreviewModel) moveStage(delta int) {
	model.stage += delta
	if model.stage < 0 {
		model.stage = 0
	}
	if model.stage >= len(model.stages) {
		model.stage = len(model.stages) - 1
	}
	model.scroll = 0
}

func (model *planPreviewModel) clampScroll() {
	maxScroll := len(model.currentActions()) - model.pageSize()
	if maxScroll < 0 {
		maxScroll = 0
	}
	if model.scroll < 0 {
		model.scroll = 0
	}
	if model.scroll > maxScroll {
		model.scroll = maxScroll
	}
}

func (model planPreviewModel) currentActions() []string {
	if len(model.stages) == 0 {
		return nil
	}
	return model.stages[model.stage].Actions
}

func (model planPreviewModel) pageSize() int {
	return maxInt(model.height-12, 4)
}

type dryRunLogGroups struct {
	Prelude []string
	Order   []string
	ByStage map[string][]string
}

func groupDryRunLogByStage(log string) dryRunLogGroups {
	groups := dryRunLogGroups{ByStage: map[string][]string{}}
	current := ""
	for _, raw := range strings.Split(log, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if stage, ok := strings.CutPrefix(line, "==> stage: "); ok {
			current = strings.TrimSpace(stage)
			if _, exists := groups.ByStage[current]; !exists {
				groups.Order = append(groups.Order, current)
				groups.ByStage[current] = nil
			}
			continue
		}
		if current == "" {
			groups.Prelude = append(groups.Prelude, line)
			continue
		}
		groups.ByStage[current] = append(groups.ByStage[current], line)
	}
	return groups
}

func valueOrAuto(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "auto"
	}
	return value
}

func stdinIsTerminal() bool {
	return fileIsTerminal(os.Stdin)
}

func stdoutIsTerminal() bool {
	return fileIsTerminal(os.Stdout)
}

func fileIsTerminal(file *os.File) bool {
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

func managementPlanName(bondName string, ifaces []string) string {
	if len(ifaces) <= 1 {
		if len(ifaces) == 1 {
			return ifaces[0]
		}
		return "-"
	}
	if strings.TrimSpace(bondName) == "" {
		return "bond0"
	}
	return bondName
}

func truncateText(value string, width int) string {
	if width <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= width {
		return value
	}
	if width == 1 {
		return string(runes[:1])
	}
	return string(runes[:width-1]) + "~"
}

func emptyAsDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

func minInt(left int, right int) int {
	if left < right {
		return left
	}
	return right
}

func maxInt(left int, right int) int {
	if left > right {
		return left
	}
	return right
}

func parseStages(raw string) (map[string]bool, error) {
	items := splitListValues(raw)
	if len(items) == 0 {
		return nil, fmt.Errorf("--stages requires at least one value; use all or one of: %s", strings.Join(runner.StageNames(), ", "))
	}
	out := map[string]bool{}
	for _, item := range items {
		stage, ok := runner.CanonicalStage(item)
		if !ok {
			return nil, fmt.Errorf("unknown stage %q; use all or one of: %s", item, strings.Join(runner.StageNames(), ", "))
		}
		out[stage] = true
	}
	return out, nil
}

func normalizeArgsForStages(args []string) ([]string, error) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--stages" || arg == "-stages":
			values, next, err := collectStageValues(args, i+1)
			if err != nil {
				return nil, err
			}
			out = append(out, arg, strings.Join(values, ","))
			i = next - 1
		case strings.HasPrefix(arg, "--stages=") || strings.HasPrefix(arg, "-stages="):
			idx := strings.IndexByte(arg, '=')
			base := arg[:idx+1]
			values := splitListValues(arg[idx+1:])
			collected, next, err := collectStageValues(args, i+1)
			if err != nil && len(values) == 0 {
				return nil, err
			}
			values = append(values, collected...)
			if len(values) == 0 {
				return nil, stagesRequiredError()
			}
			out = append(out, base+strings.Join(values, ","))
			i = next - 1
		default:
			out = append(out, arg)
		}
	}
	return out, nil
}

func collectStageValues(args []string, start int) ([]string, int, error) {
	values := make([]string, 0, 2)
	i := start
	for ; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			break
		}
		values = append(values, splitListValues(args[i])...)
	}
	if len(values) == 0 {
		return nil, start, stagesRequiredError()
	}
	return values, i, nil
}

func stagesRequiredError() error {
	return fmt.Errorf("--stages requires at least one value; use all or one of: %s", strings.Join(runner.StageNames(), ", "))
}

// commandSpec describes one subcommand for the generated usage text.
type commandSpec struct {
	name    string
	summary string
	flags   func() *flag.FlagSet
}

func commandSpecs() []commandSpec {
	return []commandSpec{
		{
			name:    "config",
			summary: "Prepare editable bundle/inventory templates offline; blank planning values are allowed",
			flags:   func() *flag.FlagSet { return configcli.FlagSet("env_init") },
		},
		{
			name:    "plan",
			summary: "Parse the inventory and preview planned actions stage by stage; --plain prints text",
			flags:   func() *flag.FlagSet { fs, _ := newRunFlagSet("env_init plan"); return fs },
		},
		{
			name:    "apply",
			summary: "Write files and execute commands; root privileges are required; all-stage runs resume from saved progress",
			flags:   func() *flag.FlagSet { fs, _ := newRunFlagSet("env_init apply"); return fs },
		},
		{
			name:    "discover",
			summary: "Discover mgmt_ip plus rdmaN_name/rdmaN_ip for one or more hosts and write them back to the inventory",
			flags:   func() *flag.FlagSet { fs, _ := newDiscoverFlagSet(); return fs },
		},
		{
			name:    "check",
			summary: "Run performance checks; opens the interactive setup TUI when --hosts is omitted",
			flags:   func() *flag.FlagSet { fs, _ := newCheckFlagSet(); return fs },
		},
		{
			name:    "prune-backups",
			summary: "Remove the oldest backup sets under defaults.backup_root and keep the newest --keep entries",
			flags:   func() *flag.FlagSet { fs, _ := newPruneFlagSet(); return fs },
		},
		{
			name:    "status",
			summary: "Read-only diagnosis: which state blocks apply, whether recorded fingerprints still match, and what clears each item",
			flags:   func() *flag.FlagSet { fs, _ := newStatusFlagSet(); return fs },
		},
		{
			name:    "reset-state",
			summary: "Clear specific envinit state gates; prints the plan, then executes with no confirmation (use --dry-run to preview)",
			flags:   func() *flag.FlagSet { return runner.NewResetStateFlagSet() },
		},
	}
}

// usage is generated from the real flag sets, so it cannot drift away from the
// accepted parameters.
func usage() {
	var b strings.Builder
	b.WriteString("envinit\n\nUsage:\n  env_init <command> [flags]\n  env_init --version\n  env_init --help\n\nCommands:\n")
	specs := commandSpecs()
	for _, spec := range specs {
		fmt.Fprintf(&b, "  %-14s %s\n", spec.name, spec.summary)
	}
	for _, spec := range specs {
		fs := spec.flags()
		var flags strings.Builder
		fs.SetOutput(&flags)
		fs.PrintDefaults()
		fmt.Fprintf(&b, "\nenv_init %s [flags]\n%s", spec.name, flags.String())
	}
	b.WriteString("\nExit codes:\n  0 success (including --help)   1 stage failure   2 configuration error   3 user canceled   4 manual intervention required\n")
	b.WriteString("\nEvery command accepts --help and prints its own flags.\n")
	fmt.Fprint(os.Stderr, b.String())
}

// statusOptions holds the parsed `env_init status` command line. status is
// strictly read-only, so it deliberately exposes no --stages, no --restart, no
// --rerun-recorded and no recovery flag of any kind.
type statusOptions struct {
	inventoryPath string
	bundlePath    string
	host          string
	sheet         string
	root          string
	json          bool
	strict        bool
}

func newStatusFlagSet() (*flag.FlagSet, *statusOptions) {
	fs := flag.NewFlagSet("env_init status", flag.ContinueOnError)
	opts := &statusOptions{}
	fs.StringVar(&opts.inventoryPath, "inventory", "", "Path to the inventory file (.csv/.tsv/.txt/.xlsx); needed to recompute the current configuration fingerprint")
	fs.StringVar(&opts.bundlePath, "bundle", "", "Path to the offline installation bundle JSON; needed to recompute the current configuration fingerprint")
	fs.StringVar(&opts.host, "host", "", "hostname/mgmt_ip from the inventory (legacy host_id is accepted); auto-detect the current machine when omitted")
	fs.StringVar(&opts.sheet, "sheet", "", "Worksheet name for .xlsx inventories, defaults to the first sheet")
	fs.StringVar(&opts.root, "root", "/", "Observe the state directory of another filesystem root; lock occupancy is not determined under a non-default root")
	fs.BoolVar(&opts.json, "json", false, "Emit a machine-readable JSON document instead of text")
	fs.BoolVar(&opts.strict, "strict", false, "Exit 1 when any item is unknown, not only when something blocks")
	return fs, opts
}

// runStatus returns the process exit code instead of calling os.Exit itself, so
// the caller stays in control.
//
//	0  no blocking item
//	1  at least one blocking item (or, with --strict, at least one unknown item)
//	2  configuration error
func runStatus(args []string) int {
	fs, opts := newStatusFlagSet()
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		// Asking for usage text is a successful request, exactly like the main
		// CLI treats flag.ErrHelp.
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitConfigError
	}

	report, err := status.Collect(status.Options{
		InventoryPath: opts.inventoryPath,
		BundlePath:    opts.bundlePath,
		Host:          opts.host,
		Sheet:         opts.sheet,
		Root:          opts.root,
		Strict:        opts.strict,
		Version:       releaseVersion,
	}, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		var cfg *status.ConfigError
		if errors.As(err, &cfg) {
			return exitConfigError
		}
		return exitStageFailure
	}

	if opts.json {
		err = report.WriteJSON(os.Stdout)
	} else {
		err = report.WriteText(os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitConfigError
	}
	return report.ExitCode
}
