package stateeval

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

// fakeSysfs is a machine whose /sys/class/net is described by three maps. A
// path that is not listed does not exist; a path listed in dirResults or
// fileResults overrides the map with an explicit outcome, which is how the
// "exists but cannot be read" cases are set up.
type fakeSysfs struct {
	dirs        map[string][]string
	files       map[string]string
	kinds       map[string]SysfsPathKind
	dirResults  map[string]Result
	fileResults map[string]Result
	readOrder   []string
}

func newFakeSysfs() *fakeSysfs {
	return &fakeSysfs{
		dirs:        map[string][]string{},
		files:       map[string]string{},
		kinds:       map[string]SysfsPathKind{},
		dirResults:  map[string]Result{},
		fileResults: map[string]Result{},
	}
}

func (f *fakeSysfs) ReadDir(path string) Result {
	f.readOrder = append(f.readOrder, "dir:"+path)
	if res, ok := f.dirResults[path]; ok {
		return res
	}
	names, ok := f.dirs[path]
	if !ok {
		return Result{Outcome: OutcomeAbsent}
	}
	return Result{Outcome: OutcomeOK, Names: names}
}

func (f *fakeSysfs) ReadFile(path string) Result {
	f.readOrder = append(f.readOrder, "file:"+path)
	if res, ok := f.fileResults[path]; ok {
		return res
	}
	data, ok := f.files[path]
	if !ok {
		return Result{Outcome: OutcomeAbsent}
	}
	return Result{Outcome: OutcomeOK, Data: []byte(data)}
}

func (f *fakeSysfs) Stat(path string) SysfsPathKind {
	if kind, ok := f.kinds[path]; ok {
		return kind
	}
	return SysfsMissing
}

func TestAggregateInterface(t *testing.T) {
	const netDir = "/sys/class/net"
	tests := []struct {
		name    string
		iface   string
		markers map[string]SysfsPathKind
		want    bool
	}{
		{"plain physical interface", "eno1", nil, false},
		{"bond", "bond0", map[string]SysfsPathKind{"/sys/class/net/bond0/bonding": SysfsDirectory}, true},
		{"bridge", "br0", map[string]SysfsPathKind{"/sys/class/net/br0/bridge": SysfsDirectory}, true},
		{"team", "team0", map[string]SysfsPathKind{"/sys/class/net/team0/team": SysfsDirectory}, true},
		{
			"any existing marker counts, not only a directory",
			"bond0",
			map[string]SysfsPathKind{"/sys/class/net/bond0/bonding": SysfsExisting},
			true,
		},
		{
			"a marker of another interface does not count",
			"eno1",
			map[string]SysfsPathKind{"/sys/class/net/bond0/bonding": SysfsDirectory},
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSysfs()
			for path, kind := range tt.markers {
				f.kinds[path] = kind
			}
			if got := AggregateInterface(f, netDir, tt.iface); got != tt.want {
				t.Fatalf("AggregateInterface(%q) = %t, want %t", tt.iface, got, tt.want)
			}
		})
	}
}

