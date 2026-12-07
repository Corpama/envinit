package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type bindingState struct {
	Version     int                `json:"version"`
	Fingerprint string             `json:"configuration_sha256"`
	Bindings    []interfaceBinding `json:"bindings"`
}

// restoreBindingState reuses the NIC mapping an operator confirmed earlier when
// it still matches the current plan. It reports whether the saved confirmation
// was adopted; when it was not, the caller must run the review again.
func (a *App) restoreBindingState(fingerprint string) (bool, error) {
	raw, err := os.ReadFile(a.targetPath("/var/lib/envinit/nic-bindings.json"))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var state bindingState
	if err := json.Unmarshal(raw, &state); err != nil {
		return false, fmt.Errorf("cannot read saved NIC bindings: %w", err)
	}
	if state.Version != 1 || state.Fingerprint != fingerprint {
		a.logf("saved NIC bindings invalidated by configuration change")
		return false, nil
	}
	if err := validateReviewBindings(state.Bindings); err != nil {
		a.logf("saved NIC bindings invalidated because the physical mapping is incomplete or duplicated: %v", err)
		return false, nil
	}
	if err := a.savedBindingsMatchPlan(state.Bindings); err != nil {
		a.logf("saved NIC bindings invalidated: %v", err)
		return false, nil
	}
	byMAC, err := a.netDeviceByMAC()
	if err != nil {
		return false, err
	}
	for _, b := range state.Bindings {
		found := false
		for mac := range byMAC {
			if strings.EqualFold(mac, b.MAC) {
				found = true
				break
			}
		}
		if !found {
			a.logf("saved NIC %s is absent; require binding review", b.MAC)
			return false, nil
		}
	}
	if err := syncConfirmedInterfaceBindings(a, state.Bindings); err != nil {
		a.logf("saved NIC bindings invalidated: %v", err)
		return false, nil
	}
	a.confirmedInterfaceBindings = cloneInterfaceBindings(state.Bindings)
	for _, b := range state.Bindings {
		a.logf("reuse confirmed binding %s -> %s (%s)", b.Name, b.MAC, b.Reason)
	}
	return true, nil
}

// savedBindingsMatchPlan rejects a saved confirmation whose target names or
// explicitly planned MACs no longer agree with this run's plan.
func (a *App) savedBindingsMatchPlan(bindings []interfaceBinding) error {
	planMACs := map[string]string{}
	for idx, name := range a.Machine.MgmtIfaces {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if idx < len(a.Machine.MgmtMACs) {
			planMACs["mgmt/"+name] = strings.ToLower(strings.TrimSpace(a.Machine.MgmtMACs[idx]))
		} else {
			planMACs["mgmt/"+name] = ""
		}
	}
	for _, item := range a.Machine.RDMA {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		planMACs["rdma/"+name] = strings.ToLower(strings.TrimSpace(item.MAC))
	}
	seen := map[string]bool{}
	for _, binding := range bindings {
		key := binding.Kind + "/" + strings.TrimSpace(binding.Name)
		plannedMAC, ok := planMACs[key]
		if !ok {
			return fmt.Errorf("saved target %s is not part of the current plan", key)
		}
		if seen[key] {
			return fmt.Errorf("saved target %s appears twice", key)
		}
		seen[key] = true
		if plannedMAC != "" && !strings.EqualFold(plannedMAC, binding.MAC) {
			return fmt.Errorf("saved target %s is bound to %s but the plan requires %s", key, binding.MAC, plannedMAC)
		}
	}
	for key := range planMACs {
		if !seen[key] {
			return fmt.Errorf("saved confirmation does not cover planned target %s", key)
		}
	}
	return nil
}

func (a *App) saveBindingState(fingerprint string, bindings []interfaceBinding) error {
	if a.DryRun {
		return nil
	}
	p := a.targetPath("/var/lib/envinit/nic-bindings.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(bindingState{Version: 1, Fingerprint: fingerprint, Bindings: bindings}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(p, append(data, '\n'), 0o600)
}
