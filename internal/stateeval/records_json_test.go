package stateeval

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Every record moved into this package is pinned twice:
//
//  1. TestRecordJSONShapesAreUnchanged asserts the exact field list, field order
//     and json tag of every type. A renamed tag, a dropped field or a reordered
//     field fails here even when no fixture happens to exercise it.
//  2. TestRecordDocumentsRoundTripByteIdentically feeds a realistic document as
//     it exists under /var/lib/envinit today, unmarshals it and re-marshals it,
//     and requires the bytes to be identical. A tag that stops matching an
//     existing key silently drops the value, and the re-marshaled document then
//     differs, so existing state files cannot silently stop parsing.

// recordShapes is the authoritative field list (name + raw struct tag) of every
// record type in this package, in declaration order.
var recordShapes = []struct {
	name  string
	value any
	want  []string
}{
	{"ApplyProgress", ApplyProgress{}, []string{
		"Version `json:\"version\"`",
		"HostID `json:\"host_id\"`",
		"ConfigurationSHA256 `json:\"configuration_sha256\"`",
		"ResolvedNICs `json:\"resolved_nics,omitempty\"`",
		"CompletedStages `json:\"completed_stages\"`",
		"CurrentStage `json:\"current_stage,omitempty\"`",
		"Status `json:\"status,omitempty\"`",
		"LastError `json:\"last_error,omitempty\"`",
		"UpdatedAt `json:\"updated_at\"`",
	}},
	{"OperationState", OperationState{}, []string{
		"Version `json:\"version\"`",
		"ID `json:\"id\"`",
		"Fingerprint `json:\"fingerprint\"`",
		"Input `json:\"input,omitempty\"`",
		"CompletionCheck `json:\"completion_check,omitempty\"`",
		"Status `json:\"status\"`",
		"Verification `json:\"verification,omitempty\"`",
		"UpdatedAt `json:\"updated_at\"`",
		"Error `json:\"error,omitempty\"`",
		"Attempts `json:\"attempts,omitempty\"`",
		"FirstSuccessAt `json:\"first_success_at,omitempty\"`",
	}},
	{"OwnedRouteObject", OwnedRouteObject{}, []string{
		"Device `json:\"device\"`",
		"IP `json:\"ip\"`",
		"Gateway `json:\"gateway\"`",
		"RouteCIDR `json:\"route_cidr\"`",
		"Table `json:\"table\"`",
		"Priority `json:\"priority\"`",
	}},
	{"OwnedNetworkLink", OwnedNetworkLink{}, []string{
		"Name `json:\"name\"`",
		"Role `json:\"role\"`",
		"MAC `json:\"mac,omitempty\"`",
		"Master `json:\"master,omitempty\"`",
		"Bond `json:\"bond,omitempty\"`",
		"BondMode `json:\"bond_mode,omitempty\"`",
		"Address `json:\"address,omitempty\"`",
		"Gateway `json:\"gateway,omitempty\"`",
		"MTU `json:\"mtu,omitempty\"`",
		"UUID `json:\"uuid,omitempty\"`",
	}},
	{"NetworkTopology", NetworkTopology{}, []string{
		"Backend `json:\"backend\"`",
		"Links `json:\"links,omitempty\"`",
	}},
	{"NetworkManifest", NetworkManifest{}, []string{
		"Version `json:\"version\"`",
		"Files `json:\"files\"`",
		"Roles `json:\"roles\"`",
		"Runtime `json:\"runtime,omitempty\"`",
		"Topology `json:\"topology,omitempty\"`",
	}},
	{"NetworkAction", NetworkAction{}, []string{
		"ID `json:\"id\"`",
		"Kind `json:\"kind\"`",
		"Target `json:\"target\"`",
		"Status `json:\"status\"`",
		"Error `json:\"error,omitempty\"`",
		"Command `json:\"command,omitempty\"`",
		"Before `json:\"before,omitempty\"`",
		"After `json:\"after,omitempty\"`",
		"Attempts `json:\"attempts,omitempty\"`",
	}},
	{"NetworkTransaction", NetworkTransaction{}, []string{
		"Version `json:\"version\"`",
		"Fingerprint `json:\"fingerprint\"`",
		"Phase `json:\"phase\"`",
		"Old `json:\"old\"`",
		"Next `json:\"next,omitempty\"`",
		"Writes `json:\"writes\"`",
		"Retired `json:\"retired\"`",
		"Adopted `json:\"adopted,omitempty\"`",
		"Topology `json:\"topology\"`",
		"PlannedFiles `json:\"planned_files,omitempty\"`",
		"RestoreFiles `json:\"restore_files,omitempty\"`",
		"Actions `json:\"actions,omitempty\"`",
	}},
	{"DeferredNetworkRecord", DeferredNetworkRecord{}, []string{
		"Version `json:\"version\"`",
		"Fingerprint `json:\"fingerprint\"`",
		"CompletedAt `json:\"completed_at\"`",
		"Files `json:\"files\"`",
		"Roles `json:\"roles\"`",
		"Runtime `json:\"runtime,omitempty\"`",
	}},
	{"NetworkRestoreTodo", NetworkRestoreTodo{}, []string{
		"Version `json:\"version\"`",
		"UpdatedAt `json:\"updated_at\"`",
		"Reason `json:\"reason\"`",
		"Pending `json:\"pending\"`",
	}},
	{"ProbeRecovery", ProbeRecovery{}, []string{
		"Version `json:\"version\"`",
		"Interface `json:\"interface\"`",
		"MAC `json:\"mac\"`",
		"RestoreDown `json:\"restore_down\"`",
	}},
	{"InterfaceBinding", InterfaceBinding{}, []string{
		"Kind ``",
		"Name ``",
		"GroupName ``",
		"MAC ``",
		"CurrentName ``",
		"Address ``",
		"Gateway ``",
		"GatewaySource ``",
		"Table ``",
		"NeedsReview ``",
		"Reason ``",
		"Confidence ``",
		"ProbeDetails ``",
		"ProbeWarning ``",
	}},
	{"BindingState", BindingState{}, []string{
		"Version `json:\"version\"`",
		"Fingerprint `json:\"configuration_sha256\"`",
		"Bindings `json:\"bindings\"`",
	}},
	{"KernelBuildState", KernelBuildState{}, []string{
		"Version `json:\"version\"`",
		"Fingerprint `json:\"fingerprint\"`",
	}},
	{"OwnedSysctl", OwnedSysctl{}, []string{
		"Value `json:\"value\"`",
		"OriginalLines `json:\"original_lines,omitempty\"`",
		"OriginalRuntime `json:\"original_runtime,omitempty\"`",
		"MAC `json:\"mac,omitempty\"`",
		"LegacyInferred `json:\"legacy_inferred,omitempty\"`",
	}},
	{"SysctlOwnership", SysctlOwnership{}, []string{
		"Version `json:\"version\"`",
		"Entries `json:\"entries\"`",
		"Unowned `json:\"unowned,omitempty\"`",
	}},
	{"SysctlTransaction", SysctlTransaction{}, []string{
		"Version `json:\"version\"`",
		"DesiredDigest `json:\"desired_digest\"`",
		"Before `json:\"before\"`",
		"Content `json:\"content\"`",
		"Old `json:\"old\"`",
		"Next `json:\"next\"`",
	}},
	{"MSTDevice", MSTDevice{}, []string{
		"Path `json:\"mst\"`",
		"PCI `json:\"pci,omitempty\"`",
		"Net `json:\"net,omitempty\"`",
		"Recommended `json:\"-\"`",
		"Reason `json:\"-\"`",
	}},
	{"MSTSelection", MSTSelection{}, []string{
		"SchemaVersion `json:\"schema_version,omitempty\"`",
		"RDMAInterfaces `json:\"rdma_interfaces,omitempty\"`",
		"RDMAMACs `json:\"rdma_macs,omitempty\"`",
		"Devices `json:\"mlxconfig_devices\"`",
	}},
	{"RollbackFile", RollbackFile{}, []string{
		"Path `json:\"path\"`",
		"Existed `json:\"existed\"`",
	}},
	{"NetworkRollbackSnapshot", NetworkRollbackSnapshot{}, []string{
		"Version `json:\"version\"`",
		"CreatedAt `json:\"created_at\"`",
		"Backend `json:\"backend\"`",
		"Deadline `json:\"deadline_seconds\"`",
		"Files `json:\"files\"`",
		"Links `json:\"links\"`",
		"Routes `json:\"routes\"`",
	}},
	{"ExecutionLockHolder", ExecutionLockHolder{}, []string{
		"PID `json:\"pid\"`",
		"StartedAt `json:\"started_at\"`",
		"Version `json:\"version,omitempty\"`",
		"Stage `json:\"stage,omitempty\"`",
	}},
	{"NetworkWorkerOutput", NetworkWorkerOutput{}, []string{
		"Error `json:\"error,omitempty\"`",
	}},
}

