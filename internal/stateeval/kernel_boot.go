package stateeval

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Kernel boot judgements: which boot configuration generator the running system
// uses, where its output goes, what the persisted kernel boot state says about
// a fingerprint, and what the GRUB cmdline has to look like.
//
// Nothing in this file touches the filesystem or runs a command: every
// observation goes through one of the capability interfaces below.

// KernelBootStateSource observes the persisted kernel boot configuration state.
type KernelBootStateSource interface {
	// KernelBootStateContent returns the content of KernelBootStateFile below
	// the alternate root.
	//
	// A record that does not exist is OutcomeAbsent: apply then regenerates
	// the boot configuration. A record that exists but cannot be read aborts
	// the stage with the raw read error, and one that cannot be parsed aborts
	// it with "needs attention: invalid kernel boot configuration state: ...".
	KernelBootStateContent() Result
}

// KernelBootDecision is what apply does about the boot configuration.
type KernelBootDecision int

const (
	// KernelBootRegenerate means the boot configuration has to be regenerated.
	KernelBootRegenerate KernelBootDecision = iota
	// KernelBootAlreadyGenerated means the recorded fingerprint matches, so
	// the generator does not have to run again.
	KernelBootAlreadyGenerated
)

// KernelBootStateDecision judges the persisted kernel boot state against the
// fingerprint of the boot configuration as it is on disk now.
//
// The record is only consulted when the GRUB cmdline already satisfies the
// required parameters: when apply has to rewrite the cmdline it regenerates
// without opening the record at all, and that is why grubChanged short-circuits
// before the source is called.
//
// A missing record regenerates. An unreadable one aborts with the read error. A
// record that cannot be parsed aborts with apply's "needs attention" text. A
// record that parses regenerates unless it is version 1 and carries exactly
// this fingerprint.
func KernelBootStateDecision(source KernelBootStateSource, grubChanged bool, fingerprint string) (KernelBootDecision, error) {
	if grubChanged {
		return KernelBootRegenerate, nil
	}
	raw := source.KernelBootStateContent()
	switch {
	case raw.Absent():
		return KernelBootRegenerate, nil
	case raw.Unreadable():
		return KernelBootRegenerate, unreadable(KernelBootStateFile, raw)
	}
	var state KernelBuildState
	if err := json.Unmarshal(raw.Data, &state); err != nil {
		return KernelBootRegenerate, fmt.Errorf("needs attention: invalid kernel boot configuration state: %w", err)
	}
	if state.Version == 1 && state.Fingerprint == fingerprint {
		return KernelBootAlreadyGenerated, nil
	}
	return KernelBootRegenerate, nil
}

// BootConfigProbe observes the boot configuration tooling of the running
// system.
type BootConfigProbe interface {
	// LookPath resolves an executable name on PATH without running it.
	LookPath(name string) (string, error)
	// PathExists reports whether a system path exists below the alternate
	// root.
	PathExists(systemPath string) bool
	// GlobBelowRoot expands a shell-style system path pattern below the
	// alternate root and returns the matches as they exist on disk, still
	// prefixed with the root.
	GlobBelowRoot(systemPattern string) ([]string, error)
}

// BootConfigCommand is the boot configuration generator apply will run.
type BootConfigCommand struct {
	// Command is the executable name.
	Command string
	// Args are its arguments; nil for a generator that takes none.
	Args []string
	// Output is the boot configuration file the generator writes, and is empty
	// for a generator that picks its own output.
	Output string
}

// DetectBootConfigCommand picks the tool and output path the running system
// actually uses instead of assuming one fixed boot configuration.
//
// update-grub is preferred because it knows where its own output belongs;
// grub2-mkconfig needs the output path resolved explicitly, and when neither is
// installed the run stops instead of writing a boot configuration nothing
// reads.
func DetectBootConfigCommand(probe BootConfigProbe, root string) (BootConfigCommand, error) {
	if _, err := probe.LookPath("update-grub"); err == nil {
		return BootConfigCommand{Command: "update-grub"}, nil
	}
	if _, err := probe.LookPath("grub2-mkconfig"); err != nil {
		return BootConfigCommand{}, errors.New("neither update-grub nor grub2-mkconfig found")
	}
	output, err := DetectGrubOutputPath(probe, root)
	if err != nil {
		return BootConfigCommand{}, err
	}
	return BootConfigCommand{Command: "grub2-mkconfig", Args: []string{"-o", output}, Output: output}, nil
}

