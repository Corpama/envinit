package checker

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"envinit/internal/spec"
)

type synchronizedWriter struct {
	mu     sync.Mutex
	writer io.Writer
}

func (w *synchronizedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}

type Options struct {
	Bundle       spec.Bundle
	Records      []spec.MachineRecord
	Hosts        []string
	RunBandwidth bool
	RunRDMAPing  bool
	RunXCCL      bool
	// BandwidthModes selects the connection setup used by ib_write_bw. An empty
	// slice preserves the historical behavior and runs RDMA-CM only.
	BandwidthModes []string
	DryRun         bool
	LiveOutput     bool
	// AssumeYes accepts prompts that would otherwise need an operator, such as
	// the P900 mixed switch-width confirmation.
	AssumeYes bool
	// report is the run's report collector. It is set by Run so sub-checks can
	// attach raw artifacts that must survive in the persisted archive.
	report  *checkReport
	Output  io.Writer
	Context context.Context
	// RemoteCommandTimeout overrides the fixed per-command deadline. Zero keeps
	// defaultRemoteCommandTimeout.
	RemoteCommandTimeout time.Duration
	CommandRunner        func(spec.CheckConfig, Target, string) (string, error)
	FileCopier           func(spec.CheckConfig, Target, string, string) error
	bandwidthLive        *bandwidthLiveTracker
	bandwidthSpeeds      bandwidthSpeedInventory
	checkTUI             *checkTUIController
	aborts               *checkAbortManager
	bandwidthMode        string
	bandwidthStage       string
	// bandwidthPortOffset shifts this pair's ports so no two test groups share
	// a port block.
	bandwidthPortOffset int
	counterStage        string
	warnings            *checkWarnings
	whitelist           *counterWhitelist
}

// counterWhitelist returns the effective counter classification, building it
// from the bundle when the caller did not prepare one.
func (o Options) counterWhitelist() *counterWhitelist {
	if o.whitelist != nil {
		return o.whitelist
	}
	return newCounterWhitelist(o.Bundle.Check.CounterWhitelist)
}

const (
	BandwidthModeVerbs  = "verbs"
	BandwidthModeRDMACM = "rdma_cm"
)

func normalizedBandwidthModes(modes []string) []string {
	if len(modes) == 0 {
		return []string{BandwidthModeRDMACM}
	}
	seen := map[string]bool{}
	var out []string
	for _, mode := range modes {
		switch strings.ToLower(strings.TrimSpace(mode)) {
		case BandwidthModeVerbs:
			if !seen[BandwidthModeVerbs] {
				seen[BandwidthModeVerbs] = true
				out = append(out, BandwidthModeVerbs)
			}
		case BandwidthModeRDMACM, "rdma-cm", "cm":
			if !seen[BandwidthModeRDMACM] {
				seen[BandwidthModeRDMACM] = true
				out = append(out, BandwidthModeRDMACM)
			}
		}
	}
	if len(out) == 0 {
		return []string{BandwidthModeRDMACM}
	}
	return out
}

func bandwidthStageForMode(mode string) string {
	if mode == BandwidthModeVerbs {
		return "BW Verbs"
	}
	return "BW RDMA-CM"
}

func (o Options) currentBandwidthMode() string {
	if o.bandwidthMode == BandwidthModeVerbs {
		return BandwidthModeVerbs
	}
	return BandwidthModeRDMACM
}

func (o Options) currentBandwidthStage() string {
	if o.bandwidthStage != "" {
		return o.bandwidthStage
	}
	return checkTUIStageBandwidth
}

type DiscoverOptions struct {
	Bundle        spec.Bundle
	Records       []spec.MachineRecord
	Hosts         []string
	InventoryPath string
	Confirm       bool
	DryRun        bool
	Output        io.Writer
	CommandRunner func(spec.CheckConfig, Target, string) (string, error)
	// PlanningWarnings carries the planning fields discovery could not require
	// up front (management prefix/gateway, RDMA prefix/gateway). They are
	// reported after write-back so an unfilled field stays visible instead of
	// blocking the run.
	PlanningWarnings []string
}

type Target struct {
	Input              string
	Name               string
	ExpectedHostname   string
	DiscoveredHostname string
	InventoryIdentity  string
	InventoryMatched   bool
	LegacySchema       bool
	ExplicitIdentity   bool
	ControlAddress     string
	Address            string
	Management         []discoveredIPv4Address
	ManagementMAC      string
	ManagementIface    string
	// ManagementPrefix and ManagementGateway are facts read from the target.
	// They are only set when the selected management interface actually
	// carries the address and the default route, so an empty value means
	// "not observed" and never overwrites a planned value.
	ManagementPrefix  int
	ManagementGateway string
	// ManagementIface and ManagementMAC name the device that actually carries
	// the management role on the target. In bond mode that device is the bond
	// itself, which is why the recorded inventory slots below are separate:
	// they hold the bond's member interfaces and their MACs.
	//
	// ManagementMode is spec.MgmtModeSingle or spec.MgmtModeBond, and
	// ManagementTargetName is the real device name the recorded slots resolve
	// to (the bond device in bond mode, the selected interface in single
	// mode). ManagementTopologyObserved is only true when discovery resolved
	// that topology from facts on the target; it is what authorizes write-back
	// to overwrite and, in single mode, clear a stale second slot.
	ManagementMode              string
	ManagementTargetName        string
	ManagementIface1            string
	ManagementMAC1              string
	ManagementIface2            string
	ManagementMAC2              string
	ManagementTopologyObserved  bool
	ManagementTopologyAmbiguous bool
	ManagementTopologyAmbiguity string
	// ManagementNotices carries every addressed management-capable NIC that
	// discovery deliberately did not record. They are advisory: they never
	// fail a run and are reprinted in the end-of-run summary.
	ManagementNotices []ManagementTopologyNotice
	// managementTopology holds the sysfs facts topology resolution needs. It
	// stays on the target so an interactive re-selection of the management
	// candidate recomputes the recorded topology instead of keeping a stale
	// one.
	managementTopology    *managementTopologyFacts
	DeleteUnmatchedRDMA   bool
	PreserveUnmatchedRDMA bool
	PlannedRDMA           []spec.RDMARecord
	RDMA                  []spec.RDMARecord
	Local                 bool
}