func shape(t *testing.T, value any) []string {
	t.Helper()
	rt := reflect.TypeOf(value)
	out := make([]string, 0, rt.NumField())
	for i := 0; i < rt.NumField(); i++ {
		field := rt.Field(i)
		if !field.IsExported() {
			t.Fatalf("%s.%s is unexported: this package must be able to define every field of a shared record", rt.Name(), field.Name)
		}
		out = append(out, field.Name+" `"+string(field.Tag)+"`")
	}
	return out
}

func TestRecordJSONShapesAreUnchanged(t *testing.T) {
	for _, tc := range recordShapes {
		t.Run(tc.name, func(t *testing.T) {
			got := shape(t, tc.value)
			if len(got) != len(tc.want) {
				t.Fatalf("%s has %d fields, want %d:\n got: %s\nwant: %s",
					tc.name, len(got), len(tc.want), strings.Join(got, "\n      "), strings.Join(tc.want, "\n      "))
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("%s field %d = %s, want %s (field order and json tags are on-disk contract)",
						tc.name, i, got[i], tc.want[i])
				}
			}
		})
	}
}

// Realistic documents as they exist under /var/lib/envinit today. Keys are
// written in the order the record declares them, omitempty fields are either
// absent or non-zero, and maps carry a single key, so a correct decoder
// re-marshals to exactly the same bytes.
const (
	routeObjectDocument = `{"device":"rdma1","ip":"40.1.1.11","gateway":"40.1.1.254","route_cidr":"40.1.1.0/24","table":101,"priority":32761}`
	ownedLinkDocument   = `{"name":"mgmt0","role":"mgmt","mac":"aa:bb:cc:dd:ee:01","master":"bond0","bond":true,"bond_mode":"active-backup","address":"10.1.0.2/24","gateway":"10.1.0.1","mtu":9000,"uuid":"1a2b3c4d-5e6f-5a7b-8c9d-0e1f2a3b4c5d"}`
	bindingDocument     = `{"Kind":"mgmt","Name":"eth0","GroupName":"bond0","MAC":"aa:bb:cc:dd:ee:01","CurrentName":"ens3f0","Address":"10.1.0.2/24","Gateway":"10.1.0.1","GatewaySource":"inventory","Table":101,"NeedsReview":false,"Reason":"planned mgmt port","Confidence":"high","ProbeDetails":["planned address 10.1.0.2 already exists on ens3f0"],"ProbeWarning":""}`
	sysctlEntryDocument = `{"value":"2","original_lines":["net.ipv4.conf.eth0.rp_filter = 1"],"original_runtime":"1","mac":"aa:bb:cc:dd:ee:01","legacy_inferred":true}`
	manifestDocument    = `{"version":2,"files":{"/etc/netplan/00-kunlun-bond.yaml":"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"},"roles":{"/etc/netplan/00-kunlun-bond.yaml":"mgmt"},"runtime":{"3a1f2b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708":` + routeObjectDocument + `},"topology":{"backend":"netplan","links":[` + ownedLinkDocument + `]}}`
)

