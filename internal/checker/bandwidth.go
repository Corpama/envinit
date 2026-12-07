package checker

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"envinit/internal/spec"
)

func validateGroup(group spec.CheckRDMAGroup) error {
	if strings.TrimSpace(group.IBDevice) == "" {
		return fmt.Errorf("check.bandwidth.rdma_groups[].ib_device is required")
	}
	return nil
}

func runParallel(opts Options, groupsByTarget resolvedRDMAGroups, server Target, client Target) ([]Result, []error) {
	streams := bandwidthStreamsForTargets(opts, server, client, groupsByTarget)
	batches := bandwidthStreamBatchesFromStreams(streams)
	if opts.DryRun {
		dryRunConfig := opts.Bundle.Check.Bandwidth
		dryRunConfig.MinGBitsAuto = false
		dryRunConfig.MinGBits = 0
		results := make([]Result, 0)
		for batchIndex, batch := range batches {
			fmt.Fprintf(opts.Output, "dry-run bandwidth batch %d %s -> %s: %d stream(s)\n", batchIndex+1, client.Name, server.Name, len(batch))
			for _, stream := range batch {
				serverArgs := ibWriteBWArgsForMode(opts.Bundle.Check.Bandwidth, stream.ServerGroup, stream.ServerOffset, "", stream.Port, opts.currentBandwidthMode())
				clientArgs := ibWriteBWArgsForMode(opts.Bundle.Check.Bandwidth, stream.ClientGroup, stream.ClientOffset, bandwidthAddressForMode(opts, server, stream), stream.Port, opts.currentBandwidthMode())
				fmt.Fprintf(opts.Output, "dry-run server %s: %s\n", server.Name, shellJoin(serverArgs))
				fmt.Fprintf(opts.Output, "dry-run client %s: %s\n", client.Name, shellJoin(clientArgs))
				results = append(results, resultFromOutput(dryRunConfig, server, client, stream, "", true))
			}
		}
		return results, nil
	}

	var results []Result
	var errs []error
	for _, batch := range batches {
		if checkCancellationError(opts) != nil {
			break
		}
		batchResults, batchErrs := runParallelBatch(opts, server, client, batch)
		results = append(results, batchResults...)
		errs = append(errs, batchErrs...)
	}
	return results, errs
}

// bandwidthPairs enumerates every ordered (server, client) pair in a stable
// order. Port allocation, the live table and the runner all use this order so
// they always agree on which port belongs to which stream.
func bandwidthPairs(targets []Target) [][2]Target {
	pairs := make([][2]Target, 0, len(targets)*(len(targets)-1))
	for i := 0; i < len(targets); i++ {
		for j := i + 1; j < len(targets); j++ {
			pairs = append(pairs, [2]Target{targets[i], targets[j]}, [2]Target{targets[j], targets[i]})
		}
	}
	return pairs
}

// bandwidthStreamCount reports how many ports one pair consumes.
func bandwidthStreamCount(cfg spec.CheckBandwidthConfig, serverGroups, clientGroups []spec.CheckRDMAGroup) int {
	return len(bandwidthStreamsForGroupsAtPort(cfg, serverGroups, clientGroups, 0))
}

// bandwidthPairPortOffset sums the streams of every earlier pair. Each test
// group therefore gets its own port block instead of restarting at the base
// port, so a server left behind by an interrupted run can never block a later
// group.
func bandwidthPairPortOffset(cfg spec.CheckBandwidthConfig, targets []Target, groups resolvedRDMAGroups, pairIndex int) int {
	pairs := bandwidthPairs(targets)
	offset := 0
	for index := 0; index < pairIndex && index < len(pairs); index++ {
		pair := pairs[index]
		offset += bandwidthStreamCount(cfg, groups[targetKey(pair[0])], groups[targetKey(pair[1])])
	}
	return offset
}

