package stateeval

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Structural enforcement of "internal/stateeval performs no I/O at all".
//
// Every observation this package makes is injected through a capability
// interface, so the package must not import a package that can write a file or
// run a command, and must not call a writing or executing symbol.
//
// The check deliberately scans this package's own sources and their direct
// imports, NOT `go list -deps`: path/filepath legitimately pulls in os
// transitively, so a dependency-list check would false-positive on a package
// that only manipulates paths. Only non-test files are scanned; tests are
// allowed to build fixtures.

// stateevalReadonlyBannedImports maps an import path to why it is banned.
var stateevalReadonlyBannedImports = map[string]string{
	"os":        "direct filesystem and process access; every observation must be injected",
	"os/exec":   "command execution; this package must never run a command",
	"syscall":   "raw system calls; every observation must be injected",
	"io/ioutil": "filesystem I/O; every observation must be injected",
}

// stateevalReadonlyBannedSymbols maps an import path to the symbols of that
// package that write, mutate or execute.
var stateevalReadonlyBannedSymbols = map[string][]string{
	"os": {
		"WriteFile", "Create", "OpenFile", "Remove", "RemoveAll", "Rename",
		"Mkdir", "MkdirAll", "Chmod", "Chown", "Truncate",
	},
	"os/exec": {"Command", "CommandContext", "LookPath"},
}

// stateevalReadonlyPackageName is the package clause every scanned file must
// carry, so that a wrong working directory cannot produce a silent pass.
const stateevalReadonlyPackageName = "stateeval"

// stateevalReadonlyScanFile parses one Go source file and returns the import
// violations and the write/exec symbol violations it contains.
func stateevalReadonlyScanFile(fset *token.FileSet, filename string, src []byte) (importViolations []string, symbolViolations []string, err error) {
	file, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	if file.Name == nil || file.Name.Name != stateevalReadonlyPackageName {
		name := "<none>"
		if file.Name != nil {
			name = file.Name.Name
		}
		return nil, nil, fmt.Errorf("package clause is %q, want %q (is this package's directory the working directory?)", name, stateevalReadonlyPackageName)
	}

	// Local identifier -> import path, so that an aliased import is caught too.
	locals := make(map[string]string)
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, nil, fmt.Errorf("undecodable import path %s: %w", spec.Path.Value, err)
		}
		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if reason, banned := stateevalReadonlyBannedImports[importPath]; banned {
			importViolations = append(importViolations,
				fmt.Sprintf("%s: imports %q (%s)", fset.Position(spec.Pos()), importPath, reason))
		}
		if name == "_" || name == "." {
			continue
		}
		locals[name] = importPath
	}

	ast.Inspect(file, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := selector.X.(*ast.Ident)
		if !ok {
			return true
		}
		importPath, ok := locals[ident.Name]
		if !ok {
			return true
		}
		for _, symbol := range stateevalReadonlyBannedSymbols[importPath] {
			if selector.Sel.Name != symbol {
				continue
			}
			symbolViolations = append(symbolViolations,
				fmt.Sprintf("%s: uses %s.%s (from %q; this package must not write files or run commands)",
					fset.Position(selector.Pos()), ident.Name, symbol, importPath))
		}
		return true
	})

	return importViolations, symbolViolations, nil
}

// stateevalReadonlyScanPackage scans every non-test .go file of this package.
// It fails the test when it cannot scan, so a missing or unparsable source can
// never turn into a silent pass.
func stateevalReadonlyScanPackage(t *testing.T) (importViolations []string, symbolViolations []string) {
	t.Helper()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readonly check cannot run: cannot read this package's directory: %v", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		t.Fatalf("readonly check cannot run: found no non-test .go files in this package's directory")
	}

	fset := token.NewFileSet()
	for _, name := range names {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("readonly check cannot run: cannot read %s: %v", name, err)
		}
		imports, symbols, err := stateevalReadonlyScanFile(fset, name, src)
		if err != nil {
			t.Fatalf("readonly check cannot run: %s: %v", name, err)
		}
		importViolations = append(importViolations, imports...)
		symbolViolations = append(symbolViolations, symbols...)
	}
	return importViolations, symbolViolations
}

// TestStateevalReadonlyNoBannedImports asserts that no non-test file of
// internal/stateeval imports os, os/exec, syscall or io/ioutil.
func TestStateevalReadonlyNoBannedImports(t *testing.T) {
	importViolations, _ := stateevalReadonlyScanPackage(t)
	if len(importViolations) > 0 {
		t.Fatalf("internal/stateeval must perform no I/O, but %d banned import(s) were found:\n\t%s",
			len(importViolations), strings.Join(importViolations, "\n\t"))
	}
}

