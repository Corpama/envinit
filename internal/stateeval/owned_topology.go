package stateeval

import (
	"encoding/json"
	"fmt"
)

// The read that decides where the previous network state comes from.
//
// apply resolves it in beginNetworkTransaction: the recorded transaction when
// one exists — tx.Old then arrives with it — otherwise the committed manifest,
// which is decoded into tx.Old. That single decision is what refuses to stack a
// second network change on top of a half-finished one, so its read order, its
// read count and its "absent vs unreadable" classification are all part of the
// behaviour and not an implementation detail:
//
//   - the transaction file is read first and read exactly once;
//   - the manifest is read only when the transaction file does not exist, and
//     then exactly once;
//   - a transaction file that exists but cannot be read, or cannot be parsed,
//     aborts without ever looking at the manifest — an unreadable transaction
//     must never be mistaken for "no transaction", because that would let a new
//     change start on top of an unfinished one;
//   - a transaction whose version is not 1 or whose fingerprint is not this
//     run's is refused: its original inventory/bundle has to be resumed first.
//
// Nothing in this file touches the filesystem: both reads go through the
// NetworkStateSource capability, so internal/runner and internal/status observe
// the machine their own way and share this decision. The capability must keep
// absent and unreadable apart (see reader.go); collapsing them changes what
// apply does on a real machine.
//
// This file deliberately stops at the read. What apply does next with the
// transaction it got — adopting a completed deferred record, normalising nil
// maps, validating the phase, checking owned paths for external edits,
// migrating a legacy topology, saving the transaction — stays on apply's side,
// because those steps read other files, log, or write.

// NetworkStateSource observes the two state files that decide where the
// previous network state comes from.
//
// Implementations resolve the paths against their own alternate root. Both
// methods must be side-effect free.
type NetworkStateSource interface {
	// NetworkTransactionContent returns the content of NetworkTransactionFile.
	//
	// A file that does not exist is OutcomeAbsent: apply then starts from the
	// committed manifest instead. A file that exists but cannot be read is
	// OutcomeUnreadable and aborts the run with the raw read error, without
	// the manifest ever being read.
	NetworkTransactionContent() Result
	// NetworkManifestContent returns the content of NetworkManifestFile.
	//
	// It is only called when the transaction file does not exist. A file that
	// does not exist is OutcomeAbsent and leaves the previous state empty; a
	// file that exists but cannot be read aborts the run with the raw read
	// error.
	NetworkManifestContent() Result
}

// NetworkStateOrigin says which file supplied the previous network state.
type NetworkStateOrigin int

const (
	// NetworkStateUnknown accompanies an error: no state was loaded at all.
	NetworkStateUnknown NetworkStateOrigin = iota
	// NetworkStateFromTransaction means the recorded transaction was read and
	// resumed; tx.Old came with it.
	NetworkStateFromTransaction
	// NetworkStateFromManifest means there is no recorded transaction and the
	// committed manifest was decoded into tx.Old.
	NetworkStateFromManifest
	// NetworkStateAbsent means neither file exists, so tx.Old is the zero
	// manifest.
	NetworkStateAbsent
)

// String makes a NetworkStateOrigin printable in test failures.
func (o NetworkStateOrigin) String() string {
	switch o {
	case NetworkStateUnknown:
		return "unknown"
	case NetworkStateFromTransaction:
		return "transaction"
	case NetworkStateFromManifest:
		return "manifest"
	case NetworkStateAbsent:
		return "absent"
	default:
		return "invalid"
	}
}

// LoadPreviousNetworkState reads the previous network state the way apply's
// beginNetworkTransaction does, and returns the transaction apply continues
// with.
//
// The returned transaction is seeded exactly as apply seeds it before decoding
// — version 1, the given fingerprint, phase "prepared", and non-nil Writes and
// Retired maps — and the recorded transaction is decoded on top of those
// defaults, so a record that omits a field keeps the default rather than the Go
// zero value. Decoding into the seeded value is what makes a record without a
// "version" or "fingerprint" field resume instead of being refused.
//
// fingerprint is this run's network transaction fingerprint: a recorded
// transaction is only resumed when it is version 1 and carries exactly that
// fingerprint. The caller computes it, because computing it needs the bundle.
//
// The errors are apply's, byte for byte, including which ones are wrapped and
// which ones are returned raw:
//
//   - a transaction that exists but cannot be parsed aborts with
//     "read network transaction: <err>";
//   - a transaction that is not version 1 or belongs to another configuration
//     aborts with the "unfinished network transaction has a different
//     configuration" text naming NetworkTransactionFile;
//   - a manifest that cannot be parsed aborts with the raw decode error;
//   - a manifest whose version is neither 1 nor 2 aborts with
//     "unsupported network manifest version <n>";
//   - a read that failed for any reason other than the file not existing
//     aborts with the raw read error.
//
// The origin is only meaningful when the error is nil; on an error the
// transaction is nil and the origin is NetworkStateUnknown.
func LoadPreviousNetworkState(source NetworkStateSource, fingerprint string) (*NetworkTransaction, NetworkStateOrigin, error) {
	tx := &NetworkTransaction{Version: 1, Fingerprint: fingerprint, Phase: "prepared", Writes: map[string]string{}, Retired: map[string]bool{}}

	// Only "does not exist" falls through to the manifest; every other read
	// failure is returned, and the manifest is then never read at all.
	recorded := source.NetworkTransactionContent()
	switch {
	case recorded.OK():
		if err := json.Unmarshal(recorded.Data, tx); err != nil {
			return nil, NetworkStateUnknown, fmt.Errorf("read network transaction: %w", err)
		}
		if tx.Version != 1 || tx.Fingerprint != fingerprint {
			return nil, NetworkStateUnknown, fmt.Errorf("unfinished network transaction has a different configuration; resume its original inventory/bundle before changing targets (%s)", NetworkTransactionFile)
		}
		return tx, NetworkStateFromTransaction, nil
	case recorded.Absent():
	default:
		return nil, NetworkStateUnknown, unreadable(NetworkTransactionFile, recorded)
	}

	committed := source.NetworkManifestContent()
	switch {
	case committed.OK():
	case committed.Absent():
		return tx, NetworkStateAbsent, nil
	default:
		return nil, NetworkStateUnknown, unreadable(NetworkManifestFile, committed)
	}
	if err := json.Unmarshal(committed.Data, &tx.Old); err != nil {
		return nil, NetworkStateUnknown, err
	}
	if tx.Old.Version != 1 && tx.Old.Version != 2 {
		return nil, NetworkStateUnknown, fmt.Errorf("unsupported network manifest version %d", tx.Old.Version)
	}
	return tx, NetworkStateFromManifest, nil
}
