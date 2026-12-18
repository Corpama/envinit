package stateeval

import (
	"errors"
	"reflect"
	"testing"
)

// fakeFileReader is the fake for the file capability. It records the path it
// was asked for so a test can assert what stateeval composed.
type fakeFileReader struct {
	files   map[string]string
	readErr error
	asked   []string
}

func (f *fakeFileReader) ReadFile(path string) ([]byte, error) {
	f.asked = append(f.asked, path)
	if f.readErr != nil {
		return nil, f.readErr
	}
	content, ok := f.files[path]
	if !ok {
		return nil, errors.New("no such file: " + path)
	}
	return []byte(content), nil
}

// fakeSysfsMACReader is the fake for the sysfs MAC capability.
type fakeSysfsMACReader struct {
	macs map[string]string
	ok   map[string]bool

	askedNetDir []string
	askedName   []string
}

func (f *fakeSysfsMACReader) InterfaceMAC(netDir string, name string) (string, bool) {
	f.askedNetDir = append(f.askedNetDir, netDir)
	f.askedName = append(f.askedName, name)
	mac, ok := f.macs[netDir+"/"+name]
	return mac, ok
}

func TestReadOptionalTrim(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		files     map[string]string
		readErr   error
		want      string
		wantAsked string
	}{
		{
			name:      "content is trimmed on both sides",
			path:      "/sys/class/net/eth0/mtu",
			files:     map[string]string{"/sys/class/net/eth0/mtu": "  1500\n"},
			want:      "1500",
			wantAsked: "/sys/class/net/eth0/mtu",
		},
		{
			name:      "inner whitespace is preserved",
			path:      "/sys/class/net/bond0/bonding/slaves",
			files:     map[string]string{"/sys/class/net/bond0/bonding/slaves": " mgmt0 mgmt1 \n"},
			want:      "mgmt0 mgmt1",
			wantAsked: "/sys/class/net/bond0/bonding/slaves",
		},
		{
			name:      "an empty file reads as empty",
			path:      "/sys/class/net/eth0/operstate",
			files:     map[string]string{"/sys/class/net/eth0/operstate": ""},
			want:      "",
			wantAsked: "/sys/class/net/eth0/operstate",
		},
		{
			name:      "a file that was never created reads as empty",
			path:      "/sys/class/net/eth0/mtu",
			want:      "",
			wantAsked: "/sys/class/net/eth0/mtu",
		},
		{
			name:      "a file that exists but cannot be read also reads as empty",
			path:      "/sys/class/net/eth0/mtu",
			readErr:   errors.New("permission denied"),
			want:      "",
			wantAsked: "/sys/class/net/eth0/mtu",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeFileReader{files: tc.files, readErr: tc.readErr}
			if got := ReadOptionalTrim(f, tc.path); got != tc.want {
				t.Fatalf("ReadOptionalTrim(%q) = %q, want %q", tc.path, got, tc.want)
			}
			if !reflect.DeepEqual(f.asked, []string{tc.wantAsked}) {
				t.Fatalf("read %v, want [%s]", f.asked, tc.wantAsked)
			}
		})
	}
}

func TestReadMAC(t *testing.T) {
	tests := []struct {
		name         string
		root         string
		iface        string
		macs         map[string]string
		ok           map[string]bool
		want         string
		wantErr      string
		wantNetDir   string
		wantIfaceArg string
	}{
		{
			name:         "the permanent hardware address is returned",
			root:         "/",
			iface:        "eth0",
			macs:         map[string]string{"/sys/class/net/eth0": "aa:bb:cc:dd:ee:01"},
			ok:           map[string]bool{"/sys/class/net/eth0": true},
			want:         "aa:bb:cc:dd:ee:01",
			wantNetDir:   "/sys/class/net",
			wantIfaceArg: "eth0",
		},
		{
			name:         "an alternate root is applied to the sysfs directory",
			root:         "/tmp/root",
			iface:        "eth0",
			macs:         map[string]string{"/tmp/root/sys/class/net/eth0": "aa:bb:cc:dd:ee:01"},
			ok:           map[string]bool{"/tmp/root/sys/class/net/eth0": true},
			want:         "aa:bb:cc:dd:ee:01",
			wantNetDir:   "/tmp/root/sys/class/net",
			wantIfaceArg: "eth0",
		},
		{
			name:         "an interface whose address cannot be read is an error, never an empty address",
			root:         "/",
			iface:        "eth9",
			macs:         map[string]string{},
			ok:           map[string]bool{},
			wantErr:      "read mac for eth9",
			wantNetDir:   "/sys/class/net",
			wantIfaceArg: "eth9",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeSysfsMACReader{macs: tc.macs, ok: tc.ok}
			got, err := ReadMAC(f, tc.root, tc.iface)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("ReadMAC error = %v, want %q", err, tc.wantErr)
				}
				if got != "" {
					t.Fatalf("ReadMAC = %q, want no address on error", got)
				}
			} else {
				if err != nil {
					t.Fatalf("ReadMAC unexpected error: %v", err)
				}
				if got != tc.want {
					t.Fatalf("ReadMAC = %q, want %q", got, tc.want)
				}
			}
			if !reflect.DeepEqual(f.askedNetDir, []string{tc.wantNetDir}) {
				t.Fatalf("asked for netDir %v, want [%s]", f.askedNetDir, tc.wantNetDir)
			}
			if !reflect.DeepEqual(f.askedName, []string{tc.wantIfaceArg}) {
				t.Fatalf("asked for interface %v, want [%s]", f.askedName, tc.wantIfaceArg)
			}
		})
	}
}
