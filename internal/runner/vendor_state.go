package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

// Vendor archives have no common version/health interface, so the recorded
// installer exit status is the only judgement. A configured stage check is run
// for information and never changes the decision.
func (a *App) runVendorStage(stage, material string, run func() error) error {
	if a.DryRun || strings.TrimSpace(material) == "" {
		return run()
	}
	check := strings.TrimSpace(a.Bundle.StageChecks[stage])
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
	input := struct {
		MaterialSHA256, Material, Kernel string
		Devices                          []netDevice
		Check                            string
		Options                          any
	}{hex.EncodeToString(h.Sum(nil)), material, kernel, devices, check, a.Bundle.Artifacts}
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
