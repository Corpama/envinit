package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	networkChangingSentinel = "/run/envinit-network-changing"
	networkRestoreTodoFile  = "/var/lib/envinit/network-restore-todo.json"
	networkDeferredFile     = "/var/lib/envinit/network-deferred.json"
)

type networkRestoreTodo struct {
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	Reason    string    `json:"reason"`
	Pending   []string  `json:"pending"`
}

// deferredNetworkRecord marks a completed deferred network change: the files are
// final, runtime convergence awaits reboot. It is not a live success claim.
type deferredNetworkRecord struct {
	Version     int                         `json:"version"`
	Fingerprint string                      `json:"fingerprint"`
	CompletedAt time.Time                   `json:"completed_at"`
	Files       map[string]string           `json:"files"`
	Roles       map[string]string           `json:"roles"`
	Runtime     map[string]ownedRouteObject `json:"runtime,omitempty"`
}

func (a *App) readNetworkTransactionFile() *networkTransaction {
	if a.networkTransaction != nil {
		return a.networkTransaction
	}
	data, err := os.ReadFile(a.targetPath(networkTransactionFile))
	if err != nil {
		return nil
	}
	var tx networkTransaction
	if err := json.Unmarshal(data, &tx); err != nil {
		return nil
	}
	return &tx
}

// restoreSuspendedNetworkFiles puts the route replay scripts back and clears the
// in-progress marker. It is safe to call repeatedly and never touches live
// addressing; the automatic rollback timer owns runtime recovery.
func (a *App) restoreSuspendedNetworkFiles() error {
	if a.DryRun {
		return nil
	}
	var pending []string
	if tx := a.readNetworkTransactionFile(); tx != nil {
		paths := make([]string, 0, len(tx.RestoreFiles))
		for path := range tx.RestoreFiles {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			if err := atomicWriteFile(a.targetPath(path), []byte(tx.RestoreFiles[path]), 0o755); err != nil {
				pending = append(pending, fmt.Sprintf("%s: %v", path, err))
				continue
			}
			a.logf("restored suspended route replay file %s", path)
		}
	}
	if err := os.Remove(a.targetPath(networkChangingSentinel)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		pending = append(pending, fmt.Sprintf("%s: %v", networkChangingSentinel, err))
	}
	if len(pending) > 0 {
		if err := a.writeNetworkRestoreTodo("automatic restore did not complete", pending); err != nil {
			return fmt.Errorf("restore incomplete (%s) and the pending-work record could not be written: %w", strings.Join(pending, "; "), err)
		}
		return fmt.Errorf("restore incomplete; these items need manual inspection: %s (recorded in %s)", strings.Join(pending, "; "), networkRestoreTodoFile)
	}
	if err := os.Remove(a.targetPath(networkRestoreTodoFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (a *App) writeNetworkRestoreTodo(reason string, pending []string) error {
	todo := networkRestoreTodo{Version: 1, UpdatedAt: time.Now().UTC(), Reason: reason, Pending: pending}
	return a.writeNetworkState(networkRestoreTodoFile, todo)
}

// recoverInterruptedNetworkChange runs before any stage. A leftover marker or
// pending-work record means a previous run died mid-change, so the suspended
// files are restored first; a failure here stops the run instead of stacking a
// second change on top of a half-finished one.
func (a *App) recoverInterruptedNetworkChange() error {
	if a.DryRun {
		return nil
	}
	marker := a.pathExists(networkChangingSentinel)
	todo := a.pathExists(networkRestoreTodoFile)
	if !marker && !todo {
		return nil
	}
	a.logf("a previous network change did not finish; restoring suspended files and markers before continuing")
	if err := a.restoreSuspendedNetworkFiles(); err != nil {
		return fmt.Errorf("%w: %w", ErrManualIntervention, err)
	}
	a.logf("previous network change markers cleared")
	return nil
}

// abandonNetworkChange discards an unfinished network transaction so a new
// target configuration can be applied.
func (a *App) abandonNetworkChange() error {
	if a.DryRun {
		a.logf("dry-run: would abandon the unfinished network change")
		return nil
	}
	if err := a.restoreSuspendedNetworkFiles(); err != nil {
		return err
	}
	if err := os.Remove(a.targetPath(networkTransactionFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove unfinished network transaction: %w", err)
	}
	a.networkTransaction = nil
	a.logf("abandoned the unfinished network change; a new configuration can now be applied")
	return nil
}

func (a *App) writeDeferredNetworkRecord(tx *networkTransaction) error {
	record := deferredNetworkRecord{
		Version:     1,
		Fingerprint: tx.Fingerprint,
		CompletedAt: time.Now().UTC(),
		Files:       map[string]string{},
		Roles:       map[string]string{},
		Runtime:     map[string]ownedRouteObject{},
	}
	if tx.Next != nil {
		for path, digest := range tx.Next.Files {
			record.Files[path] = digest
		}
		for path, role := range tx.Next.Roles {
			record.Roles[path] = role
		}
		for key, item := range tx.Next.Runtime {
			record.Runtime[key] = item
		}
	}
	return a.writeNetworkState(networkDeferredFile, record)
}

// adoptDeferredNetworkRecord keeps ownership of files written by a completed
// deferred change, so a later run neither loses track of them nor mistakes them
// for foreign content.
func (a *App) adoptDeferredNetworkRecord(tx *networkTransaction) {
	data, err := os.ReadFile(a.targetPath(networkDeferredFile))
	if err != nil {
		return
	}
	var record deferredNetworkRecord
	if err := json.Unmarshal(data, &record); err != nil {
		a.logf("ignore unreadable deferred network record %s: %v", networkDeferredFile, err)
		return
	}
	if record.Version != 1 {
		return
	}
	if tx.Old.Files == nil {
		tx.Old.Files = map[string]string{}
	}
	if tx.Old.Roles == nil {
		tx.Old.Roles = map[string]string{}
	}
	if tx.Old.Runtime == nil {
		tx.Old.Runtime = map[string]ownedRouteObject{}
	}
	for path, digest := range record.Files {
		tx.Old.Files[path] = digest
	}
	for path, role := range record.Roles {
		tx.Old.Roles[path] = role
	}
	for key, item := range record.Runtime {
		tx.Old.Runtime[key] = item
	}
	a.logf("adopted %d file(s) from the completed deferred network change", len(record.Files))
}

func (a *App) removeDeferredNetworkRecord() {
	if err := os.Remove(a.targetPath(networkDeferredFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.logf("warning: could not remove %s: %v", networkDeferredFile, err)
	}
}