func TestReadSysfsInterfaceMAC(t *testing.T) {
	const netDir = "/sys/class/net"
	tests := []struct {
		name      string
		files     map[string]string
		unreadabl map[string]Result
		want      string
		wantOK    bool
	}{
		{
			"bonding slave permanent address wins over the runtime address",
			map[string]string{
				"/sys/class/net/eno1/bonding_slave/perm_hwaddr": "02:00:00:00:00:01\n",
				"/sys/class/net/eno1/perm_address":              "02:00:00:00:00:02\n",
				"/sys/class/net/eno1/address":                   "02:00:00:00:00:aa\n",
			},
			nil,
			"02:00:00:00:00:01",
			true,
		},
		{
			"perm_address wins over address",
			map[string]string{
				"/sys/class/net/eno1/perm_address": "02:00:00:00:00:02\n",
				"/sys/class/net/eno1/address":      "02:00:00:00:00:aa\n",
			},
			nil,
			"02:00:00:00:00:02",
			true,
		},
		{
			"address is the fallback",
			map[string]string{"/sys/class/net/eno1/address": "02:00:00:00:00:aa\n"},
			nil,
			"02:00:00:00:00:aa",
			true,
		},
		{
			"an unreadable permanent address falls through",
			map[string]string{"/sys/class/net/eno1/address": "02:00:00:00:00:aa\n"},
			map[string]Result{
				"/sys/class/net/eno1/bonding_slave/perm_hwaddr": {Outcome: OutcomeUnreadable, Err: errors.New("permission denied")},
			},
			"02:00:00:00:00:aa",
			true,
		},
		{
			"an unparseable permanent address falls through",
			map[string]string{
				"/sys/class/net/eno1/perm_address": "not a mac\n",
				"/sys/class/net/eno1/address":      "02:00:00:00:00:aa\n",
			},
			nil,
			"02:00:00:00:00:aa",
			true,
		},
		{
			"an empty permanent address falls through",
			map[string]string{
				"/sys/class/net/eno1/perm_address": "\n",
				"/sys/class/net/eno1/address":      "02:00:00:00:00:aa\n",
			},
			nil,
			"02:00:00:00:00:aa",
			true,
		},
		{
			"the address is normalized",
			map[string]string{"/sys/class/net/eno1/address": " 02:00:00:00:00:AA \n"},
			nil,
			"02:00:00:00:00:aa",
			true,
		},
		{
			"nothing readable",
			map[string]string{},
			nil,
			"",
			false,
		},
		{
			"nothing parseable",
			map[string]string{"/sys/class/net/eno1/address": "00:00:00:00:00:00 is not a mac\n"},
			nil,
			"",
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSysfs()
			for path, data := range tt.files {
				f.files[path] = data
			}
			for path, res := range tt.unreadabl {
				f.fileResults[path] = res
			}
			got, ok := ReadSysfsInterfaceMAC(f, netDir, "eno1")
			if got != tt.want || ok != tt.wantOK {
				t.Fatalf("ReadSysfsInterfaceMAC() = (%q, %t), want (%q, %t)", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestLocalInterfaceIndex(t *testing.T) {
	t.Run("maps physical MACs and sorts them", func(t *testing.T) {
		f := newFakeSysfs()
		f.dirs["/sys/class/net"] = []string{"eno2", "bond0", "eno1", "lo"}
		f.kinds["/sys/class/net/bond0/bonding"] = SysfsDirectory
		f.files["/sys/class/net/eno1/address"] = "02:00:00:00:00:02\n"
		f.files["/sys/class/net/eno2/address"] = "02:00:00:00:00:01\n"
		f.files["/sys/class/net/bond0/address"] = "02:00:00:00:00:02\n"
		// lo has no readable MAC and must simply not contribute one.

		byMAC, macs, err := LocalInterfaceIndex(f, "")
		if err != nil {
			t.Fatalf("LocalInterfaceIndex() error = %v", err)
		}
		wantMACs := []string{"02:00:00:00:00:01", "02:00:00:00:00:02"}
		if !reflect.DeepEqual(macs, wantMACs) {
			t.Fatalf("macs = %#v, want %#v", macs, wantMACs)
		}
		wantByMAC := map[string]string{
			"02:00:00:00:00:01": "eno2",
			"02:00:00:00:00:02": "eno1",
		}
		if !reflect.DeepEqual(byMAC, wantByMAC) {
			t.Fatalf("ifaceByMAC = %#v, want %#v", byMAC, wantByMAC)
		}
	})

	t.Run("an aggregate never shadows a physical member", func(t *testing.T) {
		f := newFakeSysfs()
		f.dirs["/sys/class/net"] = []string{"bond0", "eno1"}
		f.kinds["/sys/class/net/bond0/bonding"] = SysfsDirectory
		f.files["/sys/class/net/bond0/address"] = "02:00:00:00:00:aa\n"
		f.files["/sys/class/net/eno1/bonding_slave/perm_hwaddr"] = "02:00:00:00:00:01\n"

		byMAC, macs, err := LocalInterfaceIndex(f, "")
		if err != nil {
			t.Fatalf("LocalInterfaceIndex() error = %v", err)
		}
		if _, shadowed := byMAC["02:00:00:00:00:aa"]; shadowed {
			t.Fatalf("the bond runtime MAC was recorded: %#v", byMAC)
		}
		if !reflect.DeepEqual(macs, []string{"02:00:00:00:00:01"}) {
			t.Fatalf("macs = %#v", macs)
		}
	})

	t.Run("an absent directory is an empty index, not an error", func(t *testing.T) {
		f := newFakeSysfs()
		byMAC, macs, err := LocalInterfaceIndex(f, "")
		if err != nil {
			t.Fatalf("LocalInterfaceIndex() error = %v, want nil", err)
		}
		if byMAC == nil || len(byMAC) != 0 {
			t.Fatalf("ifaceByMAC = %#v, want an empty non-nil map", byMAC)
		}
		if macs != nil {
			t.Fatalf("macs = %#v, want nil", macs)
		}
	})

	t.Run("an unreadable directory is an error", func(t *testing.T) {
		boom := errors.New("permission denied")
		f := newFakeSysfs()
		f.dirResults["/sys/class/net"] = Result{Outcome: OutcomeUnreadable, Err: boom}

		byMAC, macs, err := LocalInterfaceIndex(f, "")
		if err == nil {
			t.Fatal("expected an error for an unreadable directory")
		}
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want it to wrap %v", err, boom)
		}
		if err.Error() != "read /sys/class/net: permission denied" {
			t.Fatalf("error text = %q", err.Error())
		}
		if byMAC != nil || macs != nil {
			t.Fatalf("an unreadable directory must not yield a partial index: %#v %#v", byMAC, macs)
		}
	})

	t.Run("an alternate root is honoured", func(t *testing.T) {
		f := newFakeSysfs()
		f.dirs[filepath.Join("/tmp/root", "sys/class/net")] = []string{"eno1"}
		f.files[filepath.Join("/tmp/root", "sys/class/net/eno1/address")] = "02:00:00:00:00:01\n"

		byMAC, macs, err := LocalInterfaceIndex(f, "/tmp/root")
		if err != nil {
			t.Fatalf("LocalInterfaceIndex() error = %v", err)
		}
		if byMAC["02:00:00:00:00:01"] != "eno1" || len(macs) != 1 {
			t.Fatalf("ifaceByMAC = %#v, macs = %#v", byMAC, macs)
		}
	})

	t.Run("the last interface in observer order wins a shared MAC", func(t *testing.T) {
		f := newFakeSysfs()
		f.dirs["/sys/class/net"] = []string{"eno1", "eno2"}
		f.files["/sys/class/net/eno1/address"] = "02:00:00:00:00:01\n"
		f.files["/sys/class/net/eno2/address"] = "02:00:00:00:00:01\n"

		byMAC, _, err := LocalInterfaceIndex(f, "")
		if err != nil {
			t.Fatalf("LocalInterfaceIndex() error = %v", err)
		}
		if byMAC["02:00:00:00:00:01"] != "eno2" {
			t.Fatalf("ifaceByMAC = %#v, want the last entry in observer order", byMAC)
		}
	})
}

func TestInterfaceExists(t *testing.T) {
	tests := []struct {
		name string
		root string
		kind SysfsPathKind
		want bool
	}{
		{"live system directory", "", SysfsDirectory, true},
		{"live system missing", "", SysfsMissing, false},
		{"a file is not an interface", "", SysfsExisting, false},
		{"alternate root directory", "/tmp/root", SysfsDirectory, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeSysfs()
			path := ResolveTargetPath(tt.root, "/sys/class/net/eno1")
			if tt.kind != SysfsMissing {
				f.kinds[path] = tt.kind
			}
			if got := InterfaceExists(f, tt.root, "eno1"); got != tt.want {
				t.Fatalf("InterfaceExists(%q, %q) = %t, want %t", tt.root, "eno1", got, tt.want)
			}
		})
	}
}

func TestInterfaceExistsObservesTheResolvedPath(t *testing.T) {
	f := newFakeSysfs()
	f.kinds["/tmp/root/sys/class/net/eno1"] = SysfsDirectory
	if !InterfaceExists(f, "/tmp/root", "eno1") {
		t.Fatal("the alternate root was not honoured")
	}
	if InterfaceExists(f, "", "eno1") {
		t.Fatal("the live system path must not see the alternate root")
	}
}
