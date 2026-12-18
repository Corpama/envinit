package stateeval

import (
	"strings"
	"testing"

	"envinit/internal/spec"
)

// goldenBundle and goldenRecord are the fixed inputs the pinned digests below
// were computed from. Changing any field here invalidates the golden values,
// which is the point: apply-progress.json and nic-bindings.json on a real
// machine are keyed by these digests, so a silent change to the algorithm would
// discard saved progress everywhere.
func goldenBundle() spec.Bundle {
	enabled := true
	return spec.Bundle{
		StageChecks:   map[string]string{"ofed": "ofed_info -s"},
		ApplyTimeouts: spec.ApplyTimeouts{DefaultSeconds: 30},
		Defaults: spec.Defaults{
			MgmtBondName:            "bond0",
			ApplyNetworkImmediately: &enabled,
			RDMAMode:                "full",
		},
		Platform: spec.PlatformConfig{OSFamily: "kylin"},
	}
}

func goldenRecord() spec.MachineRecord {
	return spec.MachineRecord{HostID: "node-1", Hostname: "node-1", MgmtIface1: "mgmt0", MgmtMAC1: "aa:bb:cc:dd:ee:01"}
}

func TestContentDigest(t *testing.T) {
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"nil", nil, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"empty", []byte{}, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"abc", []byte("abc"), "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ContentDigest(tc.data)
			if got != tc.want {
				t.Fatalf("ContentDigest(%q) = %s, want %s", tc.data, got, tc.want)
			}
			if len(got) != 64 || strings.ToLower(got) != got {
				t.Fatalf("digest is not 64 lowercase hex characters: %q", got)
			}
		})
	}
	if ContentDigest([]byte("a")) == ContentDigest([]byte("b")) {
		t.Fatal("distinct content produced the same digest")
	}
}

func TestApplyConfigurationFingerprintIsPinned(t *testing.T) {
	got, err := ApplyConfigurationFingerprint(goldenBundle(), goldenRecord())
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	const want = "dfc7c3611ce2a992ea28f8e64aa71d8a5b9125f5c771693a06bc40751ad8e3f2"
	if got != want {
		t.Fatalf("apply fingerprint changed: got %s, want %s", got, want)
	}

	network, err := NetworkTransactionFingerprint(goldenBundle(), goldenRecord())
	if err != nil {
		t.Fatalf("network transaction fingerprint: %v", err)
	}
	const wantNetwork = "ee85f23ff3d68964f9b7a241fe603206492c96622eb1556452a91327aa58ea92"
	if network != wantNetwork {
		t.Fatalf("network transaction fingerprint changed: got %s, want %s", network, wantNetwork)
	}
}

// The digest answers "what does this run have to reach", so how a stage runs
// must not change it, and everything that changes what it reaches must.
func TestApplyConfigurationFingerprintSensitivity(t *testing.T) {
	base := goldenBundle()
	record := goldenRecord()
	before, err := ApplyConfigurationFingerprint(base, record)
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}

	tests := []struct {
		name    string
		mutate  func(b *spec.Bundle, r *spec.MachineRecord)
		changes bool
	}{
		{"check config", func(b *spec.Bundle, _ *spec.MachineRecord) { b.Check.Bandwidth.MinGBits = 390 }, false},
		{"apply timeouts", func(b *spec.Bundle, _ *spec.MachineRecord) { b.ApplyTimeouts = spec.ApplyTimeouts{DefaultSeconds: 999} }, false},
		{"stage checks", func(b *spec.Bundle, _ *spec.MachineRecord) { b.StageChecks = map[string]string{"kernel": "uname -r"} }, false},
		{"rdma mode", func(b *spec.Bundle, _ *spec.MachineRecord) { b.Defaults.RDMAMode = "off" }, true},
		// Deprecated per-machine bundle defaults are dropped by spec.Bundle's
		// own marshaller, so they are not part of what a run has to reach.
		{"deprecated per-machine default", func(b *spec.Bundle, _ *spec.MachineRecord) { b.Defaults.MgmtBondName = "bond1" }, false},
		{"platform", func(b *spec.Bundle, _ *spec.MachineRecord) { b.Platform.OSFamily = "ubuntu" }, true},
		{"packages", func(b *spec.Bundle, _ *spec.MachineRecord) { b.Packages = []string{"ofed"} }, true},
		{"inventory record", func(_ *spec.Bundle, r *spec.MachineRecord) { r.MgmtIface1 = "changed-in-inventory" }, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, r := base, record
			tc.mutate(&b, &r)
			after, err := ApplyConfigurationFingerprint(b, r)
			if err != nil {
				t.Fatalf("fingerprint: %v", err)
			}
			if (after != before) != tc.changes {
				t.Fatalf("%s: digest changed = %v, want %v", tc.name, after != before, tc.changes)
			}
		})
	}
}

