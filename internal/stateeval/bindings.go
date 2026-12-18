package stateeval

import (
	"fmt"
	"strings"

	"envinit/internal/spec"
)

// The pure NIC binding judgements: labelling a reviewed slot, checking that a
// reviewed mapping is complete and physically unique, and checking that a saved
// confirmation still agrees with the current plan. None of them reads
// nic-bindings.json; the caller passes the already-decoded bindings.

// BindingSlotLabel names the slot at index target for operator-facing messages.
// Slots are numbered per kind, counting from the first entry up to and
// including target; a management slot that belongs to a bond group is labelled
// "<group>/m<n>", every other slot "<kind><n>". An index outside the slice has
// no slot and is reported as "-".
func BindingSlotLabel(bindings []InterfaceBinding, target int) string {
	if target < 0 || target >= len(bindings) {
		return "-"
	}
	count := 0
	for idx := 0; idx <= target; idx++ {
		if bindings[idx].Kind == bindings[target].Kind {
			count++
		}
	}
	if bindings[target].Kind == "mgmt" && strings.TrimSpace(bindings[target].GroupName) != "" {
		return fmt.Sprintf("%s/m%d", bindings[target].GroupName, count)
	}
	return fmt.Sprintf("%s%d", bindings[target].Kind, count)
}

// ValidateReviewBindings rejects a reviewed mapping that cannot be applied
// safely: a slot without a selected NIC, or two slots bound to the same
// physical NIC. MACs are compared trimmed and case-insensitively; the error
// names both slots through BindingSlotLabel.
func ValidateReviewBindings(bindings []InterfaceBinding) error {
	seen := map[string]string{}
	for idx, binding := range bindings {
		if strings.TrimSpace(binding.MAC) == "" {
			return fmt.Errorf("%s %s has no selected NIC", BindingSlotLabel(bindings, idx), binding.Name)
		}
		key := strings.ToLower(strings.TrimSpace(binding.MAC))
		if other := seen[key]; other != "" {
			return fmt.Errorf("%s %s uses the same physical NIC as %s", BindingSlotLabel(bindings, idx), binding.Name, other)
		}
		seen[key] = BindingSlotLabel(bindings, idx) + " " + binding.Name
	}
	return nil
}

// SavedBindingsMatchPlan rejects a saved confirmation whose target names or
// explicitly planned MACs no longer agree with this run's plan.
//
// plan is the resolved machine: its management interface list (with the
// positionally matching MACs) and its RDMA interfaces. A management interface
// without a planned MAC accepts any MAC; an RDMA interface always carries one.
func SavedBindingsMatchPlan(plan spec.MachineConfig, bindings []InterfaceBinding) error {
	planMACs := map[string]string{}
	for idx, name := range plan.MgmtIfaces {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if idx < len(plan.MgmtMACs) {
			planMACs["mgmt/"+name] = strings.ToLower(strings.TrimSpace(plan.MgmtMACs[idx]))
		} else {
			planMACs["mgmt/"+name] = ""
		}
	}
	for _, item := range plan.RDMA {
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
