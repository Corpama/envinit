package runner

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"envinit/internal/spec"
	"path/filepath"
)

type resolvedPowerAction struct {
	Action  string
	Confirm bool
}

func (a *App) runPostStage() error {
	if err := a.installPostPackages(); err != nil {
		return err
	}
	if a.Bundle.RDMAExists() {
		if !a.nicBindingReviewRequired() {
			a.logf("skip NIC binding review: the network stage is not selected")
		}
		if err := a.ensurePostBootService(); err != nil {
			return err
		}
	} else {
		a.logf("skip RDMA post-boot service: rdma_mode=off")
	}
	if err := a.runPostTasks(); err != nil {
		return err
	}
	powerAction, err := a.postPowerAction()
	if err != nil {
		return err
	}
	if powerAction.Action == "" || powerAction.Action == "none" {
		a.logf("skip post: post_power_action is none")
		return nil
	}
	if powerAction.Confirm {
		ok, err := a.confirmAction("power " + powerAction.Action)
		if err != nil {
			return err
		}
		if !ok {
			if a.DryRun {
				a.logf("dry-run: power %s is not executed without confirmation", powerAction.Action)
				return nil
			}
			return fmt.Errorf("%w: power %s was not confirmed; rerun and confirm, or drop post_power_action.confirm / pass --confirm-all when automation may proceed", ErrManualIntervention, powerAction.Action)
		}
	}
	return a.runPowerAction(powerAction)
}

const powerOperationID = "post/power"

// runPowerAction uses the live BMC power state as the authority. The record is
// kept for auditing and hints; it never blocks an action whose target state can
// be observed.
func (a *App) runPowerAction(powerAction resolvedPowerAction) error {
	action := powerAction.Action
	target := powerTargetState(action)
	if target != "" {
		state, err := a.bmcPowerState()
		switch {
		case err != nil:
			a.logf("warning: could not read the BMC power status (%v); proceeding with power %s", err, action)
		case state == target:
			a.logf("power %s is not needed: the BMC reports the chassis is already %s", action, target)
			return nil
		default:
			a.logf("the BMC reports the chassis is %s; executing power %s", state, action)
		}
		return a.executeRecordedOp(recordedOperation{
			ID:        powerOperationID,
			Input:     action,
			AuditOnly: true,
		}, func() error {
			return a.runCmd("", nil, "ipmitool", "power", action)
		})
	}

	// cycle / reset / status have no observable target state, so a successful
	// record must never be replayed and a failed one needs a human decision.
	path := a.operationStatePath(powerOperationID)
	previous, err := a.loadOperationState(path, powerOperationID)
	if err != nil {
		return err
	}
	switch previous.outcome() {
	case operationOutcomeSuccess:
		if !a.RerunRecorded {
			a.logf("power %s already succeeded once and has no verifiable target state; it is never repeated automatically", action)
			a.logf("to run it again: add --rerun-recorded, or delete %s and rerun", path)
			return nil
		}
		a.logf("power %s succeeded earlier; --rerun-recorded forces a rerun", action)
	case operationOutcomeFailed, operationOutcomeInterrupted, operationOutcomeUnknown:
		a.logf("power %s did not complete in the last run (status %q)", action, previous.Status)
		if strings.TrimSpace(previous.Error) != "" {
			a.logf("last failure: %s", previous.Error)
		}
		a.logf("record: %s", path)
		ok, err := a.confirmAction("retry power " + action)
		if err != nil {
			return err
		}
		if !ok {
			if a.DryRun {
				a.logf("dry-run: power %s is not retried without confirmation", action)
				return nil
			}
			return fmt.Errorf("%w: power %s was not confirmed; inspect %s and rerun with --rerun-recorded when it is safe", ErrManualIntervention, action, path)
		}
	}
	return a.executeRecordedOp(recordedOperation{
		ID:        powerOperationID,
		Input:     action,
		AuditOnly: true,
	}, func() error {
		return a.runCmd("", nil, "ipmitool", "power", action)
	})
}

