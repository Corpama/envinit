package stateeval

// The planned owned network paths: the file set a network run will claim
// ownership of, and the check that every one of them is readable.
//
// The path set is pure once the caller has resolved the backend decisions that
// need the machine, so it takes them as explicit fields. The readability check
// observes the machine through the PlannedPathReader capability.
//
// The semantics are internal/runner's (reconcileNetworkFiles): the order of
// the returned paths is the order runner reads and digests them in, and a
// planned path that cannot be read is an error rather than an empty set,
// because runner returns the raw read error and abandons the reconciliation.

// PlannedOwnedPathsInput is the neutral input of PlannedOwnedPaths.
//
// The backend decisions are passed in already resolved, because resolving them
// asks the machine (see NetworkBackend in backend_detect.go). The backup
// target lists are the ones NetplanBackupTargets and IfcfgBackupTargets
// produce for this run.
type PlannedOwnedPathsInput struct {
	// UsesIfcfgNetwork reports whether the resolved backend writes ifcfg files.
	UsesIfcfgNetwork bool
	// UsesNetworkManager reports whether the resolved backend is
	// NetworkManager. It is only consulted when UsesIfcfgNetwork is true,
	// which is when the NetworkManager dispatcher script can be owned.
	UsesNetworkManager bool
	// RDMAConfigureIPRoute reports whether the RDMA mode asks for IP and route
	// configuration. It gates the dispatcher script and the route scripts.
	RDMAConfigureIPRoute bool
	// IfcfgTargets are the ifcfg files a run rewrites, used when
	// UsesIfcfgNetwork is true.
	IfcfgTargets []string
	// NetplanTargets are the netplan files a run rewrites, used when
	// UsesIfcfgNetwork is false.
	NetplanTargets []string
	// RouteScriptPaths are the route scripts of the RDMA interfaces in record
	// order, already resolved against the backend. The caller supplies none
	// when RDMAConfigureIPRoute is false, because runner then reads no route
	// script at all.
	RouteScriptPaths []string
}

// PlannedOwnedPaths returns the network files a run will own, in the order
// reconcileNetworkFiles reads and digests them: the backend's own files first
// (plus the NetworkManager dispatcher script when NetworkManager is the ifcfg
// backend and RDMA routing is configured), then one route script per RDMA
// interface.
//
// The returned slice is never nil: a run that owns nothing yields an empty
// slice, because callers test it with len.
func PlannedOwnedPaths(in PlannedOwnedPathsInput) []string {
	paths := []string{}
	if in.UsesIfcfgNetwork {
		paths = append(paths, in.IfcfgTargets...)
		if in.UsesNetworkManager && in.RDMAConfigureIPRoute {
			paths = append(paths, NMDispatcherFile)
		}
	} else {
		paths = append(paths, in.NetplanTargets...)
	}
	paths = append(paths, in.RouteScriptPaths...)
	return paths
}

// PlannedPathReader reads the current content of one planned owned path.
//
// Unlike Reader it reports a plain error and does not split "absent" from
// "unreadable": a planned path that does not exist yet is as fatal to
// reconciliation as one that cannot be read, and runner returned the raw read
// error for both. Implementations must resolve the path against their own
// alternate root.
type PlannedPathReader interface {
	ReadPlannedPath(path string) ([]byte, error)
}

// ReadPlannedOwnedPaths reads every planned path, in order, and returns their
// content keyed by path.
//
// The walk stops at the first path that cannot be read and returns that error
// unchanged, so the caller reports exactly the failure runner reported before
// this judgement moved here. An empty path list is not an error.
func ReadPlannedOwnedPaths(r PlannedPathReader, paths []string) (map[string][]byte, error) {
	contents := make(map[string][]byte, len(paths))
	for _, path := range paths {
		data, err := r.ReadPlannedPath(path)
		if err != nil {
			return nil, err
		}
		contents[path] = data
	}
	return contents, nil
}
