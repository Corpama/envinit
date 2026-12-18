package stateeval

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The kernel boot judgements below decide which generator apply runs, where its
// output goes, whether the persisted state lets apply skip it, and what the
// GRUB cmdline has to look like. Every observation goes through a fake
// capability here, so no test touches the machine.

type fakeKernelBootState struct {
	result Result
	calls  int
}

func (f *fakeKernelBootState) KernelBootStateContent() Result {
	f.calls++
	return f.result
}

type fakeBootConfigProbe struct {
	found    map[string]bool
	exists   map[string]bool
	globs    map[string][]string
	globErr  error
	observed []string
}

func (f *fakeBootConfigProbe) LookPath(name string) (string, error) {
	f.observed = append(f.observed, "lookpath:"+name)
	if f.found[name] {
		return "/usr/sbin/" + name, nil
	}
	return "", errors.New("executable file not found in $PATH")
}

func (f *fakeBootConfigProbe) PathExists(systemPath string) bool {
	f.observed = append(f.observed, "exists:"+systemPath)
	return f.exists[systemPath]
}

func (f *fakeBootConfigProbe) GlobBelowRoot(systemPattern string) ([]string, error) {
	f.observed = append(f.observed, "glob:"+systemPattern)
	if f.globErr != nil {
		return nil, f.globErr
	}
	return f.globs[systemPattern], nil
}

type fakeGrubConfig struct {
	content []byte
	err     error
	calls   int
}

func (f *fakeGrubConfig) GrubConfigContent() ([]byte, error) {
	f.calls++
	return f.content, f.err
}

