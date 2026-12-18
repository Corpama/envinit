// Package stateeval holds the single definition of every envinit state path,
// every on-disk record shape that internal/runner writes and internal/status
// only reads, and the judgement functions both sides have to agree on.
//
// The package never touches the machine itself: no file access, no command
// execution, no writes. Anything that has to observe the host takes a
// stateeval.Reader (see reader.go) or a narrower capability interface declared
// beside the judgement that needs it, so internal/runner and internal/status
// each supply their own observation while sharing the decision.
//
// Both packages alias the path and record declarations, so a shape or path can
// no longer drift between "what apply writes" and "what status reads"; and both
// call the same judgement functions, so a verdict status reports is the verdict
// apply would reach.
//
// The move is phased. docs/envinit-status-runner-convergence.md records the
// plan and docs/envinit-status-replica-inventory.md the per-symbol checklist of
// which judgements have landed here and which still live only in
// internal/runner.
package stateeval

// State files and directories under /var/lib/envinit, /run and /run/lock.
//
// Every value is a system path: callers resolve it against their own --root
// before touching the filesystem.
const (
	ApplyLockFile     = "/var/lib/envinit/apply.lock"
	RoutesLockFile    = "/run/lock/envinit-routes.lock"
	ApplyProgressFile = "/var/lib/envinit/apply-progress.json"
	OperationsDir     = "/var/lib/envinit/operations"

	NetworkTransactionFile  = "/var/lib/envinit/network-transaction.json"
	NetworkManifestFile     = "/var/lib/envinit/network-files.json"
	NetworkDeferredFile     = "/var/lib/envinit/network-deferred.json"
	NetworkRestoreTodoFile  = "/var/lib/envinit/network-restore-todo.json"
	NetworkChangingSentinel = "/run/envinit-network-changing"

	ProbeRecoveryFile   = "/var/lib/envinit/rdma-probe.json"
	NICBindingsFile     = "/var/lib/envinit/nic-bindings.json"
	KernelBootStateFile = "/var/lib/envinit/kernel-boot-config.json"

	SysctlTransactionFile = "/var/lib/envinit/sysctl-transaction.json"
	SysctlOwnershipFile   = "/var/lib/envinit/sysctl-ownership.json"

	PostBootStateFile = "/var/lib/envinit/post-boot-physical.sha256"
	MSTSelectionFile  = "/var/lib/envinit/mst-devices.json"

	SelectedInterfacesFile       = "/var/lib/envinit/selected_interfaces"
	LegacySelectedInterfacesFile = "/etc/rdma/rdma_conf/selected_interfaces"

	NetworkRollbackDir = "/var/lib/envinit/network-rollback"
	// NetworkRollbackScriptName and NetworkRollbackStateName are base names
	// inside NetworkRollbackDir, matching how runner joins them.
	NetworkRollbackScriptName = "rollback.sh"
	NetworkRollbackStateName  = "snapshot.json"

	NetworkWorkerRequestFile = "/var/lib/envinit/network-worker.json"
	NetworkWorkerResultFile  = "/var/lib/envinit/network-worker-result.json"
	NetworkWorkerLogFile     = "/var/lib/envinit/network-worker.log"
	NetworkWorkerUnit        = "envinit-network-apply"

	TempJournalFile = "/var/lib/envinit/tmp-journal"
)

// System paths envinit reads or manages outside /var/lib/envinit, plus the
// systemd unit names the network rollback uses.
const (
	SysctlConfFile = "/etc/sysctl.conf"
	GrubConfigFile = "/etc/default/grub"

	NetplanDir        = "/etc/netplan"
	NetworkScriptsDir = "/etc/sysconfig/network-scripts"
	LocalSbinDir      = "/usr/local/sbin"
	RouteDir          = "/etc/networkd-dispatcher/routable.d"

	NMDispatcherFile   = "/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes"
	ManagementUdevFile = "/etc/udev/rules.d/70-kunlun-management-net.rules"
	RDMAUdevFile       = "/etc/udev/rules.d/71-kunlun-rdma-net.rules"

	// NetworkRollbackUnit is the systemd unit base name; the timer and the
	// service are NetworkRollbackUnit + ".timer" and NetworkRollbackUnit +
	// ".service".
	NetworkRollbackUnit = "envinit-network-rollback"
)
