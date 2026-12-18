package runner

import "envinit/internal/stateeval"

// The on-disk record shapes and the state paths live in internal/stateeval, so
// that internal/status can read exactly what this package writes without
// importing it. The declarations below are aliases, not copies: they name the
// same constants and the same types, so a change in stateeval is a change in
// both packages.
//
// Aliases are used on purpose: every existing call site keeps its name, so the
// convergence cannot change behaviour by accident. The struct field order and
// json tags are pinned by internal/stateeval/records_json_test.go.

const (
	applyLockFile  = stateeval.ApplyLockFile
	routesLockFile = stateeval.RoutesLockFile

	applyProgressFile      = stateeval.ApplyProgressFile
	operationsDir          = stateeval.OperationsDir
	networkTransactionFile = stateeval.NetworkTransactionFile
	networkManifestFile    = stateeval.NetworkManifestFile

	networkChangingSentinel = stateeval.NetworkChangingSentinel
	networkRestoreTodoFile  = stateeval.NetworkRestoreTodoFile
	networkDeferredFile     = stateeval.NetworkDeferredFile

	probeRecoveryFile    = stateeval.ProbeRecoveryFile
	kernelBuildStateFile = stateeval.KernelBootStateFile

	nicBindingsFile   = stateeval.NICBindingsFile
	postBootStateFile = stateeval.PostBootStateFile

	sysctlOwnershipFile   = stateeval.SysctlOwnershipFile
	sysctlTransactionFile = stateeval.SysctlTransactionFile

	mstSelectionFile = stateeval.MSTSelectionFile
	tempJournalFile  = stateeval.TempJournalFile

	networkRollbackDirPath = stateeval.NetworkRollbackDir
	networkRollbackScript  = stateeval.NetworkRollbackScriptName
	networkRollbackState   = stateeval.NetworkRollbackStateName
	networkRollbackUnit    = stateeval.NetworkRollbackUnit

	networkWorkerRequest = stateeval.NetworkWorkerRequestFile
	networkWorkerResult  = stateeval.NetworkWorkerResultFile
	networkWorkerLog     = stateeval.NetworkWorkerLogFile
	networkWorkerUnit    = stateeval.NetworkWorkerUnit

	netplanDir             = stateeval.NetplanDir
	networkScriptsDir      = stateeval.NetworkScriptsDir
	nmDispatcherFile       = stateeval.NMDispatcherFile
	routeDir               = stateeval.RouteDir
	localSbinDir           = stateeval.LocalSbinDir
	managementUdevFile     = stateeval.ManagementUdevFile
	rdmaUdevFile           = stateeval.RDMAUdevFile
	rdmaSelectedFile       = stateeval.SelectedInterfacesFile
	legacyRDMASelectedFile = stateeval.LegacySelectedInterfacesFile
	sysctlFile             = stateeval.SysctlConfFile
	grubFile               = stateeval.GrubConfigFile

	resetStateBindingsFile = stateeval.NICBindingsFile
	resetStatePostBootFile = stateeval.PostBootStateFile
)

type (
	applyProgress           = stateeval.ApplyProgress
	operationState          = stateeval.OperationState
	networkManifest         = stateeval.NetworkManifest
	ownedRouteObject        = stateeval.OwnedRouteObject
	networkTopology         = stateeval.NetworkTopology
	ownedNetworkLink        = stateeval.OwnedNetworkLink
	networkTransaction      = stateeval.NetworkTransaction
	networkAction           = stateeval.NetworkAction
	networkRestoreTodo      = stateeval.NetworkRestoreTodo
	deferredNetworkRecord   = stateeval.DeferredNetworkRecord
	networkRollbackSnapshot = stateeval.NetworkRollbackSnapshot
	rollbackFile            = stateeval.RollbackFile
	mstDevice               = stateeval.MSTDevice
	mstSelection            = stateeval.MSTSelection
	interfaceBinding        = stateeval.InterfaceBinding
	bindingState            = stateeval.BindingState
	kernelBuildState        = stateeval.KernelBuildState
	ownedSysctl             = stateeval.OwnedSysctl
	sysctlOwnership         = stateeval.SysctlOwnership
	sysctlTransaction       = stateeval.SysctlTransaction
	probeRecovery           = stateeval.ProbeRecovery
	executionLockHolder     = stateeval.ExecutionLockHolder
	networkWorkerOutput     = stateeval.NetworkWorkerOutput
)
