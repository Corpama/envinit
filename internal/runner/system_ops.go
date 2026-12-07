package runner

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"os/exec"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// probeCommandTimeout bounds read-only probe/query commands (captureCmd and the
// local network probes). These are expected to return within seconds, so a hung
// device query fails fast with a clear error instead of stalling the run.
const probeCommandTimeout = 30 * time.Second

func (a *App) targetPath(systemPath string) string {
	return resolveTargetPath(a.Root, systemPath)
}

// resolvePath applies the alternate-root rule to any path the bundle names, so
// sources and targets follow the same rule: an absolute path belongs to the
// machine being configured and is remapped exactly like the files envinit
// writes, while a relative path stays relative to the working directory, which
// is how driver packages are documented.
func (a *App) resolvePath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return path
	}
	return a.targetPath(path)
}

// resolvePaths applies resolvePath to every entry of a list.
func (a *App) resolvePaths(paths []string) []string {
	if len(paths) == 0 {
		return paths
	}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		out = append(out, a.resolvePath(path))
	}
	return out
}

// aptNonInteractiveEnv prevents apt/dpkg from opening interactive config
// prompts that would block forever on stdin during unattended installs.
func aptNonInteractiveEnv(extra map[string]string) map[string]string {
	env := map[string]string{
		"DEBIAN_FRONTEND": "noninteractive",
	}
	for key, value := range extra {
		env[key] = value
	}
	return env
}

func (a *App) logf(format string, args ...any) {
	if a.Output == nil {
		return
	}
	fmt.Fprintf(a.Output, format+"\n", args...)
}

// commandContext derives a context bounded by timeout. A zero timeout means no
// deadline (used by long vendor stages and the post stage). When the apply run
// registered an interrupt context, a signal cancels running commands as well.
// The returned cancel must always be called.
func commandContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	return commandContextFrom(context.Background(), timeout)
}

func commandContextFrom(base context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if base == nil {
		base = context.Background()
	}
	if timeout <= 0 {
		return context.WithCancel(base)
	}
	return context.WithTimeout(base, timeout)
}

func (a *App) commandContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	return commandContextFrom(a.interruptCtx, timeout)
}

// startProcessGroup runs cmd in its own process group and wires cancellation to
// SIGKILL the whole group, so a timeout also reaps any children the command
// spawned (apt, installers, firmware scripts).
func prepareProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &unix.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		if err := unix.Kill(-cmd.Process.Pid, unix.SIGKILL); err != nil {
			if err == unix.ESRCH {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}

func timeoutError(rendered string, timeout time.Duration, ctx context.Context, err error) error {
	if timeout > 0 && ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("run %s exceeded %s and was terminated: %w", rendered, timeout, err)
	}
	return fmt.Errorf("run %s: %w", rendered, err)
}

func (a *App) runCmd(dir string, env map[string]string, name string, args ...string) error {
	return a.runCmdTimeout(a.currentStageTimeout, dir, env, name, args...)
}

