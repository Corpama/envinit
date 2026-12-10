package inventory

import (
	"strings"
	"testing"

	"envinit/internal/spec"
)

// bondAdvisoryRow is the reported shape: two management slots are filled in, but
// mgmt_mode is left empty. That resolves to bond mode and the bond device name
// falls back to the default, which is valid but silently inferred.
func bondAdvisoryRow(hostname string) spec.MachineRecord {
	return spec.MachineRecord{
		Hostname:      hostname,
		FromInventory: true,
		MgmtMode:      "",
		MgmtIP:        "10.208.14.100",
		MgmtPrefix:    "24",
		MgmtGateway:   "10.208.14.1",
		MgmtIface1:    "xgbe0",
		MgmtMAC1:      "00:11:22:33:44:55",
		MgmtIface2:    "xgbe1",
		MgmtMAC2:      "00:11:22:33:44:66",
	}
}

// The agreed behavior: an inferred bond with the default device name must be
// announced, not refused.
func TestAdvisoryWarnsOnInferredBondWithDefaultName(t *testing.T) {
	b := discoveryBundle()
	records := []spec.MachineRecord{bondAdvisoryRow("node1")}

	advisories, err := ValidateRecordsWithAdvisories(b, records)
	if err != nil {
		t.Fatalf("an inferred bond must not block plan or apply, got: %v", err)
	}
	if len(advisories) == 0 {
		t.Fatal("expected an advisory for the inferred bond and default device name")
	}
	joined := strings.Join(advisories, "\n")
	for _, want := range []string{"node1", "bond", spec.DefaultBondDeviceName} {
		if !strings.Contains(joined, want) {
			t.Fatalf("advisory must mention %q, got:\n%s", want, joined)
		}
	}
}

// Collecting advisories must not weaken plan or apply: a missing planning field
// still has to fail there.
func TestAdvisoryCollectionKeepsStrictValidation(t *testing.T) {
	b := discoveryBundle()
	record := bondAdvisoryRow("node1")
	record.MgmtPrefix = ""
	record.MgmtGateway = ""
	records := []spec.MachineRecord{record}

	if _, err := ValidateRecordsWithAdvisories(b, records); err == nil {
		t.Fatal("advisory collection must not tolerate missing planning fields; plan and apply stay strict")
	}
}

// A structural error must still fail while advisories are collected.
func TestAdvisoryCollectionKeepsStructuralErrors(t *testing.T) {
	b := discoveryBundle()
	records := []spec.MachineRecord{bondAdvisoryRow("node1"), bondAdvisoryRow("node1")}

	if _, err := ValidateRecordsWithAdvisories(b, records); err == nil {
		t.Fatal("a duplicate hostname must still fail")
	}
}

// An explicit mode is not an inference, so no advisory is owed.
func TestNoAdvisoryWhenModeIsExplicit(t *testing.T) {
	b := discoveryBundle()
	for _, mode := range []string{spec.MgmtModeBond, spec.MgmtModeSingle, spec.MgmtModeAuto} {
		record := bondAdvisoryRow("node1")
		record.MgmtMode = mode
		if mode == spec.MgmtModeSingle {
			// single mode with two slots is a real error, not an advisory.
			if _, err := ValidateRecordsWithAdvisories(b, []spec.MachineRecord{record}); err == nil {
				t.Fatalf("mode %q with two slots must fail", mode)
			}
			continue
		}
		if mode == spec.MgmtModeBond {
			record.MgmtTargetName = "bond0"
		}
		advisories, err := ValidateRecordsWithAdvisories(b, []spec.MachineRecord{record})
		if err != nil {
			t.Fatalf("mode %q must validate, got: %v", mode, err)
		}
		if len(advisories) != 0 {
			t.Fatalf("mode %q is explicit and must not raise an advisory, got:\n%s", mode, strings.Join(advisories, "\n"))
		}
	}
}

// A bond device name that the operator chose is not the silent default.
func TestNoAdvisoryWhenBondNameIsPlanned(t *testing.T) {
	b := discoveryBundle()
	record := bondAdvisoryRow("node1")
	record.MgmtTargetName = "bond1"

	advisories, err := ValidateRecordsWithAdvisories(b, []spec.MachineRecord{record})
	if err != nil {
		t.Fatalf("planned bond name must validate, got: %v", err)
	}
	if len(advisories) != 0 {
		t.Fatalf("a planned bond name must not raise the default-name advisory, got:\n%s", strings.Join(advisories, "\n"))
	}
}

// One management slot never infers bond, so no advisory is owed.
func TestNoAdvisoryForSingleSlot(t *testing.T) {
	b := discoveryBundle()
	record := bondAdvisoryRow("node1")
	record.MgmtIface2 = ""
	record.MgmtMAC2 = ""

	advisories, err := ValidateRecordsWithAdvisories(b, []spec.MachineRecord{record})
	if err != nil {
		t.Fatalf("single slot row must validate, got: %v", err)
	}
	if len(advisories) != 0 {
		t.Fatalf("one slot must not raise a bond advisory, got:\n%s", strings.Join(advisories, "\n"))
	}
}

// The advisory must not change what the strict path decides.
func TestAdvisoryDoesNotChangeStrictResult(t *testing.T) {
	b := discoveryBundle()
	records := []spec.MachineRecord{bondAdvisoryRow("node1")}

	strictErr := ValidateRecords(b, records)
	_, advisoryErr := ValidateRecordsWithAdvisories(b, records)
	if (strictErr == nil) != (advisoryErr == nil) {
		t.Fatalf("collecting advisories changed the verdict: strict=%v advisory=%v", strictErr, advisoryErr)
	}
}