// bandwidthPortRange returns the inclusive port block this run may use.
func bandwidthPortRange(cfg spec.CheckBandwidthConfig, targets []Target, groups resolvedRDMAGroups) (int, int) {
	base := bandwidthBasePort(cfg)
	total := 0
	for _, pair := range bandwidthPairs(targets) {
		total += bandwidthStreamCount(cfg, groups[targetKey(pair[0])], groups[targetKey(pair[1])])
	}
	if total <= 0 {
		return base, base
	}
	return base, base + total - 1
}

// bandwidthPairOptions returns options carrying the port offset of one pair.
func bandwidthPairOptions(opts Options, targets []Target, groups resolvedRDMAGroups, pairIndex int) Options {
	pairOpts := opts
	pairOpts.bandwidthPortOffset = bandwidthPairPortOffset(opts.Bundle.Check.Bandwidth, targets, groups, pairIndex)
	return pairOpts
}

func resolveStreamGroups(groupsByTarget resolvedRDMAGroups, server Target, client Target, stream checkStream) checkStream {
	if groups := groupsByTarget[targetKey(server)]; stream.ServerRDMAIndex >= 0 && stream.ServerRDMAIndex < len(groups) {
		stream.ServerGroup = groups[stream.ServerRDMAIndex]
	}
	if groups := groupsByTarget[targetKey(client)]; stream.ClientRDMAIndex >= 0 && stream.ClientRDMAIndex < len(groups) {
		stream.ClientGroup = groups[stream.ClientRDMAIndex]
	}
	return stream
}

func runParallelBatch(opts Options, server Target, client Target, streams []checkStream) ([]Result, []error) {
	type serverProcess struct {
		stream checkStream
		pid    string
		log    string
		opts   Options
		finish func()
	}
	processes := make([]serverProcess, 0, len(streams))
	results := make([]Result, 0, len(streams))
	var errs []error
	for _, stream := range streams {
		itemOpts, finishItem := beginCheckItem(opts, opts.currentBandwidthStage(), bandwidthStreamTUIIDForStage(opts.currentBandwidthStage(), server, client, stream))
		serverArgs := ibWriteBWArgsForMode(opts.Bundle.Check.Bandwidth, stream.ServerGroup, stream.ServerOffset, "", stream.Port, opts.currentBandwidthMode())
		logPath := fmt.Sprintf("/tmp/envinit-check-%s-%d-%d.log", sanitizeName(stream.ServerGroup.IBDevice), stream.Port, time.Now().UnixNano())
		serverCmd := bandwidthServerStartCommand(serverArgs, logPath)
		pid, err := runCheckCommand(itemOpts, server, serverCmd)
		if err != nil {
			serverOutput, cleanupErr := collectBandwidthServerOutputDetached(itemOpts, server, "", logPath, stream.Port)
			streamErr := fmt.Errorf("start server on %s %s: %w", server.Name, streamLabel(stream), err)
			serverError := streamErr.Error()
			warnBandwidthLogCollection(itemOpts, server, stream, cleanupErr)
			result := failedBandwidthResult(opts.Bundle.Check.Bandwidth, server, client, stream, "", serverOutput, "", serverError)
			results = append(results, result)
			errs = append(errs, streamErr)
			opts.bandwidthLive.CompleteWithError(result, err)
			finishItem()
			continue
		}
		processes = append(processes, serverProcess{stream: stream, pid: strings.TrimSpace(pid), log: logPath, opts: itemOpts, finish: finishItem})
	}
	if len(processes) == 0 {
		return results, errs
	}
	runningStreams := make([]checkStream, 0, len(processes))
	for _, process := range processes {
		runningStreams = append(runningStreams, process.stream)
	}
	opts.bandwidthLive.MarkRunning(server, client, runningStreams)
	if err := waitContext(checkContext(opts), 800*time.Millisecond); err != nil {
		for _, process := range processes {
			serverOutput, _ := collectBandwidthServerOutputDetached(process.opts, server, process.pid, process.log, process.stream.Port)
			result := failedBandwidthResult(opts.Bundle.Check.Bandwidth, server, client, process.stream, "", serverOutput, err.Error(), "")
			results = append(results, result)
			opts.bandwidthLive.CompleteWithError(result, checkCancellationError(opts))
			process.finish()
		}
		return results, append(errs, checkCancellationError(opts))
	}

	type streamResult struct {
		index  int
		result Result
		err    error
	}
	ch := make(chan streamResult, len(processes))
	var wg sync.WaitGroup
	for index, process := range processes {
		index := index
		process := process
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer process.finish()
			clientArgs := ibWriteBWArgsForMode(opts.Bundle.Check.Bandwidth, process.stream.ClientGroup, process.stream.ClientOffset, bandwidthAddressForMode(opts, server, process.stream), process.stream.Port, opts.currentBandwidthMode())
			clientOutput, clientErr := runCheckCommandWithTimeout(process.opts, client, shellJoin(clientArgs), bandwidthClientTimeout(opts.Bundle.Check.Bandwidth))
			serverOutput, serverErr := collectBandwidthServerOutput(process.opts, server, process.pid, process.log, process.stream.Port)
			result := resultFromOutput(opts.Bundle.Check.Bandwidth, server, client, process.stream, clientOutput, false)
			result.ServerOutput = serverOutput
			var runErr error
			if clientErr != nil {
				result.ClientError = clientErr.Error()
				runErr = fmt.Errorf("run client on %s against %s %s: %w", client.Name, server.Name, streamLabel(process.stream), clientErr)
				result.Passed = false
			}
			// Log collection is diagnostics: a failure here must not turn a
			// measured stream into a failed one.
			warnBandwidthLogCollection(process.opts, server, process.stream, serverErr)
			ch <- streamResult{index: index, result: result, err: runErr}
		}()
	}
	go func() {
		wg.Wait()
		close(ch)
	}()

	ordered := make([]*Result, len(processes))
	for item := range ch {
		ordered[item.index] = &item.result
		opts.bandwidthLive.CompleteWithError(item.result, item.err)
		if item.err != nil {
			errs = append(errs, item.err)
			continue
		}
	}
	for _, result := range ordered {
		if result != nil {
			results = append(results, *result)
		}
	}
	return results, errs
}