// DetectGrubOutputPath resolves the boot configuration file by boot method:
// UEFI vendor directories first, then the legacy BIOS locations. When none of
// them exists the stage fails instead of writing to a path nothing reads.
//
// Matches are sorted so the choice does not depend on directory order, and each
// match is turned back into the system path the running system uses before it
// is probed, so an alternate root never leaks into the returned path.
func DetectGrubOutputPath(probe BootConfigProbe, root string) (string, error) {
	candidates := []string{}
	if probe.PathExists("/sys/firmware/efi") {
		matches, err := probe.GlobBelowRoot("/boot/efi/EFI/*/grub.cfg")
		if err != nil {
			return "", err
		}
		sort.Strings(matches)
		for _, match := range matches {
			candidates = append(candidates, RelativeToRoot(root, match))
		}
	}
	candidates = append(candidates, "/boot/grub2/grub.cfg", "/boot/grub/grub.cfg")
	for _, candidate := range candidates {
		if probe.PathExists(candidate) {
			return candidate, nil
		}
	}
	if probe.PathExists("/boot/loader/entries") {
		return "", fmt.Errorf("this system uses BootLoaderSpec entries under /boot/loader/entries but no grub.cfg was found in %s; install the grub2 tooling or regenerate the boot configuration manually", strings.Join(candidates, ", "))
	}
	return "", fmt.Errorf("cannot determine which boot configuration to regenerate: none of %s exists (uefi=%t)", strings.Join(candidates, ", "), probe.PathExists("/sys/firmware/efi"))
}

// GrubConfigSource observes the persisted GRUB configuration file.
type GrubConfigSource interface {
	// GrubConfigContent returns the content of the GRUB configuration file.
	//
	// Every read failure — a missing file included — is an error, because
	// apply treats an unreadable /etc/default/grub as a hard failure whose
	// text names the file. There is therefore no absent case here.
	GrubConfigContent() ([]byte, error)
}

// EnsureGrubCmdline reports whether the GRUB configuration has to be rewritten
// so that every required kernel parameter is on GRUB_CMDLINE_LINUX, and
// returns the content to write when it does.
//
// The parameter line is rewritten in place, so unrelated lines survive. The
// "quiet" token is dropped, every required token that is missing is appended,
// and a configuration without any GRUB_CMDLINE_LINUX line gets one. When
// nothing has to change the content is returned untouched.
func EnsureGrubCmdline(grub GrubConfigSource, required []string) (bool, string, error) {
	data, err := grub.GrubConfigContent()
	if err != nil {
		return false, "", fmt.Errorf("read grub config: %w", err)
	}
	lines := strings.Split(string(data), "\n")
	changed := false
	found := false
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "GRUB_CMDLINE_LINUX=") {
			continue
		}
		found = true
		value := strings.TrimPrefix(trimmed, "GRUB_CMDLINE_LINUX=")
		unquoted, err := strconv.Unquote(value)
		if err != nil {
			unquoted = strings.Trim(value, `"`)
		}
		tokens := strings.Fields(unquoted)
		filtered := make([]string, 0, len(tokens))
		for _, token := range tokens {
			if token == "quiet" {
				changed = true
				continue
			}
			filtered = append(filtered, token)
		}
		for _, token := range required {
			if !slices.Contains(filtered, token) {
				filtered = append(filtered, token)
				changed = true
			}
		}
		lines[idx] = fmt.Sprintf("GRUB_CMDLINE_LINUX=%q", strings.Join(filtered, " "))
	}
	if !found {
		changed = true
		lines = append(lines, fmt.Sprintf("GRUB_CMDLINE_LINUX=%q", strings.Join(required, " ")))
	}
	if !changed {
		return false, string(data), nil
	}
	return true, strings.Join(lines, "\n"), nil
}
