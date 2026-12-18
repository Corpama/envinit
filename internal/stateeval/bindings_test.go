package stateeval

import (
	"strings"
	"testing"

	"envinit/internal/spec"
)

func TestBindingSlotLabel(t *testing.T) {
	bindings := []InterfaceBinding{
		{Kind: "mgmt", GroupName: "bond0", Name: "ens10f0np0"},
		{Kind: "rdma", Name: "rdma1"},
		{Kind: "mgmt", GroupName: "bond0", Name: "ens10f1np1"},
		{Kind: "mgmt", Name: "eno1"},
		{Kind: "rdma", Name: "rdma2"},
	}
	tests := []struct {
		name   string
		target int
		want   string
	}{
		{"first management slot in a bond", 0, "bond0/m1"},
		{"first rdma slot", 1, "rdma1"},
		{"second management slot in a bond", 2, "bond0/m2"},
		{"management slot without a group", 3, "mgmt3"},
		{"second rdma slot", 4, "rdma2"},
		{"negative index", -1, "-"},
		{"index past the end", len(bindings), "-"},
		{"far past the end", 99, "-"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := BindingSlotLabel(bindings, tc.target); got != tc.want {
				t.Fatalf("BindingSlotLabel(bindings, %d) = %q, want %q", tc.target, got, tc.want)
			}
		})
	}

	// A blank group name is not a group: the slot falls back to the plain label.
	blank := []InterfaceBinding{{Kind: "mgmt", GroupName: "   ", Name: "eno1"}}
	if got := BindingSlotLabel(blank, 0); got != "mgmt1" {
		t.Fatalf("blank group name produced %q, want %q", got, "mgmt1")
	}
	if got := BindingSlotLabel(nil, 0); got != "-" {
		t.Fatalf("nil bindings produced %q, want %q", got, "-")
	}
}

func TestValidateReviewBindings(t *testing.T) {
	tests := []struct {
		name     string
		bindings []InterfaceBinding
		wantErr  string
	}{
		{
			name: "distinct bond members validate",
			bindings: []InterfaceBinding{
				{Kind: "mgmt", GroupName: "bond0", Name: "ens10f0np0", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", GroupName: "bond0", Name: "ens10f1np1", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
		},
		{
			name:     "no bindings validate",
			bindings: nil,
		},
		{
			name: "duplicate physical NIC in a management bond",
			bindings: []InterfaceBinding{
				{Kind: "mgmt", GroupName: "bond0", Name: "ens10f0np0", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", GroupName: "bond0", Name: "ens10f1np1", MAC: "aa:bb:cc:dd:ee:01"},
			},
			wantErr: "bond0/m2 ens10f1np1 uses the same physical NIC as bond0/m1 ens10f0np0",
		},
		{
			name: "duplicate across kinds, case and spacing insensitive",
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "rdma", Name: "rdma1", MAC: "  AA:BB:CC:DD:EE:01  "},
			},
			wantErr: "rdma1 rdma1 uses the same physical NIC as mgmt1 eno1",
		},
		{
			name: "slot without a selected NIC",
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "rdma", Name: "rdma1", MAC: "   "},
			},
			wantErr: "rdma1 rdma1 has no selected NIC",
		},
		{
			name:     "first slot without a selected NIC",
			bindings: []InterfaceBinding{{Kind: "mgmt", GroupName: "bond0", Name: "eno1"}},
			wantErr:  "bond0/m1 eno1 has no selected NIC",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateReviewBindings(tc.bindings)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected the mapping to validate, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error %q, got none", tc.wantErr)
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestSavedBindingsMatchPlan(t *testing.T) {
	plan := spec.MachineConfig{
		MgmtIfaces: []string{"eno1", "eno2"},
		MgmtMACs:   []string{"AA:BB:CC:DD:EE:01"},
		RDMA: []spec.RDMAConfig{
			{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
		},
	}
	tests := []struct {
		name     string
		plan     spec.MachineConfig
		bindings []InterfaceBinding
		wantErr  string
	}{
		{
			name: "saved confirmation matching the plan",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
		},
		{
			name: "planned mac is compared case insensitively",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "AA:BB:CC:DD:EE:01"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "AA:BB:CC:DD:EE:03"},
			},
		},
		{
			name: "a management interface without a planned mac accepts any mac",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:99"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
		},
		{
			name: "names are trimmed on both sides",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: " eno1 ", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
		},
		{
			name: "target outside the plan",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
				{Kind: "rdma", Name: "rdma9", MAC: "aa:bb:cc:dd:ee:04"},
			},
			wantErr: "saved target rdma/rdma9 is not part of the current plan",
		},
		{
			name: "kind is part of the target key",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "mgmt", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
			wantErr: "saved target mgmt/rdma1 is not part of the current plan",
		},
		{
			name: "target saved twice",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
			wantErr: "saved target mgmt/eno1 appears twice",
		},
		{
			name: "saved mac disagrees with the planned mac",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:09"},
				{Kind: "mgmt", Name: "eno2", MAC: "aa:bb:cc:dd:ee:02"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
			wantErr: "saved target mgmt/eno1 is bound to aa:bb:cc:dd:ee:09 but the plan requires aa:bb:cc:dd:ee:01",
		},
		{
			name: "planned target not covered",
			plan: plan,
			bindings: []InterfaceBinding{
				{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"},
				{Kind: "rdma", Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"},
			},
			wantErr: "saved confirmation does not cover planned target mgmt/eno2",
		},
		{
			name:     "empty plan and empty confirmation",
			plan:     spec.MachineConfig{},
			bindings: nil,
		},
		{
			name:     "empty confirmation against a non-empty plan",
			plan:     spec.MachineConfig{RDMA: []spec.RDMAConfig{{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"}}},
			bindings: nil,
			wantErr:  "saved confirmation does not cover planned target rdma/rdma1",
		},
		{
			name: "blank planned names are ignored",
			plan: spec.MachineConfig{
				MgmtIfaces: []string{"eno1", "   "},
				MgmtMACs:   []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"},
				RDMA:       []spec.RDMAConfig{{Name: "", MAC: "aa:bb:cc:dd:ee:03"}},
			},
			bindings: []InterfaceBinding{{Kind: "mgmt", Name: "eno1", MAC: "aa:bb:cc:dd:ee:01"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := SavedBindingsMatchPlan(tc.plan, tc.bindings)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected the saved confirmation to match, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error %q, got none", tc.wantErr)
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// A plan with several uncovered targets reports one of them; the map iteration
// order is not part of the contract, so only the shape is asserted.
func TestSavedBindingsMatchPlanReportsAnUncoveredTarget(t *testing.T) {
	plan := spec.MachineConfig{
		MgmtIfaces: []string{"eno1", "eno2"},
		RDMA:       []spec.RDMAConfig{{Name: "rdma1", MAC: "aa:bb:cc:dd:ee:03"}},
	}
	err := SavedBindingsMatchPlan(plan, nil)
	if err == nil {
		t.Fatal("an empty confirmation must not match a non-empty plan")
	}
	if !strings.HasPrefix(err.Error(), "saved confirmation does not cover planned target ") {
		t.Fatalf("unexpected error: %v", err)
	}
}
