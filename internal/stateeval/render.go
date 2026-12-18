package stateeval

import "path/filepath"

// Pure path composition for the ifcfg network backend, shared by
// internal/runner and internal/status. Every function takes an interface name
// and returns a system path built from the constants in paths.go.

// IfcfgPath is the ifcfg file of an interface.
func IfcfgPath(iface string) string {
	return filepath.Join(NetworkScriptsDir, "ifcfg-"+iface)
}

// IfcfgRoutePath is the route file of an interface.
func IfcfgRoutePath(iface string) string {
	return filepath.Join(NetworkScriptsDir, "route-"+iface)
}

// IfcfgRulePath is the policy routing rule file of an interface.
func IfcfgRulePath(iface string) string {
	return filepath.Join(NetworkScriptsDir, "rule-"+iface)
}