func runStream(opts Options, server Target, client Target, stream checkStream) (Result, error) {
	serverArgs := ibWriteBWArgsForMode(opts.Bundle.Check.Bandwidth, stream.ServerGroup, stream.ServerOffset, "", stream.Port, opts.currentBandwidthMode())
	clientArgs := ibWriteBWArgsForMode(opts.Bundle.Check.Bandwidth, stream.ClientGroup, stream.ClientOffset, bandwidthAddressForMode(opts, server, stream), stream.Port, opts.currentBandwidthMode())

	if opts.DryRun {
		fmt.Fprintf(opts.Output, "dry-run server %s: %s\n", server.Name, shellJoin(serverArgs))
		fmt.Fprintf(opts.Output, "dry-run client %s: %s\n", client.Name, shellJoin(clientArgs))
		dryRunConfig := opts.Bundle.Check.Bandwidth
		dryRunConfig.MinGBitsAuto = false
		dryRunConfig.MinGBits = 0
		return resultFromOutput(dryRunConfig, server, client, stream, "", true), nil
	}

	logPath := fmt.Sprintf("/tmp/envinit-check-%s-%d-%d.log", sanitizeName(stream.ServerGroup.IBDevice), stream.Port, time.Now().UnixNano())
	serverCmd := bandwidthServerStartCommand(serverArgs, logPath)
	pid, err := runCheckCommand(opts, server, serverCmd)
	if err != nil {
		serverOutput, cleanupErr := collectBandwidthServerOutputDetached(opts, server, "", logPath, stream.Port)
		streamErr := fmt.Errorf("start server on %s: %w", server.Name, err)
		serverError := streamErr.Error()
		warnBandwidthLogCollection(opts, server, stream, cleanupErr)
		return failedBandwidthResult(opts.Bundle.Check.Bandwidth, server, client, stream, "", serverOutput, "", serverError), streamErr
	}
	pid = strings.TrimSpace(pid)
	if err := waitContext(checkContext(opts), 800*time.Millisecond); err != nil {
		serverOutput, serverErr := collectBandwidthServerOutputDetached(opts, server, pid, logPath, stream.Port)
		cancelErr := checkCancellationError(opts)
		warnBandwidthLogCollection(opts, server, stream, serverErr)
		return failedBandwidthResult(opts.Bundle.Check.Bandwidth, server, client, stream, "", serverOutput, cancelErr.Error(), ""), cancelErr
	}

	clientOutput, clientErr := runCheckCommandWithTimeout(opts, client, shellJoin(clientArgs), bandwidthClientTimeout(opts.Bundle.Check.Bandwidth))
	serverOutput, serverErr := collectBandwidthServerOutput(opts, server, pid, logPath, stream.Port)
	result := resultFromOutput(opts.Bundle.Check.Bandwidth, server, client, stream, clientOutput, false)
	result.ServerOutput = serverOutput
	var runErr error
	if clientErr != nil {
		result.ClientError = clientErr.Error()
		runErr = fmt.Errorf("run client on %s against %s: %w", client.Name, server.Name, clientErr)
		result.Passed = false
	}
	// Log collection is diagnostics: a failure here must not turn a measured
	// stream into a failed one.
	warnBandwidthLogCollection(opts, server, stream, serverErr)
	return result, runErr
}

