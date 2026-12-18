package runner

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"envinit/internal/xpuvariant"

	"envinit/internal/spec"

	"os/exec"
	"path/filepath"
)

func (a *App) runAPTStage() error {
	if a.usesYum() {
		return a.runYumStage()
	}
	before := a.managedFileRevision
	repo := a.offlineRepoConfig()
	if offlineRepoEnabled(repo) {
		if err := a.prepareOfflineRepoMaterials(repo); err != nil {
			return err
		}
		if a.Bundle.DisableExistingAptSources() {
			if err := a.disableExistingAptSources(); err != nil {
				return err
			}
		}
		content := strings.Join(a.renderOfflineRepoEntries(repo), "\n") + "\n"
		if err := a.writeManagedFile(repo.TargetFile, content, 0o644); err != nil {
			return err
		}
	}
	packages, err := a.requiredPackages()
	if err != nil {
		return err
	}
	packages, err = a.missingRequestedPackages(packages)
	if err != nil {
		return err
	}

	if len(packages) == 0 && !offlineRepoEnabled(repo) {
		a.logf("skip software: no offline apt entries and no packages configured")
		return nil
	}
	if len(packages) == 0 && a.managedFileRevision == before {
		a.logf("software packages and apt source already satisfied; skip apt-get update")
		return nil
	}
	if err := a.runCmd("", aptNonInteractiveEnv(nil), "apt-get", "update"); err != nil {
		return err
	}
	if len(packages) == 0 {
		return nil
	}
	args := append([]string{"install", "-y"}, packages...)
	return a.runCmd("", aptNonInteractiveEnv(nil), "apt-get", args...)
}

func (a *App) renderOfflineRepoEntries(repo spec.OfflineAPTConfig) []string {
	entries := make([]string, 0, len(repo.Entries))
	source := strings.TrimSpace(repo.MaterialPath)
	target := strings.TrimSpace(repo.CopyTo)
	replacer := strings.NewReplacer(
		"{{offline_apt_target}}", target,
		"{{ offline_apt_target }}", target,
		"{{offline_repo_target}}", target,
		"{{ offline_repo_target }}", target,
	)
	for _, entry := range repo.Entries {
		rendered := strings.TrimSpace(replacer.Replace(entry))
		if source != "" && target != "" {
			rendered = strings.ReplaceAll(rendered, source, target)
		}
		if rendered == "" {
			continue
		}
		entries = append(entries, rendered)
	}
	return entries
}

func (a *App) runYumStage() error {
	before := a.managedFileRevision
	repo := a.offlineRepoConfig()
	if offlineRepoEnabled(repo) {
		if err := a.prepareOfflineRepoMaterials(repo); err != nil {
			return err
		}
		if a.Bundle.DisableExistingRepos() {
			if err := a.disableExistingYumRepos(repo.TargetFile); err != nil {
				return err
			}
		}
		content := strings.Join(a.renderOfflineRepoEntries(repo), "\n") + "\n"
		if err := a.writeManagedFile(repo.TargetFile, content, 0o644); err != nil {
			return err
		}
	}
	packages, err := a.requiredPackages()
	if err != nil {
		return err
	}
	packages, err = a.missingRequestedPackages(packages)
	if err != nil {
		return err
	}
	if len(packages) == 0 && !offlineRepoEnabled(repo) {
		a.logf("skip software: no offline yum repo entries and no packages configured")
		return nil
	}
	if len(packages) == 0 && a.managedFileRevision == before {
		a.logf("software packages and yum repo already satisfied; skip yum makecache")
		return nil
	}
	if err := a.runCmd("", nil, "yum", "makecache"); err != nil {
		return err
	}
	if len(packages) == 0 {
		return nil
	}
	args := append([]string{"install", "-y"}, packages...)
	return a.runCmd("", nil, "yum", args...)
}

func offlineRepoEnabled(repo spec.OfflineAPTConfig) bool {
	return repo.Enabled && (len(repo.Entries) > 0 || strings.TrimSpace(repo.MaterialPath) != "")
}

func (a *App) prepareOfflineRepoMaterials(repo spec.OfflineAPTConfig) error {
	// copyMaterial applies the alternate-root rule to the source, so the path
	// stays unrooted here.
	source := strings.TrimSpace(repo.MaterialPath)
	target := strings.TrimSpace(repo.CopyTo)
	if source == "" || target == "" {
		return nil
	}
	return a.copyMaterial(source, target)
}

