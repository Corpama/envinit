package stateeval

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"envinit/internal/spec"
)

// The sysfs judgements: what a machine's /sys/class/net says about its
// interfaces. They read nothing themselves; every observation goes through
// the SysfsObserver capability, which internal/runner implements with os and
// which a test replaces with a fake.
//
// The semantics are internal/runner's, including the places where it is
// deliberately coarser than the absent/unreadable rule in reader.go:
//
//   - A stat failure is not split into "absent" and "unreadable". Every
//     sysfs judgement here treats a path that cannot be stat'ed exactly like a
//     path that does not exist, because runner's os.Stat error check did.
//     SysfsPathKind therefore has no unreadable value.
//   - A file that cannot be read (absent or unreadable) is skipped, never
//     reported: an interface whose MAC cannot be read simply does not
//     contribute a MAC.
//
// Directory entry order matters and is the observer's: the live observer
// returns entries in os.ReadDir order (sorted by name), and when two
// interfaces report the same MAC the last one in that order is the one
// LocalInterfaceIndex records.

// SysfsPathKind classifies one observed path.
type SysfsPathKind int

const (
	// SysfsMissing means the path could not be stat'ed: it does not exist, or
	// it exists and stat failed. The sysfs judgements do not distinguish the
	// two, matching the os.Stat error check they replace.
	SysfsMissing SysfsPathKind = iota
	// SysfsExisting means the path exists and is not a directory.
	SysfsExisting
	// SysfsDirectory means the path exists and is a directory.
	SysfsDirectory
)

// SysfsObserver is the capability the sysfs judgements observe the machine
// through. Every method is a read: no probe, no rename, no link up or down.
type SysfsObserver interface {
	// ReadDir returns the entry names of a directory, without "." and "..",
	// in the order the observer read them.
	ReadDir(path string) Result
	// ReadFile returns the content of a regular file.
	ReadFile(path string) Result
	// Stat classifies a path, following symlinks the way os.Stat does.
	Stat(path string) SysfsPathKind
}

// AggregateInterface reports whether an interface is an aggregate (bond,
// bridge or team) rather than a physical NIC.
//
// The marker directories are looked up under netDir/name and any of them
// existing is enough. An aggregate must not shadow the permanent MAC of one of
// its physical members during machine resolution, which is why callers skip
// these entries.
func AggregateInterface(o SysfsObserver, netDir string, name string) bool {
	for _, marker := range []string{"bonding", "bridge", "team"} {
		if o.Stat(filepath.Join(netDir, name, marker)) != SysfsMissing {
			return true
		}
	}
	return false
}

// ReadSysfsInterfaceMAC returns the stable MAC address of an interface.
//
// A bond can propagate its runtime MAC to every enslaved physical interface,
// so the permanent address wins when it is readable: for an enslaved NIC
// bonding exposes it at bonding_slave/perm_hwaddr, otherwise perm_address and
// finally address are tried in that order.
//
// The second result is false when no candidate file could be read or none
// held a parseable, non-empty MAC. A file that exists but cannot be read is
// skipped exactly like a file that does not exist.
func ReadSysfsInterfaceMAC(o SysfsObserver, netDir string, name string) (string, bool) {
	// For an enslaved NIC, bonding exposes the original hardware address at
	// /sys/class/net/<slave>/bonding_slave/perm_hwaddr. The ordinary address
	// file may instead expose the bond's runtime MAC.
	permHWAddr := filepath.Join(netDir, name, "bonding_slave", "perm_hwaddr")
	if res := o.ReadFile(permHWAddr); res.OK() {
		if mac, err := spec.NormalizeMAC(strings.TrimSpace(string(res.Data))); err == nil && mac != "" {
			return mac, true
		}
	}
	for _, filename := range []string{"perm_address", "address"} {
		res := o.ReadFile(filepath.Join(netDir, name, filename))
		if !res.OK() {
			continue
		}
		mac, err := spec.NormalizeMAC(strings.TrimSpace(string(res.Data)))
		if err == nil && mac != "" {
			return mac, true
		}
	}
	return "", false
}

// LocalInterfaceIndex maps the MAC addresses of the machine's physical
// interfaces to their names, and returns the sorted list of those MACs.
//
// root is the alternate root the operation runs against; "/sys/class/net"
// below it is read. Aggregate interfaces are skipped, and so is any interface
// whose MAC cannot be read.
//
// An absent directory is not an error: a root without /sys/class/net yields an
// empty index and no MACs, because there is nothing to match against. A
// directory that exists but cannot be read is an error, wrapped exactly as
// "read <dir>: <reason>".
//
// The returned MAC slice is never nil when the directory was read.
func LocalInterfaceIndex(o SysfsObserver, root string) (map[string]string, []string, error) {
	dir := ResolveTargetPath(root, "/sys/class/net")
	entries := o.ReadDir(dir)
	if !entries.OK() {
		if entries.Absent() {
			return map[string]string{}, nil, nil
		}
		return nil, nil, fmt.Errorf("read %s: %w", dir, unreadableReason(entries))
	}
	ifaceByMAC := map[string]string{}
	localMACs := make([]string, 0, len(entries.Names))
	for _, name := range entries.Names {
		// Do not let a bond/team/bridge runtime MAC shadow the permanent MAC
		// of one of its physical members during machine resolution.
		if AggregateInterface(o, dir, name) {
			continue
		}
		mac, ok := ReadSysfsInterfaceMAC(o, dir, name)
		if !ok {
			continue
		}
		if mac == "" {
			continue
		}
		ifaceByMAC[mac] = name
		localMACs = append(localMACs, mac)
	}
	sort.Strings(localMACs)
	return ifaceByMAC, localMACs, nil
}

// InterfaceExists reports whether /sys/class/net/<iface> below root exists and
// is a directory. Anything else — absent, unreadable, or a non-directory — is
// not an existing interface.
func InterfaceExists(o SysfsObserver, root string, iface string) bool {
	path := ResolveTargetPath(root, filepath.Join("/sys/class/net", iface))
	return o.Stat(path) == SysfsDirectory
}

// unreadableReason returns the reason an unreadable Result carries. A
// conforming observer always sets Err; the fallback only keeps a non-conforming
// one from producing a "%!w(<nil>)" message.
func unreadableReason(res Result) error {
	if res.Err != nil {
		return res.Err
	}
	return errors.New("unreadable")
}