// warnBandwidthLogCollection reports a log-collection problem without touching
// the measurement verdict.
func warnBandwidthLogCollection(opts Options, server Target, stream checkStream, err error) {
	if err == nil {
		return
	}
	message := fmt.Sprintf("bandwidth server log collection on %s %s: %v", server.Name, streamLabel(stream), err)
	opts.warnf("%s", message)
	fmt.Fprintf(opts.Output, "WARN %s\n", message)
}

// bandwidthClientTimeout bounds one ib_write_bw client run: the configured
// duration plus generous overhead, never below the generic command deadline.
func bandwidthClientTimeout(cfg spec.CheckBandwidthConfig) time.Duration {
	timeout := defaultRemoteCommandTimeout
	if cfg.RunByDuration && cfg.Duration > 0 {
		if candidate := time.Duration(cfg.Duration)*time.Second + 5*time.Minute; candidate > timeout {
			timeout = candidate
		}
	}
	return timeout
}

// validServerPID keeps only a single pure decimal process id. Anything else
// (empty output, several ids, shell noise) is discarded so the remote kill can
// never target an unrelated process; the command-line fallback below covers it.
func validServerPID(pid string) string {
	pid = strings.TrimSpace(pid)
	if pid == "" || len(pid) > 10 {
		return ""
	}
	for _, char := range pid {
		if char < '0' || char > '9' {
			return ""
		}
	}
	value, err := strconv.Atoi(pid)
	if err != nil || value <= 1 {
		return ""
	}
	return pid
}

// bandwidthKillByPortCommand kills every ib_write_bw whose command line carries
// this port, which also removes servers orphaned by an interrupted run.
func bandwidthKillByPortCommand(port int) string {
	return fmt.Sprintf(`for q in $(pgrep -x ib_write_bw 2>/dev/null || true); do cmd=$(tr '\0' ' ' < /proc/$q/cmdline 2>/dev/null || true); case "$cmd" in *" -p %d "*|*" -p %d") kill "$q" >/dev/null 2>&1 || true ;; esac; done`, port, port)
}

