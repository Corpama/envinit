package status

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Read-only external commands. Nothing in this file starts, stops, reloads or
// configures anything; every command is a query. Each helper reports whether
// the query was available so the caller can degrade to "unknown" instead of
// guessing.

const queryTimeout = 5 * time.Second

// lookPath only resolves an executable on PATH; it never runs it.
func lookPath(name string) (string, error) { return exec.LookPath(name) }

func serviceActive(service string) bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	return exec.Command("systemctl", "is-active", "--quiet", service).Run() == nil
}

// detectIfcfgNetworkBackend replicates internal/runner/platform.go:48-58.
func detectIfcfgNetworkBackend() string {
	if serviceActive("network") {
		return "network"
	}
	if serviceActive("NetworkManager") {
		return "networkmanager"
	}
	if _, err := exec.LookPath("nmcli"); err == nil {
		return "networkmanager"
	}
	return "networkmanager"
}

// unitActiveState returns `systemctl is-active <unit>` output verbatim.
func unitActiveState(unit string) (state string, available bool) {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "is-active", unit).Output()
	state = strings.TrimSpace(string(out))
	if err != nil && state == "" {
		return "", false
	}
	return state, true
}

// timerArmed reports whether the automatic network rollback timer would still
// fire. Only `systemctl is-active` and `systemctl list-timers` are used.
func timerArmed(unit string) (armed bool, detail string, available bool) {
	state, ok := unitActiveState(unit)
	if !ok {
		return false, "", false
	}
	switch state {
	case "active", "activating", "reloading":
		return true, "systemctl is-active " + unit + " = " + state, true
	case "inactive", "failed", "unknown", "":
		return false, "systemctl is-active " + unit + " = " + state, true
	default:
		return false, "systemctl is-active " + unit + " = " + state, true
	}
}

// interfaceAddresses replicates internal/runner/network_topology.go:110-134.
// `ip -j -4 address show` is a query; it never changes an interface.
func (e *env) interfaceAddresses(name string) ([]string, error) {
	if _, err := exec.LookPath("ip"); err != nil {
		return nil, fmt.Errorf("ip command not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", "-j", "-4", "address", "show", "dev", name).Output()
	if err != nil {
		return nil, err
	}
	var links []struct {
		AddrInfo []struct {
			Local  string `json:"local"`
			Prefix int    `json:"prefixlen"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal(out, &links); err != nil {
		return nil, fmt.Errorf("decode addresses for %s: %w", name, err)
	}
	var result []string
	for _, link := range links {
		for _, addr := range link.AddrInfo {
			result = append(result, fmt.Sprintf("%s/%d", addr.Local, addr.Prefix))
		}
	}
	return result, nil
}

// sysctlRuntime reads a live sysctl value with `sysctl -n`, exactly like
// internal/runner/sysctl_ownership.go:264. `sysctl -n` only reads.
func sysctlRuntime(key string) (string, error) {
	if _, err := exec.LookPath("sysctl"); err != nil {
		return "", fmt.Errorf("sysctl command not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sysctl", "-n", key).Output()
	if err != nil {
		return "", err
	}
	return normalizedSysctlValue(string(out)), nil
}