// ManagementTopologyNotice records one addressed management-capable NIC that
// discovery deliberately did not write into the inventory. Discover records
// only the interface that actually carries the management role; a second
// addressed NIC is reported for operator review rather than invented into a
// bond.
type ManagementTopologyNotice struct {
	Host          string
	RecordedIface string
	RecordedIP    string
	SkippedIface  string
	SkippedIP     string
	SkippedPrefix int
}

type Result struct {
	Server          Target
	Client          Target
	ServerGroup     spec.CheckRDMAGroup
	ClientGroup     spec.CheckRDMAGroup
	ServerRDMAIndex int
	ClientRDMAIndex int
	ServerXP        string
	ClientXP        string
	ServerTopology  string
	ClientTopology  string
	Degraded        bool
	Port            int
	GBits           float64
	Passed          bool
	Output          string
	ClientOutput    string
	ServerOutput    string
	ClientError     string
	ServerError     string
	ThresholdMode   string
	// Measured is false when no bandwidth value could be parsed from the
	// perftest output. NoDataReason explains why. DryRun marks preview rows,
	// which never measured anything and keep the historical pass-through.
	Measured         bool
	NoDataReason     string
	DryRun           bool
	BaselineGBits    float64
	ThresholdGBits   float64
	ThresholdKnown   bool
	ThresholdError   string
	ClientMaxMbps    int
	ServerMaxMbps    int
	ClientNowMbps    int
	ServerNowMbps    int
	ClientSpeedError string
	ServerSpeedError string
}

type bandwidthResultRow struct {
	Status     string
	Client     string
	Server     string
	ClientNIC  string
	ServerNIC  string
	ClientIP   string
	ServerIP   string
	ClientDev  string
	ServerDev  string
	Port       string
	ClientXP   string
	ServerXP   string
	ClientTopo string
	ServerTopo string
	Bandwidth  string
	Degraded   bool
	Failure    bool
}

type checkStream struct {
	ServerGroup     spec.CheckRDMAGroup
	ServerRDMAIndex int
	ClientGroup     spec.CheckRDMAGroup
	ClientRDMAIndex int
	ServerOffset    string
	ClientOffset    string
	Port            int
	ServerSpeed     bandwidthNICSpeed
	ClientSpeed     bandwidthNICSpeed
}

type rdmaPingItem struct {
	SourceIndex      int
	DestinationIndex int
	SourceName       string
	SourceIP         string
	DestinationName  string
	DestinationIP    string
	PayloadSize      int
}

type rdmaPingResultRow struct {
	Status         string
	Source         string
	Destination    string
	SourceNIC      string
	DestinationNIC string
	SourceIP       string
	DestinationIP  string
	Payload        string
	Result         string
	Failure        bool
}

type nicCounterSnapshot struct {
	Interfaces map[string]map[string]int64
	// FEC holds the ethtool --include-statistics --show-fec statistics per
	// interface. An interface missing from this map produced no FEC data.
	FEC     map[string]map[string]int64
	Drivers map[string]string
}

type rdmaDeviceCounterSnapshot struct {
	Devices map[string]map[string]map[string]int64
}

type resolvedRDMAGroups map[string][]spec.CheckRDMAGroup

type nicCounterRow struct {
	Status  string
	State   string
	Node    string
	Iface   string
	Counter string
	Before  int64
	After   int64
	Delta   int64
	Failure bool
}

type rdmaDeviceCounterRow struct {
	Status  string
	State   string
	Node    string
	Device  string
	Port    string
	Counter string
	Before  int64
	After   int64
	Delta   int64
	Failure bool
}

type xcclTargetPlan struct {
	Target          Target
	XPUCount        int
	XPUOrder        []int
	RDMANICs        []string
	RDMANICOrder    []string
	RDMADeviceOrder []string
	RDMALinkOrder   []string
	RDMARailOrder   []string
	Mapping         []string
	SocketInterface string
	MPIInterfaceIP  string
	// Switch10Bit and FISocketsIface are resolved by the P900 preset only. An
	// empty value keeps the variable out of the rank environment entirely.
	Switch10Bit    string
	FISocketsIface string
}

type xcclPerformanceRow struct {
	SizeBytes int64
	Count     int64
	DataType  string
	Operation string
	Mode      string
	TimeUS    float64
	AlgGBs    float64
	BusGBs    float64
}