func (a *App) runOFEDStage() error {
	archive := a.resolvePath(a.Bundle.Artifacts.OFEDArchive)
	if archive == "" {
		a.logf("skip ofed: ofed_archive not configured")
		return nil
	}
	if isOFEDRPM(archive) {
		return a.installDOCAHostRPM(archive)
	}
	if err := a.ensureOFEDPrerequisites(); err != nil {
		return err
	}

	extractDir := a.resolvePath(filepath.Join(a.Bundle.Artifacts.WorkDir, "ofed-"+a.now().Format("20060102-150405")))
	if !a.DryRun {
		if err := os.MkdirAll(extractDir, 0o755); err != nil {
			return fmt.Errorf("create ofed work dir: %w", err)
		}
	}
	if err := a.extractArchive(archive, extractDir); err != nil {
		return err
	}

	installDir, err := findDirWithFiles(extractDir, "mlnxofedinstall")
	if err != nil {
		return fmt.Errorf("locate mlnxofedinstall: %w", err)
	}

	kernel, err := a.unameR()
	if err != nil {
		return err
	}

	return a.runCmd(
		installDir,
		nil,
		"./mlnxofedinstall",
		"--without-fw-update",
		"--add-kernel-support",
		"-k", kernel,
		"--skip-distro-check",
		"--force",
	)
}

func isOFEDRPM(path string) bool {
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(path)), ".rpm")
}

// ensureOfaKernelCompatSymlink exposes the DOCA/OFED kernel build tree under
// the flat path the XRE kunlun-peermem.Kbuild probes. DOCA 3.6 / OFED 26.10
// install it as /usr/src/ofa_kernel/x86_64/<uname -r>, while the Kbuild only
// looks at /usr/src/ofa_kernel/<uname -r> and /usr/src/ofa_kernel/default.
// This runs after runVendorStage, so a stage skipped by an unchanged input
// fingerprint still gets the symlink.
func (a *App) ensureOfaKernelCompatSymlink() error {
	if !a.Bundle.IsP900() {
		a.logf("skip ofa_kernel compat symlink: bundle does not target P900")
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(a.Bundle.Platform.OSFamily), "kylin") {
		a.logf("skip ofa_kernel compat symlink: platform os_family is %q, not kylin", a.Bundle.Platform.OSFamily)
		return nil
	}
	kernel, err := a.unameR()
	if err != nil {
		return err
	}
	source := a.targetPath("/usr/src/ofa_kernel/x86_64/" + kernel)
	if _, err := os.Stat(a.targetPath("/usr/src/ofa_kernel/x86_64/" + kernel + "/Module.symvers")); err != nil {
		a.logf("skip ofa_kernel compat symlink: %s/Module.symvers is unavailable (%v)", source, err)
		return nil
	}
	link := a.targetPath("/usr/src/ofa_kernel/" + kernel)
	want := "x86_64/" + kernel
	info, err := os.Lstat(link)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			if target, readErr := os.Readlink(link); readErr == nil {
				if target == want || target == source {
					a.logf("ofa_kernel compat symlink already present: %s -> %s", link, target)
					return nil
				}
				if resolved, evalErr := filepath.EvalSymlinks(link); evalErr == nil {
					if resolvedSource, srcErr := filepath.EvalSymlinks(source); srcErr == nil && resolved == resolvedSource {
						a.logf("ofa_kernel compat symlink already present: %s -> %s", link, target)
						return nil
					}
				}
			}
		}
		a.logf("warning: %s already exists and was not created by envinit; leaving it untouched", link)
		return nil
	case !os.IsNotExist(err):
		return fmt.Errorf("inspect %s: %w", link, err)
	}
	if a.DryRun {
		a.logf("would create ofa_kernel compat symlink %s -> %s", link, want)
		return nil
	}
	if err := os.Symlink(want, link); err != nil {
		return fmt.Errorf("create ofa_kernel compat symlink %s -> %s: %w", link, want, err)
	}
	a.logf("created ofa_kernel compat symlink %s -> %s", link, want)
	return nil
}

