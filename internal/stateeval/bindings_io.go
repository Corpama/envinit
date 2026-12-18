package stateeval

import (
	"fmt"
	"strings"
)

// The NIC binding reads: the two sysfs/file observations that back the binding
// and topology judgements. Neither writes anything; both take a narrow
// capability so internal/runner and internal/status observe the machine their
// own way and share the decision.

// FileContentReader reads one file.
type FileContentReader interface {
	// ReadFile returns the content of an already-resolved path. A path that
	// does not exist and a path that cannot be read are both errors; callers
	// that must tell them apart have to use a capability that reports the
	// difference.
	ReadFile(path string) ([]byte, error)
}

// SysfsMACReader reads the permanent hardware address of one interface from
// sysfs.
type SysfsMACReader interface {
	// InterfaceMAC returns the permanent MAC address of <netDir>/<name> and
	// whether one could be read at all. For an enslaved NIC the bonding
	// slave's permanent hardware address wins over the ordinary address file,
	// which may expose the bond's runtime MAC instead.
	InterfaceMAC(netDir string, name string) (string, bool)
}

// ReadOptionalTrim returns the whitespace-trimmed content of a file, or the
// empty string when it cannot be read.
//
// Absent and unreadable deliberately collapse to the same result: every caller
// treats a missing sysfs attribute and an unreadable one identically, and an
// empty attribute value is indistinguishable from a missing file for the
// judgements that consume it. Use a capability that reports the outcome when a
// caller has to tell them apart.
func ReadOptionalTrim(r FileContentReader, path string) string {
	data, err := r.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// ReadMAC returns the permanent MAC address of an interface.
//
// The read itself — which sysfs attributes to consult and in which order — is
// the caller's; this function only maps "no address could be read" to the
// error every caller reports. Note that a machine that genuinely cannot
// resolve the interface's address is an error, never an empty address.
func ReadMAC(macs SysfsMACReader, root string, iface string) (string, error) {
	mac, ok := macs.InterfaceMAC(ResolveTargetPath(root, netdevSysfsDir), iface)
	if !ok {
		return "", fmt.Errorf("read mac for %s", iface)
	}
	return mac, nil
}