func bandwidthServerCollectCommand(pid, pidPath, logPath string, port int) string {
	parts := []string{
		"sleep 0.1",
		fmt.Sprintf("p=%s", shellQuote(pid)),
		fmt.Sprintf("if [ -f %s ]; then p=$(cat %s 2>/dev/null || true); fi", shellQuote(pidPath), shellQuote(pidPath)),
		"case \"$p\" in ''|*[!0-9]*) ;; *) kill \"$p\" >/dev/null 2>&1 || true ;; esac",
	}
	if port > 0 {
		parts = append(parts, bandwidthKillByPortCommand(port))
	}
	parts = append(parts,
		"sleep 0.05",
		fmt.Sprintf("if [ -f %s ]; then cat %s; fi", shellQuote(logPath), shellQuote(logPath)),
		fmt.Sprintf("rm -f %s %s", shellQuote(logPath), shellQuote(pidPath)),
	)
	return strings.Join(parts, "; ")
}

// collectBandwidthServerOutput stops the server, reads its log and removes the
// log/pid files. It runs on the check context so an operator can abort it, and
// under its own short deadline so a wedged remote shell cannot stall the item.
func collectBandwidthServerOutput(opts Options, server Target, pid, logPath string, port int) (string, error) {
	command := bandwidthServerCollectCommand(validServerPID(pid), logPath+".pid", logPath, port)
	return runCheckCommandWithTimeout(opts, server, command, shortCommandTimeout)
}

// collectBandwidthServerOutputDetached is the cleanup variant used after the
// check was canceled: it still has to stop the server and read its log.
func collectBandwidthServerOutputDetached(opts Options, server Target, pid, logPath string, port int) (string, error) {
	command := bandwidthServerCollectCommand(validServerPID(pid), logPath+".pid", logPath, port)
	return runCleanupCommand(opts, server, command, shortCommandTimeout)
}

// bandwidthOrphanSweepCommand kills every ib_write_bw still listening inside
// this run's port block and prints what it removed.
func bandwidthOrphanSweepCommand(minPort, maxPort int) string {
	return fmt.Sprintf(`for q in $(pgrep -x ib_write_bw 2>/dev/null || true); do cmd=$(tr '\0' ' ' < /proc/$q/cmdline 2>/dev/null || true); port=$(printf '%%s' "$cmd" | sed -n 's/.* -p \([0-9][0-9]*\).*/\1/p'); [ -n "$port" ] || continue; if [ "$port" -ge %d ] && [ "$port" -le %d ]; then kill "$q" >/dev/null 2>&1 || true; printf 'killed orphan ib_write_bw pid=%%s cmd=%%s\n' "$q" "$cmd"; fi; done`, minPort, maxPort)
}

// sweepBandwidthOrphans is a best-effort cleanup of servers left behind by an
// interrupted run. It never fails the check; problems are reported as warnings.
func sweepBandwidthOrphans(opts Options, targets []Target, groups resolvedRDMAGroups, reason string) {
	if opts.DryRun || len(targets) == 0 {
		return
	}
	minPort, maxPort := bandwidthPortRange(opts.Bundle.Check.Bandwidth, targets, groups)
	command := bandwidthOrphanSweepCommand(minPort, maxPort)
	for _, target := range targets {
		output, err := runCleanupCommand(opts, target, command, shortCommandTimeout)
		if err != nil {
			opts.warnf("bandwidth orphan sweep on %s (%s): %v", target.Name, reason, err)
			continue
		}
		if text := strings.TrimSpace(output); text != "" {
			fmt.Fprintf(opts.Output, "INFO bandwidth orphan sweep %s (%s, ports %d-%d):\n%s\n", target.Name, reason, minPort, maxPort, text)
		}
	}
}

func bandwidthServerStartCommand(serverArgs []string, logPath string) string {
	pidPath := logPath + ".pid"
	return fmt.Sprintf("nohup %s > %s 2>&1 & p=$!; printf '%%s\\n' \"$p\" > %s; printf '%%s\\n' \"$p\"",
		shellJoin(serverArgs), shellQuote(logPath), shellQuote(pidPath))
}

