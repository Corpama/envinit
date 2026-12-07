package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

var requiredKernelCmdline = []string{"rw", "biosdevname=0", "iommu=pt", "mitigations=off", "nokaslr"}

const kernelBuildStateFile = "/var/lib/envinit/kernel-boot-config.json"

type kernelBuildState struct {
	Version     int    `json:"version"`
	Fingerprint string `json:"fingerprint"`
}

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
	if !changed {
		if raw, err := os.ReadFile(statePath); err == nil {
			var state kernelBuildState
			if err := json.Unmarshal(raw, &state); err != nil {
				return fmt.Errorf("needs attention: invalid kernel boot configuration state: %w", err)
			}
			if state.Version == 1 && state.Fingerprint == fingerprint {
				a.logf("kernel boot configuration already generated; skip %s", command)
				return nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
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

// detectBootConfigCommand picks the tool and output path the running system
// actually uses instead of assuming one fixed boot configuration.
func (a *App) detectBootConfigCommand() (string, []string, error) {
	if _, err := exec.LookPath("update-grub"); err == nil {
		return "update-grub", nil, nil
	}
	if _, err := exec.LookPath("grub2-mkconfig"); err != nil {
		return "", nil, errors.New("neither update-grub nor grub2-mkconfig found")
	}
	output, err := a.detectGrubOutputPath()
	if err != nil {
		return "", nil, err
	}
	a.logf("boot configuration generator: grub2-mkconfig -o %s", output)
	return "grub2-mkconfig", []string{"-o", output}, nil
}

// detectGrubOutputPath resolves the boot configuration file by boot method:
// UEFI vendor directories first, then the legacy BIOS locations. When none of
// them exists the stage fails instead of writing to a path nothing reads.
func (a *App) detectGrubOutputPath() (string, error) {
	candidates := []string{}
	if a.pathExists("/sys/firmware/efi") {
		matches, err := filepath.Glob(a.targetPath("/boot/efi/EFI/*/grub.cfg"))
		if err != nil {
			return "", err
		}
		sort.Strings(matches)
		for _, match := range matches {
			candidates = append(candidates, a.relativeToRoot(match))
		}
	}
	candidates = append(candidates, "/boot/grub2/grub.cfg", "/boot/grub/grub.cfg")
	for _, candidate := range candidates {
		if a.pathExists(candidate) {
			return candidate, nil
		}
	}
	if a.pathExists("/boot/loader/entries") {
		return "", fmt.Errorf("this system uses BootLoaderSpec entries under /boot/loader/entries but no grub.cfg was found in %s; install the grub2 tooling or regenerate the boot configuration manually", strings.Join(candidates, ", "))
	}
	return "", fmt.Errorf("cannot determine which boot configuration to regenerate: none of %s exists (uefi=%t)", strings.Join(candidates, ", "), a.pathExists("/sys/firmware/efi"))
}

// relativeToRoot turns a path below the alternate root back into the absolute
// path the running system uses.
func (a *App) relativeToRoot(path string) string {
	root := strings.TrimSuffix(a.Root, "/")
	if root == "" {
		return path
	}
	return strings.TrimPrefix(path, root)
}
