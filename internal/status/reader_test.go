package status

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"envinit/internal/stateeval"
)

// The capability adapters in reader.go, exercised against a temporary root.
//
// Every test here builds its own --root, so nothing in this file touches the
// developer's real /var/lib/envinit, /etc or /sys, and nothing runs a command
// against the live host: the two adapters that execute a query
// (sysctlRuntimeSource and addressQuery) take an injected runner, and the
// offline-root guard is asserted to stop them before the runner is reached.

// offlineEnv is an env whose root is a fresh temporary directory, which is what
// status sets for any --root other than "/".
func offlineEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	return &env{root: root, offlineRoot: true}
}

// liveEnv is an env that observes the live filesystem. It is only used to prove
// that the offline guard is scoped to an offline root, and never with a real
// command runner.
func liveEnv(t *testing.T) *env {
	t.Helper()
	return &env{root: "/", offlineRoot: false}
}

// makeDirUnderRoot creates a directory where a file is expected. Reading it
// fails with EISDIR, which is an error that is not fs.ErrNotExist — the portable
// way to produce "exists but cannot be read" without depending on the test
// user's privileges. An entry already at that path is removed first; this only
// ever touches the test's own temporary root.
func makeDirUnderRoot(t *testing.T, root string, systemPath string) string {
	t.Helper()
	full := filepath.Join(root, strings.TrimPrefix(systemPath, "/"))
	if err := os.RemoveAll(full); err != nil {
		t.Fatalf("clear %s: %v", systemPath, err)
	}
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", systemPath, err)
	}
	return full
}

// makeFile creates a file at an arbitrary (already resolved) path.
func makeFile(t *testing.T, path string, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// recordedQuery is one call a fake runner saw.
type recordedQuery struct {
	name string
	args []string
}

// fakeRunner returns a queryRunner that records every call and answers with out
// / err. No process is started.
func fakeRunner(calls *[]recordedQuery, out []byte, err error) queryRunner {
	return func(name string, args ...string) ([]byte, error) {
		*calls = append(*calls, recordedQuery{name: name, args: append([]string(nil), args...)})
		return out, err
	}
}

// assertOutcome fails unless got has the wanted outcome class.
func assertOutcome(t *testing.T, what string, got stateeval.Result, want stateeval.Outcome) {
	t.Helper()
	if got.Outcome != want {
		t.Fatalf("%s: outcome = %s, want %s (err=%v)", what, got.Outcome, want, got.Err)
	}
	if want == stateeval.OutcomeUnreadable && got.Err == nil {
		t.Fatalf("%s: an unreadable result must carry the reason in Err", what)
	}
}

// ---------------------------------------------------- BackendSystemQuery ---

func TestBackendSystemQueryResolvesOnPathAndNeverInventsAService(t *testing.T) {
	q := backendSystemQuery{}

	const missing = "envinit-reader-test-no-such-executable"
	if q.CommandAvailable(missing) {
		t.Fatalf("CommandAvailable(%q) = true, want false", missing)
	}
	// The adapter must answer exactly what exec.LookPath answers, and must not
	// execute anything: compare against the lookup itself for a name that is on
	// PATH on every unix host.
	_, lookErr := lookPath("sh")
	if got := q.CommandAvailable("sh"); got != (lookErr == nil) {
		t.Fatalf("CommandAvailable(\"sh\") = %t, want %t (exec.LookPath)", got, lookErr == nil)
	}

	// `systemctl is-active --quiet <service>` on a unit that cannot exist exits
	// non-zero, and without systemctl on PATH nothing runs at all.
	if q.ServiceIsActive("envinit-reader-test-no-such.service") {
		t.Fatal("ServiceIsActive of a non-existent unit = true, want false")
	}
	if stateeval.ServiceActive(q, "envinit-reader-test-no-such.service") {
		t.Fatal("stateeval.ServiceActive of a non-existent unit = true, want false")
	}
}

// ----------------------------------------------------- FileContentReader ---

func TestFileContentReaderUsesThePathVerbatim(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "net", "marker")
	makeFile(t, marker, "content\n")

	r := fileContentReader{}
	data, err := r.ReadFile(marker)
	if err != nil || string(data) != "content\n" {
		t.Fatalf("ReadFile(existing) = %q, %v; want %q, nil", data, err, "content\n")
	}

	// Absent and unreadable are both errors for this interface; it has no
	// absent case, so the caller cannot tell them apart and must not be able to.
	if _, err := r.ReadFile(filepath.Join(root, "net", "missing")); err == nil {
		t.Fatal("ReadFile(absent) = nil error, want an error")
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadFile(absent) error = %v, want a not-exist error", err)
	}
	if _, err := r.ReadFile(root); err == nil {
		t.Fatal("ReadFile(directory) = nil error, want an error")
	}

	// The path is already resolved: a system path that exists only below the
	// root must not be found, because this adapter must not resolve it again.
	rootOnly := filepath.Join(root, "envinit-reader-test-marker")
	makeFile(t, rootOnly, "root\n")
	if data, err := r.ReadFile(rootOnly); err != nil || string(data) != "root\n" {
		t.Fatalf("ReadFile(resolved path) = %q, %v; want %q, nil", data, err, "root\n")
	}
	if _, err := r.ReadFile("/envinit-reader-test-marker"); err == nil {
		t.Fatal("ReadFile resolved a system path against an alternate root; the interface takes an already-resolved path")
	}
}