func (a *App) runCmdTimeout(timeout time.Duration, dir string, env map[string]string, name string, args ...string) error {
	rendered := strings.TrimSpace(strings.Join(append([]string{name}, args...), " "))
	if dir != "" {
		a.logf("run (dir=%s): %s", dir, rendered)
	} else {
		a.logf("run: %s", rendered)
	}
	if a.DryRun {
		return nil
	}
	ctx, cancel := a.commandContext(timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	prepareProcessGroup(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = a.Output
	cmd.Stderr = a.Output
	cmd.Env = os.Environ()
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if err := cmd.Run(); err != nil {
		return timeoutError(rendered, timeout, ctx, err)
	}
	return nil
}

// runCmdAllowFailure runs a command whose failure the caller may tolerate, but
// it still returns the error: a caller that checks the result must abort, and a
// caller that treats the command as best effort has to ignore it explicitly.
func (a *App) runCmdAllowFailure(dir string, env map[string]string, name string, args ...string) error {
	rendered := strings.TrimSpace(strings.Join(append([]string{name}, args...), " "))
	if dir != "" {
		a.logf("run (allow failure, dir=%s): %s", dir, rendered)
	} else {
		a.logf("run (allow failure): %s", rendered)
	}
	if a.DryRun {
		return nil
	}
	ctx, cancel := a.commandContext(a.currentStageTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	prepareProcessGroup(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = a.Output
	cmd.Stderr = a.Output
	cmd.Env = os.Environ()
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if err := cmd.Run(); err != nil {
		failure := timeoutError(rendered, a.currentStageTimeout, ctx, err)
		a.logf("command failed: %s (%v)", rendered, failure)
		return failure
	}
	return nil
}

// captureCmd runs a read-only command and buffers its output. It always uses the
// short probe timeout because these are queries (ethtool, mlxconfig query,
// rpm -q, systemctl is-*), not long installers.
func (a *App) captureCmd(dir string, env map[string]string, name string, args ...string) (string, error) {
	rendered := strings.TrimSpace(strings.Join(append([]string{name}, args...), " "))
	a.logf("capture: %s", rendered)
	if a.DryRun {
		return "", nil
	}
	ctx, cancel := a.commandContext(probeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	prepareProcessGroup(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = os.Environ()
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("probe command %s exceeded %s and was terminated: %w\n%s", rendered, probeCommandTimeout, err, string(output))
		}
		return "", fmt.Errorf("run %s: %w\n%s", rendered, err, string(output))
	}
	return string(output), nil
}

func kernelHeadersDir(unameR string) string {
	return filepath.Join("/usr/src", "linux-headers-"+unameR)
}

func (a *App) kernelHeadersDir(unameR string) string {
	template := strings.TrimSpace(a.Bundle.Platform.KernelHeadersDir)
	if template == "" {
		return kernelHeadersDir(unameR)
	}
	return expandUnameTemplate(template, unameR)
}

func (a *App) kernelHeadersPackage() string {
	pkg := strings.TrimSpace(a.Bundle.Platform.KernelHeadersPackage)
	if pkg != "" {
		return pkg
	}
	if a.usesYum() {
		return "kernel-devel-{{uname_r}}"
	}
	return "linux-headers-{{uname_r}}"
}

func expandPackagesWithUname(packages []string, unameR string) ([]string, error) {
	out := make([]string, 0, len(packages))
	for _, item := range packages {
		item = strings.TrimSpace(expandUnameTemplate(item, unameR))
		if item == "" {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

func expandUnameTemplate(value string, unameR string) string {
	replacer := strings.NewReplacer("{{uname_r}}", unameR, "{{ uname_r }}", unameR)
	return replacer.Replace(value)
}

func (a *App) requiredPackages() ([]string, error) {
	unameR, err := a.unameR()
	if err != nil {
		return nil, err
	}
	return a.requiredPackagesWithUname(unameR)
}

func (a *App) requiredPackagesWithUname(unameR string) ([]string, error) {
	base := append([]string{}, a.Bundle.Packages...)
	if pkg := a.kernelHeadersPackage(); strings.TrimSpace(pkg) != "" && !strings.EqualFold(strings.TrimSpace(pkg), "none") {
		base = append(base, pkg)
	}
	if action, err := a.postPowerAction(); err == nil && action.Action != "" && action.Action != "none" {
		base = append(base, "ipmitool")
	}
	expanded, err := expandPackagesWithUname(base, unameR)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(expanded))
	for _, item := range expanded {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out, nil
}

func (a *App) unameR() (string, error) {
	cmd := exec.Command("uname", "-r")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("run uname -r: %w\n%s", err, string(out))
	}
	return strings.TrimSpace(string(out)), nil
}

func (a *App) extractArchive(archive string, destination string) error {
	args := []string{"-xf", archive, "-C", destination}
	if strings.HasSuffix(archive, ".tar.gz") || strings.HasSuffix(archive, ".tgz") {
		args = []string{"-xzf", archive, "-C", destination}
	}
	return a.runCmd("", nil, "tar", args...)
}
