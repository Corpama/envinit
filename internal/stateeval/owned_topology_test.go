package stateeval

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The read that decides where the previous network state comes from. Every
// observation goes through a recording fake, so no test touches the machine,
// and every scenario pins the exact sequence of reads: an added or reordered
// read is a behaviour change on a real machine, not a refactor.

type recordingNetworkState struct {
	transaction Result
	manifest    Result
	reads       []string
}

func (f *recordingNetworkState) NetworkTransactionContent() Result {
	f.reads = append(f.reads, "transaction")
	return f.transaction
}

func (f *recordingNetworkState) NetworkManifestContent() Result {
	f.reads = append(f.reads, "manifest")
	return f.manifest
}

func ok(content string) Result {
	return Result{Outcome: OutcomeOK, Data: []byte(content)}
}

func absent() Result { return Result{Outcome: OutcomeAbsent} }

func unreadableResult(err error) Result {
	return Result{Outcome: OutcomeUnreadable, Err: err}
}

const testFingerprint = "fingerprint-of-this-run"

func TestLoadPreviousNetworkStateTransactionSuppliesOld(t *testing.T) {
	source := &recordingNetworkState{
		transaction: ok(`{"version":1,"fingerprint":"` + testFingerprint + `","phase":"retired","old":{"version":2,"files":{"/etc/netplan/10-kunlun-eth1.yaml":"digest-old"},"topology":{"backend":"networkd","links":[{"name":"eth1","role":"rdma"}]}},"writes":{"/etc/netplan/10-kunlun-eth1.yaml":"digest-new"}}`),
		// The manifest must never be consulted when a transaction exists.
		manifest: ok(`{"version":2,"files":{"/etc/netplan/manifest-only.yaml":"digest"}}`),
	}

	tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if origin != NetworkStateFromTransaction {
		t.Fatalf("origin = %v, want transaction", origin)
	}
	if got, want := tx.Phase, "retired"; got != want {
		t.Errorf("phase = %q, want %q", got, want)
	}
	if got, want := tx.Old.Version, 2; got != want {
		t.Errorf("old version = %d, want %d", got, want)
	}
	if got, want := tx.Old.Files, map[string]string{"/etc/netplan/10-kunlun-eth1.yaml": "digest-old"}; !reflect.DeepEqual(got, want) {
		t.Errorf("old files = %v, want %v", got, want)
	}
	if got, want := tx.Writes, map[string]string{"/etc/netplan/10-kunlun-eth1.yaml": "digest-new"}; !reflect.DeepEqual(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
	if got, want := len(tx.Old.Topology.Links), 1; got != want {
		t.Fatalf("old topology links = %d, want %d", got, want)
	}
	if got, want := tx.Old.Topology.Links[0].Name, "eth1"; got != want {
		t.Errorf("old topology link = %q, want %q", got, want)
	}
	if got, want := source.reads, []string{"transaction"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
}

func TestLoadPreviousNetworkStateManifestSuppliesOld(t *testing.T) {
	source := &recordingNetworkState{
		transaction: absent(),
		manifest:    ok(`{"version":1,"files":{"/etc/netplan/10-kunlun-eth1.yaml":"digest-old"},"roles":{"/etc/netplan/10-kunlun-eth1.yaml":"rdma"},"topology":{"backend":"networkd","links":[{"name":"eth1","role":"rdma"}]}}`),
	}

	tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if origin != NetworkStateFromManifest {
		t.Fatalf("origin = %v, want manifest", origin)
	}
	if got, want := tx.Old.Version, 1; got != want {
		t.Errorf("old version = %d, want %d", got, want)
	}
	if got, want := tx.Old.Files, map[string]string{"/etc/netplan/10-kunlun-eth1.yaml": "digest-old"}; !reflect.DeepEqual(got, want) {
		t.Errorf("old files = %v, want %v", got, want)
	}
	if got, want := tx.Old.Roles, map[string]string{"/etc/netplan/10-kunlun-eth1.yaml": "rdma"}; !reflect.DeepEqual(got, want) {
		t.Errorf("old roles = %v, want %v", got, want)
	}
	if got, want := tx.Old.Topology.Links[0].Name, "eth1"; got != want {
		t.Errorf("old topology link = %q, want %q", got, want)
	}
	// The transaction itself keeps the seeded defaults: the manifest is decoded
	// into tx.Old only.
	if got, want := tx.Version, 1; got != want {
		t.Errorf("tx version = %d, want %d", got, want)
	}
	if got, want := tx.Fingerprint, testFingerprint; got != want {
		t.Errorf("tx fingerprint = %q, want %q", got, want)
	}
	if got, want := tx.Phase, "prepared"; got != want {
		t.Errorf("tx phase = %q, want %q", got, want)
	}
	if tx.Writes == nil || len(tx.Writes) != 0 {
		t.Errorf("tx writes = %v, want an empty non-nil map", tx.Writes)
	}
	if tx.Retired == nil || len(tx.Retired) != 0 {
		t.Errorf("tx retired = %v, want an empty non-nil map", tx.Retired)
	}
	if got, want := source.reads, []string{"transaction", "manifest"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
}

func TestLoadPreviousNetworkStateAbsentFiles(t *testing.T) {
	source := &recordingNetworkState{transaction: absent(), manifest: absent()}

	tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if origin != NetworkStateAbsent {
		t.Fatalf("origin = %v, want absent", origin)
	}
	if !reflect.DeepEqual(tx.Old, NetworkManifest{}) {
		t.Errorf("old = %+v, want the zero manifest", tx.Old)
	}
	if got, want := tx.Phase, "prepared"; got != want {
		t.Errorf("tx phase = %q, want %q", got, want)
	}
	if got, want := source.reads, []string{"transaction", "manifest"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
}

// A transaction that exists but cannot be read is not a missing transaction:
// the manifest must not be read at all, or a second change could be stacked on
// a half-finished one.
func TestLoadPreviousNetworkStateUnreadableTransactionDoesNotReadManifest(t *testing.T) {
	readErr := errors.New("permission denied")
	source := &recordingNetworkState{
		transaction: unreadableResult(readErr),
		manifest:    ok(`{"version":2,"files":{"/etc/netplan/manifest-only.yaml":"digest"}}`),
	}

	tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !errors.Is(err, readErr) {
		t.Errorf("error = %v, want the raw read error %v", err, readErr)
	}
	if err.Error() != readErr.Error() {
		t.Errorf("error text = %q, want the raw read error text %q", err.Error(), readErr.Error())
	}
	if tx != nil {
		t.Errorf("transaction = %+v, want nil", tx)
	}
	if origin != NetworkStateUnknown {
		t.Errorf("origin = %v, want unknown", origin)
	}
	if got, want := source.reads, []string{"transaction"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v (the manifest must not be read)", got, want)
	}
}

func TestLoadPreviousNetworkStateMalformedTransactionDoesNotReadManifest(t *testing.T) {
	source := &recordingNetworkState{
		transaction: ok(`{"version":1,`),
		manifest:    ok(`{"version":2,"files":{"/etc/netplan/manifest-only.yaml":"digest"}}`),
	}

	tx, _, err := LoadPreviousNetworkState(source, testFingerprint)
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.HasPrefix(err.Error(), "read network transaction: ") {
		t.Errorf("error text = %q, want the \"read network transaction: \" prefix", err.Error())
	}
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		t.Errorf("error = %v, want the decode error wrapped with %%w", err)
	}
	if tx != nil {
		t.Errorf("transaction = %+v, want nil", tx)
	}
	if got, want := source.reads, []string{"transaction"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v (the manifest must not be read)", got, want)
	}
}

func TestLoadPreviousNetworkStateRefusesAnotherConfiguration(t *testing.T) {
	const want = "unfinished network transaction has a different configuration; resume its original inventory/bundle before changing targets (/var/lib/envinit/network-transaction.json)"
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "other fingerprint", body: `{"version":1,"fingerprint":"another-run","phase":"prepared"}`},
		{name: "other version", body: `{"version":2,"fingerprint":"` + testFingerprint + `","phase":"prepared"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &recordingNetworkState{transaction: ok(tc.body), manifest: ok(`{"version":2}`)}

			tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if err.Error() != want {
				t.Errorf("error text =\n%q\nwant\n%q", err.Error(), want)
			}
			if errors.Unwrap(err) != nil {
				t.Errorf("error = %v, want no wrapped cause", err)
			}
			if tx != nil {
				t.Errorf("transaction = %+v, want nil", tx)
			}
			if origin != NetworkStateUnknown {
				t.Errorf("origin = %v, want unknown", origin)
			}
			if got, want := source.reads, []string{"transaction"}; !reflect.DeepEqual(got, want) {
				t.Errorf("reads = %v, want %v", got, want)
			}
		})
	}
}

// A record that omits version and fingerprint keeps the seeded defaults, which
// is what makes such a record resume instead of being refused.
func TestLoadPreviousNetworkStateSeedsDefaultsBeforeDecoding(t *testing.T) {
	source := &recordingNetworkState{
		transaction: ok(`{"phase":"files-written"}`),
		manifest:    absent(),
	}

	tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if origin != NetworkStateFromTransaction {
		t.Fatalf("origin = %v, want transaction", origin)
	}
	if got, want := tx.Version, 1; got != want {
		t.Errorf("version = %d, want the seeded %d", got, want)
	}
	if got, want := tx.Fingerprint, testFingerprint; got != want {
		t.Errorf("fingerprint = %q, want the seeded %q", got, want)
	}
	if got, want := tx.Phase, "files-written"; got != want {
		t.Errorf("phase = %q, want %q", got, want)
	}
	if tx.Writes == nil || tx.Retired == nil {
		t.Errorf("writes = %v, retired = %v, want the seeded non-nil maps", tx.Writes, tx.Retired)
	}
}

func TestLoadPreviousNetworkStateUnsupportedManifestVersion(t *testing.T) {
	source := &recordingNetworkState{transaction: absent(), manifest: ok(`{"version":3,"files":{}}`)}

	tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if got, want := err.Error(), "unsupported network manifest version 3"; got != want {
		t.Errorf("error text = %q, want %q", got, want)
	}
	if errors.Unwrap(err) != nil {
		t.Errorf("error = %v, want no wrapped cause", err)
	}
	if tx != nil {
		t.Errorf("transaction = %+v, want nil", tx)
	}
	if origin != NetworkStateUnknown {
		t.Errorf("origin = %v, want unknown", origin)
	}
	if got, want := source.reads, []string{"transaction", "manifest"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
}

func TestLoadPreviousNetworkStateAcceptsManifestVersionsOneAndTwo(t *testing.T) {
	for _, version := range []int{1, 2} {
		source := &recordingNetworkState{transaction: absent(), manifest: ok(fmt.Sprintf(`{"version":%d,"files":{}}`, version))}

		tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
		if err != nil {
			t.Fatalf("version %d: unexpected error: %v", version, err)
		}
		if origin != NetworkStateFromManifest {
			t.Errorf("version %d: origin = %v, want manifest", version, origin)
		}
		if got, want := tx.Old.Version, version; got != want {
			t.Errorf("version %d: old version = %d, want %d", version, got, want)
		}
	}
}

func TestLoadPreviousNetworkStateUnreadableManifest(t *testing.T) {
	readErr := errors.New("input/output error")
	source := &recordingNetworkState{transaction: absent(), manifest: unreadableResult(readErr)}

	tx, origin, err := LoadPreviousNetworkState(source, testFingerprint)
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !errors.Is(err, readErr) || err.Error() != readErr.Error() {
		t.Errorf("error = %v, want the raw read error %v", err, readErr)
	}
	if tx != nil {
		t.Errorf("transaction = %+v, want nil", tx)
	}
	if origin != NetworkStateUnknown {
		t.Errorf("origin = %v, want unknown", origin)
	}
	if got, want := source.reads, []string{"transaction", "manifest"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
}

func TestLoadPreviousNetworkStateMalformedManifest(t *testing.T) {
	source := &recordingNetworkState{transaction: absent(), manifest: ok(`{"version":1,`)}

	tx, _, err := LoadPreviousNetworkState(source, testFingerprint)
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	// The manifest decode error is returned raw: no prefix, no wrapping.
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		t.Fatalf("error = %v, want the raw decode error", err)
	}
	if errors.Unwrap(err) != nil {
		t.Errorf("error = %v, want no wrapped cause", err)
	}
	if strings.Contains(err.Error(), "read network transaction") || strings.Contains(err.Error(), "unsupported network manifest") {
		t.Errorf("error text = %q, want the raw decode error", err.Error())
	}
	if tx != nil {
		t.Errorf("transaction = %+v, want nil", tx)
	}
	if got, want := source.reads, []string{"transaction", "manifest"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
}

// The read sequence is part of the behaviour: this pins, for every scenario,
// exactly which files are read and in which order.
func TestLoadPreviousNetworkStateReadSequence(t *testing.T) {
	readErr := errors.New("unreadable")
	validTx := `{"version":1,"fingerprint":"` + testFingerprint + `","phase":"prepared","old":{"version":2,"files":{}}}`

	for _, tc := range []struct {
		name        string
		transaction Result
		manifest    Result
		wantReads   []string
		wantOrigin  NetworkStateOrigin
		wantErr     bool
	}{
		{
			name:        "transaction present",
			transaction: ok(validTx),
			manifest:    ok(`{"version":2}`),
			wantReads:   []string{"transaction"},
			wantOrigin:  NetworkStateFromTransaction,
		},
		{
			name:        "transaction unreadable",
			transaction: unreadableResult(readErr),
			manifest:    ok(`{"version":2}`),
			wantReads:   []string{"transaction"},
			wantErr:     true,
		},
		{
			name:        "transaction malformed",
			transaction: ok(`{`),
			manifest:    ok(`{"version":2}`),
			wantReads:   []string{"transaction"},
			wantErr:     true,
		},
		{
			name:        "transaction of another configuration",
			transaction: ok(`{"version":1,"fingerprint":"another-run","phase":"prepared"}`),
			manifest:    ok(`{"version":2}`),
			wantReads:   []string{"transaction"},
			wantErr:     true,
		},
		{
			name:        "transaction absent, manifest present",
			transaction: absent(),
			manifest:    ok(`{"version":2,"files":{}}`),
			wantReads:   []string{"transaction", "manifest"},
			wantOrigin:  NetworkStateFromManifest,
		},
		{
			name:        "transaction absent, manifest absent",
			transaction: absent(),
			manifest:    absent(),
			wantReads:   []string{"transaction", "manifest"},
			wantOrigin:  NetworkStateAbsent,
		},
		{
			name:        "transaction absent, manifest unreadable",
			transaction: absent(),
			manifest:    unreadableResult(readErr),
			wantReads:   []string{"transaction", "manifest"},
			wantErr:     true,
		},
		{
			name:        "transaction absent, manifest malformed",
			transaction: absent(),
			manifest:    ok(`{`),
			wantReads:   []string{"transaction", "manifest"},
			wantErr:     true,
		},
		{
			name:        "transaction absent, manifest version unsupported",
			transaction: absent(),
			manifest:    ok(`{"version":9,"files":{}}`),
			wantReads:   []string{"transaction", "manifest"},
			wantErr:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &recordingNetworkState{transaction: tc.transaction, manifest: tc.manifest}

			_, origin, err := LoadPreviousNetworkState(source, testFingerprint)
			if tc.wantErr && err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := source.reads; !reflect.DeepEqual(got, tc.wantReads) {
				t.Errorf("reads = %v, want %v", got, tc.wantReads)
			}
			if len(source.reads) != len(tc.wantReads) {
				t.Errorf("read count = %d, want %d", len(source.reads), len(tc.wantReads))
			}
			if tc.wantErr {
				if origin != NetworkStateUnknown {
					t.Errorf("origin = %v, want unknown", origin)
				}
				return
			}
			if origin != tc.wantOrigin {
				t.Errorf("origin = %v, want %v", origin, tc.wantOrigin)
			}
		})
	}
}
