package stateeval

import (
	"testing"

	"envinit/internal/spec"
)

func TestConfigureManagementNetwork(t *testing.T) {
	enabled, disabled := true, false
	tests := []struct {
		name    string
		bundle  spec.Bundle
		machine spec.MachineConfig
		want    bool
	}{
		{
			name:    "bundle allows it by default and the machine has a management ip",
			bundle:  spec.Bundle{},
			machine: spec.MachineConfig{MgmtIP: "10.101.9.11"},
			want:    true,
		},
		{
			name:    "explicitly enabled",
			bundle:  spec.Bundle{Defaults: spec.Defaults{ConfigureManagementNetwork: &enabled}},
			machine: spec.MachineConfig{MgmtIP: "10.101.9.11"},
			want:    true,
		},
		{
			name:    "explicitly disabled",
			bundle:  spec.Bundle{Defaults: spec.Defaults{ConfigureManagementNetwork: &disabled}},
			machine: spec.MachineConfig{MgmtIP: "10.101.9.11"},
			want:    false,
		},
		{
			name:    "machine without a management ip",
			bundle:  spec.Bundle{},
			machine: spec.MachineConfig{},
			want:    false,
		},
		{
			name:    "management ip is only whitespace",
			bundle:  spec.Bundle{},
			machine: spec.MachineConfig{MgmtIP: "   "},
			want:    false,
		},
		{
			name:    "disabled bundle and machine without a management ip",
			bundle:  spec.Bundle{Defaults: spec.Defaults{ConfigureManagementNetwork: &disabled}},
			machine: spec.MachineConfig{},
			want:    false,
		},
		{
			name:    "a bond machine still counts",
			bundle:  spec.Bundle{},
			machine: spec.MachineConfig{MgmtIP: "10.101.9.11", MgmtMode: spec.MgmtModeBond, MgmtIfaces: []string{"eno1", "eno2"}},
			want:    true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ConfigureManagementNetwork(tc.bundle, tc.machine); got != tc.want {
				t.Fatalf("ConfigureManagementNetwork = %v, want %v", got, tc.want)
			}
		})
	}
}
