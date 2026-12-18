package status

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"testing"
)

// Structural enforcement of the two layering rules that keep `env_init status`
// read-only.
//
//   - The import graph of envinit/internal/status must never contain
//     envinit/internal/runner: not as a direct import, and not transitively
//     through any other package. internal/runner is the mutating apply
//     implementation; pulling it in would turn "status never changes
//     anything" from a structural fact into a convention.
//   - envinit/internal/stateeval, the judgement package both sides share, must
//     import neither envinit/internal/runner nor envinit/internal/status.
//
// These are import-graph facts rather than comment conventions: there are
// replica comments describing the same rules, and a comment cannot be enforced.
// The graph is resolved with the toolchain (`go list -json -deps`), which is
// the only way to see transitive edges; it runs in this package's own
// directory. A test that cannot resolve the graph fails — it never passes
// vacuously.

const (
	importBoundaryStatusPkg    = "envinit/internal/status"
	importBoundaryStateevalPkg = "envinit/internal/stateeval"
	importBoundaryRunnerPkg    = "envinit/internal/runner"
)

// importBoundaryPackage is the subset of `go list -json` output this test
// needs. Deps is go list's own transitive dependency list, so it is the
// authoritative answer; Imports is used to reconstruct a readable import chain
// for the failure message.
type importBoundaryPackage struct {
	ImportPath string
	Dir        string
	Imports    []string
	Deps       []string
	Error      *struct {
		Err string
	}
}

// importBoundaryLoad resolves the packages named by roots, together with their
// full dependency closure, using `go list -json -deps`.
//
// Every failure mode here is a t.Fatal: a boundary test that cannot resolve the
// graph must fail rather than report "no violation found".
func importBoundaryLoad(t *testing.T, roots ...string) map[string]importBoundaryPackage {
	t.Helper()

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("import boundary cannot be checked: no go toolchain on PATH: %v", err)
	}

	args := append([]string{"list", "-json", "-deps"}, roots...)
	// go test runs a test binary with this package's directory as the working
	// directory, and the module-path patterns above resolve against the module
	// that directory belongs to.
	cmd := exec.Command(goBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("import boundary cannot be checked: `go %s` failed in this package's directory: %v\nstderr:\n%s",
			strings.Join(args, " "), err, stderr.String())
	}

	graph := make(map[string]importBoundaryPackage)
	decoder := json.NewDecoder(&stdout)
	for decoder.More() {
		var pkg importBoundaryPackage
		if err := decoder.Decode(&pkg); err != nil {
			t.Fatalf("import boundary cannot be checked: `go list -json` output is not decodable: %v", err)
		}
		if pkg.Error != nil && pkg.Error.Err != "" {
			t.Fatalf("import boundary cannot be checked: go list reported an error for %s: %s",
				pkg.ImportPath, pkg.Error.Err)
		}
		if pkg.ImportPath == "" {
			t.Fatalf("import boundary cannot be checked: go list returned a package without an import path")
		}
		graph[pkg.ImportPath] = pkg
	}

	if len(graph) == 0 {
		t.Fatalf("import boundary cannot be checked: `go %s` returned no packages", strings.Join(args, " "))
	}
	for _, root := range roots {
		if _, ok := graph[root]; !ok {
			t.Fatalf("import boundary cannot be checked: package %s is missing from the `go %s` output",
				root, strings.Join(args, " "))
		}
	}
	return graph
}

// importBoundaryChain returns the shortest import chain from root to target, or
// nil when target is not reachable from root. Imports are visited in sorted
// order so the reported chain is deterministic.
func importBoundaryChain(graph map[string]importBoundaryPackage, root, target string) []string {
	if root == target {
		return []string{root}
	}

	previous := map[string]string{root: ""}
	queue := []string{root}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		pkg, ok := graph[current]
		if !ok {
			continue
		}
		imports := append([]string(nil), pkg.Imports...)
		sort.Strings(imports)
		for _, imported := range imports {
			if _, seen := previous[imported]; seen {
				continue
			}
			previous[imported] = current
			if imported == target {
				chain := []string{target}
				for at := target; at != root; {
					at = previous[at]
					chain = append(chain, at)
				}
				for left, right := 0, len(chain)-1; left < right; left, right = left+1, right-1 {
					chain[left], chain[right] = chain[right], chain[left]
				}
				return chain
			}
			queue = append(queue, imported)
		}
	}
	return nil
}