// The source is the matched inventory record, not the resolved machine: a
// runtime rename performed by an earlier stage must not invalidate finished
// work, while an inventory edit must.
func TestApplyConfigurationFingerprintUsesTheSourceItIsGiven(t *testing.T) {
	bundle := goldenBundle()
	record := goldenRecord()
	machine := spec.MachineConfig{HostID: "node-1", Hostname: "node-1", MgmtIfaces: []string{"renamed-after-network-stage"}}

	fromRecord, err := ApplyConfigurationFingerprint(bundle, record)
	if err != nil {
		t.Fatalf("fingerprint from record: %v", err)
	}
	fromMachine, err := ApplyConfigurationFingerprint(bundle, machine)
	if err != nil {
		t.Fatalf("fingerprint from machine: %v", err)
	}
	if fromRecord == fromMachine {
		t.Fatal("an inventory record and a resolved machine must not hash to the same digest")
	}

	renamed := machine
	renamed.MgmtIfaces = []string{"renamed-again"}
	after, err := ApplyConfigurationFingerprint(bundle, renamed)
	if err != nil {
		t.Fatalf("fingerprint after rename: %v", err)
	}
	if after == fromMachine {
		t.Fatal("a changed source must change the digest")
	}
}

func TestApplyConfigurationFingerprintReportsEncodingFailure(t *testing.T) {
	_, err := ApplyConfigurationFingerprint(spec.Bundle{}, make(chan int))
	if err == nil {
		t.Fatal("an unmarshalable source must be reported, not hashed")
	}
	if !strings.Contains(err.Error(), "encode resolved apply configuration") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// A network transaction must survive a run that flips
// defaults.apply_network_immediately, so the transaction fingerprint is the
// apply fingerprint of the same run with that setting unset.
func TestNetworkTransactionFingerprintIgnoresApplyNetworkImmediately(t *testing.T) {
	enabled, disabled := true, false
	record := goldenRecord()

	tests := []struct {
		name       string
		flag       *bool
		differs    bool
		wantDigest string
	}{
		{"unset", nil, false, "ee85f23ff3d68964f9b7a241fe603206492c96622eb1556452a91327aa58ea92"},
		{"false", &disabled, true, "ee85f23ff3d68964f9b7a241fe603206492c96622eb1556452a91327aa58ea92"},
		{"true", &enabled, true, "ee85f23ff3d68964f9b7a241fe603206492c96622eb1556452a91327aa58ea92"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bundle := goldenBundle()
			bundle.Defaults.ApplyNetworkImmediately = tc.flag

			got, err := NetworkTransactionFingerprint(bundle, record)
			if err != nil {
				t.Fatalf("network transaction fingerprint: %v", err)
			}
			if got != tc.wantDigest {
				t.Fatalf("transaction fingerprint = %s, want %s", got, tc.wantDigest)
			}

			apply, err := ApplyConfigurationFingerprint(bundle, record)
			if err != nil {
				t.Fatalf("apply fingerprint: %v", err)
			}
			if (apply != got) != tc.differs {
				t.Fatalf("apply vs transaction fingerprint differ = %v, want %v", apply != got, tc.differs)
			}

			// The caller's bundle must survive the call untouched.
			if bundle.Defaults.ApplyNetworkImmediately != tc.flag {
				t.Fatal("the caller's bundle was modified")
			}
			if tc.flag != nil && *bundle.Defaults.ApplyNetworkImmediately != *tc.flag {
				t.Fatal("the caller's apply_network_immediately value was modified")
			}
		})
	}
}

// The transaction fingerprint is exactly the apply fingerprint of the bundle
// with the setting cleared; nothing else is dropped.
func TestNetworkTransactionFingerprintEqualsApplyFingerprintWithoutTheFlag(t *testing.T) {
	enabled := true
	bundle := goldenBundle()
	bundle.Defaults.ApplyNetworkImmediately = &enabled
	record := goldenRecord()

	cleared := bundle
	cleared.Defaults.ApplyNetworkImmediately = nil
	want, err := ApplyConfigurationFingerprint(cleared, record)
	if err != nil {
		t.Fatalf("apply fingerprint: %v", err)
	}
	got, err := NetworkTransactionFingerprint(bundle, record)
	if err != nil {
		t.Fatalf("transaction fingerprint: %v", err)
	}
	if got != want {
		t.Fatalf("transaction fingerprint = %s, want %s", got, want)
	}
}
