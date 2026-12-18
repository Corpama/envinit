package runner

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"envinit/internal/spec"
)

// vendorInputDevices returns a small, deterministic set of probed NICs with
// every netDevice field populated, stable and unstable alike.
func vendorInputDevices() []netDevice {
	return []netDevice{
		{
			Name:          "eth0",
			MAC:           "aa:bb:cc:00:00:01",
			PCI:           "0000:17:00.0",
			Driver:        "mlx5_core",
			SpeedMbps:     100000,
			MaxSpeedMbps:  200000,
			MTU:           1500,
			VendorID:      "0x15b3",
			DeviceID:      "0x101e",
			PhysPortName:  "p0",
			OperState:     "up",
			CarrierUp:     true,
			CarrierKnown:  true,
			HasInfiniband: false,
			DevPort:       0,
			HasDevPort:    true,
		},
		{
			Name:          "eth1",
			MAC:           "aa:bb:cc:00:00:02",
			PCI:           "0000:17:00.1",
			Driver:        "mlx5_core",
			SpeedMbps:     100000,
			MaxSpeedMbps:  200000,
			MTU:           1500,
			VendorID:      "0x15b3",
			DeviceID:      "0x101e",
			PhysPortName:  "p1",
			OperState:     "down",
			CarrierUp:     false,
			CarrierKnown:  true,
			HasInfiniband: false,
			DevPort:       1,
			HasDevPort:    true,
		},
		{
			Name:          "eth2",
			MAC:           "aa:bb:cc:00:00:03",
			PCI:           "0000:65:00.0",
			Driver:        "",
			SpeedMbps:     -1,
			MaxSpeedMbps:  0,
			MTU:           1500,
			VendorID:      "0x8086",
			DeviceID:      "0x1572",
			PhysPortName:  "",
			OperState:     "unknown",
			CarrierUp:     false,
			CarrierKnown:  false,
			HasInfiniband: false,
			DevPort:       0,
			HasDevPort:    false,
		},
	}
}

// vendorInputMarshal serializes exactly the way executeRecordedOp does, because
// the persisted bytes are what the skip/rerun decision compares.
func vendorInputMarshal(t *testing.T, input any) []byte {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal vendor input: %v", err)
	}
	return data
}

// vendorInputArtifacts is a representative spec.Artifacts value.
func vendorInputArtifacts() spec.Artifacts {
	return spec.Artifacts{
		WorkDir:           "/opt/envinit",
		OFEDArchive:       "ofed/MLNX_OFED.tgz",
		XREInstaller:      "xre/install.sh",
		XREArgs:           []string{"--force"},
		XDRArchive:        "xdr/xdr.tar.gz",
		FirmwareArchive:   "fw/firmware.tar.gz",
		ContainerPackages: []string{"docker-ce"},
	}
}

const (
	vendorInputSHA     = "0123456789abcdef"
	vendorInputKernel  = "5.15.0-104-generic"
	vendorInputMatPath = "ofed/MLNX_OFED.tgz"
)

func vendorInputBuild(devices []netDevice, options any) vendorInputRecord {
	return vendorOperationInput(vendorInputSHA, vendorInputMatPath, vendorInputKernel, devices, options)
}

// Test 1: every unstable probe field differs, stable identity does not.
func TestVendorInputIgnoresUnstableDeviceFields(t *testing.T) {
	before := vendorInputDevices()
	after := vendorInputDevices()
	for i := range after {
		after[i].Name = "renamed" + string(rune('a'+i))
		after[i].Driver = "other_driver"
		after[i].SpeedMbps = 25000
		after[i].MaxSpeedMbps = 50000
		after[i].MTU = 9000
		after[i].OperState = "down"
		after[i].CarrierUp = !after[i].CarrierUp
		after[i].CarrierKnown = !after[i].CarrierKnown
		after[i].HasInfiniband = true
	}

	left := vendorInputMarshal(t, vendorInputBuild(before, vendorInputArtifacts()))
	right := vendorInputMarshal(t, vendorInputBuild(after, vendorInputArtifacts()))
	if string(left) != string(right) {
		t.Fatalf("unstable probe fields changed the recorded input\n before: %s\n after:  %s", left, right)
	}
}