// powerTargetState returns the observable chassis state an action aims for, or
// an empty string when the action has no such state.
func powerTargetState(action string) string {
	switch action {
	case "soft", "off":
		return "off"
	case "on":
		return "on"
	default:
		return ""
	}
}

func (a *App) bmcPowerState() (string, error) {
	out, err := a.captureCmd("", nil, "ipmitool", "power", "status")
	if err != nil {
		return "", err
	}
	lower := strings.ToLower(out)
	switch {
	case strings.Contains(lower, "power is on"):
		return "on", nil
	case strings.Contains(lower, "power is off"):
		return "off", nil
	default:
		return "", fmt.Errorf("unrecognized ipmitool power status output: %s", strings.TrimSpace(out))
	}
}

func (a *App) installPostPackages() error {
	for _, pkg := range nonEmpty(a.Bundle.PostPackages) {
		if err := a.installLocalPackages(a.resolvePaths([]string{pkg})); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) runPostTasks() error {
	for idx, task := range a.Bundle.PostTasks {
		if err := a.runPostTask(idx, task); err != nil {
			return err
		}
	}
	return nil
}

func describePostTask(idx int, total int, task spec.PostTask) (string, error) {
	label := fmt.Sprintf("post task %d/%d", idx+1, total)
	if strings.TrimSpace(task.Name) != "" {
		label = fmt.Sprintf("%s (%s)", label, strings.TrimSpace(task.Name))
	}
	switch normalizePostTaskType(task.Type) {
	case "copy":
		if err := requirePostTaskFields(idx, task, "source", "target"); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s: copy %s to %s", label, strings.TrimSpace(task.Source), strings.TrimSpace(task.Target)), nil
	case "cmd":
		if err := requirePostTaskFields(idx, task, "command"); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s: run %s", label, strings.TrimSpace(task.Command)), nil
	case "mv":
		if err := requirePostTaskFields(idx, task, "source", "target"); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s: move %s to %s", label, strings.TrimSpace(task.Source), strings.TrimSpace(task.Target)), nil
	case "rm":
		if err := requirePostTaskFields(idx, task, "path"); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s: remove %s", label, strings.TrimSpace(task.Path)), nil
	case "mkdir":
		if err := requirePostTaskFields(idx, task, "path"); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s: create directory %s", label, strings.TrimSpace(task.Path)), nil
	default:
		return "", fmt.Errorf("post_tasks[%d].type %q is unsupported", idx, task.Type)
	}
}

func (a *App) runPostTask(idx int, task spec.PostTask) error {
	switch normalizePostTaskType(task.Type) {
	case "copy":
		if err := requirePostTaskFields(idx, task, "source", "target"); err != nil {
			return err
		}
		source := strings.TrimSpace(task.Source)
		target := strings.TrimSpace(task.Target)
		if err := a.copyMaterial(source, target); err != nil {
			return err
		}
		if strings.TrimSpace(task.Mode) == "" {
			return nil
		}
		mode, err := parsePostTaskMode(idx, task.Mode)
		if err != nil {
			return err
		}
		return a.chmodPath(target, mode)
	case "cmd":
		if err := requirePostTaskFields(idx, task, "command"); err != nil {
			return err
		}
		return a.executeRecordedOp(recordedOperation{
			ID:        postTaskOperationID(task),
			Input:     task,
			LogCheck:  strings.TrimSpace(task.CheckCommand),
			AlwaysRun: task.AlwaysRun,
			SkipHints: []string{
				fmt.Sprintf("to run it manually: %s", strings.TrimSpace(task.Command)),
			},
		}, func() error {
			return a.runCmd("", nil, "bash", "-lc", strings.TrimSpace(task.Command))
		})
	case "mv":
		if err := requirePostTaskFields(idx, task, "source", "target"); err != nil {
			return err
		}
		// Re-validate: the configuration may have changed after bundle validation.
		if err := spec.ValidatePostTaskSafety(idx, task); err != nil {
			return err
		}
		source, target := strings.TrimSpace(task.Source), strings.TrimSpace(task.Target)
		if _, err := os.Stat(a.targetPath(source)); errors.Is(err, fs.ErrNotExist) {
			if _, targetErr := os.Stat(a.targetPath(target)); targetErr == nil {
				a.logf("already satisfied: move %s -> %s", source, target)
				return nil
			}
			return fmt.Errorf("move source %s and target %s are both absent", source, target)
		}
		return a.movePath(source, target)
	case "rm":
		if err := requirePostTaskFields(idx, task, "path"); err != nil {
			return err
		}
		// Re-validate: the configuration may have changed after bundle validation.
		if err := spec.ValidatePostTaskSafety(idx, task); err != nil {
			return err
		}
		return a.removePath(strings.TrimSpace(task.Path))
	case "mkdir":
		if err := requirePostTaskFields(idx, task, "path"); err != nil {
			return err
		}
		mode := fs.FileMode(0o755)
		if strings.TrimSpace(task.Mode) != "" {
			parsed, err := parsePostTaskMode(idx, task.Mode)
			if err != nil {
				return err
			}
			mode = parsed
		}
		return a.mkdirPath(strings.TrimSpace(task.Path), mode)
	default:
		return fmt.Errorf("post_tasks[%d].type %q is unsupported", idx, task.Type)
	}
}

func normalizePostTaskType(raw string) string {
	return strings.TrimSpace(strings.ToLower(raw))
}

// postTaskOperationID keeps the record stable across task reordering: the task
// name when present, otherwise a short digest of the command itself.
func postTaskOperationID(task spec.PostTask) string {
	if name := strings.TrimSpace(task.Name); name != "" {
		return "post/cmd/" + name
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(task.Command)))
	return "post/cmd/" + hex.EncodeToString(sum[:])[:12]
}