// -------------------------------------------------------- SysfsMACReader ---

func TestSysfsMACReaderReadsTheGivenDirectory(t *testing.T) {
	netDir := t.TempDir()

	makeFile(t, filepath.Join(netDir, "plain", "address"), "AA:BB:CC:DD:EE:01\n")
	makeFile(t, filepath.Join(netDir, "perm", "perm_address"), "aa:bb:cc:dd:ee:02\n")
	makeFile(t, filepath.Join(netDir, "perm", "address"), "aa:bb:cc:dd:ee:99\n")
	makeFile(t, filepath.Join(netDir, "slave", "bonding_slave", "perm_hwaddr"), "aa:bb:cc:dd:ee:03\n")
	makeFile(t, filepath.Join(netDir, "slave", "address"), "aa:bb:cc:dd:ee:98\n")
	makeFile(t, filepath.Join(netDir, "garbage", "address"), "not-a-mac\n")
	if err := os.MkdirAll(filepath.Join(netDir, "unreadable", "address"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(netDir, "nomac"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	r := sysfsMACReader{}
	cases := []struct {
		name string
		mac  string
		ok   bool
	}{
		{"plain", "aa:bb:cc:dd:ee:01", true},
		{"perm", "aa:bb:cc:dd:ee:02", true},
		{"slave", "aa:bb:cc:dd:ee:03", true},
		{"garbage", "", false},
		{"unreadable", "", false},
		{"nomac", "", false},
		{"absent", "", false},
	}
	for _, tc := range cases {
		mac, ok := r.InterfaceMAC(netDir, tc.name)
		if mac != tc.mac || ok != tc.ok {
			t.Errorf("InterfaceMAC(%q) = %q, %t; want %q, %t", tc.name, mac, ok, tc.mac, tc.ok)
		}
	}

	// netDir is already resolved: the interface name is joined onto it, never
	// onto a root, so an interface directory outside any root is still read.
	if mac, ok := r.InterfaceMAC(netDir, "plain"); !ok || mac == "" {
		t.Fatalf("InterfaceMAC on a directory that is not below any root failed: %q, %t", mac, ok)
	}
}

// ---------------------------------------------------------- ProcessProbe ---

func TestProcessSignalProbeClassifiesSignalZero(t *testing.T) {
	p := processSignalProbe{}

	if got := p.SignalZero(os.Getpid()); got != stateeval.ProcessSignalAccepted {
		t.Fatalf("SignalZero(self) = %v, want accepted", got)
	}
	if !stateeval.ProcessAlive(p, os.Getpid()) {
		t.Fatal("ProcessAlive(self) = false, want true")
	}

	// A pid above every kernel's pid_max cannot exist, so signal 0 fails with
	// ESRCH: no handle is impossible here, and permission denied must not be
	// reported for it.
	const impossible = 1 << 30
	got := p.SignalZero(impossible)
	if got == stateeval.ProcessSignalAccepted || got == stateeval.ProcessSignalPermissionDenied {
		t.Fatalf("SignalZero(impossible pid) = %v, want a gone classification", got)
	}
	if stateeval.ProcessAlive(p, impossible) {
		t.Fatal("ProcessAlive(impossible pid) = true, want false")
	}
}

// ------------------------------------------------- KernelBootStateSource ---

func TestKernelBootStateSourceClassifiesTheRecordBelowRoot(t *testing.T) {
	e := offlineEnv(t)
	s := kernelBootStateSource{env: e}

	assertOutcome(t, "absent", s.KernelBootStateContent(), stateeval.OutcomeAbsent)

	writeState(t, e.root, kernelBootFile, `{"version":1,"fingerprint":"abc"}`)
	res := s.KernelBootStateContent()
	assertOutcome(t, "present", res, stateeval.OutcomeOK)
	if string(res.Data) != `{"version":1,"fingerprint":"abc"}` {
		t.Fatalf("content = %q, want the record as written", res.Data)
	}

	makeDirUnderRoot(t, e.root, kernelBootFile)
	assertOutcome(t, "unreadable", s.KernelBootStateContent(), stateeval.OutcomeUnreadable)
}

func TestKernelBootStateSourceResolvesBelowRoot(t *testing.T) {
	e := offlineEnv(t)
	s := kernelBootStateSource{env: e}
	writeState(t, e.root, kernelBootFile, "root-only\n")

	// The live system has no such record in a temporary-root test run, and the
	// adapter must read the inspected root, not the host.
	res := s.KernelBootStateContent()
	assertOutcome(t, "below root", res, stateeval.OutcomeOK)
	if string(res.Data) != "root-only\n" {
		t.Fatalf("content = %q, want the record from the alternate root", res.Data)
	}
}

// ------------------------------------------------------ BootConfigProbe ---

func TestBootConfigProbeResolvesBelowRoot(t *testing.T) {
	e := offlineEnv(t)
	p := bootConfigProbe{env: e}

	// /etc exists on every live unix host and must not be found through a
	// temporary root that has no /etc.
	if p.PathExists("/etc") {
		t.Fatal("PathExists(\"/etc\") = true under a temporary root: the path was not resolved below the root")
	}

	writeState(t, e.root, "/boot/grub/grub.cfg", "grub\n")
	if !p.PathExists("/boot/grub/grub.cfg") {
		t.Fatal("PathExists of a file that exists below the root = false")
	}
	if p.PathExists("/boot/grub2/grub.cfg") {
		t.Fatal("PathExists of a file that does not exist below the root = true")
	}

	matches, err := p.GlobBelowRoot("/boot/efi/EFI/*/grub.cfg")
	if err != nil {
		t.Fatalf("GlobBelowRoot: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("GlobBelowRoot over an empty root = %v, want no match", matches)
	}

	writeState(t, e.root, "/boot/efi/EFI/vendorA/grub.cfg", "a\n")
	writeState(t, e.root, "/boot/efi/EFI/vendorB/grub.cfg", "b\n")
	matches, err = p.GlobBelowRoot("/boot/efi/EFI/*/grub.cfg")
	if err != nil {
		t.Fatalf("GlobBelowRoot: %v", err)
	}
	want := []string{
		filepath.Join(e.root, "boot/efi/EFI/vendorA/grub.cfg"),
		filepath.Join(e.root, "boot/efi/EFI/vendorB/grub.cfg"),
	}
	if !reflect.DeepEqual(matches, want) {
		t.Fatalf("GlobBelowRoot = %v, want %v (matches must stay prefixed with the root)", matches, want)
	}

	if _, err := p.LookPath("envinit-reader-test-no-such-executable"); err == nil {
		t.Fatal("LookPath of a missing executable = nil error")
	}
}

// ----------------------------------------------------- GrubConfigSource ---

func TestGrubConfigSourceHasNoAbsentCase(t *testing.T) {
	e := offlineEnv(t)
	g := grubConfigSource{env: e}

	if _, err := g.GrubConfigContent(); err == nil {
		t.Fatal("GrubConfigContent of a missing file = nil error; this interface has no absent case")
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("GrubConfigContent of a missing file error = %v, want a not-exist error", err)
	}

	writeState(t, e.root, grubConfigFile, "GRUB_CMDLINE_LINUX=\"rw\"\n")
	data, err := g.GrubConfigContent()
	if err != nil {
		t.Fatalf("GrubConfigContent: %v", err)
	}
	if string(data) != "GRUB_CMDLINE_LINUX=\"rw\"\n" {
		t.Fatalf("content = %q, want the file below the alternate root", data)
	}

	makeDirUnderRoot(t, e.root, grubConfigFile)
	if _, err := g.GrubConfigContent(); err == nil {
		t.Fatal("GrubConfigContent of an unreadable file = nil error")
	}
}

// ---------------------------------------------------------- MachineFacts ---

func TestHostMachineFactsMatchesTheExistingObservation(t *testing.T) {
	facts := hostMachineFacts{}

	hostname, err := os.Hostname()
	got, gotErr := facts.Hostname()
	if got != hostname || (gotErr != nil) != (err != nil) {
		t.Fatalf("Hostname() = %q, %v; want %q, %v", got, gotErr, hostname, err)
	}

	// The adapter must reproduce the enumeration status already uses, through
	// the shared judgement rather than through a second implementation.
	if want, got := localIPv4s(), stateeval.LocalIPv4s(hostLocalAddresses{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("stateeval.LocalIPv4s(hostLocalAddresses{}) = %v, want %v", got, want)
	}
	if want, got := facts.LocalIPv4s(), localIPv4s(); !reflect.DeepEqual(got, want) {
		t.Fatalf("LocalIPv4s() = %v, want %v", got, want)
	}
}

// ---------------------------------------------------- LocalAddressSource ---

func TestHostLocalAddressesEnumeratesEveryInterface(t *testing.T) {
	src := hostLocalAddresses{}
	ifaces, err := src.Interfaces()
	if err != nil {
		t.Fatalf("Interfaces: %v", err)
	}
	if len(ifaces) == 0 {
		t.Fatal("Interfaces() returned no interface on a host that has at least a loopback")
	}
	for _, iface := range ifaces {
		if iface.Name == "" {
			t.Fatalf("interface with an empty name: %+v", iface)
		}
	}
	// stateeval.LocalIPv4s keeps only *net.IPNet IPv4 addresses and skips an
	// interface whose listing failed; status's localIPv4s must agree with it.
	if want, got := localIPv4s(), stateeval.LocalIPv4s(src); !reflect.DeepEqual(got, want) {
		t.Fatalf("stateeval.LocalIPv4s = %v, want %v", got, want)
	}
}

// ----------------------------------------------------- PlannedPathReader ---

func TestPlannedPathReaderResolvesBelowRootAndReportsRawErrors(t *testing.T) {
	e := offlineEnv(t)
	p := plannedPathReader{env: e}

	const planned = "/etc/sysconfig/network-scripts/ifcfg-eth0"
	if _, err := p.ReadPlannedPath(planned); err == nil {
		t.Fatal("ReadPlannedPath of a path that does not exist below the root = nil error")
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadPlannedPath(absent) error = %v, want a not-exist error", err)
	}

	writeState(t, e.root, planned, "DEVICE=eth0\n")
	data, err := p.ReadPlannedPath(planned)
	if err != nil {
		t.Fatalf("ReadPlannedPath: %v", err)
	}
	if string(data) != "DEVICE=eth0\n" {
		t.Fatalf("content = %q, want the file below the alternate root", data)
	}

	// A path that exists on the live host but not below the root must fail:
	// resolving is this adapter's job, and it must resolve against e.root.
	if _, err := p.ReadPlannedPath("/etc/hosts"); err == nil {
		t.Fatal("ReadPlannedPath read the live /etc/hosts instead of the alternate root")
	}

	makeDirUnderRoot(t, e.root, planned)
	if _, err := p.ReadPlannedPath(planned); err == nil {
		t.Fatal("ReadPlannedPath of an unreadable path = nil error")
	}
}

// ---------------------------------------------------- NetworkStateSource ---

func TestNetworkStateSourceClassifiesBothFiles(t *testing.T) {
	e := offlineEnv(t)
	s := networkStateSource{env: e}

	// Nothing below the root: both absent, and an absent transaction is what
	// lets the manifest be consulted at all.
	assertOutcome(t, "transaction absent", s.NetworkTransactionContent(), stateeval.OutcomeAbsent)
	assertOutcome(t, "manifest absent", s.NetworkManifestContent(), stateeval.OutcomeAbsent)

	writeState(t, e.root, networkTxFile, `{"version":1,"fingerprint":"abc"}`)
	writeState(t, e.root, networkManifestPath, `{"version":1,"files":{}}`)
	tx := s.NetworkTransactionContent()
	assertOutcome(t, "transaction present", tx, stateeval.OutcomeOK)
	if string(tx.Data) != `{"version":1,"fingerprint":"abc"}` {
		t.Fatalf("transaction content = %q", tx.Data)
	}
	manifest := s.NetworkManifestContent()
	assertOutcome(t, "manifest present", manifest, stateeval.OutcomeOK)
	if string(manifest.Data) != `{"version":1,"files":{}}` {
		t.Fatalf("manifest content = %q", manifest.Data)
	}

	makeDirUnderRoot(t, e.root, networkTxFile)
	makeDirUnderRoot(t, e.root, networkManifestPath)
	assertOutcome(t, "transaction unreadable", s.NetworkTransactionContent(), stateeval.OutcomeUnreadable)
	assertOutcome(t, "manifest unreadable", s.NetworkManifestContent(), stateeval.OutcomeUnreadable)
}

func TestNetworkStateSourceResolvesBelowRoot(t *testing.T) {
	e := offlineEnv(t)
	s := networkStateSource{env: e}
	writeState(t, e.root, networkTxFile, "root-only\n")

	res := s.NetworkTransactionContent()
	assertOutcome(t, "transaction below root", res, stateeval.OutcomeOK)
	if string(res.Data) != "root-only\n" {
		t.Fatalf("content = %q, want the record from the alternate root", res.Data)
	}
	// The shared judgement must see the absent manifest, not the live host's.
	assertOutcome(t, "manifest absent below root", s.NetworkManifestContent(), stateeval.OutcomeAbsent)
}

// --------------------------------------------------------- sysctl sources ---

func TestSysctlConfAndOwnershipSourcesClassifyBelowRoot(t *testing.T) {
	e := offlineEnv(t)
	conf := sysctlConfSource{env: e}
	ownership := sysctlOwnershipSource{env: e}

	assertOutcome(t, "conf absent", conf.SysctlConfContent(), stateeval.OutcomeAbsent)
	assertOutcome(t, "ownership absent", ownership.SysctlOwnershipContent(), stateeval.OutcomeAbsent)

	writeState(t, e.root, sysctlConfFile, "net.ipv4.ip_forward = 1\n")
	writeState(t, e.root, sysctlOwnerFile, `{"version":1,"entries":{}}`)
	gotConf := conf.SysctlConfContent()
	assertOutcome(t, "conf present", gotConf, stateeval.OutcomeOK)
	if string(gotConf.Data) != "net.ipv4.ip_forward = 1\n" {
		t.Fatalf("conf content = %q", gotConf.Data)
	}
	gotOwnership := ownership.SysctlOwnershipContent()
	assertOutcome(t, "ownership present", gotOwnership, stateeval.OutcomeOK)
	if string(gotOwnership.Data) != `{"version":1,"entries":{}}` {
		t.Fatalf("ownership content = %q", gotOwnership.Data)
	}

	// A missing sysctl.conf must never be unreadable: apply treats it as empty
	// content. Remove it again and re-check before making it unreadable.
	if err := os.Remove(e.path(sysctlConfFile)); err != nil {
		t.Fatalf("remove conf: %v", err)
	}
	assertOutcome(t, "conf absent again", conf.SysctlConfContent(), stateeval.OutcomeAbsent)

	makeDirUnderRoot(t, e.root, sysctlConfFile)
	makeDirUnderRoot(t, e.root, sysctlOwnerFile)
	assertOutcome(t, "conf unreadable", conf.SysctlConfContent(), stateeval.OutcomeUnreadable)
	assertOutcome(t, "ownership unreadable", ownership.SysctlOwnershipContent(), stateeval.OutcomeUnreadable)
}

func TestSysctlRuntimeSourceReturnsUnnormalisedOutput(t *testing.T) {
	var calls []recordedQuery
	s := sysctlRuntimeSource{env: liveEnv(t), run: fakeRunner(&calls, []byte("1  2\n"), nil)}

	res := s.SysctlRuntimeValue("net.ipv4.ip_forward")
	assertOutcome(t, "runtime value", res, stateeval.OutcomeOK)
	if string(res.Data) != "1  2\n" {
		t.Fatalf("Data = %q, want the raw stdout verbatim (the interface asks for the unnormalised output)", res.Data)
	}
	if stateeval.NormalizedSysctlValue(string(res.Data)) != "1 2" {
		t.Fatal("the raw output must still normalise to the same value")
	}

	want := []recordedQuery{{name: "sysctl", args: []string{"-n", "net.ipv4.ip_forward"}}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("queries = %+v, want %+v", calls, want)
	}
}

func TestSysctlRuntimeSourceReportsACommandFailureAsUnreadable(t *testing.T) {
	var calls []recordedQuery
	boom := errors.New("sysctl: exit status 1")
	s := sysctlRuntimeSource{env: liveEnv(t), run: fakeRunner(&calls, nil, boom)}

	res := s.SysctlRuntimeValue("net.ipv4.no_such_key")
	assertOutcome(t, "failed query", res, stateeval.OutcomeUnreadable)
	if !errors.Is(res.Err, boom) {
		t.Fatalf("Err = %v, want the command failure verbatim", res.Err)
	}
	if res.Data != nil {
		t.Fatalf("Data = %q, want nil: an unreadable key must never look like an empty value", res.Data)
	}
}

func TestSysctlRuntimeSourceRefusesAnOfflineRootWithoutRunningAnything(t *testing.T) {
	var calls []recordedQuery
	e := offlineEnv(t)
	s := sysctlRuntimeSource{env: e, run: fakeRunner(&calls, []byte("1\n"), nil)}

	res := s.SysctlRuntimeValue("net.ipv4.ip_forward")
	assertOutcome(t, "offline root", res, stateeval.OutcomeUnreadable)
	if len(calls) != 0 {
		t.Fatalf("the adapter ran %d query/queries under an offline root: %+v", len(calls), calls)
	}
	if res.Err == nil || !strings.Contains(res.Err.Error(), e.root) {
		t.Fatalf("Err = %v, want an error naming the alternate root", res.Err)
	}
}

// --------------------------------------------------------- SysfsObserver ---

func TestSysfsObserverClassifiesDirectoryAndFileReads(t *testing.T) {
	dir := t.TempDir()
	makeFile(t, filepath.Join(dir, "iface", "address"), "aa:bb:cc:dd:ee:01\n")
	makeFile(t, filepath.Join(dir, "plain-file"), "x\n")

	o := sysfsObserver{}

	entries := o.ReadDir(dir)
	assertOutcome(t, "ReadDir ok", entries, stateeval.OutcomeOK)
	if !reflect.DeepEqual(entries.Names, []string{"iface", "plain-file"}) {
		t.Fatalf("Names = %v, want the entries without . and ..", entries.Names)
	}

	assertOutcome(t, "ReadDir absent", o.ReadDir(filepath.Join(dir, "missing")), stateeval.OutcomeAbsent)
	// A path that exists but is not a directory cannot be listed: unreadable,
	// never absent.
	assertOutcome(t, "ReadDir unreadable", o.ReadDir(filepath.Join(dir, "plain-file")), stateeval.OutcomeUnreadable)

	file := o.ReadFile(filepath.Join(dir, "iface", "address"))
	assertOutcome(t, "ReadFile ok", file, stateeval.OutcomeOK)
	if string(file.Data) != "aa:bb:cc:dd:ee:01\n" {
		t.Fatalf("Data = %q", file.Data)
	}
	assertOutcome(t, "ReadFile absent", o.ReadFile(filepath.Join(dir, "iface", "perm_address")), stateeval.OutcomeAbsent)
	assertOutcome(t, "ReadFile unreadable", o.ReadFile(filepath.Join(dir, "iface")), stateeval.OutcomeUnreadable)

	if got := o.Stat(filepath.Join(dir, "iface")); got != stateeval.SysfsDirectory {
		t.Fatalf("Stat(directory) = %v, want SysfsDirectory", got)
	}
	if got := o.Stat(filepath.Join(dir, "plain-file")); got != stateeval.SysfsExisting {
		t.Fatalf("Stat(file) = %v, want SysfsExisting", got)
	}
	if got := o.Stat(filepath.Join(dir, "missing")); got != stateeval.SysfsMissing {
		t.Fatalf("Stat(absent) = %v, want SysfsMissing", got)
	}
	// A stat failure is not split into absent and unreadable for sysfs.
	if got := o.Stat(filepath.Join(dir, "plain-file", "below-a-file")); got != stateeval.SysfsMissing {
		t.Fatalf("Stat(failing) = %v, want SysfsMissing", got)
	}
}

func TestSysfsObserverFeedsTheSharedIndex(t *testing.T) {
	root := t.TempDir()
	netDir := filepath.Join(root, "sys/class/net")
	makeFile(t, filepath.Join(netDir, "eth0", "address"), "aa:bb:cc:dd:ee:01\n")
	makeFile(t, filepath.Join(netDir, "bond0", "address"), "aa:bb:cc:dd:ee:02\n")
	makeFile(t, filepath.Join(netDir, "bond0", "bonding", "slaves"), "eth0\n")

	byMAC, macs, err := stateeval.LocalInterfaceIndex(sysfsObserver{}, root)
	if err != nil {
		t.Fatalf("LocalInterfaceIndex: %v", err)
	}
	if !reflect.DeepEqual(byMAC, map[string]string{"aa:bb:cc:dd:ee:01": "eth0"}) {
		t.Fatalf("index = %v, want only the physical interface", byMAC)
	}
	if !reflect.DeepEqual(macs, []string{"aa:bb:cc:dd:ee:01"}) {
		t.Fatalf("macs = %v", macs)
	}

	// An absent directory is not an error, and an unreadable one is.
	empty := t.TempDir()
	if _, _, err := stateeval.LocalInterfaceIndex(sysfsObserver{}, empty); err != nil {
		t.Fatalf("absent /sys/class/net must not be an error: %v", err)
	}
	makeFile(t, filepath.Join(empty, "sys/class/net"), "not a directory\n")
	if _, _, err := stateeval.LocalInterfaceIndex(sysfsObserver{}, empty); err == nil {
		t.Fatal("an unreadable /sys/class/net must be an error")
	}
}

// --------------------------------------------------------- InterfaceState ---

func TestInterfaceStateUsesResolvedPathsAndTheGivenRoot(t *testing.T) {
	e := offlineEnv(t)
	s := interfaceState{env: e}

	// netDir is already resolved: build it outside e.root to prove the adapter
	// never resolves it again.
	netDir := filepath.Join(t.TempDir(), "net")
	makeFile(t, filepath.Join(netDir, "eth0", "address"), "aa:bb:cc:dd:ee:01\n")
	makeFile(t, filepath.Join(netDir, "notdir"), "x\n")

	if !s.InterfaceExists(netDir, "eth0") {
		t.Fatal("InterfaceExists(existing directory) = false")
	}
	if s.InterfaceExists(netDir, "notdir") {
		t.Fatal("InterfaceExists(file) = true, want false: only a directory is an interface")
	}
	if s.InterfaceExists(netDir, "missing") {
		t.Fatal("InterfaceExists(absent) = true")
	}

	if !s.PathExists(filepath.Join(netDir, "eth0")) {
		t.Fatal("PathExists(directory) = false")
	}
	if !s.PathExists(filepath.Join(netDir, "notdir")) {
		t.Fatal("PathExists(file) = false; this method must not care about the kind")
	}
	if s.PathExists(filepath.Join(netDir, "missing")) {
		t.Fatal("PathExists(absent) = true")
	}

	// InterfaceIndex takes the root and resolves the directory itself, so it
	// must use the root it is handed, not the env's.
	indexRoot := t.TempDir()
	makeFile(t, filepath.Join(indexRoot, "sys/class/net", "eth1", "address"), "aa:bb:cc:dd:ee:07\n")
	byMAC, err := s.InterfaceIndex(indexRoot)
	if err != nil {
		t.Fatalf("InterfaceIndex: %v", err)
	}
	if !reflect.DeepEqual(byMAC, map[string]string{"aa:bb:cc:dd:ee:07": "eth1"}) {
		t.Fatalf("InterfaceIndex = %v, want the index of the root it was handed", byMAC)
	}
}

// ---------------------------------------------------------- SymlinkReader ---

func TestSymlinkReaderReadsTheGivenPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	makeFile(t, target, "x\n")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	r := symlinkReader{}
	got, err := r.ReadLink(link)
	if err != nil || got != target {
		t.Fatalf("ReadLink = %q, %v; want %q, nil", got, err, target)
	}
	if _, err := r.ReadLink(target); err == nil {
		t.Fatal("ReadLink of a regular file = nil error")
	}
	if _, err := r.ReadLink(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("ReadLink of an absent path = nil error")
	}
}

// ----------------------------------------------------------- AddressQuery ---

func TestAddressQueryReturnsRawStdoutAndOnlyThatQuery(t *testing.T) {
	var calls []recordedQuery
	raw := `[{"ifname":"eth0","addr_info":[{"local":"10.0.0.1","prefixlen":24}]}]`
	q := addressQuery{env: liveEnv(t), run: fakeRunner(&calls, []byte(raw), nil)}

	out, err := q.QueryAddresses("eth0")
	if err != nil {
		t.Fatalf("QueryAddresses: %v", err)
	}
	if out != raw {
		t.Fatalf("QueryAddresses = %q, want the raw stdout verbatim", out)
	}
	want := []recordedQuery{{name: "ip", args: []string{"-j", "-4", "address", "show", "dev", "eth0"}}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("queries = %+v, want %+v", calls, want)
	}

	// stateeval decodes the raw output itself.
	addrs, err := stateeval.InterfaceAddresses(q, "eth0")
	if err != nil {
		t.Fatalf("InterfaceAddresses: %v", err)
	}
	if !reflect.DeepEqual(addrs, []string{"10.0.0.1/24"}) {
		t.Fatalf("InterfaceAddresses = %v", addrs)
	}
}

func TestAddressQueryReturnsTheQueryErrorVerbatim(t *testing.T) {
	var calls []recordedQuery
	boom := errors.New("ip: exit status 1")
	q := addressQuery{env: liveEnv(t), run: fakeRunner(&calls, nil, boom)}

	out, err := q.QueryAddresses("eth0")
	if out != "" {
		t.Fatalf("out = %q, want empty on failure", out)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the query failure verbatim", err)
	}
}

func TestAddressQueryRefusesAnOfflineRootWithoutRunningAnything(t *testing.T) {
	var calls []recordedQuery
	e := offlineEnv(t)
	q := addressQuery{env: e, run: fakeRunner(&calls, []byte("[]"), nil)}

	if _, err := q.QueryAddresses("eth0"); err == nil {
		t.Fatal("QueryAddresses under an offline root = nil error; it would describe this host, not the inspected root")
	}
	if len(calls) != 0 {
		t.Fatalf("the adapter ran %d query/queries under an offline root: %+v", len(calls), calls)
	}
}

// ------------------------------------------------ read-only query guard ---

func TestRunReadOnlyQueryRefusesAnythingElse(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"ip", []string{"link", "set", "eth0", "up"}},
		{"ip", []string{"-j", "-4", "address", "show", "dev", ""}},
		{"sysctl", []string{"-w", "net.ipv4.ip_forward=1"}},
		{"systemctl", []string{"restart", "network"}},
		{"sh", []string{"-c", "true"}},
	}
	for _, tc := range cases {
		if _, err := runReadOnlyQuery(tc.name, tc.args...); err == nil {
			t.Errorf("runReadOnlyQuery(%q, %v) = nil error, want a refusal", tc.name, tc.args)
		} else if !strings.Contains(err.Error(), "refusing") {
			t.Errorf("runReadOnlyQuery(%q, %v) error = %v, want a refusal", tc.name, tc.args, err)
		}
	}

	if !allowedReadOnlyQuery("ip", ipAddressQueryArgs("eth0")) {
		t.Error("the address query argv must be allowed")
	}
	if !allowedReadOnlyQuery("sysctl", sysctlRuntimeArgs("net.ipv4.ip_forward")) {
		t.Error("the sysctl runtime argv must be allowed")
	}
	if allowedReadOnlyQuery("ip", ipAddressQueryArgs("")) {
		t.Error("an empty interface name must be refused")
	}
}

// ------------------------------------------- composed preflight capability ---

// statusTopologyPreflightProbe is the composition stateeval.TopologyPreflightProbe
// describes: it declares no method of its own, so the five narrow adapters below
// together satisfy it.
type statusTopologyPreflightProbe struct {
	interfaceState
	symlinkReader
	addressQuery
	fileContentReader
	sysfsMACReader
}

var _ stateeval.TopologyPreflightProbe = statusTopologyPreflightProbe{}

func TestComposedProbeSatisfiesTopologyPreflight(t *testing.T) {
	root := t.TempDir()
	netDir := filepath.Join(root, "sys/class/net")
	// eth0 exists and carries a MAC the next topology does not own.
	makeFile(t, filepath.Join(netDir, "eth0", "address"), "11:22:33:44:55:66\n")

	var calls []recordedQuery
	probe := statusTopologyPreflightProbe{
		interfaceState: interfaceState{env: &env{root: root, offlineRoot: true}},
		addressQuery:   addressQuery{env: &env{root: root, offlineRoot: true}, run: fakeRunner(&calls, []byte("[]"), nil)},
	}

	violation, err := stateeval.TopologyPreflight(stateeval.TopologyPreflightInput{
		Old: stateeval.NetworkTopology{Backend: "network"},
		Next: stateeval.NetworkTopology{
			Backend: "network",
			Links: []stateeval.OwnedNetworkLink{
				{Name: "eth0", Role: "rdma", MAC: "aa:bb:cc:dd:ee:ff"},
			},
		},
		Root: root,
	}, probe)
	if err != nil {
		t.Fatalf("TopologyPreflight: %v", err)
	}
	if violation == nil {
		t.Fatal("expected the name-occupied gate to fire")
	}
	if violation.Gate != stateeval.TopologyGateNameOccupied {
		t.Fatalf("gate = %q, want %q", violation.Gate, stateeval.TopologyGateNameOccupied)
	}
	if !strings.Contains(violation.Message, "11:22:33:44:55:66") {
		t.Fatalf("message = %q, want the observed MAC", violation.Message)
	}
}
