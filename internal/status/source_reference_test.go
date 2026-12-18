package status

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// sourceReference matches the hardcoded source references this package carries
// in its gate/item `source` fields and in its comments:
//
//	internal/runner/network_topology.go:197-200 (error at :199)
//	internal/stateeval/sysctl_gates.go:209
//
// Group 1 is the referenced path, groups 2 and 3 the start and (optional) end
// of a line range, group 4 the optional "error at :<line>" qualifier.
var sourceReference = regexp.MustCompile(
	`(internal/(?:runner|stateeval)/[a-z0-9_]+\.go):(\d+)(?:-(\d+))?(?:\s*\(error at :(\d+)\))?`)

// TestEverySourceReferenceResolvesToAnExistingLine keeps the `source` fields
// this package prints honest. Every reference names a file that exists and a
// line that is inside it; a reference that has drifted past the end of its file
// would make status point an operator at a location that cannot be opened.
//
// It reads the package's own sources from disk, so it deliberately imports
// nothing from internal/runner or internal/stateeval: the point is to check
// the references without depending on the packages they name.
func TestEverySourceReferenceResolvesToAnExistingLine(t *testing.T) {
	root := moduleRoot(t)

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}

	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		t.Fatal("no .go files found in the package directory")
	}

	lines := map[string]int{}
	lineCount := func(path string) int {
		if n, ok := lines[path]; ok {
			return n
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		n := len(strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"))
		lines[path] = n
		return n
	}

	checked := 0
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for offset, line := range strings.Split(string(data), "\n") {
			for _, match := range sourceReference.FindAllStringSubmatch(line, -1) {
				checked++
				where := fmt.Sprintf("%s:%d", name, offset+1)
				ref := match[0]
				path := filepath.Join(root, match[1])

				if _, err := os.Stat(path); err != nil {
					t.Errorf("%s: %s names a file that does not exist: %v", where, ref, err)
					continue
				}
				total := lineCount(path)

				start, err := strconv.Atoi(match[2])
				if err != nil || start < 1 {
					t.Errorf("%s: %s has an unusable start line %q", where, ref, match[2])
					continue
				}
				end := start
				if match[3] != "" {
					end, err = strconv.Atoi(match[3])
					if err != nil || end < start {
						t.Errorf("%s: %s has an end line %q before its start line %d", where, ref, match[3], start)
						continue
					}
				}
				if end > total {
					t.Errorf("%s: %s points past the end of %s, which has %d lines", where, ref, match[1], total)
					continue
				}
				if match[4] != "" {
					at, err := strconv.Atoi(match[4])
					if err != nil || at < start || at > end {
						t.Errorf("%s: %s names error line %q outside its range %d-%d", where, ref, match[4], start, end)
						continue
					}
				}
			}
		}
	}

	if checked == 0 {
		t.Fatal("found no source references at all; the pattern no longer matches this package's sources")
	}
	t.Logf("checked %d source references across %d files", checked, len(names))
}

// moduleRoot walks up from the package directory to the directory holding
// go.mod, so the referenced paths resolve regardless of where `go test` runs.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("resolve working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod found above the package directory")
		}
		dir = parent
	}
}
