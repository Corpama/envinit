package stateeval

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"

	"envinit/internal/spec"
)

// The machine-selection judgements that have to observe the host: which
// inventory record is the machine this process runs on.
//
// The pure parts (MatchesRecord, RecordMACs) already live in machine.go. What
// is here takes the live host identity through the narrow capability
// interfaces declared below, so internal/runner and internal/status share the
// decision while each supplies its own observation.

// MachineFacts observes the live identity of the host an operation runs on.
//
// Both methods must be side-effect free, and both are only asked when the
// caller did not name a host explicitly.
type MachineFacts interface {
	// Hostname returns the host's name. An error means the name could not be
	// determined, which is not fatal: selection then falls through to the
	// address and MAC passes.
	Hostname() (string, error)
	// LocalIPv4s returns the host's IPv4 addresses.
	LocalIPv4s() []string
}

// HostInterface is one host interface as observed by a LocalAddressSource.
//
// Err is set when this interface's addresses could not be listed. Such an
// interface contributes no addresses, exactly as a caller that skips it on a
// listing failure would.
type HostInterface struct {
	Name  string
	Addrs []net.Addr
	Err   error
}

// LocalAddressSource enumerates the host's interfaces and their addresses.
type LocalAddressSource interface {
	// Interfaces returns every host interface. An error means the interface
	// list itself could not be read, in which case no address is known.
	Interfaces() ([]HostInterface, error)
}

// LocalIPv4s returns every IPv4 address configured on the host, sorted.
//
// Only *net.IPNet addresses that carry an IPv4 address are reported, in their
// dotted-quad form; IPv6 addresses, non-IPNet address types and interfaces
// whose addresses cannot be listed are skipped. A host whose interface list
// cannot be read yields nil rather than an error, because callers use the
// result only to decide whether exactly one inventory record matches.
func LocalIPv4s(src LocalAddressSource) []string {
	ifaces, err := src.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Err != nil {
			continue
		}
		for _, addr := range iface.Addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil || ipNet.IP.To4() == nil {
				continue
			}
			out = append(out, ipNet.IP.String())
		}
	}
	sort.Strings(out)
	return out
}

// SelectMachine picks the inventory record of the machine this operation runs
// on.
//
// A non-blank host short-circuits everything: the record is looked up by
// MatchesRecord and a miss is an error, because the operator named a host that
// the inventory does not contain. Otherwise the record is auto-matched from
// live host state, in a fixed order — hostname, then local IPv4 addresses,
// then local MAC addresses — and each pass only accepts a pass that matches
// exactly one record. Anything ambiguous falls through to the next pass, so a
// hostname shared by two records is decided by addresses, and two records
// sharing an address are decided by MACs.
//
// localMACs are the host's own MAC addresses; facts supplies the hostname and
// the local IPv4 addresses, and is only consulted when host is blank.
func SelectMachine(records []spec.MachineRecord, host string, localMACs []string, facts MachineFacts) (spec.MachineRecord, error) {
	if strings.TrimSpace(host) != "" {
		for _, record := range records {
			if MatchesRecord(record, host) {
				return record, nil
			}
		}
		return spec.MachineRecord{}, fmt.Errorf("inventory does not contain host %q", host)
	}

	hostname, _ := facts.Hostname()
	localIPs := facts.LocalIPv4s()

	var hostnameMatches []spec.MachineRecord
	for _, record := range records {
		if hostname != "" && (strings.EqualFold(record.Hostname, hostname) || strings.EqualFold(record.HostID, hostname)) {
			hostnameMatches = append(hostnameMatches, record)
		}
	}
	if len(hostnameMatches) == 1 {
		return hostnameMatches[0], nil
	}

	var ipMatches []spec.MachineRecord
	for _, record := range records {
		if slices.Contains(localIPs, strings.TrimSpace(record.MgmtIP)) {
			ipMatches = append(ipMatches, record)
			continue
		}
		for _, item := range record.RDMA {
			if slices.Contains(localIPs, strings.TrimSpace(item.IP)) {
				ipMatches = append(ipMatches, record)
				break
			}
		}
	}
	if len(ipMatches) == 1 {
		return ipMatches[0], nil
	}

	var macMatches []spec.MachineRecord
	for _, record := range records {
		for _, mac := range RecordMACs(record) {
			if slices.Contains(localMACs, mac) {
				macMatches = append(macMatches, record)
				break
			}
		}
	}
	if len(macMatches) == 1 {
		return macMatches[0], nil
	}

	return spec.MachineRecord{}, errors.New("failed to auto-match the current machine; specify --host with a hostname/mgmt_ip from the inventory, or add MAC addresses to the inventory")
}