func failedBandwidthResult(cfg spec.CheckBandwidthConfig, server, client Target, stream checkStream, clientOutput, serverOutput, clientError, serverError string) Result {
	result := pendingBandwidthResultForConfig(cfg, server, client, stream)
	result.Passed = false
	result.ClientOutput = clientOutput
	result.Output = clientOutput
	result.ServerOutput = serverOutput
	result.ClientError = clientError
	result.ServerError = serverError
	return result
}

func resultFromOutput(cfg spec.CheckBandwidthConfig, server Target, client Target, stream checkStream, output string, dryRun bool) Result {
	gbits, noDataReason, ok := parseBandwidthGBitsDetailed(output)
	if !ok {
		gbits = math.NaN()
	}
	serverTopology := groupTopologyLink(stream.ServerGroup, stream.ServerOffset)
	clientTopology := groupTopologyLink(stream.ClientGroup, stream.ClientOffset)
	result := Result{
		Server:          server,
		Client:          client,
		ServerGroup:     stream.ServerGroup,
		ClientGroup:     stream.ClientGroup,
		ServerRDMAIndex: stream.ServerRDMAIndex,
		ClientRDMAIndex: stream.ClientRDMAIndex,
		ServerXP:        stream.ServerOffset,
		ClientXP:        stream.ClientOffset,
		ServerTopology:  serverTopology,
		ClientTopology:  clientTopology,
		Degraded:        topologyLinkDegraded(serverTopology) || topologyLinkDegraded(clientTopology),
		Port:            stream.Port,
		GBits:           gbits,
		Passed:          true,
		Output:          output,
		ClientOutput:    output,
	}
	result.ClientMaxMbps = stream.ClientSpeed.MaximumMbps
	result.ServerMaxMbps = stream.ServerSpeed.MaximumMbps
	result.ClientNowMbps = stream.ClientSpeed.CurrentMbps
	result.ServerNowMbps = stream.ServerSpeed.CurrentMbps
	result.ClientSpeedError = stream.ClientSpeed.Error
	result.ServerSpeedError = stream.ServerSpeed.Error
	applyBandwidthThreshold(cfg, &result, ok)
	result.DryRun = dryRun
	result.Measured = ok
	if !ok && !dryRun {
		// No measurement is a failure, not a pass: the threshold was never
		// compared against anything.
		result.NoDataReason = noDataReason
		result.Passed = false
	}
	return result
}

func applyBandwidthThreshold(cfg spec.CheckBandwidthConfig, result *Result, measured bool) {
	result.ThresholdMode = cfg.MinGBitsMode()
	switch result.ThresholdMode {
	case "manual":
		result.ThresholdKnown = true
		result.ThresholdGBits = cfg.MinGBits
	case "auto":
		if result.ClientMaxMbps <= 0 || result.ServerMaxMbps <= 0 {
			result.ThresholdError = fmt.Sprintf("auto threshold unavailable: client max=%s (%s), server max=%s (%s)", bandwidthSpeedLabel(result.ClientMaxMbps), firstNonEmpty(result.ClientSpeedError, "no maximum speed"), bandwidthSpeedLabel(result.ServerMaxMbps), firstNonEmpty(result.ServerSpeedError, "no maximum speed"))
			result.Passed = false
			return
		}
		result.ThresholdKnown = true
		result.BaselineGBits = float64(minInt(result.ClientMaxMbps, result.ServerMaxMbps)) / 1000
		result.ThresholdGBits = result.BaselineGBits * bandwidthAutoThresholdRatio
	case "disabled":
		result.Passed = true
		return
	}
	if measured {
		result.Passed = !math.IsNaN(result.GBits) && result.GBits >= result.ThresholdGBits
	}
}

func bandwidthStreamsForGroups(cfg spec.CheckBandwidthConfig, serverGroups, clientGroups []spec.CheckRDMAGroup) []checkStream {
	return bandwidthStreamsForGroupsAtPort(cfg, serverGroups, clientGroups, bandwidthBasePort(cfg))
}

