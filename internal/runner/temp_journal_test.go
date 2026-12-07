package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePathAppliesRootOnlyToAbsolutePaths(t *testing.T) {
	app := &App{Root: "/tmp/fakeroot"}
	if got := app.resolvePath("/opt/kunlun"); got != "/tmp/fakeroot/opt/kunlun" {
		t.Fatalf("absolute path must be remapped, got %q", got)
	}
	if got := app.resolvePath("data/misc/xccl.tar.gz"); got != "data/misc/xccl.tar.gz" {
		t.Fatalf("relative path must stay relative, got %q", got)
	}
	if got := app.resolvePath(""); got != "" {
		t.Fatalf("empty path must stay empty, got %q", got)
	}
	rooted := &App{Root: "/"}
	if got := rooted.resolvePath("/opt/kunlun"); got != "/opt/kunlun" {
		t.Fatalf("default root must not change the path, got %q", got)
	}
}

func TestSweepTempArtifactsRemovesDeadOwnersOnly(t *testing.T) {
	root := t.TempDir()
	journal := tempJournalPath(root)
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatalf("mkdir journal dir: %v", err)
	}
	dead := filepath.Join(root, "etc", ".envinit-atomic-123")
	alive := filepath.Join(root, "etc", ".envinit-atomic-456")
	foreign := filepath.Join(root, "etc", "keep-me")
	for _, path := range []string{dead, alive, foreign} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	// pid 1 is always alive; a very high pid is treated as dead.
	content := "1\t" + alive + "\n2147483646\t" + dead + "\n2147483646\t" + foreign + "\n"
	if err := os.WriteFile(journal, []byte(content), 0o600); err != nil {
		t.Fatalf("write journal: %v", err)
	}

	sweepTempArtifacts(root)

	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatalf("artifact of a dead process must be removed, stat err=%v", err)
	}
	if _, err := os.Stat(alive); err != nil {
		t.Fatalf("artifact of a live process must be kept: %v", err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("foreign file must never be touched: %v", err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("journal must be cleared, stat err=%v", err)
	}
}
