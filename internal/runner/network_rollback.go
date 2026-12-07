package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	networkRollbackUnit    = "envinit-network-rollback"
	networkRollbackDirPath = "/var/lib/envinit/network-rollback"
	networkRollbackScript  = "rollback.sh"
	networkRollbackState   = "snapshot.json"
)

type networkRollbackSnapshot struct {
	Version   int                `json:"version"`
	CreatedAt time.Time          `json:"created_at"`
	Backend   string             `json:"backend"`
	Deadline  int                `json:"deadline_seconds"`
	Files     []rollbackFile     `json:"files"`
	Links     []ownedNetworkLink `json:"links"`
	Routes    []ownedRouteObject `json:"routes"`
}

type rollbackFile struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
}

func (a *App) networkRollbackSeconds() int {
	return a.Bundle.Defaults.EffectiveNetworkRollbackSeconds()
}

// startNetworkRollbackTimer arms an automatic, process-independent restore of
// the configuration captured before any live change. It must succeed before the
// network is touched; a failure here aborts the stage with nothing changed.
func (a *App) startNetworkRollbackTimer() error {
	if a.DryRun || !a.Bundle.ApplyNetworkImmediately() {
		return nil
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return fmt.Errorf("automatic network rollback requires systemd-run; refusing to change the network without it: %w", err)
	}
	seconds := a.networkRollbackSeconds()
	snapshot, err := a.captureNetworkRollbackSnapshot(seconds)
	if err != nil {
		return fmt.Errorf("capture the pre-change network state: %w", err)
	}
	dir := a.targetPath(networkRollbackDirPath)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
		return err
	}
	for _, item := range snapshot.Files {
		if !item.Existed {
			continue
		}
		data, err := os.ReadFile(a.targetPath(item.Path))
		if err != nil {
			return err
		}
		if err := atomicWriteFile(filepath.Join(dir, "files", strings.TrimPrefix(item.Path, "/")), data, 0o600); err != nil {
			return err
		}
	}
	if err := a.writeNetworkState(filepath.Join(networkRollbackDirPath, networkRollbackState), snapshot); err != nil {
		return err
	}
	scriptPath := filepath.Join(dir, networkRollbackScript)
	if err := atomicWriteFile(scriptPath, []byte(renderNetworkRollbackScript(dir, snapshot)), 0o700); err != nil {
		return err
	}
	// A previous run must not leave a second timer behind.
	a.runCmdAllowFailure("", nil, "systemctl", "stop", networkRollbackUnit+".timer")
	a.runCmdAllowFailure("", nil, "systemctl", "reset-failed", networkRollbackUnit+".timer")
	a.runCmdAllowFailure("", nil, "systemctl", "reset-failed", networkRollbackUnit+".service")
	if err := a.runCmdTimeout(probeCommandTimeout, "", nil, "systemd-run",
		"--unit="+networkRollbackUnit,
		"--on-active="+strconv.Itoa(seconds)+"s",
		"--timer-property=AccuracySec=1s",
		"/bin/sh", scriptPath,
	); err != nil {
		return fmt.Errorf("could not arm the automatic network rollback; the network was not changed: %w", err)
	}
	a.networkRollbackActive = true
	a.logf("automatic network rollback is armed: if this run fails or the connection drops, the configuration captured before the change is restored after %d seconds", seconds)
	a.logf("  cancel it:   systemctl stop %s.timer", networkRollbackUnit)
	a.logf("  inspect it:  systemctl status %s.timer; journalctl -u %s", networkRollbackUnit, networkRollbackUnit)
	a.logf("  restore now: systemctl start %s.service", networkRollbackUnit)
	return nil
}

func (a *App) cancelNetworkRollbackTimer() {
	if !a.networkRollbackActive {
		return
	}
	a.runCmdAllowFailure("", nil, "systemctl", "stop", networkRollbackUnit+".timer")
	a.networkRollbackActive = false
	a.logf("cancelled the automatic network rollback; the new configuration stays in place")
}