// TestStateevalReadonlyNoWriteOrExecSymbols asserts that no non-test file of
// internal/stateeval calls a filesystem-mutating or command-executing symbol.
func TestStateevalReadonlyNoWriteOrExecSymbols(t *testing.T) {
	_, symbolViolations := stateevalReadonlyScanPackage(t)
	if len(symbolViolations) > 0 {
		t.Fatalf("internal/stateeval must perform no writes and no command execution, but %d banned symbol use(s) were found:\n\t%s",
			len(symbolViolations), strings.Join(symbolViolations, "\n\t"))
	}
}

// TestStateevalReadonlyScannerFlagsViolations is a positive control on the
// scanner: against synthetic sources that break the rule, it must report the
// file, the line and the symbol. Without it, a scanner that silently matches
// nothing would make the two tests above pass for the wrong reason.
// stateevalReadonlyLineOf returns the 1-based line of the first line of source
// that contains needle, so the positive control does not hard-code line
// numbers that go stale when the fixture changes.
func stateevalReadonlyLineOf(t *testing.T, source, needle string) int {
	t.Helper()
	for index, line := range strings.Split(source, "\n") {
		if strings.Contains(line, needle) {
			return index + 1
		}
	}
	t.Fatalf("fixture does not contain %q", needle)
	return 0
}

// TestStateevalReadonlyScannerFlagsViolations is a positive control on the
// scanner: against a synthetic source that breaks the rule, it must report the
// file, the line and the symbol. Without it, a scanner that silently matches
// nothing would make the two tests above pass for the wrong reason.
func TestStateevalReadonlyScannerFlagsViolations(t *testing.T) {
	const source = `package stateeval

import (
	"os"
	osexec "os/exec"
)

func writeAndRun(dir string) error {
	if err := os.WriteFile(dir+"/x", nil, 0o644); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return osexec.Command("ip", "link").Run()
}
`
	fset := token.NewFileSet()
	importViolations, symbolViolations, err := stateevalReadonlyScanFile(fset, "synthetic.go", []byte(source))
	if err != nil {
		t.Fatalf("scanning the synthetic source failed: %v", err)
	}

	if len(importViolations) != 2 {
		t.Fatalf("synthetic source: got %d import violations (%v), want 2 (os and os/exec)", len(importViolations), importViolations)
	}
	imports := strings.Join(importViolations, "\n")
	for _, want := range []string{
		fmt.Sprintf("synthetic.go:%d:", stateevalReadonlyLineOf(t, source, `"os"`)),
		fmt.Sprintf("synthetic.go:%d:", stateevalReadonlyLineOf(t, source, `"os/exec"`)),
	} {
		if !strings.Contains(imports, want) {
			t.Fatalf("import violations do not name the file and line %q:\n%s", want, imports)
		}
	}
	if !strings.Contains(imports, `imports "os"`) || !strings.Contains(imports, `imports "os/exec"`) {
		t.Fatalf("import violations do not name the banned import paths:\n%s", imports)
	}

	symbols := strings.Join(symbolViolations, "\n")
	for _, needle := range []string{"os.WriteFile", "os.MkdirAll", "osexec.Command"} {
		want := fmt.Sprintf("synthetic.go:%d:", stateevalReadonlyLineOf(t, source, needle+"("))
		if !strings.Contains(symbols, want) {
			t.Fatalf("symbol violations do not name the file and line %q:\n%s", want, symbols)
		}
		if !strings.Contains(symbols, "uses "+needle+" ") {
			t.Fatalf("symbol violations do not name the symbol %q:\n%s", needle, symbols)
		}
	}
	if len(symbolViolations) != 3 {
		t.Fatalf("synthetic source: got %d symbol violations (%v), want 3", len(symbolViolations), symbolViolations)
	}
}

// TestStateevalReadonlyScannerAllowsInjectedPackages is the negative control:
// the packages this package legitimately imports must not be reported.
func TestStateevalReadonlyScannerAllowsInjectedPackages(t *testing.T) {
	const source = `package stateeval

import (
	"crypto/sha256"
	"encoding/json"
	"net"
	"path/filepath"

	"envinit/internal/spec"
)

func allowed(root string, ip net.IP, bundle spec.Bundle) string {
	return filepath.Join(root, bundle.Version, ip.String())
}

var _ = json.Marshal
var _ = sha256.Sum256
`
	fset := token.NewFileSet()
	importViolations, symbolViolations, err := stateevalReadonlyScanFile(fset, "synthetic_allowed.go", []byte(source))
	if err != nil {
		t.Fatalf("scanning the synthetic source failed: %v", err)
	}
	if len(importViolations) != 0 || len(symbolViolations) != 0 {
		t.Fatalf("allowed imports were reported as violations: imports=%v symbols=%v", importViolations, symbolViolations)
	}
}
