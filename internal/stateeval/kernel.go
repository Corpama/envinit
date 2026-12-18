package stateeval

import "strings"

// Pure kernel path judgements shared by internal/runner and internal/status.
// They read only their arguments.

// RelativeToRoot turns a path below the alternate root back into the absolute
// path the running system uses.
//
// The root is compared with its trailing slash removed, so root "/" and the
// empty root both leave the path untouched. A path that does not start with the
// root is returned unchanged: the prefix trim is not a path-aware containment
// check, and callers only pass paths they resolved below the root themselves.
func RelativeToRoot(root string, path string) string {
	root = strings.TrimSuffix(root, "/")
	if root == "" {
		return path
	}
	return strings.TrimPrefix(path, root)
}