func (a *App) reportPendingNetworkRollback() {
	if !a.networkRollbackActive {
		return
	}
	a.logf("the automatic network rollback is still armed and will restore the previous configuration in %d seconds", a.networkRollbackSeconds())
	a.logf("  restore immediately: systemctl start %s.service", networkRollbackUnit)
	a.logf("  cancel it:           systemctl stop %s.timer", networkRollbackUnit)
}

func (a *App) captureNetworkRollbackSnapshot(seconds int) (*networkRollbackSnapshot, error) {
	tx := a.networkTransaction
	snapshot := &networkRollbackSnapshot{
		Version:   1,
		CreatedAt: time.Now().UTC(),
		Backend:   a.networkBackend(),
		Deadline:  seconds,
	}
	paths := map[string]bool{}
	if tx != nil {
		for path := range tx.Old.Files {
			paths[path] = true
		}
		for path := range tx.PlannedFiles {
			paths[path] = true
		}
		for path := range tx.Writes {
			paths[path] = true
		}
		for _, link := range tx.Old.Topology.Links {
			if link.Name != "" {
				paths[ifcfgPath(link.Name)] = true
			}
		}
		for _, item := range tx.Old.Runtime {
			paths[a.routeScriptPath(item.Device)] = true
		}
	}
	paths[managementUdevFile] = true
	paths[rdmaUdevFile] = true
	paths[nmDispatcherFile] = true
	for _, item := range a.Machine.RDMA {
		paths[a.routeScriptPath(item.Name)] = true
	}
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)
	for _, path := range ordered {
		if !ownedNetworkPath(path) && path != managementUdevFile && path != rdmaUdevFile && path != nmDispatcherFile {
			continue
		}
		_, err := os.Stat(a.targetPath(path))
		snapshot.Files = append(snapshot.Files, rollbackFile{Path: path, Existed: err == nil})
	}
	if tx != nil {
		snapshot.Links = append(snapshot.Links, tx.Old.Topology.Links...)
		for _, item := range tx.Old.Runtime {
			snapshot.Routes = append(snapshot.Routes, item)
		}
	}
	return snapshot, nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// renderNetworkRollbackScript produces a script that only replays the captured