func bandwidthStreamsForGroupsAtPort(cfg spec.CheckBandwidthConfig, serverGroups, clientGroups []spec.CheckRDMAGroup, port int) []checkStream {
	streams := make([]checkStream, 0)
	mmapEnabled := strings.TrimSpace(cfg.MmapDevice) != ""
	for clientGroupIndex, clientGroup := range clientGroups {
		clientOffsets := []string{""}
		if mmapEnabled {
			clientOffsets = clientGroup.XPUOffsets
		}
		for serverGroupIndex, serverGroup := range serverGroups {
			serverOffsets := []string{""}
			if mmapEnabled {
				serverOffsets = serverGroup.XPUOffsets
			}
			for _, clientOffset := range clientOffsets {
				for _, serverOffset := range serverOffsets {
					streams = append(streams, checkStream{
						ServerGroup:     serverGroup,
						ServerRDMAIndex: serverGroupIndex,
						ClientGroup:     clientGroup,
						ClientRDMAIndex: clientGroupIndex,
						ServerOffset:    strings.TrimSpace(serverOffset),
						ClientOffset:    strings.TrimSpace(clientOffset),
						Port:            port,
					})
					port++
				}
			}
		}
	}
	return streams
}

func bandwidthStreamBatches(cfg spec.CheckBandwidthConfig) [][]checkStream {
	return bandwidthStreamBatchesForGroups(cfg, cfg.RDMAGroups, cfg.RDMAGroups)
}

func bandwidthStreamBatchesForGroups(cfg spec.CheckBandwidthConfig, serverGroups, clientGroups []spec.CheckRDMAGroup) [][]checkStream {
	streams := bandwidthStreamsForGroups(cfg, serverGroups, clientGroups)
	return bandwidthStreamBatchesFromStreams(streams)
}

func bandwidthStreamBatchesFromStreams(streams []checkStream) [][]checkStream {
	batches := make([][]checkStream, 0)
	remaining := append([]checkStream(nil), streams...)
	for len(remaining) > 0 {
		usedClients := make(map[int]bool)
		usedServers := make(map[int]bool)
		batch := make([]checkStream, 0)
		nextRemaining := make([]checkStream, 0, len(remaining))
		for _, stream := range remaining {
			if usedClients[stream.ClientRDMAIndex] || usedServers[stream.ServerRDMAIndex] {
				nextRemaining = append(nextRemaining, stream)
				continue
			}
			batch = append(batch, stream)
			usedClients[stream.ClientRDMAIndex] = true
			usedServers[stream.ServerRDMAIndex] = true
		}
		if len(batch) == 0 {
			return append(batches, remaining)
		}
		batches = append(batches, batch)
		remaining = nextRemaining
	}
	return batches
}

func bandwidthBasePort(cfg spec.CheckBandwidthConfig) int {
	if cfg.BasePort > 0 {
		return cfg.BasePort
	}
	return 18515
}

func bandwidthPeerAddress(server Target, stream checkStream) string {
	if stream.ServerRDMAIndex >= 0 && stream.ServerRDMAIndex < len(server.RDMA) {
		if address := strings.TrimSpace(server.RDMA[stream.ServerRDMAIndex].IP); address != "" {
			return address
		}
	}
	return server.Address
}

func bandwidthAddressForMode(opts Options, server Target, stream checkStream) string {
	if opts.currentBandwidthMode() == BandwidthModeVerbs {
		return targetControlAddress(server)
	}
	return bandwidthPeerAddress(server, stream)
}

func ibWriteBWArgs(cfg spec.CheckBandwidthConfig, group spec.CheckRDMAGroup, offset string, serverAddress string, port int) []string {
	return ibWriteBWArgsForMode(cfg, group, offset, serverAddress, port, BandwidthModeRDMACM)
}