// Test 2: renaming interfaces and reordering the probed slice must not change
// the input, i.e. the ordering key is not Name.
func TestVendorInputOrderIndependentOfInterfaceName(t *testing.T) {
	original := vendorInputDevices()
	renamed := vendorInputDevices()
	// Permute the names across devices and hand the slice over in reverse
	// discovery order.
	names := []string{"ens3f0np0", "ens3f0np1", "eno1"}
	for i := range renamed {
		renamed[i].Name = names[(i+1)%len(names)]
	}
	reversed := make([]netDevice, 0, len(renamed))
	for i := len(renamed) - 1; i >= 0; i-- {
		reversed = append(reversed, renamed[i])
	}

	left := vendorInputMarshal(t, vendorInputBuild(original, vendorInputArtifacts()))
	right := vendorInputMarshal(t, vendorInputBuild(reversed, vendorInputArtifacts()))
	if string(left) != string(right) {
		t.Fatalf("interface names changed the recorded input\n original: %s\n renamed:  %s", left, right)
	}
}

// Test 3: a different MAC is a different machine identity and must invalidate.
func TestVendorInputDiffersOnMAC(t *testing.T) {
	base := vendorInputDevices()
	changed := vendorInputDevices()
	changed[1].MAC = "aa:bb:cc:00:00:99"

	left := vendorInputMarshal(t, vendorInputBuild(base, vendorInputArtifacts()))
	right := vendorInputMarshal(t, vendorInputBuild(changed, vendorInputArtifacts()))
	if string(left) == string(right) {
		t.Fatalf("a changed MAC did not change the recorded input: %s", left)
	}
}

// Test 4: a different PCI address must invalidate.
func TestVendorInputDiffersOnPCI(t *testing.T) {
	base := vendorInputDevices()
	changed := vendorInputDevices()
	changed[1].PCI = "0000:99:00.0"

	left := vendorInputMarshal(t, vendorInputBuild(base, vendorInputArtifacts()))
	right := vendorInputMarshal(t, vendorInputBuild(changed, vendorInputArtifacts()))
	if string(left) == string(right) {
		t.Fatalf("a changed PCI did not change the recorded input: %s", left)
	}
}

// Test 5: Options must stay the whole spec.Artifacts, otherwise real inputs
// such as Artifacts.XREArgs would stop invalidating the record.
func TestVendorInputDiffersOnOptions(t *testing.T) {
	devices := vendorInputDevices()
	changed := vendorInputArtifacts()
	changed.XREArgs = []string{"--force", "--rebuild"}

	left := vendorInputMarshal(t, vendorInputBuild(devices, vendorInputArtifacts()))
	right := vendorInputMarshal(t, vendorInputBuild(devices, changed))
	if string(left) == string(right) {
		t.Fatalf("a changed Artifacts.XREArgs did not change the recorded input: %s", left)
	}
}

// Test 6: Material records the configured value, not the resolved path.
func TestVendorInputKeepsConfiguredMaterial(t *testing.T) {
	input := vendorInputBuild(vendorInputDevices(), vendorInputArtifacts())
	if input.Material != vendorInputMatPath {
		t.Fatalf("Material = %q, want the configured value %q", input.Material, vendorInputMatPath)
	}
	data := vendorInputMarshal(t, input)
	if !strings.Contains(string(data), `"Material":"`+vendorInputMatPath+`"`) {
		t.Fatalf("marshalled input does not carry the configured material: %s", data)
	}
	if strings.Contains(string(data), "/run/media/") || strings.Contains(string(data), "/mnt/") {
		t.Fatalf("marshalled input leaked a resolved mount path: %s", data)
	}
}

// Test 7: the constructor is deterministic.
func TestVendorInputMarshalIsDeterministic(t *testing.T) {
	devices := vendorInputDevices()
	first := vendorInputMarshal(t, vendorInputBuild(devices, vendorInputArtifacts()))
	second := vendorInputMarshal(t, vendorInputBuild(devices, vendorInputArtifacts()))
	if string(first) != string(second) {
		t.Fatalf("marshalling is not deterministic\n first:  %s\n second: %s", first, second)
	}
	if !reflect.DeepEqual(vendorInputBuild(devices, vendorInputArtifacts()), vendorInputBuild(devices, vendorInputArtifacts())) {
		t.Fatal("constructor returned different records for identical inputs")
	}
}

// Guards the projection itself: only stable identity fields survive, and
// Check is gone from the input shape.
func TestVendorInputProjectionShape(t *testing.T) {
	input := vendorInputBuild(vendorInputDevices(), vendorInputArtifacts())
	want := []string{"MAC", "PCI", "VendorID", "DeviceID", "PhysPortName", "DevPort"}
	got := make([]string, 0, len(input.Devices))
	if len(input.Devices) == 0 {
		t.Fatal("projection dropped every device")
	}
	for _, field := range reflect.VisibleFields(reflect.TypeOf(input.Devices[0])) {
		got = append(got, field.Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("device projection fields = %v, want %v", got, want)
	}
	if strings.Contains(string(vendorInputMarshal(t, input)), `"Check"`) {
		t.Fatal("the diagnostic stage check must not appear in the recorded input")
	}
}
