package checker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"envinit/internal/spec"
)

// xcclP900CaseResult records one case so the run can report every case even
// when an earlier one failed.
type xcclP900CaseResult struct {
	Case      xcclCase
	Ranks     int
	Status    string
	SizeBytes int64
	BusGBs    float64
	LogPath   string
	Detail    string
}

// runXCCLP900Cases runs every case with its own mpirun. A failing case never
// stops the remaining ones: the operator needs the complete picture, and the
// run fails at the end if any case failed.
func runXCCLP900Cases(opts Options, cfg spec.CheckXCCLConfig, basePlans []xcclTargetPlan, cases []xcclCase, discovered int, workDir, marker, localTemp string, multiHost bool) error {
	results := make([]xcclP900CaseResult, 0, len(cases))
	var failures []error
	caseLogDir := localTemp
	if opts.report != nil {
		// Per-case logs belong in the persisted report, not in the local staging
		// directory that is deleted when the run ends.
		if dir, err := opts.report.artifactDir("xccl-cases"); err == nil {
			caseLogDir = dir
		}
	}
	for index, current := range cases {
		ranks := current.Ranks
		if ranks == 0 {
			ranks = discovered
		}
		result := xcclP900CaseResult{Case: current, Ranks: ranks, Status: "PASS"}
		fmt.Fprintf(opts.Output, "INFO xccl p900 case %d/%d: %s\n", index+1, len(cases), current.label())
		if ranks > discovered {
			result.Status = "SKIPPED"
			result.Detail = fmt.Sprintf("ranks %d exceeds %d discovered XPUs", ranks, discovered)
			fmt.Fprintf(opts.Output, "WARN xccl p900 case %s: %s\n", current.label(), result.Detail)
			results = append(results, result)
			continue
		}
		casePlans, err := limitXCCLPlansForRanks(cfg, basePlans, ranks)
		if err != nil {
			result.Status = "FAIL"
			result.Detail = err.Error()
			failures = append(failures, fmt.Errorf("case %s: %w", current.label(), err))
			results = append(results, result)
			continue
		}
		if err := stageXCCLCaseFiles(opts, cfg, casePlans, workDir, localTemp, multiHost); err != nil {
			result.Status = "FAIL"
			result.Detail = err.Error()
			failures = append(failures, fmt.Errorf("case %s: %w", current.label(), err))
			results = append(results, result)
			continue
		}
		caseCfg := cfg
		caseCfg.Test = current.Operator
		caseCfg.DataType = current.DataType
		caseOpts := opts
		caseOpts.Bundle.Check.XCCL = caseCfg
		caseLog := filepath.Join(caseLogDir, fmt.Sprintf("case-%02d-%s-np%d.log", index+1, current.Operator, ranks))
		result.LogPath = caseLog
		live := newXCCLLiveTracker(caseOpts.Output, caseOpts.LiveOutput, caseCfg, casePlans, ranks)
		rows, err := executeXCCLCase(caseOpts, caseCfg, casePlans, xcclCase{Operator: current.Operator, Ranks: ranks, DataType: current.DataType}, workDir, marker, multiHost, live, caseLog)
		if err != nil {
			result.Status = "FAIL"
			result.Detail = err.Error()
			if live != nil {
				live.Fail(err)
			}
			failures = append(failures, fmt.Errorf("case %s: %w", current.label(), err))
			results = append(results, result)
			continue
		}
		if len(rows) == 0 {
			err := fmt.Errorf("completed but no performance rows were parsed")
			result.Status = "FAIL"
			result.Detail = err.Error()
			if live != nil {
				live.Fail(err)
			}
			failures = append(failures, fmt.Errorf("case %s: %w", current.label(), err))
			results = append(results, result)
			continue
		}
		evaluation := evaluateXCCLResult(caseOpts, casePlans, rows)
		if live != nil {
			live.Finalize(evaluation)
		}
		result.SizeBytes = evaluation.Selected.SizeBytes
		result.BusGBs = evaluation.Selected.BusGBs
		if printErr := printXCCLResultEvaluation(caseOpts, ranks, rows, evaluation); printErr != nil {
			result.Status = "FAIL"
			result.Detail = printErr.Error()
			failures = append(failures, fmt.Errorf("case %s: %w", current.label(), printErr))
		} else if evaluation.Status == "WARN" {
			result.Status = "WARN"
			result.Detail = "degraded topology"
		}
		fmt.Fprintf(opts.Output, "INFO xccl p900 case result: %s ranks=%d status=%s size=%d busbw=%.2f GB/s log=%s\n", current.Operator, ranks, result.Status, result.SizeBytes, result.BusGBs, caseLog)
		results = append(results, result)
	}
	printXCCLP900Summary(opts, results)
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	return nil
}