func (a *App) installDOCAHostRPM(path string) error {
	if !a.usesYum() {
		return errors.New("DOCA host RPM requires a yum/dnf platform")
	}
	// Query the package name, not its filename: installing another RPM would
	// leave yum free to pick doca-ofed from an unrelated repository.
	name, err := a.captureCmd("", nil, "rpm", "-qp", "--qf", "%{NAME}\\n", "--", path)
	if err != nil {
		return err
	}
	// rpm may print a signature warning before the query result on stderr.
	lines := strings.Split(strings.TrimSpace(name), "\n")
	if !a.DryRun && lines[len(lines)-1] != "doca-host" {
		return fmt.Errorf("expected a doca-host repository RPM, got %q", name)
	}
	if err := a.ensureOFEDPrerequisites(); err != nil {
		return err
	}
	// Reinstalling the repository payload also restores doca.repo if the
	// software stage backed it up while disabling existing repositories.
	if err := a.runCmd("", nil, "rpm", "-Uvh", "--replacepkgs", "--", path); err != nil {
		return err
	}
	return a.runCmd("", nil, "yum", "-y", "--enablerepo=doca", "repository-packages", "doca", "install", "doca-ofed")
}

func (a *App) ensureOFEDPrerequisites() error {
	packages, err := a.ofedPrerequisitePackages()
	if err != nil {
		return err
	}
	if len(packages) == 0 {
		return nil
	}
	if a.DryRun {
		a.logf("dry-run: would ensure OFED prerequisite packages before install: %s", strings.Join(packages, " "))
		return nil
	}
	missing, err := a.missingOFEDPrerequisitePackages(packages)
	if err != nil {
		return err
	}
	if len(missing) == 0 {
		a.logf("OFED prerequisite packages are already installed: %s", strings.Join(packages, " "))
		return nil
	}
	a.logf("install missing OFED prerequisite packages: %s", strings.Join(missing, " "))
	if a.usesYum() {
		args := append([]string{"install", "-y"}, missing...)
		return a.runCmd("", nil, "yum", args...)
	}
	if err := a.runCmd("", aptNonInteractiveEnv(nil), "apt-get", "update"); err != nil {
		return err
	}
	args := append([]string{"install", "-y"}, missing...)
	return a.runCmd("", aptNonInteractiveEnv(nil), "apt-get", args...)
}

func (a *App) ofedPrerequisitePackages() ([]string, error) {
	if isOFEDRPM(a.Bundle.Artifacts.OFEDArchive) {
		kernel, err := a.unameR()
		if err != nil {
			return nil, err
		}
		return []string{"elfutils-devel", "kernel-devel-" + kernel}, nil
	}
	if a.usesYum() {
		return []string{"elfutils-devel"}, nil
	}
	unameR, err := a.unameR()
	if err != nil {
		return nil, err
	}
	return []string{
		expandUnameTemplate("linux-headers-{{uname_r}}", unameR),
		"build-essential",
		"debhelper",
		"fakeroot",
	}, nil
}

func (a *App) missingOFEDPrerequisitePackages(packages []string) ([]string, error) {
	missing := make([]string, 0, len(packages))
	for _, pkg := range packages {
		var err error
		if a.usesYum() {
			_, err = a.captureCmd("", nil, "rpm", "-q", pkg)
		} else {
			_, err = a.captureCmd("", nil, "dpkg", "-s", pkg)
		}
		if err != nil {
			missing = append(missing, pkg)
		}
	}
	return missing, nil
}

func (a *App) runXREStage() error {
	installer := a.resolvePath(a.Bundle.Artifacts.XREInstaller)
	if installer == "" {
		a.logf("skip xre: xre_installer not configured")
		return nil
	}
	cardModel, err := normalizeXRECardModel(a.Bundle.XRE.CardModel)
	if err != nil {
		return err
	}
	unameR, err := a.unameR()
	if err != nil {
		return err
	}
	args := append([]string{installer}, a.Bundle.Artifacts.XREArgs...)
	env := map[string]string{
		"KERNELDIR": a.kernelHeadersDir(unameR),
	}
	if err := a.runCmd("", env, "bash", args...); err != nil {
		return err
	}
	// Verification after the installer: a missing /proc/kunlun/version means the
	// driver did not load, so the stage must fail instead of continuing.
	if err := a.runCmdAllowFailure("", nil, "bash", "-lc", `cat /proc/kunlun/version | grep KUNLUN | awk '{print $10}'`); err != nil {
		return fmt.Errorf("xre driver verification failed (/proc/kunlun/version): %w", err)
	}
	if err := a.runCmd("", nil, "sleep", "10"); err != nil {
		return err
	}
	return a.configureXRECard(cardModel)
}

