package checker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"envinit/internal/spec"
)

func Run(opts Options) (runErr error) {
	baseContext := opts.Context
	if baseContext == nil {
		baseContext = context.Background()
	}
	// An interrupt has to cancel the run instead of killing the process: only
	// then can the leftover servers be swept and the report be written.
	signalCtx, stopSignals := signal.NotifyContext(baseContext, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	go func() {
		<-signalCtx.Done()
		// Restore the default behavior so a second interrupt still terminates
		// a run that refuses to wind down.
		stopSignals()
	}()
	checkCtx, cancelCheck := context.WithCancel(signalCtx)
	defer cancelCheck()
	opts.Context = checkCtx
	var tuiOutput *os.File
	if opts.LiveOutput && !opts.DryRun {
		tuiOutput, _ = opts.Output.(*os.File)
	}
	if opts.Output == nil {
		opts.Output = io.Discard
	}
	consoleOutput := opts.Output
	opts.warnings = newCheckWarnings()
	opts.whitelist = newCounterWhitelist(opts.Bundle.Check.CounterWhitelist)
	if _, ok := opts.Output.(*synchronizedWriter); !ok {
		opts.Output = &synchronizedWriter{writer: opts.Output}
	}
	runBandwidth := opts.RunBandwidth
	runRDMAPing := opts.RunRDMAPing
	runXCCL := opts.RunXCCL
	if !runBandwidth && !runRDMAPing && !runXCCL {
		runBandwidth = true
	}
	runRDMATraffic := runBandwidth || runXCCL
	var tuiStages []string
	if runRDMAPing {
		tuiStages = append(tuiStages, checkTUIStagePing)
	}
	if runBandwidth {
		for _, mode := range normalizedBandwidthModes(opts.BandwidthModes) {
			tuiStages = append(tuiStages, bandwidthStageForMode(mode))
		}
	}
	if runXCCL {
		tuiStages = append(tuiStages, checkTUIStageXCCL)
	}
	// The report is always created: a run without the TUI used to leave no
	// report at all, so every result was lost with the terminal.
	reportStages := append([]string{"Preflight"}, tuiStages...)
	if tuiOutput == nil {
		// Without the TUI nothing fills the result tables, so only the raw log
		// and the warnings are meaningful.
		reportStages = nil
	}
	stagingDir := checkReportStagingDir()
	// A killed run leaves its raw logs behind; the next start cleans them up
	// instead of accumulating staging directories forever.
	sweepCheckReportStaging(stagingDir)
	report, err := newCheckReportIn(stagingDir, reportStages, opts.Hosts)
	if err != nil {
		return fmt.Errorf("prepare check report: %w", err)
	}
	defer report.close()
	opts.report = report
	// Registered before the TUI finish hook so it runs after it: the final logs
	// have to be in the archive.
	defer func() { persistCheckReport(consoleOutput, report, runErr) }()
	if tuiOutput != nil {
		opts.aborts = newCheckAbortManager(tuiStages)
		opts.checkTUI = startCheckTUI(os.Stdin, tuiOutput, append([]string{"Preflight"}, tuiStages...), checkCtx, cancelCheck, opts.aborts, report)
		opts.Output = opts.checkTUI
		defer func() { opts.checkTUI.Finish(runErr) }()
	} else {
		tee := newReportLogWriter(opts.Output, report)
		defer tee.flush()
		opts.Output = tee
	}
	targets, err := ResolveTargets(opts.Records, opts.Hosts)
	if err != nil {
		return err
	}
	if len(targets) < 2 && (runBandwidth || runRDMAPing) {
		return errors.New("bandwidth and rdma-ping checks require at least two hosts; single-host mode is supported only for --check-stage xccl")
	}
	targets = markLocalTargets(targets)
	{
		hosts := make([]string, 0, len(targets))
		for _, target := range targets {
			hosts = append(hosts, target.Name)
		}
		report.setHosts(hosts)
	}
	if !opts.DryRun {
		if opts.CommandRunner == nil {
			if err := preflightTargetConnectivity(checkCtx, opts.Bundle.Check, targets, opts.Output); err != nil {
				return err
			}
		}
		warnHostnameMismatches(opts, targets)
		// Counters are part of the verdict, so a missing ethtool stops the run
		// instead of producing a "clean" result with no data behind it.
		if err := preflightCounterTools(opts, targets); err != nil {
			return err
		}
	}
	fmt.Fprintf(opts.Output, "INFO %s\n", opts.counterWhitelist().summary())
	if runBandwidth && opts.Bundle.Check.Bandwidth.BandwidthQPs < 0 {
		return errors.New("bundle check.bandwidth.bandwidth_qps must not be negative")
	}
	if runBandwidth {
		if err := validateBandwidthDuration(opts.Bundle.Check.Bandwidth); err != nil {
			return err
		}
	}
	if runRDMATraffic {
		for _, group := range opts.Bundle.Check.Bandwidth.RDMAGroups {
			if err := validateGroup(group); err != nil {
				return err
			}
		}
	}
	resolvedGroups := resolvedRDMAGroups{}
	if runRDMATraffic {
		var err error
		resolvedGroups, err = resolveBandwidthGroups(opts, targets)
		if err != nil {
			return err
		}
		if runBandwidth {
			resolvedGroups, err = resolveXDRTopologyGroups(opts, targets, resolvedGroups)
			if err != nil {
				return err
			}
			if err := resolveBandwidthGIDs(opts, targets, resolvedGroups); err != nil {
				return err
			}
		}
	}
	var failures []string
	var bandwidthResults []Result
	nicBefore, nicFailures := collectNICCounterSnapshots(opts, targets, "before")
	failures = append(failures, nicFailures...)
	canceled := checkCancellationError(opts) != nil
	if runRDMAPing && !canceled {
		opts.checkTUI.SetActiveStage(checkTUIStagePing)
		pingOpts := opts
		finishStage := func() {}
		if opts.aborts != nil {
			pingOpts, finishStage = opts.aborts.beginStage(opts, checkTUIStagePing)
		}
		failures = append(failures, runRDMAPingChecks(pingOpts, targets)...)
		finishStage()
		canceled = checkCancellationError(opts) != nil
	}
	if runBandwidth && !canceled {
		for _, mode := range normalizedBandwidthModes(opts.BandwidthModes) {
			if err := validateBandwidthGIDArgs(opts.Bundle.Check.Bandwidth, mode, resolvedGroups); err != nil {
				return err
			}
			modeOpts := opts
			modeOpts.bandwidthMode = mode
			modeOpts.bandwidthStage = bandwidthStageForMode(mode)
			var modeResults []Result
			var modeFailures []string
			modeResults, modeFailures = runBandwidthMode(modeOpts, targets, resolvedGroups)
			bandwidthResults = append(bandwidthResults, modeResults...)
			failures = append(failures, modeFailures...)
			canceled = checkCancellationError(opts) != nil
			if canceled {
				break
			}
		}
	}
	if runXCCL && !canceled {
		opts.checkTUI.SetActiveStage(checkTUIStageXCCL)
		xcclOpts := opts
		xcclOpts.counterStage = checkTUIStageXCCL
		finishStage := func() {}
		if opts.aborts != nil {
			xcclOpts, finishStage = opts.aborts.beginStage(opts, checkTUIStageXCCL)
		}
		rdmaDeviceBefore, rdmaFailures := collectRDMADeviceCounterSnapshots(xcclOpts, targets, resolvedGroups, "before")
		failures = append(failures, rdmaFailures...)
		if err := runXCCLCheck(xcclOpts, targets, resolvedGroups); err != nil {
			failures = append(failures, err.Error())
			fmt.Fprintf(opts.Output, "FAIL xccl: %v\n", err)
		}
		if checkCancellationError(xcclOpts) == nil {
			rdmaDeviceAfter, afterFailures := collectRDMADeviceCounterSnapshots(xcclOpts, targets, resolvedGroups, "after")
			failures = append(failures, afterFailures...)
			failures = append(failures, compareRDMADeviceCounterSnapshots(xcclOpts, targets, resolvedGroups, rdmaDeviceBefore, rdmaDeviceAfter)...)
		}
		finishStage()
		canceled = checkCancellationError(opts) != nil
	}
	if runBandwidth && !canceled && (opts.checkTUI == nil || opts.DryRun) {
		printBandwidthResultTable(opts.Output, bandwidthResults)
	}
	if runBandwidth && opts.checkTUI == nil {
		printBandwidthFailureDetails(opts.Output, bandwidthResults)
	}
	if !canceled {
		nicAfter, nicFailures := collectNICCounterSnapshots(opts, targets, "after")
		failures = append(failures, nicFailures...)
		failures = append(failures, compareNICCounterSnapshots(opts, targets, nicBefore, nicAfter)...)
		canceled = checkCancellationError(opts) != nil
	}
	failures = append(failures, opts.aborts.failures()...)
	warnings := opts.warnings.list()
	printWarningsSummary(opts.Output, warnings)
	report.setWarnings(warnings)
	var finalErr error
	if canceled {
		finalErr = checkCancellationError(opts)
	} else if len(failures) > 0 {
		finalErr = fmt.Errorf("check failed: %s", strings.Join(failures, "; "))
		if opts.aborts.aborted() {
			// The operator stopped an item or a stage: that is a user abort, not
			// a failed check, and has to keep its own status and exit code.
			finalErr = fmt.Errorf("%w: %w", errCheckCanceled, finalErr)
		}
	}
	return finalErr
}

// persistCheckReport writes the report to the fixed path without waiting for a
// manual export. A failure here is reported but never changes the check verdict.
func persistCheckReport(output io.Writer, report *checkReport, runErr error) {
	report.finish(runErr)
	path := resolveCheckReportPath(report.started)
	if err := report.export(path); err != nil {
		fmt.Fprintf(output, "WARN check report could not be written to %s: %v\n", path, err)
		return
	}
	fmt.Fprintf(output, "INFO check report written to %s\n", path)
}

// minBandwidthDurationSeconds is the smallest duration perftest accepts for a
// duration-mode run: it requires the duration to exceed twice its margin, and
// no margin is passed any more, so anything below this is rejected up front
// instead of failing every stream.
const minBandwidthDurationSeconds = 5

func validateBandwidthDuration(cfg spec.CheckBandwidthConfig) error {
	if !cfg.RunByDuration {
		return nil
	}
	if cfg.Duration < minBandwidthDurationSeconds {
		return fmt.Errorf("bundle check.bandwidth.duration must be at least %d seconds when run_by_duration is true, got %d", minBandwidthDurationSeconds, cfg.Duration)
	}
	return nil
}

func runBandwidthMode(opts Options, targets []Target, resolvedGroups resolvedRDMAGroups) ([]Result, []string) {
	stage := opts.currentBandwidthStage()
	opts.counterStage = stage
	opts.checkTUI.SetActiveStage(stage)
	bandwidthOpts := opts
	finishStage := func() {}
	if opts.aborts != nil {
		bandwidthOpts, finishStage = opts.aborts.beginStage(opts, stage)
	}
	defer finishStage()
	rdmaBefore, counterFailures := collectRDMADeviceCounterSnapshots(bandwidthOpts, targets, resolvedGroups, "before")
	if bandwidthOpts.Bundle.Check.Bandwidth.MinGBitsMode() == "auto" && !bandwidthOpts.DryRun {
		bandwidthOpts.bandwidthSpeeds = collectBandwidthNICSpeeds(bandwidthOpts, targets)
	}
	if bandwidthOpts.LiveOutput && !bandwidthOpts.DryRun {
		bandwidthOpts.bandwidthLive = newBandwidthLiveTracker(bandwidthOpts, targets, resolvedGroups)
		registerBandwidthRetests(bandwidthOpts, targets, resolvedGroups)
	}
	var results []Result
	failures := append([]string(nil), counterFailures...)
	// Servers orphaned by an earlier interrupted run would keep this mode's
	// ports busy, so they are swept before any stream starts.
	sweepBandwidthOrphans(bandwidthOpts, targets, resolvedGroups, "before "+stage)
	// Whatever this mode leaves behind (an aborted item, a collection that could
	// not stop its server) is swept on the way out, including after an interrupt.
	defer sweepBandwidthOrphans(bandwidthOpts, targets, resolvedGroups, "after "+stage)
bandwidthLoop:
	for pairIndex, pair := range bandwidthPairs(targets) {
		pairOpts := bandwidthPairOptions(bandwidthOpts, targets, resolvedGroups, pairIndex)
		if checkCancellationError(bandwidthOpts) != nil {
			break bandwidthLoop
		}
		if pairOpts.Bundle.Check.Bandwidth.Parallel {
			batchResults, errs := runParallel(pairOpts, resolvedGroups, pair[0], pair[1])
			for _, err := range errs {
				failures = append(failures, err.Error())
			}
			for _, result := range batchResults {
				results = append(results, result)
				failures = appendBandwidthResultFailure(bandwidthOpts, failures, result)
			}
			continue
		}
		for _, stream := range bandwidthStreamsForTargets(pairOpts, pair[0], pair[1], resolvedGroups) {
			if checkCancellationError(bandwidthOpts) != nil {
				break bandwidthLoop
			}
			itemID := bandwidthStreamTUIIDForStage(stage, pair[0], pair[1], stream)
			itemOpts, finishItem := beginCheckItem(pairOpts, stage, itemID)
			bandwidthOpts.bandwidthLive.MarkRunning(pair[0], pair[1], []checkStream{stream})
			result, err := runStream(itemOpts, pair[0], pair[1], stream)
			finishItem()
			results = append(results, result)
			if err != nil {
				failures = append(failures, err.Error())
				bandwidthOpts.bandwidthLive.CompleteWithError(result, err)
				continue
			}
			bandwidthOpts.bandwidthLive.Complete(result)
			failures = appendBandwidthResultFailure(bandwidthOpts, failures, result)
		}
	}
	if checkCancellationError(bandwidthOpts) == nil {
		rdmaAfter, afterFailures := collectRDMADeviceCounterSnapshots(bandwidthOpts, targets, resolvedGroups, "after")
		failures = append(failures, afterFailures...)
		failures = append(failures, compareRDMADeviceCounterSnapshots(bandwidthOpts, targets, resolvedGroups, rdmaBefore, rdmaAfter)...)
	}
	return results, failures
}

func appendBandwidthResultFailure(opts Options, failures []string, result Result) []string {
	if opts.DryRun {
		return failures
	}
	if result.ClientError != "" || result.ServerError != "" {
		return failures
	}
	label := resultLabel(result)
	if !result.Measured {
		return append(failures, fmt.Sprintf("%s -> %s %s no bandwidth data was measured: %s", result.Client.Name, result.Server.Name, label, result.NoDataReason))
	}
	if !result.Passed {
		if result.ThresholdError != "" {
			failures = append(failures, fmt.Sprintf("%s -> %s %s %s", result.Client.Name, result.Server.Name, label, result.ThresholdError))
		} else if result.ThresholdKnown {
			failures = append(failures, fmt.Sprintf("%s -> %s %s %.2f Gbps below %.2f Gbps (%s threshold)", result.Client.Name, result.Server.Name, label, result.GBits, result.ThresholdGBits, result.ThresholdMode))
		}
	}
	return failures
}
