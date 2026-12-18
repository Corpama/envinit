package stateeval

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Pure path judgements shared by internal/runner (what apply does) and
// internal/status (what status reports). Nothing in this file touches the
// filesystem: every function is a pure mapping from its arguments to a path,
// a path list or a boolean.

// ResolveTargetPath maps a system path into the alternate root an operation
// runs against.
//
// root "/" and the empty root both mean "the live system", and the system path
// is then returned verbatim — deliberately not cleaned, so a caller that passes
// an unclean system path gets exactly what it passed. Any other root joins the
// root with the system path minus its leading slash, which also cleans the
// result.
func ResolveTargetPath(root string, systemPath string) string {
	if root == "/" || root == "" {
		return systemPath
	}
	clean := strings.TrimPrefix(systemPath, "/")
	return filepath.Join(root, clean)
}

// NetworkBackupInput is the neutral input of NetplanBackupTargets and
// IfcfgBackupTargets.
//
// Callers resolve the two decisions that need bundle or record state and pass
// the results in: ConfigureManagementNetwork is whether the management network
// is configured at all, RDMAConfigureIPRoute is whether the RDMA mode asks for
// IP and route configuration. The interface names are passed as plain strings
// in record order, so this package needs no knowledge of the bundle or record
// types.
type NetworkBackupInput struct {
	// ConfigureManagementNetwork is the caller's already-resolved decision to
	// write management network files.
	ConfigureManagementNetwork bool
	// RDMAConfigureIPRoute is the caller's already-resolved decision to write
	// per-interface RDMA IP and route configuration.
	RDMAConfigureIPRoute bool
	// MgmtIfaces are the management interfaces in record order.
	MgmtIfaces []string
	// MgmtBondName is the management bond name, used when MgmtIfaces does not
	// hold exactly one interface.
	MgmtBondName string
	// RDMAInterfaces are the RDMA interface names in record order.
	RDMAInterfaces []string
}

// NetplanBackupTargets returns the netplan files a run rewrites, in the order
// the management file first and then one file per RDMA interface.
//
// The returned slice is never nil: an empty result is an empty slice, because
// callers test it with len.
func NetplanBackupTargets(in NetworkBackupInput) []string {
	targets := []string{}
	if in.ConfigureManagementNetwork {
		targets = append(targets, filepath.Join(NetplanDir, "00-kunlun-bond.yaml"))
	}
	if !in.RDMAConfigureIPRoute {
		return targets
	}
	for _, name := range in.RDMAInterfaces {
		targets = append(targets, filepath.Join(NetplanDir, fmt.Sprintf("10-kunlun-%s.yaml", name)))
	}
	return targets
}

// IfcfgBackupTargets returns the ifcfg files a run rewrites: the management
// ifcfg file (the single interface, or the bond plus every member), then the
// ifcfg, route and rule file of each RDMA interface in record order.
//
// The returned slice is never nil: an empty result is an empty slice, because
// callers test it with len.
func IfcfgBackupTargets(in NetworkBackupInput) []string {
	targets := []string{}
	if in.ConfigureManagementNetwork {
		if len(in.MgmtIfaces) == 1 {
			targets = append(targets, IfcfgPath(in.MgmtIfaces[0]))
		} else {
			targets = append(targets, IfcfgPath(in.MgmtBondName))
			for _, iface := range in.MgmtIfaces {
				targets = append(targets, IfcfgPath(iface))
			}
		}
	}
	if !in.RDMAConfigureIPRoute {
		return targets
	}
	for _, name := range in.RDMAInterfaces {
		targets = append(targets, IfcfgPath(name), IfcfgRoutePath(name), IfcfgRulePath(name))
	}
	return targets
}

// OwnedNetworkPath reports whether a system path is one envinit writes itself
// and therefore may claim ownership of.
//
// The path must already be clean: an unclean spelling of an owned path is not
// owned, because the caller compares the path against recorded manifests and a
// differently spelled path would never match. Directory and base name are then
// matched against the exact conventions envinit renders.
func OwnedNetworkPath(p string) bool {
	if p != filepath.Clean(p) {
		return false
	}
	dir, base := filepath.Dir(p), filepath.Base(p)
	switch dir {
	case NetplanDir:
		return strings.HasPrefix(base, "00-kunlun-") || strings.HasPrefix(base, "10-kunlun-")
	case NetworkScriptsDir:
		return strings.HasPrefix(base, "ifcfg-") || strings.HasPrefix(base, "route-") || strings.HasPrefix(base, "rule-")
	case LocalSbinDir:
		return strings.HasPrefix(base, "kunlun-config_rt_") && strings.HasSuffix(base, ".sh")
	case RouteDir:
		return strings.HasPrefix(base, "config_rt_") && strings.HasSuffix(base, ".sh")
	default:
		return p == NMDispatcherFile
	}
}