func printXCCLP900Summary(opts Options, results []xcclP900CaseResult) {
	headers := []string{"STATUS", "OPERATOR", "RANKS", "DATA TYPE", "SIZE(B)", "BUSBW(GB/s)", "DETAIL"}
	rows := make([][]string, 0, len(results))
	for _, result := range results {
		dataType := result.Case.DataType
		if dataType == "" {
			dataType = "default"
		}
		size := "-"
		bus := "-"
		if result.SizeBytes > 0 {
			size = strconv.FormatInt(result.SizeBytes, 10)
			bus = fmt.Sprintf("%.2f", result.BusGBs)
		}
		rows = append(rows, []string{result.Status, result.Case.Operator, strconv.Itoa(result.Ranks), dataType, size, bus, result.Detail})
	}
	widths := make([]int, len(headers))
	for idx, header := range headers {
		widths[idx] = len(header)
	}
	for _, cells := range rows {
		for idx, cell := range cells {
			widths[idx] = maxInt(widths[idx], len(cell))
		}
	}
	fmt.Fprintln(opts.Output, "XCCL P900 case summary:")
	fmt.Fprintln(opts.Output, formatTableLine(headers, widths))
	fmt.Fprintln(opts.Output, formatTableSeparator(widths))
	for _, cells := range rows {
		line := formatTableLine(cells, widths)
		if cells[0] == "FAIL" {
			line = redText(line)
		}
		fmt.Fprintln(opts.Output, line)
	}
}

// stageXCCLCaseFiles rewrites the per-host rank scripts and the hostfile for a
// case, because a smaller rank count selects a different XPU/NIC subset.
func stageXCCLCaseFiles(opts Options, cfg spec.CheckXCCLConfig, plans []xcclTargetPlan, workDir, localTemp string, multiHost bool) error {
	for idx, plan := range plans {
		rankScript := filepath.Join(localTemp, fmt.Sprintf("rank-%d.sh", idx))
		if err := os.WriteFile(rankScript, []byte(xcclRankScriptForPreset(cfg, plan, workDir, multiHost, xcclPresetP900)), 0o700); err != nil {
			return fmt.Errorf("write XCCL rank script for %s: %w", plan.Target.Name, err)
		}
		if err := copyFileToTarget(opts, plan.Target, rankScript, filepath.Join(workDir, "run-rank.sh")); err != nil {
			return fmt.Errorf("distribute XCCL rank script to %s: %w", plan.Target.Name, err)
		}
	}
	if !multiHost {
		return nil
	}
	hostFile := filepath.Join(localTemp, "hosts")
	if err := os.WriteFile(hostFile, []byte(xcclHostFile(plans)), 0o600); err != nil {
		return fmt.Errorf("write XCCL hostfile: %w", err)
	}
	if err := copyFileToTarget(opts, plans[0].Target, hostFile, filepath.Join(workDir, "hosts")); err != nil {
		return fmt.Errorf("stage XCCL hostfile: %w", err)
	}
	return nil
}