func requirePostTaskFields(idx int, task spec.PostTask, fields ...string) error {
	values := map[string]string{
		"source":  task.Source,
		"target":  task.Target,
		"path":    task.Path,
		"command": task.Command,
	}
	for _, field := range fields {
		if strings.TrimSpace(values[field]) == "" {
			return fmt.Errorf("post_tasks[%d].%s is required", idx, field)
		}
	}
	return nil
}

func parsePostTaskMode(idx int, raw string) (fs.FileMode, error) {
	raw = strings.TrimSpace(raw)
	value, err := strconv.ParseUint(raw, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("post_tasks[%d].mode %q must be an octal file mode such as 0644 or 0755", idx, raw)
	}
	return fs.FileMode(value).Perm(), nil
}

func (a *App) postPowerAction() (resolvedPowerAction, error) {
	action := normalizePowerAction(a.Bundle.PostPowerAction.Action)
	if action == "" {
		return resolvedPowerAction{}, fmt.Errorf("unsupported post_power_action.action %q", a.Bundle.PostPowerAction.Action)
	}
	// An explicitly planned power action needs confirmation unless the bundle
	// opts out. Silently powering a chassis off in automation is not safe.
	confirm := true
	if a.Bundle.PostPowerAction.Confirm != nil {
		confirm = *a.Bundle.PostPowerAction.Confirm
	}
	if isHardPowerAction(a.Bundle.PostPowerAction.Action) {
		a.logf("post_power_action.action %q is a hard BMC power cycle (ipmitool power cycle): the chassis is cut off immediately, it is not a graceful reboot", strings.TrimSpace(a.Bundle.PostPowerAction.Action))
	}
	return resolvedPowerAction{Action: action, Confirm: confirm}, nil
}

// isHardPowerAction reports actions that map to an immediate BMC power cycle.
func isHardPowerAction(raw string) bool {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "cycle", "power_cycle", "reboot":
		return true
	default:
		return false
	}
}

func normalizePowerAction(raw string) string {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "", "none":
		return "none"
	case "soft", "shutdown":
		return "soft"
	case "off", "power_off", "poweroff":
		return "off"
	case "cycle", "power_cycle", "reboot":
		return "cycle"
	case "reset":
		return "reset"
	case "on", "power_on":
		return "on"
	case "status":
		return "status"
	default:
		return ""
	}
}

