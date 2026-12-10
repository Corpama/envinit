package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"envinit/internal/spec"
	"envinit/internal/xpuvariant"
)

const (
	netplanDir             = "/etc/netplan"
	networkScriptsDir      = "/etc/sysconfig/network-scripts"
	nmDispatcherFile       = "/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes"
	routeDir               = "/etc/networkd-dispatcher/routable.d"
	localSbinDir           = "/usr/local/sbin"
	managementUdevFile     = "/etc/udev/rules.d/70-kunlun-management-net.rules"
	rdmaUdevFile           = "/etc/udev/rules.d/71-kunlun-rdma-net.rules"
	rdmaSelectedFile       = "/var/lib/envinit/selected_interfaces"
	defaultBackupRoot      = "/var/lib/envinit/backups"
	legacyRDMASelectedFile = "/etc/rdma/rdma_conf/selected_interfaces"
	sysctlFile             = "/etc/sysctl.conf"
	grubFile               = "/etc/default/grub"

	kunlunModprobeFile = "/etc/modprobe.d/kunlun.conf"

	postBootScript  = "/usr/local/sbin/kunlun-post-boot.sh"
	postBootService = "/etc/systemd/system/kunlun-post-boot.service"
)

const (
	xreCardModelP800 = "P800"
	xreCardModelP900 = "P900"
	p800PartNumberVC = xpuvariant.PartNumberVC
	p800PartNumberVD = xpuvariant.PartNumberVD
)

var stageOrder = []string{
	"hostname",
	"software",
	"ofed",
	"network",
	"xre",
	"xdr",
	"firmware",
	"container",
	"mlxconfig",
	"sysctl",
	"kernel",
	"post",
}

var knownStages = func() map[string]bool {
	out := map[string]bool{"all": true}
	for _, stage := range stageOrder {
		out[stage] = true
	}
	out["udev"] = true
	return out
}()

type App struct {
	Bundle                  spec.Bundle
	Machine                 spec.MachineConfig
	Root                    string
	DryRun                  bool
	InteractiveDryRunReview bool
	Stages                  map[string]bool
	Output                  io.Writer `json:"-"`
	HostSpecified           bool
	ResumeApply             bool
	ResetApplyProgress      bool
	RerunRecorded           bool
	AbandonNetworkChange    bool
	ConfirmAll              bool
	Version                 string
	interruptCtx            context.Context

	networkApplyDeferred       bool
	deferredNetworkApply       bool
	networkRollbackActive      bool
	confirmedInterfaceBindings []interfaceBinding
	interfaceBindingsConfirmed bool
	udevRulesPersisted         bool
	now                        func() time.Time
	runStageOverride           func(string) error
	applySourceRecord          spec.MachineRecord
	hasApplySourceRecord       bool
	managedFileRevision        uint64
	currentStageTimeout        time.Duration
	networkTransaction         *networkTransaction
	networkWorker              bool
	applyUnlock                func()
	probeBlocked               error
}

func New(bundle spec.Bundle, records []spec.MachineRecord, host string, root string, dryRun bool, stages map[string]bool, out io.Writer) (*App, error) {
	if root == "" {
		root = "/"
	}
	ifaceByMAC, localMACs, err := localInterfaceIndex(root)
	if err != nil {
		return nil, err
	}
	record, err := matchMachine(records, host, root, localMACs)
	if err != nil {
		return nil, err
	}

	machine, err := spec.ResolveMachine(bundle, record, ifaceByMAC)
	if err != nil {
		return nil, err
	}

	if out == nil {
		out = io.Discard
	}
	app := &App{
		Bundle:               bundle,
		Machine:              machine,
		Root:                 root,
		DryRun:               dryRun,
		Stages:               stages,
		Output:               out,
		HostSpecified:        strings.TrimSpace(host) != "",
		applySourceRecord:    record,
		hasApplySourceRecord: true,
		now:                  time.Now,
	}
	if app.configureManagementNetwork() && app.nicBindingReviewRequired() {
		// Resolving the management interfaces probes physical NICs and can ask
		// for confirmation, so it belongs to the network and udev stages only. A
		// standalone sysctl, mlxconfig, post or hostname run must not probe NICs
		// or fail on a missing management candidate. Describe and the plan
		// preview report the skipped resolution instead of an empty member list.
		if err := app.ensureAutoManagementInterfaces(); err != nil {
			return nil, err
		}
	}
	return app, nil
}

