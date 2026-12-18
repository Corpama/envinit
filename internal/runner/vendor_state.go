package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// vendorInputDevice is the stable hardware identity of a single NIC, as it
// participates in the recorded vendor operation input.
//
// Everything that a live probe can change between two runs is deliberately
// excluded, because the recorded input is compared against the current input to
// decide whether the operation may be skipped:
//
//   - Name: the `network` stage renames interfaces (pendingInterfaceRename),
//     and it runs between `ofed` and `xre`/`xdr`/`firmware`, so the same NIC has
//     a different name in different stages and in different runs.
//   - Driver: read from the `device/driver` symlink; empty while the driver is
//     not bound, i.e. it differs before and after the very install this input
//     describes.
//   - HasInfiniband: whether `device/infiniband` exists; it is false before the
//     OFED install and true after it, so it always self-invalidates.
//   - SpeedMbps / MaxSpeedMbps: live link values (ethtool / sysfs `speed`),
//     `-1` or `0` while the link is down, and `MaxSpeedMbps` additionally
//     depends on whether `ethtool` is available at all.
//   - MTU: the `network` stage raises the RDMA MTU to 9000.
//   - OperState / CarrierUp / CarrierKnown: live link state, and the carrier
//     probe itself depends on whether `ethtool` is usable.
//
// Keeping any of those would make every apply reinstall OFED and reflash
// firmware. What remains identifies the hardware the installer acts on.
type vendorInputDevice struct {
	MAC          string
	PCI          string
	VendorID     string
	DeviceID     string
	PhysPortName string
	DevPort      int
}

// vendorInputRecord is the persisted input of a vendor stage operation.
//
// The field declaration order is part of the contract: encoding/json emits
// object keys in declaration order, so a fixed order keeps the marshalled bytes
// (and therefore the recorded fingerprint) deterministic.
type vendorInputRecord struct {
	MaterialSHA256 string
	Material       string
	Kernel         string
	Devices        []vendorInputDevice
	// Options carries the whole spec.Artifacts on purpose; see
	// vendorOperationInput for why it is not narrowed.
	Options any
}

// vendorOperationInput builds the input recorded for a vendor stage operation.
// It is pure: no *App receiver and no I/O, so the stability guarantees above are
// unit-testable.
//
// configuredMaterial is the value as configured in the bundle, NOT the
// a.resolvePath() absolute path: a bundle mounted at a different path
// (/run/media/<user>/ISO-x vs /mnt/dvd) must not invalidate the record.
//
// The device projection is sorted by stable hardware identity only (MAC, then
// PCI, then the remaining stable fields as tiebreaks) so that the order can
// never depend on an interface name. sortNetDevices cannot be reused here
// because it ends with a `Name` tiebreak and is therefore not rename
// independent.
//
// Options deliberately keeps the whole a.Bundle.Artifacts, which deviates from
// the narrowing suggested in docs/operation-record-fingerprint-bugfix.md
// §1.4(b)/(e). Narrowing it to this stage's archive path would open a new
// silent-skip gap: runXREStage also reads Artifacts.XREArgs and
// Bundle.XRE.CardModel, neither of which is derivable from `material`, so those
// real inputs would stop invalidating the record. Under-invalidation (silently
// skipping an operation whose real input changed) is worse than
// over-invalidation (one unnecessary rerun), so the broader value stays.
func vendorOperationInput(materialSHA256, configuredMaterial, kernel string, devices []netDevice, options any) vendorInputRecord {
	projected := make([]vendorInputDevice, 0, len(devices))
	for _, device := range devices {
		projected = append(projected, vendorInputDevice{
			MAC:          device.MAC,
			PCI:          device.PCI,
			VendorID:     device.VendorID,
			DeviceID:     device.DeviceID,
			PhysPortName: device.PhysPortName,
			DevPort:      device.DevPort,
		})
	}
	sort.Slice(projected, func(i, j int) bool {
		left, right := projected[i], projected[j]
		if left.MAC != right.MAC {
			return left.MAC < right.MAC
		}
		if left.PCI != right.PCI {
			return left.PCI < right.PCI
		}
		if left.VendorID != right.VendorID {
			return left.VendorID < right.VendorID
		}
		if left.DeviceID != right.DeviceID {
			return left.DeviceID < right.DeviceID
		}
		if left.PhysPortName != right.PhysPortName {
			return left.PhysPortName < right.PhysPortName
		}
		return left.DevPort < right.DevPort
	})
	return vendorInputRecord{
		MaterialSHA256: materialSHA256,
		Material:       configuredMaterial,
		Kernel:         kernel,
		Devices:        projected,
		Options:        options,
	}
}

// Vendor archives have no common version/health interface, so the recorded
// installer exit status is the only judgement. A configured stage check is run
// for information and never changes the decision.
func (a *App) runVendorStage(stage, material string, run func() error) error {
	if a.DryRun || strings.TrimSpace(material) == "" {
		return run()
	}
	check := strings.TrimSpace(a.Bundle.StageChecks[stage])
	// The configured value is what goes into the recorded input; the resolved
	// absolute path is only used to open the archive and to print the hint.
	configuredMaterial := material
	material = a.resolvePath(material)
	f, err := os.Open(material)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	kernel, err := a.unameR()
	if err != nil {
		return err
	}
	devices, err := a.discoverNetDevices()
	if err != nil {
		return err
	}
	// The stage check is diagnostic only (LogCheck already carries it, and
	// applyConfigurationFingerprint deliberately zeroes Bundle.StageChecks), so
	// it must not participate in the recorded input.
	input := vendorOperationInput(hex.EncodeToString(h.Sum(nil)), configuredMaterial, kernel, devices, a.Bundle.Artifacts)
	if check == "" {
		a.logf("%s has no stage_checks.%s; the installer exit status alone decides whether it may be skipped", stage, stage)
	}
	return a.executeRecordedOp(recordedOperation{
		ID:       "vendor/" + stage,
		Input:    input,
		LogCheck: check,
		SkipHints: []string{
			fmt.Sprintf("to install manually: handle the archive yourself: %s", material),
		},
	}, run)
}