func (a *App) ensurePostBootService() error {
	before := a.managedFileRevision
	script, err := a.renderPostBootScriptWithExistingCustom()
	if err != nil {
		return err
	}
	if err := a.writeManagedFile(postBootScript, script, 0o755); err != nil {
		return err
	}
	if err := a.writeManagedFile(postBootService, renderPostBootService(), 0o644); err != nil {
		return err
	}
	changed := a.managedFileRevision != before
	// A replacement card can retain the logical interface name and produce
	// identical script text. Include physical identity in the service state.
	identity, err := a.postBootPhysicalFingerprint(script)
	if err != nil {
		return err
	}
	identityPath := "/var/lib/envinit/post-boot-physical.sha256"
	savedIdentity, readErr := os.ReadFile(a.targetPath(identityPath))
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	physicalChanged := strings.TrimSpace(string(savedIdentity)) != identity
	if changed {
		if err := a.runCmd("", nil, "systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	unit := filepath.Base(postBootService)
	if a.DryRun {
		if err := a.runCmd("", nil, "systemctl", "enable", unit); err != nil {
			return err
		}
		return a.runCmd("", nil, "systemctl", "restart", unit)
	}
	if _, err := a.captureCmd("", nil, "systemctl", "is-enabled", "--quiet", unit); err != nil {
		if err := a.runCmd("", nil, "systemctl", "enable", unit); err != nil {
			return err
		}
	}
	if changed || physicalChanged {
		if err := a.runCmd("", nil, "systemctl", "restart", unit); err != nil {
			return err
		}
		return atomicWriteFile(a.targetPath(identityPath), []byte(identity+"\n"), 0o600)
	}
	if _, err := a.captureCmd("", nil, "systemctl", "is-active", "--quiet", unit); err != nil {
		return a.runCmd("", nil, "systemctl", "start", unit)
	}
	a.logf("post-boot service already satisfied")
	return nil
}

func (a *App) postBootPhysicalFingerprint(script string) (string, error) {
	var b strings.Builder
	b.WriteString(script)
	for _, item := range a.Machine.RDMA {
		mac, _ := a.readMAC(item.Name)
		fmt.Fprintf(&b, "\n%s %s %s", item.Name, mac, a.interfacePCI(item.Name))
	}
	return contentDigest([]byte(b.String())), nil
}

func (a *App) renderPostBootScriptWithExistingCustom() (string, error) {
	custom := defaultPostBootCustomBlock()
	existing, err := os.ReadFile(a.targetPath(postBootScript))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", postBootScript, err)
	}
	if err == nil {
		custom = extractPostBootCustomBlock(string(existing))
	}
	return renderPostBootScript(a.Machine, custom), nil
}

// confirmAction asks on the controlling terminal, the same channel the NIC
// review uses. Automation cannot answer it: without a terminal the run fails
// instead of silently skipping a power action, unless --confirm-all was given.
func (a *App) confirmAction(action string) (bool, error) {
	if a.DryRun {
		a.logf("dry-run: would ask for confirmation before ipmitool %s", action)
		return false, nil
	}
	if a.ConfirmAll {
		a.logf("--confirm-all: proceeding with ipmitool %s without asking", action)
		return true, nil
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false, fmt.Errorf("%w: %s needs an interactive confirmation but /dev/tty is not available; run from a local console or an SSH session with a TTY, or pass --confirm-all when automation may proceed: %w", ErrManualIntervention, action, err)
	}
	defer tty.Close()
	fmt.Fprintf(a.Output, "Confirm %s now? Type 'yes' to continue: ", action)
	reader := bufio.NewReader(tty)
	answer, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read %s confirmation: %w", strings.ReplaceAll(action, " ", "-"), err)
	}
	answer = strings.TrimSpace(strings.ToLower(answer))
	return answer == "yes", nil
}