// state. It makes no decisions and depends on nothing but the saved files.
func renderNetworkRollbackScript(dir string, snapshot *networkRollbackSnapshot) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# envinit automatic network rollback: restore the configuration captured before the change.\n")
	b.WriteString("set -u\n")
	fmt.Fprintf(&b, "BASE=%s\n", shellQuote(dir))
	fmt.Fprintf(&b, "TODO=%s\n", shellQuote(networkRestoreTodoFile))
	fmt.Fprintf(&b, "LOG=\"$BASE/rollback.log\"\n")
	b.WriteString("exec >>\"$LOG\" 2>&1\n")
	b.WriteString("echo \"=== rollback started $(date -Is 2>/dev/null || date) ===\"\n")
	b.WriteString("failed=0\n")

	for _, item := range snapshot.Files {
		target := shellQuote(item.Path)
		if item.Existed {
			source := shellQuote(filepath.Join(dir, "files", strings.TrimPrefix(item.Path, "/")))
			fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\" || failed=1\n", target)
			fmt.Fprintf(&b, "cp -p %s %s || failed=1\n", source, target)
			continue
		}
		fmt.Fprintf(&b, "rm -f %s || failed=1\n", target)
	}
	fmt.Fprintf(&b, "rm -f %s || failed=1\n", shellQuote(networkChangingSentinel))

	links := append([]ownedNetworkLink(nil), snapshot.Links...)
	sort.SliceStable(links, func(i, j int) bool { return links[i].Bond && !links[j].Bond })
	for _, link := range links {
		if link.Name == "" {
			continue
		}
		name := shellQuote(link.Name)
		if link.Bond {
			fmt.Fprintf(&b, "if ! ip link show %s >/dev/null 2>&1; then\n", name)
			if link.BondMode != "" {
				fmt.Fprintf(&b, "  ip link add name %s type bond mode %s || failed=1\n", name, shellQuote(link.BondMode))
			} else {
				fmt.Fprintf(&b, "  ip link add name %s type bond || failed=1\n", name)
			}
			b.WriteString("fi\n")
			b.WriteString("cur=" + name + "\n")
		} else {
			if link.MAC == "" {
				continue
			}
			b.WriteString("cur=\"\"\n")
			b.WriteString("for d in /sys/class/net/*; do\n")
			fmt.Fprintf(&b, "  if [ \"$(cat \"$d/address\" 2>/dev/null)\" = %s ]; then cur=\"${d##*/}\"; fi\n", shellQuote(strings.ToLower(link.MAC)))
			b.WriteString("done\n")
			fmt.Fprintf(&b, "if [ -n \"$cur\" ]; then\n")
			b.WriteString("  ip link set dev \"$cur\" down || failed=1\n")
			fmt.Fprintf(&b, "  if [ \"$cur\" != %s ]; then\n", name)
			fmt.Fprintf(&b, "    ip link set dev \"$cur\" name %s || failed=1\n", name)
			fmt.Fprintf(&b, "    cur=%s\n", name)
			b.WriteString("  fi\n")
		}
		if link.MTU > 0 {
			fmt.Fprintf(&b, "ip link set dev \"$cur\" mtu %d || failed=1\n", link.MTU)
		}
		if link.Address != "" {
			b.WriteString("ip address flush dev \"$cur\" || failed=1\n")
			fmt.Fprintf(&b, "ip address add %s dev \"$cur\" || failed=1\n", shellQuote(link.Address))
		}
		if link.Master != "" {
			fmt.Fprintf(&b, "ip link set dev \"$cur\" master %s || failed=1\n", shellQuote(link.Master))
		}
		if link.Gateway != "" {
			fmt.Fprintf(&b, "ip route replace default via %s dev \"$cur\" || failed=1\n", shellQuote(link.Gateway))
		}
		b.WriteString("ip link set dev \"$cur\" up || failed=1\n")
		if !link.Bond {
			b.WriteString("fi\n")
		}
	}

	for _, route := range snapshot.Routes {
		if route.Device == "" {
			continue
		}
		fmt.Fprintf(&b, "ip route replace default via %s dev %s table %d || failed=1\n", shellQuote(route.Gateway), shellQuote(route.Device), route.Table)
		fmt.Fprintf(&b, "ip route replace %s dev %s scope link src %s table %d || failed=1\n", shellQuote(route.RouteCIDR), shellQuote(route.Device), shellQuote(route.IP), route.Table)
		fmt.Fprintf(&b, "ip rule add priority %d from %s/32 table %d 2>/dev/null || true\n", route.Priority, shellQuote(route.IP), route.Table)
		fmt.Fprintf(&b, "ip rule add priority %d oif %s table %d 2>/dev/null || true\n", route.Priority, shellQuote(route.Device), route.Table)
	}

	switch snapshot.Backend {
	case "networkmanager":
		b.WriteString("nmcli connection reload || failed=1\n")
	case "network":
		b.WriteString("systemctl restart network || failed=1\n")
	default:
		b.WriteString("netplan apply || failed=1\n")
	}

	b.WriteString("if [ \"$failed\" -ne 0 ]; then\n")
	b.WriteString("  printf '{\\n  \"version\": 1,\\n  \"reason\": \"automatic network rollback did not complete\",\\n  \"log\": \"%s\"\\n}\\n' \"$LOG\" > \"$TODO\"\n")
	b.WriteString("  echo \"=== rollback incomplete ===\"\n")
	b.WriteString("  exit 1\n")
	b.WriteString("fi\n")
	b.WriteString("rm -f \"$TODO\"\n")
	b.WriteString("echo \"=== rollback completed ===\"\n")
	b.WriteString("exit 0\n")
	return b.String()
}

// readNetworkRollbackSnapshot is used by tests and diagnostics.
func readNetworkRollbackSnapshot(path string) (*networkRollbackSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var snapshot networkRollbackSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return nil, err
	}
	return &snapshot, nil
}