// importBoundaryAssertUnreachable fails when forbidden is reachable from root,
// and names both the offending package and the import chain that reaches it.
func importBoundaryAssertUnreachable(t *testing.T, graph map[string]importBoundaryPackage, root, forbidden, why string) {
	t.Helper()

	// Non-vacuity: the forbidden package has to be a real, resolvable package
	// of this module, otherwise "not reachable" would be true by construction.
	forbiddenPkg, ok := graph[forbidden]
	if !ok || forbiddenPkg.Dir == "" {
		t.Fatalf("import boundary cannot be checked: forbidden package %s is not a resolvable package of this module, so the check would pass vacuously", forbidden)
	}

	rootPkg := graph[root]
	for _, dep := range rootPkg.Deps {
		if dep != forbidden {
			continue
		}
		chain := importBoundaryChain(graph, root, forbidden)
		chainText := strings.Join(chain, "\n\t-> ")
		if chainText == "" {
			chainText = fmt.Sprintf("(import chain could not be reconstructed from `go list` Imports, but %s is in the transitive dependency list of %s)",
				forbidden, root)
		}
		t.Fatalf("import boundary violated: %s must not depend on %s, but its import graph reaches it:\n\t%s\n\n%s",
			root, forbidden, chainText, why)
	}

	// Belt and braces: the reconstructed chain must agree with go list's own
	// transitive list. A disagreement means the graph is not what we think it
	// is, which must fail rather than pass.
	if chain := importBoundaryChain(graph, root, forbidden); chain != nil {
		t.Fatalf("import boundary violated: %s must not depend on %s, but its import graph reaches it:\n\t%s\n\n%s",
			root, forbidden, strings.Join(chain, "\n\t-> "), why)
	}
}

// TestImportBoundaryStatusDoesNotImportRunner asserts that nothing in the
// import graph of envinit/internal/status reaches envinit/internal/runner,
// directly or transitively.
func TestImportBoundaryStatusDoesNotImportRunner(t *testing.T) {
	graph := importBoundaryLoad(t, importBoundaryStatusPkg, importBoundaryRunnerPkg)

	// Guard against a graph that resolved to the wrong module or to nothing
	// useful: status really does depend on the shared judgement package.
	if !importBoundaryContains(graph[importBoundaryStatusPkg].Deps, importBoundaryStateevalPkg) {
		t.Fatalf("import boundary cannot be checked: %s does not depend on %s, so this is not the package graph this test is written against",
			importBoundaryStatusPkg, importBoundaryStateevalPkg)
	}

	importBoundaryAssertUnreachable(t, graph, importBoundaryStatusPkg, importBoundaryRunnerPkg,
		"internal/status is the read-only `env_init status` command; importing internal/runner (directly or transitively) drags the mutating apply implementation into the status binary and turns the read-only guarantee into a convention.")
}

// TestImportBoundaryStateevalImportsNeitherRunnerNorStatus asserts that the
// shared judgement package depends on neither of its two callers, so neither
// side can be pulled in through it.
func TestImportBoundaryStateevalImportsNeitherRunnerNorStatus(t *testing.T) {
	graph := importBoundaryLoad(t, importBoundaryStateevalPkg, importBoundaryRunnerPkg, importBoundaryStatusPkg)

	importBoundaryAssertUnreachable(t, graph, importBoundaryStateevalPkg, importBoundaryRunnerPkg,
		"internal/stateeval is the shared judgement package; it must stay free of internal/runner so that importing it never drags in the mutating apply implementation.")
	importBoundaryAssertUnreachable(t, graph, importBoundaryStateevalPkg, importBoundaryStatusPkg,
		"internal/stateeval is the shared judgement package; it must stay free of internal/status so that importing it never drags in the status command.")
}

// TestImportBoundaryChainFindsTransitiveViolation is a positive control on the
// diagnostics: against a synthetic graph where status reaches runner through an
// intermediate package, the chain finder must report that exact chain. Without
// it, a broken traversal would make the two tests above pass for the wrong
// reason.
func TestImportBoundaryChainFindsTransitiveViolation(t *testing.T) {
	graph := map[string]importBoundaryPackage{
		"envinit/internal/status": {ImportPath: "envinit/internal/status", Imports: []string{"fmt", "envinit/internal/middle"}},
		"envinit/internal/middle": {ImportPath: "envinit/internal/middle", Imports: []string{"envinit/internal/runner"}},
		"envinit/internal/runner": {ImportPath: "envinit/internal/runner"},
		"fmt":                     {ImportPath: "fmt"},
	}

	chain := importBoundaryChain(graph, "envinit/internal/status", "envinit/internal/runner")
	want := "envinit/internal/status -> envinit/internal/middle -> envinit/internal/runner"
	if got := strings.Join(chain, " -> "); got != want {
		t.Fatalf("import chain for a transitive violation = %q, want %q", got, want)
	}
	if chain := importBoundaryChain(graph, "envinit/internal/runner", "envinit/internal/status"); chain != nil {
		t.Fatalf("import chain from runner to status = %v, want none", chain)
	}
}

func importBoundaryContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
