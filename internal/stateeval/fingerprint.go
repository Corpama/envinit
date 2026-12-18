package stateeval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"envinit/internal/spec"
)

// ContentDigest is the sha256 hex digest envinit records for file content,
// journaled network writes and derived identifiers. internal/runner wraps it
// (internal/runner/network_transaction.go) so every existing call site keeps
// its name; internal/status reads the same definition.
func ContentDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ApplyConfigurationFingerprint is the digest apply keys its saved progress and
// its NIC binding confirmation by.
//
// source is the record the digest is taken over and is passed as `any` on
// purpose: it must be the matched inventory record (spec.MachineRecord), not
// the resolved machine, because a runtime rename performed by an earlier stage
// must not invalidate finished work. Callers that have no inventory record
// pass the resolved spec.MachineConfig instead, which is what
// internal/runner does when its App was not built by New().
//
// The bundle is copied before the fields that do not describe *what* a run has
// to reach are cleared, so the caller's bundle is never modified.
func ApplyConfigurationFingerprint(bundle spec.Bundle, source any) (string, error) {
	applyBundle := bundle
	applyBundle.Check = spec.CheckConfig{}
	// Timeouts and completion checks decide how a stage runs, not what it has to
	// reach. Changing them must not invalidate finished work.
	applyBundle.ApplyTimeouts = spec.ApplyTimeouts{}
	applyBundle.StageChecks = nil
	payload := struct {
		Bundle any `json:"bundle"`
		Source any `json:"inventory_record"`
	}{Bundle: applyBundle, Source: source}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode resolved apply configuration: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// NetworkTransactionFingerprint is the digest a network transaction is keyed
// by. It is the apply fingerprint of the same run with
// defaults.apply_network_immediately treated as unset, so a transaction started
// by a deferred run can be resumed by an immediate one (and the other way
// round) without being rejected as "a different configuration".
//
// internal/runner reaches this through a copy of its App with
// Defaults.ApplyNetworkImmediately nil'd (internal/runner/network_transaction.go
// beginNetworkTransaction); the copy is reproduced here on the bundle value, so
// the caller's bundle is left untouched.
func NetworkTransactionFingerprint(bundle spec.Bundle, source any) (string, error) {
	networkBundle := bundle
	networkBundle.Defaults.ApplyNetworkImmediately = nil
	return ApplyConfigurationFingerprint(networkBundle, source)
}