func TestKernelBootStateDecision(t *testing.T) {
	const fingerprint = "abc123"
	for _, tc := range []struct {
		name        string
		raw         Result
		grubChanged bool
		want        KernelBootDecision
		wantErr     string
		wantCalls   int
	}{
		{
			name:        "a rewritten cmdline regenerates without opening the record",
			raw:         okResult(`{"version":1,"fingerprint":"abc123"}`),
			grubChanged: true,
			want:        KernelBootRegenerate,
			wantCalls:   0,
		},
		{
			name:      "an absent record regenerates",
			raw:       Result{Outcome: OutcomeAbsent},
			want:      KernelBootRegenerate,
			wantCalls: 1,
		},
		{
			name:      "an unreadable record aborts with the read error",
			raw:       Result{Outcome: OutcomeUnreadable, Err: errors.New("permission denied")},
			want:      KernelBootRegenerate,
			wantErr:   "permission denied",
			wantCalls: 1,
		},
		{
			name:      "a record that cannot be parsed needs attention",
			raw:       okResult(`{"version":`),
			want:      KernelBootRegenerate,
			wantErr:   "needs attention: invalid kernel boot configuration state: ",
			wantCalls: 1,
		},
		{
			name:      "a matching version 1 fingerprint skips the generator",
			raw:       okResult(`{"version":1,"fingerprint":"abc123"}`),
			want:      KernelBootAlreadyGenerated,
			wantCalls: 1,
		},
		{
			name:      "another fingerprint regenerates",
			raw:       okResult(`{"version":1,"fingerprint":"other"}`),
			want:      KernelBootRegenerate,
			wantCalls: 1,
		},
		{
			name:      "another version regenerates even with the same fingerprint",
			raw:       okResult(`{"version":2,"fingerprint":"abc123"}`),
			want:      KernelBootRegenerate,
			wantCalls: 1,
		},
		{
			name:      "a record without a version regenerates",
			raw:       okResult(`{"fingerprint":"abc123"}`),
			want:      KernelBootRegenerate,
			wantCalls: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &fakeKernelBootState{result: tc.raw}
			got, err := KernelBootStateDecision(source, tc.grubChanged, fingerprint)
			if source.calls != tc.wantCalls {
				t.Fatalf("expected %d observations of the record, got %d", tc.wantCalls, source.calls)
			}
			if got != tc.want {
				t.Fatalf("expected decision %d, got %d", tc.want, got)
			}
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatal("expected an error")
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("expected a message containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestDetectBootConfigCommand(t *testing.T) {
	t.Run("update-grub wins and no output path is probed", func(t *testing.T) {
		probe := &fakeBootConfigProbe{found: map[string]bool{"update-grub": true, "grub2-mkconfig": true}}
		command, err := DetectBootConfigCommand(probe, "/")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if command.Command != "update-grub" || command.Args != nil || command.Output != "" {
			t.Fatalf("unexpected command: %+v", command)
		}
		if want := []string{"lookpath:update-grub"}; !reflect.DeepEqual(probe.observed, want) {
			t.Fatalf("expected only %v, got %v", want, probe.observed)
		}
	})

	t.Run("neither generator installed", func(t *testing.T) {
		probe := &fakeBootConfigProbe{found: map[string]bool{}}
		command, err := DetectBootConfigCommand(probe, "/")
		if err == nil || err.Error() != "neither update-grub nor grub2-mkconfig found" {
			t.Fatalf("expected the missing-generator error, got %v", err)
		}
		if command.Command != "" || command.Args != nil {
			t.Fatalf("expected an empty command, got %+v", command)
		}
	})

	t.Run("grub2-mkconfig needs its output path resolved", func(t *testing.T) {
		probe := &fakeBootConfigProbe{
			found:  map[string]bool{"grub2-mkconfig": true},
			exists: map[string]bool{"/boot/grub2/grub.cfg": true},
		}
		command, err := DetectBootConfigCommand(probe, "/")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if command.Command != "grub2-mkconfig" {
			t.Fatalf("unexpected command: %+v", command)
		}
		if want := []string{"-o", "/boot/grub2/grub.cfg"}; !reflect.DeepEqual(command.Args, want) {
			t.Fatalf("expected args %v, got %v", want, command.Args)
		}
		if command.Output != "/boot/grub2/grub.cfg" {
			t.Fatalf("expected the output path to be reported, got %q", command.Output)
		}
	})

	t.Run("an unresolvable output path fails the command", func(t *testing.T) {
		probe := &fakeBootConfigProbe{found: map[string]bool{"grub2-mkconfig": true}}
		command, err := DetectBootConfigCommand(probe, "/")
		if err == nil {
			t.Fatal("expected an error")
		}
		if command.Command != "" || command.Args != nil {
			t.Fatalf("expected an empty command, got %+v", command)
		}
	})
}

func TestDetectGrubOutputPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		root    string
		probe   *fakeBootConfigProbe
		want    string
		wantErr string
	}{
		{
			name: "uefi vendor directories are preferred and sorted",
			root: "/mnt/root",
			probe: &fakeBootConfigProbe{
				exists: map[string]bool{
					"/sys/firmware/efi":             true,
					"/boot/efi/EFI/ubuntu/grub.cfg": true,
					"/boot/efi/EFI/debian/grub.cfg": true,
				},
				globs: map[string][]string{
					"/boot/efi/EFI/*/grub.cfg": {
						"/mnt/root/boot/efi/EFI/ubuntu/grub.cfg",
						"/mnt/root/boot/efi/EFI/debian/grub.cfg",
					},
				},
			},
			want: "/boot/efi/EFI/debian/grub.cfg",
		},
		{
			name: "the first existing candidate in probe order wins",
			root: "/",
			probe: &fakeBootConfigProbe{
				exists: map[string]bool{
					"/sys/firmware/efi":    true,
					"/boot/grub/grub.cfg":  true,
					"/boot/grub2/grub.cfg": true,
				},
				globs: map[string][]string{"/boot/efi/EFI/*/grub.cfg": {"/boot/efi/EFI/vendor/grub.cfg"}},
			},
			want: "/boot/grub2/grub.cfg",
		},
		{
			name: "a bios system never globs the uefi directories",
			root: "/",
			probe: &fakeBootConfigProbe{
				exists: map[string]bool{"/boot/grub2/grub.cfg": true},
			},
			want: "/boot/grub2/grub.cfg",
		},
		{
			name: "a path outside the root is returned unchanged",
			root: "/mnt/root",
			probe: &fakeBootConfigProbe{
				exists: map[string]bool{"/sys/firmware/efi": true, "/boot/grub/grub.cfg": true},
				globs:  map[string][]string{"/boot/efi/EFI/*/grub.cfg": {"/boot/efi/EFI/ubuntu/grub.cfg"}},
			},
			want: "/boot/grub/grub.cfg",
		},
		{
			name: "bootloader spec entries without grub.cfg",
			root: "/",
			probe: &fakeBootConfigProbe{
				exists: map[string]bool{"/boot/loader/entries": true},
			},
			wantErr: "this system uses BootLoaderSpec entries under /boot/loader/entries but no grub.cfg was found in /boot/grub2/grub.cfg, /boot/grub/grub.cfg; install the grub2 tooling or regenerate the boot configuration manually",
		},
		{
			name:    "nothing to regenerate",
			root:    "/",
			probe:   &fakeBootConfigProbe{},
			wantErr: "cannot determine which boot configuration to regenerate: none of /boot/grub2/grub.cfg, /boot/grub/grub.cfg exists (uefi=false)",
		},
		{
			name: "nothing to regenerate on a uefi system",
			root: "/",
			probe: &fakeBootConfigProbe{
				exists: map[string]bool{"/sys/firmware/efi": true},
				globs:  map[string][]string{"/boot/efi/EFI/*/grub.cfg": {"/boot/efi/EFI/ubuntu/grub.cfg"}},
			},
			wantErr: "cannot determine which boot configuration to regenerate: none of /boot/efi/EFI/ubuntu/grub.cfg, /boot/grub2/grub.cfg, /boot/grub/grub.cfg exists (uefi=true)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DetectGrubOutputPath(tc.probe, tc.root)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatal("expected an error")
			case tc.wantErr != "":
				if err.Error() != tc.wantErr {
					t.Fatalf("expected %q, got %q", tc.wantErr, err.Error())
				}
				if got != "" {
					t.Fatalf("expected no path, got %q", got)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestDetectGrubOutputPathPropagatesGlobFailure(t *testing.T) {
	probe := &fakeBootConfigProbe{
		exists:  map[string]bool{"/sys/firmware/efi": true},
		globErr: errors.New("syntax error in pattern"),
	}
	if _, err := DetectGrubOutputPath(probe, "/"); err == nil || err.Error() != "syntax error in pattern" {
		t.Fatalf("expected the glob error verbatim, got %v", err)
	}
}

func TestEnsureGrubCmdline(t *testing.T) {
	required := []string{"rw", "biosdevname=0", "iommu=pt", "mitigations=off", "nokaslr"}
	for _, tc := range []struct {
		name        string
		content     string
		wantChanged bool
		wantContent string
	}{
		{
			name:        "quiet is dropped and every required parameter is added",
			content:     "GRUB_CMDLINE_LINUX=\"quiet\"\n",
			wantChanged: true,
			wantContent: "GRUB_CMDLINE_LINUX=\"rw biosdevname=0 iommu=pt mitigations=off nokaslr\"\n",
		},
		{
			name:        "a satisfied cmdline is left byte for byte alone",
			content:     "GRUB_CMDLINE_LINUX=\"rw biosdevname=0 iommu=pt mitigations=off nokaslr\"\n",
			wantChanged: false,
			wantContent: "GRUB_CMDLINE_LINUX=\"rw biosdevname=0 iommu=pt mitigations=off nokaslr\"\n",
		},
		{
			name:        "an unquoted value is accepted",
			content:     "GRUB_CMDLINE_LINUX=rw\n",
			wantChanged: true,
			wantContent: "GRUB_CMDLINE_LINUX=\"rw biosdevname=0 iommu=pt mitigations=off nokaslr\"\n",
		},
		{
			name:        "existing foreign parameters survive",
			content:     "GRUB_DEFAULT=0\nGRUB_CMDLINE_LINUX=\"crashkernel=auto rw\"\nGRUB_TIMEOUT=5\n",
			wantChanged: true,
			wantContent: "GRUB_DEFAULT=0\nGRUB_CMDLINE_LINUX=\"crashkernel=auto rw biosdevname=0 iommu=pt mitigations=off nokaslr\"\nGRUB_TIMEOUT=5\n",
		},
		{
			name:        "a configuration without the parameter gets one",
			content:     "GRUB_DEFAULT=0\n",
			wantChanged: true,
			wantContent: "GRUB_DEFAULT=0\n\nGRUB_CMDLINE_LINUX=\"rw biosdevname=0 iommu=pt mitigations=off nokaslr\"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &fakeGrubConfig{content: []byte(tc.content)}
			changed, content, err := EnsureGrubCmdline(source, required)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if source.calls != 1 {
				t.Fatalf("the configuration must be observed exactly once, got %d", source.calls)
			}
			if changed != tc.wantChanged {
				t.Fatalf("expected changed=%t, got %t (content %q)", tc.wantChanged, changed, content)
			}
			if content != tc.wantContent {
				t.Fatalf("expected %q, got %q", tc.wantContent, content)
			}
		})
	}
}

func TestEnsureGrubCmdlineReadFailure(t *testing.T) {
	source := &fakeGrubConfig{err: errors.New("open /etc/default/grub: no such file or directory")}
	changed, content, err := EnsureGrubCmdline(source, []string{"rw"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if want := "read grub config: open /etc/default/grub: no such file or directory"; err.Error() != want {
		t.Fatalf("expected %q, got %q", want, err.Error())
	}
	if changed || content != "" {
		t.Fatalf("expected no change and no content, got %t %q", changed, content)
	}
}
