package status

import "envinit/internal/stateeval"

// The state paths and the on-disk record shapes live in internal/stateeval, the
// single definition shared with internal/runner. Everything below is an alias,
// not a copy: this package reads exactly the shapes apply writes.
//
// This package still must not import internal/runner; internal/stateeval has no
// I/O, no command execution and no dependency on either package.

const (
	applyLockFile     = stateeval.ApplyLockFile
	routesLockFile    = stateeval.RoutesLockFile
	applyProgressFile = stateeval.ApplyProgressFile
	operationsDir     = stateeval.OperationsDir

	networkTxFile          = stateeval.NetworkTransactionFile
	networkManifestPath    = stateeval.NetworkManifestFile
	networkDeferred        = stateeval.NetworkDeferredFile
	networkRestoreTodoPath = stateeval.NetworkRestoreTodoFile
	networkSentinel        = stateeval.NetworkChangingSentinel

	probeRecoveryFile = stateeval.ProbeRecoveryFile
	nicBindingsFile   = stateeval.NICBindingsFile
	kernelBootFile    = stateeval.KernelBootStateFile

	sysctlTxFile    = stateeval.SysctlTransactionFile
	sysctlOwnerFile = stateeval.SysctlOwnershipFile

	postBootFile       = stateeval.PostBootStateFile
	mstSelectionFile   = stateeval.MSTSelectionFile
	selectedIfacesFile = stateeval.SelectedInterfacesFile
	legacySelectedFile = stateeval.LegacySelectedInterfacesFile

	rollbackDir = stateeval.NetworkRollbackDir
	// The snapshot and the script are composed exactly like runner composes
	// them: directory + base name.
	rollbackSnapshot = stateeval.NetworkRollbackDir + "/" + stateeval.NetworkRollbackStateName
	rollbackScript   = stateeval.NetworkRollbackDir + "/" + stateeval.NetworkRollbackScriptName

	workerRequestFile = stateeval.NetworkWorkerRequestFile
	workerResultFile  = stateeval.NetworkWorkerResultFile
	workerLogFile     = stateeval.NetworkWorkerLogFile
	tempJournalFile   = stateeval.TempJournalFile

	sysctlConfFile = stateeval.SysctlConfFile
	grubConfigFile = stateeval.GrubConfigFile

	// The rollback timer and service are the unit base name plus the systemd
	// suffix, which is how runner starts them.
	rollbackTimerUnit = stateeval.NetworkRollbackUnit + ".timer"
	rollbackService   = stateeval.NetworkRollbackUnit + ".service"
	networkWorkerUnit = stateeval.NetworkWorkerUnit

	netplanDir         = stateeval.NetplanDir
	networkScriptsDir  = stateeval.NetworkScriptsDir
	localSbinDir       = stateeval.LocalSbinDir
	routeDir           = stateeval.RouteDir
	nmDispatcherFile   = stateeval.NMDispatcherFile
	managementUdevFile = stateeval.ManagementUdevFile
	rdmaUdevFile       = stateeval.RDMAUdevFile
)

type (
	applyProgress           = stateeval.ApplyProgress
	operationState          = stateeval.OperationState
	ownedRouteObject        = stateeval.OwnedRouteObject
	ownedNetworkLink        = stateeval.OwnedNetworkLink
	networkTopology         = stateeval.NetworkTopology
	networkManifest         = stateeval.NetworkManifest
	networkAction           = stateeval.NetworkAction
	networkTransaction      = stateeval.NetworkTransaction
	deferredNetworkRecord   = stateeval.DeferredNetworkRecord
	networkRestoreTodo      = stateeval.NetworkRestoreTodo
	probeRecovery           = stateeval.ProbeRecovery
	interfaceBinding        = stateeval.InterfaceBinding
	bindingState            = stateeval.BindingState
	kernelBuildState        = stateeval.KernelBuildState
	ownedSysctl             = stateeval.OwnedSysctl
	sysctlOwnership         = stateeval.SysctlOwnership
	sysctlTransaction       = stateeval.SysctlTransaction
	mstDevice               = stateeval.MSTDevice
	mstSelection            = stateeval.MSTSelection
	rollbackFile            = stateeval.RollbackFile
	networkRollbackSnapshot = stateeval.NetworkRollbackSnapshot
	lockHolder              = stateeval.ExecutionLockHolder
	networkWorkerOutput     = stateeval.NetworkWorkerOutput
)