func printXCCLP900DryRun(opts Options, cfg spec.CheckXCCLConfig, basePlans []xcclTargetPlan, cases []xcclCase, discovered int, workDir, marker string, multiHost bool) {
	for _, plan := range basePlans {
		fmt.Fprintf(opts.Output, "dry-run xccl prepare %s: %s\n", plan.Target.Name, xcclPrepareDirectoriesCommand(workDir))
		fmt.Fprintf(opts.Output, "dry-run xccl copy %s: %s -> %s/incoming/mpich.tar.gz\n", plan.Target.Name, cfg.MPICHArchive, workDir)
		fmt.Fprintf(opts.Output, "dry-run xccl copy %s: %s -> %s/incoming/xccl.tar.gz\n", plan.Target.Name, cfg.XCCLArchive, workDir)
		fmt.Fprintf(opts.Output, "dry-run xccl rank environment %s:\n%s", plan.Target.Name, xcclRankScriptForPreset(cfg, plan, workDir, multiHost, xcclPresetP900))
		if multiHost {
			fmt.Fprintf(opts.Output, "dry-run xccl temporary authorization %s: append one key marked %s to $HOME/.ssh/authorized_keys\n", plan.Target.Name, marker)
		}
	}
	coordinator := basePlans[0].Target
	if multiHost {
		fmt.Fprintf(opts.Output, "dry-run xccl launcher: temporary SSH mesh from coordinator %s\n", coordinator.Name)
	} else {
		fmt.Fprintf(opts.Output, "dry-run xccl launcher: local Hydra processes on %s; authorized_keys will not be modified\n", coordinator.Name)
	}
	for index, current := range cases {
		ranks := current.Ranks
		if ranks == 0 {
			ranks = discovered
		}
		if ranks > discovered {
			fmt.Fprintf(opts.Output, "dry-run xccl p900 case %d/%d %s: skipped, ranks exceed %d discovered XPUs\n", index+1, len(cases), current.label(), discovered)
			continue
		}
		fmt.Fprintf(opts.Output, "dry-run xccl p900 case %d/%d coordinator=%s ranks=%d: %s\n", index+1, len(cases), coordinator.Name, ranks,
			shellJoin(xcclMPIRunArgsForCase(cfg, xcclCase{Operator: current.Operator, Ranks: ranks, DataType: current.DataType}, workDir, ranks, multiHost)))
	}
	if multiHost {
		fmt.Fprintf(opts.Output, "dry-run xccl cleanup: remove only key marker %s, owned MPICH symlink, and %s on every target\n", marker, workDir)
	} else {
		fmt.Fprintf(opts.Output, "dry-run xccl cleanup: remove owned MPICH symlink and %s from %s; do not touch authorized_keys\n", workDir, coordinator.Name)
	}
}

// xcclMPIRunArgsForCase builds one mpirun invocation. An empty data type omits
// -d, which is what the P900 scripts do by default.
func xcclMPIRunArgsForCase(cfg spec.CheckXCCLConfig, current xcclCase, workDir string, totalRanks int, multiHost bool) []string {
	args := []string{xcclMPICHPrefix + "/bin/mpiexec.hydra"}
	if multiHost {
		args = append(args,
			"-launcher", "ssh",
			"-launcher-exec", filepath.Join(workDir, "ssh-wrapper"),
			"-f", filepath.Join(workDir, "hosts"),
		)
	} else {
		args = append(args, "-launcher", "fork")
	}
	collective, _ := xcclCollectiveName(current.Operator)
	args = append(args,
		"-np", strconv.Itoa(totalRanks),
		"-wdir", workDir,
		filepath.Join(workDir, "run-rank.sh"),
		"-O", collective,
		"-x", "1",
		"-b", cfg.MinBytes,
		"-e", cfg.MaxBytes,
		"-f", strconv.Itoa(cfg.StepFactor),
	)
	if cfg.WarmupIterations > 0 {
		args = append(args, "-w", strconv.Itoa(cfg.WarmupIterations))
	}
	args = append(args,
		"-n", strconv.Itoa(cfg.Iterations),
		"-c", "0",
	)
	if dataType := strings.TrimSpace(current.DataType); dataType != "" {
		args = append(args, "-d", dataType)
	}
	if normalizedXCCLLayout(cfg.Layout) == "same_index" {
		args = append(args,
			"--split_mode",
			"--split_step", strconv.Itoa(cfg.SplitStep),
			"--split_op", strconv.Itoa(cfg.SplitOperation),
		)
	}
	return args
}
