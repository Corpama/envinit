package stateeval

import (
	"regexp"
	"testing"
)

func TestNetworkProfileUUID(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		// Pinned: an existing NetworkManager profile created by an earlier apply
		// carries this UUID, and the retirement path deletes it by UUID.
		{"bond0", "0b2278c0-cba2-5abd-a9c4-acfb36f51a44"},
		{"eno1", "a1fc477c-fa9c-532c-aadb-38215ba72f4d"},
	}
	shape := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-a[0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]string{}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NetworkProfileUUID(tc.name)
			if got != tc.want {
				t.Fatalf("NetworkProfileUUID(%q) = %s, want %s", tc.name, got, tc.want)
			}
			if !shape.MatchString(got) {
				t.Fatalf("not a v5 UUID with variant a: %q", got)
			}
			if other, dup := seen[got]; dup {
				t.Fatalf("%q and %q produced the same UUID", other, tc.name)
			}
			seen[got] = tc.name
		})
	}
	if got := NetworkProfileUUID(""); !shape.MatchString(got) {
		t.Fatalf("empty name produced %q", got)
	}
	if NetworkProfileUUID("bond0") == NetworkProfileUUID("bond1") {
		t.Fatal("distinct link names produced the same UUID")
	}
}

func TestTopologyLink(t *testing.T) {
	topology := NetworkTopology{
		Backend: "network",
		Links: []OwnedNetworkLink{
			{Name: "bond0", Role: "mgmt", Bond: true},
			{Name: "eno1", Role: "mgmt", MAC: "aa:bb:cc:dd:ee:01", Master: "bond0"},
			{Name: "eno1", Role: "rdma", MAC: "aa:bb:cc:dd:ee:02"},
		},
	}
	tests := []struct {
		name     string
		topology NetworkTopology
		link     string
		wantOK   bool
		wantRole string
		wantMAC  string
	}{
		{"bond", topology, "bond0", true, "mgmt", ""},
		{"first entry wins", topology, "eno1", true, "mgmt", "aa:bb:cc:dd:ee:01"},
		{"unknown link", topology, "eno9", false, "", ""},
		{"empty name", topology, "", false, "", ""},
		{"name match is exact", topology, "ENO1", false, "", ""},
		{"empty topology", NetworkTopology{}, "eno1", false, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := TopologyLink(tc.topology, tc.link)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				if got != (OwnedNetworkLink{}) {
					t.Fatalf("a miss must return the zero link, got %#v", got)
				}
				return
			}
			if got.Role != tc.wantRole || got.MAC != tc.wantMAC {
				t.Fatalf("link = %#v, want role=%q mac=%q", got, tc.wantRole, tc.wantMAC)
			}
		})
	}
}

func TestContainsString(t *testing.T) {
	tests := []struct {
		name  string
		items []string
		value string
		want  bool
	}{
		{"present first", []string{"a", "b"}, "a", true},
		{"present last", []string{"a", "b"}, "b", true},
		{"absent", []string{"a", "b"}, "c", false},
		{"empty slice", []string{}, "a", false},
		{"nil slice", nil, "a", false},
		{"empty value in empty slice", nil, "", false},
		{"empty value present", []string{"a", ""}, "", true},
		{"comparison is exact", []string{"aa"}, "a", false},
		{"comparison is case sensitive", []string{"A"}, "a", false},
		{"duplicates", []string{"a", "a"}, "a", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ContainsString(tc.items, tc.value); got != tc.want {
				t.Fatalf("ContainsString(%v, %q) = %v, want %v", tc.items, tc.value, got, tc.want)
			}
		})
	}
}
