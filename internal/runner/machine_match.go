package runner

import (
	"net"
	"os"

	"envinit/internal/spec"
	"envinit/internal/stateeval"
)

// root is accepted and deliberately unused: auto-matching reads the live host
// (hostname, local addresses, local MACs), which is not the alternate root the
// caller passes. The parameter stays so the call sites do not change.
func matchMachine(records []spec.MachineRecord, host string, root string, localMACs []string) (spec.MachineRecord, error) {
	return stateeval.SelectMachine(records, host, localMACs, hostMachineFacts{})
}

func matchesRecord(record spec.MachineRecord, host string) bool {
	return stateeval.MatchesRecord(record, host)
}

func localIPv4s() []string {
	return stateeval.LocalIPv4s(hostLocalAddresses{})
}

func recordMACs(record spec.MachineRecord) []string {
	return stateeval.RecordMACs(record)
}

// hostMachineFacts is the live implementation of the machine-selection
// capability of internal/stateeval. Both methods are only called when no host
// was named, so neither runs on the explicit-host path.
type hostMachineFacts struct{}

func (hostMachineFacts) Hostname() (string, error) { return os.Hostname() }

func (hostMachineFacts) LocalIPv4s() []string { return localIPv4s() }

// hostLocalAddresses is the live implementation of the local address
// capability: it lists the host's interfaces and their addresses and does
// nothing else.
type hostLocalAddresses struct{}

func (hostLocalAddresses) Interfaces() ([]stateeval.HostInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]stateeval.HostInterface, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		out = append(out, stateeval.HostInterface{Name: iface.Name, Addrs: addrs, Err: err})
	}
	return out, nil
}