// ManagementInterfacesResolved reports whether this run resolved the management
// interfaces against the host. It is false when the network and udev stages are
// not selected, in which case the member list is not observed rather than empty.
func (a *App) ManagementInterfacesResolved() bool {
	return a.configureManagementNetwork() && a.nicBindingReviewRequired()
}

func (a *App) Apply() error {
	if !a.DryRun {
		if a.Root != "" && a.Root != "/" {
			return errors.New("apply mode does not support an alternate filesystem root")
		}
		if os.Geteuid() != 0 {
			return errors.New("apply mode must be run as root")
		}
		if err := requireApplyTTY(); err != nil {
			return err
		}
		interruptCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stopSignals()
		a.interruptCtx = interruptCtx
		unlock, err := acquireExecutionLockWithHolder(a.targetPath("/var/lib/envinit/apply.lock"), executionLockHolder{
			PID:       os.Getpid(),
			StartedAt: time.Now().UTC(),
			Version:   a.Version,
			Stage:     "startup",
		})
		if err != nil {
			return err
		}
		a.applyUnlock = unlock
		defer func() {
			if a.applyUnlock != nil {
				a.applyUnlock()
				a.applyUnlock = nil
			}
		}()
		// The lock is held, so no other apply owns the leftovers of an earlier
		// interrupted run: clean them up and start recording this run.
		sweepTempArtifacts(a.Root)
		enableTempJournal(a.Root)
		defer disableTempJournal()
		// An interrupted probe is recovered when possible. When it cannot be
		// recovered, only the stages that need the probed NIC are refused, so a
		// run such as --stages software is not blocked by an unrelated NIC.
		if err := a.recoverInterruptedProbe(); err != nil {
			a.probeBlocked = err
			a.logf("warning: RDMA probe recovery did not finish: %v", err)
			a.logf("stages that need the probed NIC (network, udev) are refused until it is fixed; after fixing the interface, delete %s and rerun", a.targetPath(probeRecoveryFile))
		}
		if a.AbandonNetworkChange {
			if err := a.abandonNetworkChange(); err != nil {
				return err
			}
		}
		if err := a.recoverInterruptedNetworkChange(); err != nil {
			return err
		}
	}
	if err := a.runSelectedStages(); err != nil {
		return a.wrapInterrupt(err)
	}
	if a.stageEnabled("udev") && !a.stageEnabled("network") {
		if err := a.runStage("udev"); err != nil {
			return a.wrapInterrupt(err)
		}
	}
	if !a.DryRun {
		if _, err := a.PruneBackups(defaultBackupRetention); err != nil {
			a.logf("warning: could not prune old backups: %v", err)
		}
	}
	return nil
}

// wrapInterrupt turns a failure that was caused by SIGINT/SIGTERM into an
// orderly-stop result, after the stage-specific cleanup already ran.
func (a *App) wrapInterrupt(err error) error {
	if err == nil || a.interruptCtx == nil || a.interruptCtx.Err() == nil {
		return err
	}
	a.logf("stopped safely after an interrupt; rerun to continue from the saved progress")
	return fmt.Errorf("%w: %w", ErrInterrupted, err)
}

func (a *App) interrupted() bool {
	return a.interruptCtx != nil && a.interruptCtx.Err() != nil
}