var recordDocuments = []struct {
	name     string
	value    any
	document string
}{
	{"apply-progress.json", ApplyProgress{}, `{"version":1,"host_id":"node-01","configuration_sha256":"6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b","resolved_nics":["mgmt/eth0/aa:bb:cc:dd:ee:01/0000:3b:00.0"],"completed_stages":["hostname","software"],"current_stage":"network","status":"running","last_error":"simulated xdr failure","updated_at":"2026-12-01T00:00:00Z"}`},
	{"operations/<sha256>.json", OperationState{}, `{"version":1,"id":"post/power","fingerprint":"5f2b1c9d","input":{"action":"cycle"},"completion_check":"ipmitool power status","status":"success","verification":"verified","updated_at":"2026-12-01T00:00:00Z","attempts":2,"first_success_at":"2026-11-30T09:15:00Z"}`},
	{"owned route object", OwnedRouteObject{}, routeObjectDocument},
	{"owned network link", OwnedNetworkLink{}, ownedLinkDocument},
	{"network topology", NetworkTopology{}, `{"backend":"networkmanager","links":[` + ownedLinkDocument + `]}`},
	{"network-files.json", NetworkManifest{}, manifestDocument},
	{"network action", NetworkAction{}, `{"id":"reload/1","kind":"reload","target":"netplan","status":"started","command":["netplan","apply"],"before":"old","after":"new","attempts":1}`},
	{"network-transaction.json", NetworkTransaction{}, `{"version":1,"fingerprint":"6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b","phase":"files-written","old":` + manifestDocument + `,"next":` + manifestDocument + `,"writes":{"/etc/netplan/10-kunlun-rdma1.yaml":"4b227777d4dd1fc61c6f884f48641d02b4d121d3fd328cb08b5531fcacdabf8a"},"retired":{"/etc/netplan/00-kunlun-old.yaml":true},"adopted":{"/etc/netplan/10-kunlun-rdma2.yaml":"ef2d127de37b942baad06145e54b0c619a1f22327b2ebbcfbec78f5564afe39d"},"topology":{"backend":"netplan","links":[` + ownedLinkDocument + `]},"planned_files":{"/etc/netplan/10-kunlun-rdma1.yaml":"4b227777d4dd1fc61c6f884f48641d02b4d121d3fd328cb08b5531fcacdabf8a"},"restore_files":{"/usr/local/sbin/kunlun-config_rt_rdma1.sh":"#!/bin/sh\nip route add original\n"},"actions":[{"id":"reload/1","kind":"reload","target":"netplan","status":"finished"}]}`},
	{"network-deferred.json", DeferredNetworkRecord{}, `{"version":1,"fingerprint":"6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b","completed_at":"2026-12-01T00:00:00Z","files":{"/etc/netplan/00-kunlun-bond.yaml":"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"},"roles":{"/etc/netplan/00-kunlun-bond.yaml":"mgmt"},"runtime":{"3a1f2b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708":` + routeObjectDocument + `}}`},
	{"network-restore-todo.json", NetworkRestoreTodo{}, `{"version":1,"updated_at":"2026-12-01T00:00:00Z","reason":"automatic network rollback did not complete","pending":["/usr/local/sbin/kunlun-config_rt_rdma1.sh: permission denied"]}`},
	{"rdma-probe.json", ProbeRecovery{}, `{"version":1,"interface":"ens3np0","mac":"aa:bb:cc:dd:ee:01","restore_down":true}`},
	{"nic binding", InterfaceBinding{}, bindingDocument},
	{"nic-bindings.json", BindingState{}, `{"version":1,"configuration_sha256":"6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b","bindings":[` + bindingDocument + `]}`},
	{"kernel-boot-config.json", KernelBuildState{}, `{"version":1,"fingerprint":"deadbeef"}`},
	{"owned sysctl entry", OwnedSysctl{}, sysctlEntryDocument},
	{"sysctl-ownership.json", SysctlOwnership{}, `{"version":1,"entries":{"net.ipv4.conf.eth0.rp_filter":` + sysctlEntryDocument + `},"unowned":{"net.ipv4.ip_forward":true}}`},
	{"sysctl-transaction.json", SysctlTransaction{}, `{"version":1,"desired_digest":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","before":"net.ipv4.conf.eth0.rp_filter = 1\n","content":"net.ipv4.conf.eth0.rp_filter = 2\n","old":{"version":1,"entries":{"net.ipv4.conf.eth0.rp_filter":` + sysctlEntryDocument + `}},"next":{"version":1,"entries":{"net.ipv4.conf.eth0.rp_filter":` + sysctlEntryDocument + `}}}`},
	{"mst device", MSTDevice{}, `{"mst":"/dev/mst/mt4123_pciconf0","pci":"0000:3b:00.0","net":"rdma1"}`},
	{"mst-devices.json", MSTSelection{}, `{"schema_version":2,"rdma_interfaces":["rdma1"],"rdma_macs":["aa:bb:cc:dd:ee:01"],"mlxconfig_devices":[{"mst":"/dev/mst/mt4123_pciconf0","pci":"0000:3b:00.0","net":"rdma1"}]}`},
	{"rollback file", RollbackFile{}, `{"path":"/etc/netplan/00-kunlun-bond.yaml","existed":true}`},
	{"network-rollback/snapshot.json", NetworkRollbackSnapshot{}, `{"version":1,"created_at":"2026-12-01T00:00:00Z","backend":"netplan","deadline_seconds":300,"files":[{"path":"/etc/netplan/00-kunlun-bond.yaml","existed":true}],"links":[` + ownedLinkDocument + `],"routes":[` + routeObjectDocument + `]}`},
	{"apply.lock holder", ExecutionLockHolder{}, `{"pid":4242,"started_at":"2026-12-01T00:00:00Z","version":"v1.2.3","stage":"network"}`},
	{"network-worker-result.json", NetworkWorkerOutput{}, `{"error":"network worker failed: could not acquire apply lock"}`},
}

func TestRecordDocumentsRoundTripByteIdentically(t *testing.T) {
	for _, tc := range recordDocuments {
		t.Run(tc.name, func(t *testing.T) {
			target := reflect.New(reflect.TypeOf(tc.value))
			if err := json.Unmarshal([]byte(tc.document), target.Interface()); err != nil {
				t.Fatalf("an existing %s document must still parse: %v", tc.name, err)
			}
			out, err := json.Marshal(target.Interface())
			if err != nil {
				t.Fatalf("re-marshal %s: %v", tc.name, err)
			}
			if string(out) != tc.document {
				t.Fatalf("%s does not round-trip byte-identically\n got: %s\nwant: %s", tc.name, out, tc.document)
			}
		})
	}
}

// Every record type must be reachable from the documents above, otherwise a
// newly added type would silently escape both pins.
func TestEveryRecordShapeHasADocument(t *testing.T) {
	documented := map[string]bool{}
	for _, tc := range recordDocuments {
		documented[reflect.TypeOf(tc.value).Name()] = true
	}
	for _, tc := range recordShapes {
		if !documented[tc.name] {
			t.Fatalf("%s has a pinned shape but no round-trip document", tc.name)
		}
	}
}