func ibWriteBWArgsForMode(cfg spec.CheckBandwidthConfig, group spec.CheckRDMAGroup, offset string, serverAddress string, port int, mode string) []string {
	iterations := cfg.Iterations
	if iterations == 0 {
		iterations = 100
	}
	args := []string{"ib_write_bw"}
	if cfg.RunByDuration {
		duration := cfg.Duration
		if duration <= 0 {
			duration = 10
		}
		// No fixed margin (-f) argument: perftest requires duration to exceed
		// twice the margin, so a hard-coded margin makes every short duration
		// fail outright. Short durations are rejected during validation instead.
		args = append(args, "-D", strconv.Itoa(duration), "-N")
	} else {
		args = append(args, "-n", strconv.Itoa(iterations))
	}
	args = append(args, "-d", group.IBDevice)
	if mode == BandwidthModeVerbs {
		portNumber := group.IBPort
		if portNumber == 0 {
			portNumber = 1
		}
		args = append(args, "-i", strconv.Itoa(portNumber))
		if cfg.GIDIndexAuto && group.GIDIndex != nil {
			args = append(args, "-x", strconv.Itoa(*group.GIDIndex))
		} else if cfg.GIDIndex >= 0 && !cfg.GIDIndexAuto {
			args = append(args, "-x", strconv.Itoa(cfg.GIDIndex))
		}
	}
	if cfg.BandwidthQPs > 0 {
		args = append(args, "-q", strconv.Itoa(cfg.BandwidthQPs))
	}
	if cfg.MessageSize > 0 {
		args = append(args, "-s", strconv.Itoa(cfg.MessageSize))
	}
	args = append(args, "--report_gbits")
	if strings.TrimSpace(cfg.MmapDevice) != "" {
		args = append(args, "--mmap="+cfg.MmapDevice)
	}
	if strings.TrimSpace(offset) != "" {
		args = append(args, "--mmap-offset="+offset)
	}
	args = append(args, "-F")
	if mode != BandwidthModeVerbs {
		args = append(args, "-R")
	}
	if port > 0 {
		args = append(args, "-p", strconv.Itoa(port))
	}
	if strings.TrimSpace(serverAddress) != "" {
		args = append(args, serverAddress)
	}
	return args
}

// ParseBandwidthGBits reads the bandwidth row that directly follows the perftest
// result header. It never picks "the last line that looks numeric", so trailing
// banners or unrelated numbers cannot be mistaken for a measurement.
func ParseBandwidthGBits(output string) (float64, bool) {
	value, _, ok := parseBandwidthGBitsDetailed(output)
	return value, ok
}

// parseBandwidthGBitsDetailed also explains why no value could be read.
func parseBandwidthGBitsDetailed(output string) (float64, string, bool) {
	lines := strings.Split(output, "\n")
	for idx, rawLine := range lines {
		if !isBandwidthHeaderLine(rawLine) {
			continue
		}
		for _, candidate := range lines[idx+1:] {
			line := strings.TrimSpace(candidate)
			if line == "" || strings.Contains(line, "---") {
				continue
			}
			values := numericFields(line)
			if len(values) < 4 {
				return 0, "the row below the perftest result header is not a bandwidth row: " + line, false
			}
			// perftest bandwidth rows are:
			// #bytes #iterations BW peak[Gb/sec] BW average[Gb/sec] ...
			// Any trailing MsgRate column is not bandwidth.
			bandwidth := values[3]
			if math.IsNaN(bandwidth) || math.IsInf(bandwidth, 0) {
				return 0, "the perftest bandwidth value is not a finite number", false
			}
			return bandwidth, "", true
		}
		return 0, "the perftest result header has no data row below it", false
	}
	return 0, "no perftest result header (#bytes/#iterations) was found in the output", false
}

func isBandwidthHeaderLine(line string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(trimmed, "#bytes") && strings.Contains(trimmed, "#iterations")
}

func numericFields(line string) []float64 {
	var values []float64
	for _, field := range strings.Fields(line) {
		value, err := strconv.ParseFloat(strings.Trim(field, "[],"), 64)
		if err != nil {
			continue
		}
		if math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		values = append(values, value)
	}
	return values
}