func (a *App) runSelectedStages() error {
	if a.ResumeApply && !a.DryRun && a.Stages["all"] {
		return a.runStagesWithProgress()
	}
	for _, stage := range stageOrder {
		if !a.stageEnabled(stage) {
			continue
		}
		if err := a.executeStage(stage); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) executeStage(stage string) error {
	if a.runStageOverride != nil {
		return a.runStageOverride(stage)
	}
	return a.runStage(stage)
}

func requireApplyTTY() error {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("apply mode requires an interactive TTY; run from a local console or an SSH session allocated with a TTY, not a non-interactive remote command: %w", err)
	}
	_ = tty.Close()
	return nil
}

// stageNeedsProbedNIC reports the stages that touch the RDMA NIC an interrupted
// probe may have left in a temporary state.
func stageNeedsProbedNIC(stage string) bool {
	switch stage {
	case "network", "udev":
		return true
	default:
		return false
	}
}

func (a *App) runStage(stage string) error {
	a.logf("==> stage: %s", stage)
	if a.probeBlocked != nil && stageNeedsProbedNIC(stage) {
		return fmt.Errorf("%w: stage %s needs the NIC left behind by an interrupted RDMA probe (%v); fix the interface and delete %s, or rerun with stages that do not touch RDMA NICs", ErrManualIntervention, stage, a.probeBlocked, a.targetPath(probeRecoveryFile))
	}
	if !a.DryRun {
		updateLockHolderStage(a.targetPath("/var/lib/envinit/apply.lock"), stage)
	}
	previousTimeout := a.currentStageTimeout
	a.currentStageTimeout = a.Bundle.ApplyTimeouts.StageTimeout(stage)
	defer func() { a.currentStageTimeout = previousTimeout }()
	switch stage {
	case "hostname":
		return a.ensureHostname()
	case "network":
		return a.runNetworkStage()
	case "udev":
		return a.runUdevStage()
	case "software":
		return a.runAPTStage()
	case "ofed":
		return a.runVendorStage("ofed", a.Bundle.Artifacts.OFEDArchive, a.runOFEDStage)
	case "xre":
		return a.runVendorStage("xre", a.Bundle.Artifacts.XREInstaller, a.runXREStage)
	case "xdr":
		return a.runVendorStage("xdr", a.Bundle.Artifacts.XDRArchive, a.runXDRStage)
	case "firmware":
		return a.runVendorStage("firmware", a.Bundle.Artifacts.FirmwareArchive, a.runFirmwareStage)
	case "container":
		return a.runContainerStage()
	case "mlxconfig":
		return a.runMlxConfigStage()
	case "sysctl":
		return a.runSysctlStage()
	case "kernel":
		return a.runKernelStage()
	case "post":
		return a.runPostStage()
	default:
		return fmt.Errorf("unknown stage %q", stage)
	}
}

// StageNames lists every accepted stage name in execution order, so error
// messages and usage text can name the real set instead of a stale copy.
func StageNames() []string {
	names := append([]string(nil), stageOrder...)
	return append(names, "udev")
}

func CanonicalStage(stage string) (string, bool) {
	stage = strings.TrimSpace(strings.ToLower(stage))
	switch stage {
	case "hostname", "host-name", "host_name", "hostnames":
		return "hostname", true
	case "software", "software-repo", "software_repo", "softwarerepo", "packages", "package", "repo", "apt", "yum":
		return "software", true
	case "kernel", "kernel-params", "kernel_params", "kernelparams", "kernel-param", "kernel_param", "kernelparam", "boot-params", "boot_params", "bootparams", "iommu":
		return "kernel", true
	default:
		return stage, knownStages[stage]
	}
}

func (a *App) stageEnabled(stage string) bool {
	if a.Stages["all"] || a.Stages[stage] {
		return true
	}
	return (stage == "software" && a.Stages["apt"]) || (stage == "kernel" && a.Stages["iommu"])
}

const (
	postBootCustomBegin = "# BEGIN CUSTOM ACTIONS"
	postBootCustomEnd   = "# END CUSTOM ACTIONS"
)
