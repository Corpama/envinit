package stateeval

import (
	"encoding/json"
	"time"
)

// The on-disk record shapes envinit persists under /var/lib/envinit.
//
// Field order and json tags are part of the on-disk contract: existing state
// files must keep parsing, and the bytes runner writes must not change.
// internal/stateeval/records_json_test.go pins both.

// ApplyProgress is /var/lib/envinit/apply-progress.json.
type ApplyProgress struct {
	Version             int      `json:"version"`
	HostID              string   `json:"host_id"`
	ConfigurationSHA256 string   `json:"configuration_sha256"`
	ResolvedNICs        []string `json:"resolved_nics,omitempty"`
	CompletedStages     []string `json:"completed_stages"`
	CurrentStage        string   `json:"current_stage,omitempty"`
	Status              string   `json:"status,omitempty"`
	LastError           string   `json:"last_error,omitempty"`
	UpdatedAt           string   `json:"updated_at"`
}

// OperationState is one /var/lib/envinit/operations/<sha256(id)>.json record.
type OperationState struct {
	Version         int             `json:"version"`
	ID              string          `json:"id"`
	Fingerprint     string          `json:"fingerprint"`
	Input           json.RawMessage `json:"input,omitempty"`
	CompletionCheck string          `json:"completion_check,omitempty"`
	Status          string          `json:"status"`
	Verification    string          `json:"verification,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
	Error           string          `json:"error,omitempty"`
	Attempts        int             `json:"attempts,omitempty"`
	FirstSuccessAt  *time.Time      `json:"first_success_at,omitempty"`
}

// OwnedRouteObject is one runtime route envinit owns.
type OwnedRouteObject struct {
	Device    string `json:"device"`
	IP        string `json:"ip"`
	Gateway   string `json:"gateway"`
	RouteCIDR string `json:"route_cidr"`
	Table     int    `json:"table"`
	Priority  int    `json:"priority"`
}

// OwnedNetworkLink is one link in a recorded network topology.
type OwnedNetworkLink struct {
	Name     string `json:"name"`
	Role     string `json:"role"`
	MAC      string `json:"mac,omitempty"`
	Master   string `json:"master,omitempty"`
	Bond     bool   `json:"bond,omitempty"`
	BondMode string `json:"bond_mode,omitempty"`
	Address  string `json:"address,omitempty"`
	Gateway  string `json:"gateway,omitempty"`
	MTU      int    `json:"mtu,omitempty"`
	UUID     string `json:"uuid,omitempty"`
}

// NetworkTopology is the recorded link topology of a network change.
type NetworkTopology struct {
	Backend string             `json:"backend"`
	Links   []OwnedNetworkLink `json:"links,omitempty"`
}

// NetworkManifest is /var/lib/envinit/network-files.json.
type NetworkManifest struct {
	Version  int                         `json:"version"`
	Files    map[string]string           `json:"files"`
	Roles    map[string]string           `json:"roles"`
	Runtime  map[string]OwnedRouteObject `json:"runtime,omitempty"`
	Topology NetworkTopology             `json:"topology,omitempty"`
}

// NetworkAction is one journaled step of a network transaction.
type NetworkAction struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Target   string   `json:"target"`
	Status   string   `json:"status"`
	Error    string   `json:"error,omitempty"`
	Command  []string `json:"command,omitempty"`
	Before   string   `json:"before,omitempty"`
	After    string   `json:"after,omitempty"`
	Attempts int      `json:"attempts,omitempty"`
}

// NetworkTransaction is /var/lib/envinit/network-transaction.json.
//
// Old remains the last committed ownership record until both persistent and
// live configuration have been verified. Writes are journaled BEFORE replacing
// files, including when a process dies between rename(2) and saving progress.
type NetworkTransaction struct {
	Version     int               `json:"version"`
	Fingerprint string            `json:"fingerprint"`
	Phase       string            `json:"phase"`
	Old         NetworkManifest   `json:"old"`
	Next        *NetworkManifest  `json:"next,omitempty"`
	Writes      map[string]string `json:"writes"`
	Retired     map[string]bool   `json:"retired"`
	// Adopted records pre-existing files this transaction takes over because
	// defaults.network_ownership=warn: path -> digest of the content found on
	// disk before envinit replaced it. It is deliberately NOT part of
	// Old.Files: seeding Old.Files on a fresh machine would make
	// beginNetworkTransaction start a legacy topology migration.
	Adopted      map[string]string `json:"adopted,omitempty"`
	Topology     NetworkTopology   `json:"topology"`
	PlannedFiles map[string]string `json:"planned_files,omitempty"`
	RestoreFiles map[string]string `json:"restore_files,omitempty"`
	Actions      []NetworkAction   `json:"actions,omitempty"`
}

// DeferredNetworkRecord marks a completed deferred network change: the files
// are final, runtime convergence awaits reboot. It is not a live success claim.
type DeferredNetworkRecord struct {
	Version     int                         `json:"version"`
	Fingerprint string                      `json:"fingerprint"`
	CompletedAt time.Time                   `json:"completed_at"`
	Files       map[string]string           `json:"files"`
	Roles       map[string]string           `json:"roles"`
	Runtime     map[string]OwnedRouteObject `json:"runtime,omitempty"`
}

// NetworkRestoreTodo is /var/lib/envinit/network-restore-todo.json.
type NetworkRestoreTodo struct {
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	Reason    string    `json:"reason"`
	Pending   []string  `json:"pending"`
}

// ProbeRecovery is /var/lib/envinit/rdma-probe.json.
type ProbeRecovery struct {
	Version     int    `json:"version"`
	Interface   string `json:"interface"`
	MAC         string `json:"mac"`
	RestoreDown bool   `json:"restore_down"`
}

// InterfaceBinding is one reviewed NIC slot. It carries no json tags on
// purpose: the persisted keys are the Go field names.
type InterfaceBinding struct {
	Kind          string
	Name          string
	GroupName     string
	MAC           string
	CurrentName   string
	Address       string
	Gateway       string
	GatewaySource string
	Table         int
	NeedsReview   bool
	Reason        string
	Confidence    string
	ProbeDetails  []string
	ProbeWarning  string
}

// BindingState is /var/lib/envinit/nic-bindings.json.
type BindingState struct {
	Version     int                `json:"version"`
	Fingerprint string             `json:"configuration_sha256"`
	Bindings    []InterfaceBinding `json:"bindings"`
}

// KernelBuildState is /var/lib/envinit/kernel-boot-config.json.
type KernelBuildState struct {
	Version     int    `json:"version"`
	Fingerprint string `json:"fingerprint"`
}

// OwnedSysctl is one owned sysctl key inside a SysctlOwnership record.
type OwnedSysctl struct {
	Value           string   `json:"value"`
	OriginalLines   []string `json:"original_lines,omitempty"`
	OriginalRuntime string   `json:"original_runtime,omitempty"`
	MAC             string   `json:"mac,omitempty"`
	LegacyInferred  bool     `json:"legacy_inferred,omitempty"`
}

// SysctlOwnership is /var/lib/envinit/sysctl-ownership.json.
type SysctlOwnership struct {
	Version int                    `json:"version"`
	Entries map[string]OwnedSysctl `json:"entries"`
	Unowned map[string]bool        `json:"unowned,omitempty"`
}

// SysctlTransaction is /var/lib/envinit/sysctl-transaction.json.
type SysctlTransaction struct {
	Version       int             `json:"version"`
	DesiredDigest string          `json:"desired_digest"`
	Before        string          `json:"before"`
	Content       string          `json:"content"`
	Old           SysctlOwnership `json:"old"`
	Next          SysctlOwnership `json:"next"`
}

// MSTDevice is one persisted mlxconfig device. Recommended and Reason are
// review-time only and are never persisted.
type MSTDevice struct {
	Path        string `json:"mst"`
	PCI         string `json:"pci,omitempty"`
	Net         string `json:"net,omitempty"`
	Recommended bool   `json:"-"`
	Reason      string `json:"-"`
}

// MSTSelection is /var/lib/envinit/mst-devices.json.
type MSTSelection struct {
	SchemaVersion  int         `json:"schema_version,omitempty"`
	RDMAInterfaces []string    `json:"rdma_interfaces,omitempty"`
	RDMAMACs       []string    `json:"rdma_macs,omitempty"`
	Devices        []MSTDevice `json:"mlxconfig_devices"`
}

// RollbackFile is one captured file of a network rollback snapshot.
type RollbackFile struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
}

// NetworkRollbackSnapshot is /var/lib/envinit/network-rollback/snapshot.json.
type NetworkRollbackSnapshot struct {
	Version   int                `json:"version"`
	CreatedAt time.Time          `json:"created_at"`
	Backend   string             `json:"backend"`
	Deadline  int                `json:"deadline_seconds"`
	Files     []RollbackFile     `json:"files"`
	Links     []OwnedNetworkLink `json:"links"`
	Routes    []OwnedRouteObject `json:"routes"`
}

// ExecutionLockHolder is the holder record written into apply.lock and
// envinit-routes.lock.
type ExecutionLockHolder struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	Version   string    `json:"version,omitempty"`
	Stage     string    `json:"stage,omitempty"`
}

// NetworkWorkerOutput is /var/lib/envinit/network-worker-result.json.
type NetworkWorkerOutput struct {
	Error string `json:"error,omitempty"`
}
