package stateeval

import "testing"

// RelativeToRoot turns a path discovered below the alternate root back into the
// path the running system uses. It is a raw prefix trim, not a path-aware
// containment check, and the cases below pin that.

func TestRelativeToRoot(t *testing.T) {
	tests := []struct {
		name string
		root string
		path string
		want string
	}{
		{"empty root leaves the path alone", "", "/boot/grub2/grub.cfg", "/boot/grub2/grub.cfg"},
		{"live system root leaves the path alone", "/", "/boot/grub2/grub.cfg", "/boot/grub2/grub.cfg"},
		{"alternate root prefix is removed", "/mnt/root", "/mnt/root/boot/efi/EFI/ubuntu/grub.cfg", "/boot/efi/EFI/ubuntu/grub.cfg"},
		{"trailing slash on the root is ignored", "/mnt/root/", "/mnt/root/boot/grub2/grub.cfg", "/boot/grub2/grub.cfg"},
		{"path outside the root is unchanged", "/mnt/root", "/boot/grub/grub.cfg", "/boot/grub/grub.cfg"},
		{"path equal to the root becomes empty", "/mnt/root", "/mnt/root", ""},
		{"raw prefix trim also matches a longer name", "/mnt/root", "/mnt/rootother/grub.cfg", "other/grub.cfg"},
		{"only one trailing slash is removed from the root", "/mnt/root//", "/mnt/root/boot/grub2/grub.cfg", "boot/grub2/grub.cfg"},
		{"relative path under a relative root", "root", "root/boot/grub2/grub.cfg", "/boot/grub2/grub.cfg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RelativeToRoot(tt.root, tt.path); got != tt.want {
				t.Fatalf("RelativeToRoot(%q, %q) = %q, want %q", tt.root, tt.path, got, tt.want)
			}
		})
	}
}