func (a *App) configureXRECard(cardModel string) error {
	if cardModel == xreCardModelP900 {
		a.logf("skip xre card tuning: card_model=%s", cardModel)
		return nil
	}
	if a.DryRun {
		a.logf("dry-run: would run xpu-smi -q and configure %s only if all P800 cards are VD", kunlunModprobeFile)
		return nil
	}
	output, err := a.captureCmd("", nil, "xpu-smi", "-q")
	if err != nil {
		return err
	}
	variant, partNumbers, err := classifyP800PartNumbers(output)
	if err != nil {
		return err
	}
	a.logf("P800 XPU variant: %s, part numbers: %s", variant, strings.Join(partNumbers, ","))
	if variant == "VC" {
		a.logf("keep default %s for P800 VC", kunlunModprobeFile)
		return nil
	}
	if err := a.writeManagedFile(kunlunModprobeFile, renderP800VDKunlunModprobe(), 0o644); err != nil {
		return err
	}
	return a.reloadKunlunModulesSerially()
}

func (a *App) reloadKunlunModulesSerially() error {
	commands := [][]string{
		{"bash", "-c", `command -v lsof >/dev/null || { echo "lsof is required to reload kunlun modules safely" >&2; exit 1; }; pids="$(lsof /dev/xpu* 2>/dev/null | awk 'NR > 1 {print $2}')"; if [ -n "$pids" ]; then kill -9 $pids; fi`},
		{"rmmod", "kunlun_peermem"},
		{"rmmod", "kunlun"},
		{"modprobe", "kunlun"},
		{"modprobe", "kunlun_peermem"},
	}
	for _, command := range commands {
		if err := a.runCmd("", nil, command[0], command[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func normalizeXRECardModel(value string) (string, error) {
	cardModel, err := spec.NormalizeCardModel(value)
	if err != nil {
		if strings.TrimSpace(value) == "" {
			return "", errors.New("xre.card_model is required when xre_installer is configured; supported values: P800, P900")
		}
		return "", err
	}
	return cardModel, nil
}

func classifyP800PartNumbers(output string) (string, []string, error) {
	return xpuvariant.ClassifyPartNumbers(output)
}

func renderP800VDKunlunModprobe() string {
	return "options kunlun KLreg_RegistryDwords=\"RmDisableSMMU=1;C2CHighSpeed=1\"\n" +
		"install kunlun /sbin/modprobe --ignore-install kunlun && /sbin/modprobe kunlun-peermem\n"
}

func (a *App) runXDRStage() error {
	archive := a.resolvePath(a.Bundle.Artifacts.XDRArchive)
	if archive == "" {
		a.logf("skip xdr: xdr_archive not configured")
		return nil
	}

	unameR, err := a.unameR()
	if err != nil {
		return err
	}
	extractDir := a.resolvePath(filepath.Join(a.Bundle.Artifacts.WorkDir, "xdr-"+a.now().Format("20060102-150405")))
	if !a.DryRun {
		if err := os.MkdirAll(extractDir, 0o755); err != nil {
			return fmt.Errorf("create xdr work dir: %w", err)
		}
	}
	if err := a.extractArchive(archive, extractDir); err != nil {
		return err
	}

	buildDir, err := findDirWithFiles(extractDir, "build.sh", "install.sh")
	if err != nil {
		return fmt.Errorf("locate xdr build directory: %w", err)
	}

	env := map[string]string{
		"KERNELDIR": a.kernelHeadersDir(unameR),
	}
	if err := a.runCmd(buildDir, env, "./build.sh"); err != nil {
		return err
	}
	if err := a.removeFileIfExists(filepath.Join("/lib/modules", unameR, "extra", "xdr.ko")); err != nil {
		return err
	}
	_ = a.runCmd("", nil, "rmmod", "xdr")
	if err := a.runCmd("", nil, "depmod"); err != nil {
		return err
	}
	if err := a.refreshInitramfs(); err != nil {
		return err
	}
	if err := a.runCmd(buildDir, env, "./install.sh"); err != nil {
		return err
	}
	// Verification after the installer: a missing /proc/xdr/version means the
	// driver did not load, so the stage must fail instead of continuing.
	if err := a.runCmdAllowFailure("", nil, "cat", "/proc/xdr/version"); err != nil {
		return fmt.Errorf("xdr driver verification failed (/proc/xdr/version): %w", err)
	}
	// grep exits non-zero when the message is absent, which is the good case.
	if err := a.runCmdAllowFailure("", nil, "bash", "-lc", `dmesg -T | grep 'XDR disabled'`); err != nil {
		a.logf("xdr status: no 'XDR disabled' message in dmesg")
		return nil
	}
	a.logf("warning: dmesg reports 'XDR disabled'; inspect the XDR driver state")
	return nil
}

func (a *App) refreshInitramfs() error {
	if _, err := exec.LookPath("dracut"); err == nil {
		return a.runCmd("", nil, "dracut", "-f")
	}
	if _, err := exec.LookPath("update-initramfs"); err == nil {
		return a.runCmd("", nil, "update-initramfs", "-u")
	}
	return errors.New("neither dracut nor update-initramfs found in PATH")
}

func (a *App) runFirmwareStage() error {
	archive := a.resolvePath(a.Bundle.Artifacts.FirmwareArchive)
	if archive == "" {
		a.logf("skip firmware: firmware_archive not configured")
		return nil
	}
	extractDir := a.resolvePath(filepath.Join(a.Bundle.Artifacts.WorkDir, "firmware-"+a.now().Format("20060102-150405")))
	if !a.DryRun {
		if err := os.MkdirAll(extractDir, 0o755); err != nil {
			return fmt.Errorf("create firmware work dir: %w", err)
		}
	}
	if err := a.extractArchive(archive, extractDir); err != nil {
		return err
	}
	updateDir, err := findDirWithFiles(extractDir, "auto_update.sh")
	if err != nil {
		return fmt.Errorf("locate firmware auto_update.sh: %w", err)
	}
	return a.runCmd(updateDir, nil, "bash", "auto_update.sh")
}

func (a *App) runContainerStage() error {
	if len(a.Bundle.Artifacts.ContainerPackages) == 0 {
		a.logf("skip container: no container packages configured")
		return nil
	}
	return a.installLocalPackages(a.resolvePaths(a.Bundle.Artifacts.ContainerPackages))
}

func (a *App) localPackageInstallDescription(packages []string) string {
	if a.usesYum() {
		return "yum localinstall -y " + strings.Join(packages, " ")
	}
	return "dpkg -i " + strings.Join(packages, " ")
}

func (a *App) installLocalPackages(packages []string) error {
	pending, err := a.missingLocalPackages(packages)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		a.logf("local packages already satisfied")
		return nil
	}
	packages = pending
	if a.usesYum() {
		args := append([]string{"localinstall", "-y"}, packages...)
		return a.runCmd("", nil, "yum", args...)
	}
	args := append([]string{
		"--force-confdef",
		"--force-confold",
		"-i",
	}, packages...)
	return a.runCmd("", aptNonInteractiveEnv(map[string]string{
		"DPKG_FRONTEND": "noninteractive",
	}), "dpkg", args...)
}

func (a *App) runMlxConfigStage() error {
	if !a.Bundle.RDMAExists() {
		a.logf("skip mlxconfig: rdma_mode=off")
		return nil
	}
	if len(a.Bundle.MlxConfig.Settings) == 0 {
		a.logf("skip mlxconfig: no settings configured")
		return nil
	}
	if !a.nicBindingReviewRequired() {
		a.logf("skip NIC binding review, selected interface file, and rdma.service restart: the network stage is not selected")
	}
	if err := a.runCmd("", nil, "mst", "start"); err != nil {
		return err
	}
	devices, err := a.mlxconfigDevices()
	if err != nil {
		return err
	}

	keys := make([]string, 0, len(a.Bundle.MlxConfig.Settings))
	for key := range a.Bundle.MlxConfig.Settings {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, device := range devices {
		queryOut, err := a.captureCmd("", nil, "mlxconfig", "-d", device, "query")
		if err != nil {
			return err
		}
		for _, key := range keys {
			target := a.Bundle.MlxConfig.Settings[key]
			current, next := parseMlxConfigValues(queryOut, key)
			if current == target && next == target {
				a.logf("mlxconfig %s %s already %s", device, key, target)
				continue
			}
			if next == target {
				a.logf("mlxconfig %s %s is %s now and %s on next boot; pending reboot", device, key, current, target)
				continue
			}
			if err := a.runCmd("", nil, "mlxconfig", "-y", "-d", device, "set", fmt.Sprintf("%s=%s", key, target)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) runSysctlStage() error {
	if !a.nicBindingReviewRequired() {
		a.logf("skip NIC binding review: the network stage is not selected")
	}
	if err := a.ensureSysctlSettings(); err != nil {
		return err
	}
	if a.networkApplyDeferredMode() {
		return a.finalizeDeferredSysctl()
	}
	return a.applyOwnedSysctl()
}
