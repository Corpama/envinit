package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"envinit/internal/stateeval"
)

var requiredKernelCmdline = []string{"rw", "biosdevname=0", "iommu=pt", "mitigations=off", "nokaslr"}

func (a *App) runKernelStage() error {
	systemPath := a.targetPath(grubFile)
	changed, content, err := ensureGrubCmdline(systemPath, requiredKernelCmdline)
	if err != nil {
		return err
	}
	if changed {
		if err := a.writeManagedFile(grubFile, content, 0o644); err != nil {
			return err
		}
	} else {
		a.logf("grub cmdline already satisfied")
	}

	command, args, err := a.detectBootConfigCommand()
	if err != nil {
		return err
	}
	// The fingerprint describes the file as it is on disk now, not only the
	// parameters envinit cares about: any other edit to /etc/default/grub also
	// requires a regenerated boot configuration.
	onDisk, err := os.ReadFile(systemPath)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(append(append([]byte{}, onDisk...), []byte("\x00"+command+"\x00"+fmt.Sprint(args))...))
	fingerprint := hex.EncodeToString(sum[:])
	statePath := a.targetPath(kernelBuildStateFile)
	decision, err := stateeval.KernelBootStateDecision(kernelBootObserver{app: a}, changed, fingerprint)
	if err != nil {
		return err
	}
	if decision == stateeval.KernelBootAlreadyGenerated {
		a.logf("kernel boot configuration already generated; skip %s", command)
		return nil
	}
	if changed {
		a.logf("%s was rewritten; regenerating the boot configuration with %s", grubFile, command)
	}
	if err := a.runCmd("", nil, command, args...); err != nil {
		return err
	}
	if a.DryRun {
		return nil
	}
	data, err := json.MarshalIndent(kernelBuildState{Version: 1, Fingerprint: fingerprint}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		return err
	}
	return atomicWriteFile(statePath, append(data, '\n'), 0o600)
}

// kernelBootObserver performs the read the shared kernel boot state judgement in
// internal/stateeval needs. The decision itself lives in stateeval.
type kernelBootObserver struct{ app *App }

var _ stateeval.KernelBootStateSource = kernelBootObserver{}

func (o kernelBootObserver) KernelBootStateContent() stateeval.Result {
	return observeStateFile(o.app.targetPath(stateeval.KernelBootStateFile))
}

// bootConfigProbe performs the reads the shared boot configuration judgements in
// internal/stateeval need: resolving a generator on PATH, probing a path below
// the alternate root, and expanding the UEFI vendor directory pattern.
type bootConfigProbe struct{ app *App }

var _ stateeval.BootConfigProbe = bootConfigProbe{}

func (p bootConfigProbe) LookPath(name string) (string, error) { return exec.LookPath(name) }

func (p bootConfigProbe) PathExists(systemPath string) bool { return p.app.pathExists(systemPath) }

func (p bootConfigProbe) GlobBelowRoot(systemPattern string) ([]string, error) {
	return filepath.Glob(p.app.targetPath(systemPattern))
}

// detectBootConfigCommand picks the tool and output path the running system
// actually uses instead of assuming one fixed boot configuration.
func (a *App) detectBootConfigCommand() (string, []string, error) {
	command, err := stateeval.DetectBootConfigCommand(bootConfigProbe{app: a}, a.Root)
	if err != nil {
		return "", nil, err
	}
	if command.Command == "grub2-mkconfig" {
		a.logf("boot configuration generator: grub2-mkconfig -o %s", command.Output)
	}
	return command.Command, command.Args, nil
}

// detectGrubOutputPath resolves the boot configuration file by boot method:
// UEFI vendor directories first, then the legacy BIOS locations. When none of
// them exists the stage fails instead of writing to a path nothing reads.
func (a *App) detectGrubOutputPath() (string, error) {
	return stateeval.DetectGrubOutputPath(bootConfigProbe{app: a}, a.Root)
}

// relativeToRoot turns a path below the alternate root back into the absolute
// path the running system uses.
func (a *App) relativeToRoot(path string) string {
	return stateeval.RelativeToRoot(a.Root, path)
}
