package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"reflect"
	"sort"
	"strings"
	"syscall"

	"path/filepath"
)

func (a *App) runNetworkStage() error {
	if !a.DryRun && !a.networkWorker && (a.Root == "" || a.Root == "/") && a.Bundle.ApplyNetworkImmediately() {
		// Detaching must not depend on an environment variable that sudo or a
		// wrapper may strip; the parent process chain decides.
		if remote, reason := remoteSession(); remote {
			a.logf("remote session detected (%s); the network stage runs detached so it survives the connection", reason)
			return a.runDetachedNetworkStage()
		}
	}
	if err := a.beginNetworkTransaction(); err != nil {
		return err
	}
	err := func() error {
		if err := a.runNetworkBackendStage(); err != nil {
			return err
		}
		if err := a.cleanupRetiredNetworkObjects(); err != nil {
			return err
		}
		return a.finishNetworkTransaction()
	}()
	if err != nil {
		// File-level restore only; the armed rollback timer keeps the runtime
		// fallback alive on purpose.
		if restoreErr := a.restoreSuspendedNetworkFiles(); restoreErr != nil {
			a.logf("warning: %v", restoreErr)
		}
		a.reportPendingNetworkRollback()
		return err
	}
	a.cancelNetworkRollbackTimer()
	return nil
}

func (a *App) runNetworkBackendStage() error {
	before := a.managedFileRevision
	switch a.networkBackend() {
	case "networkmanager":
		return a.runNetworkManagerStage()
	case "network":
		return a.runLegacyNetworkStage()
	}
	deferApply, err := a.prepareNetworkApply()
	if err != nil {
		return err
	}
	if err := a.relocateLegacyNetworkBackups(); err != nil {
		return err
	}
	if a.Bundle.BackupExistingNetplan() {
		if err := a.disableExistingNetplan(); err != nil {
			return err
		}
	}
	if err := a.ensureNetplanRouteDispatcher(); err != nil {
		return err
	}

	if a.configureManagementNetwork() {
		mgmtPath := filepath.Join(netplanDir, "00-kunlun-bond.yaml")
		if err := a.writeManagedFile(mgmtPath, renderMgmtNetplan(a.Machine), 0o600); err != nil {
			return err
		}
	}

	for _, item := range a.Machine.RDMA {
		if a.Bundle.RDMAConfigureIPRoute() {
			netplanPath := filepath.Join(netplanDir, fmt.Sprintf("10-kunlun-%s.yaml", item.Name))
			if err := a.writeManagedFile(netplanPath, renderRDMANetplan(item, a.Machine.RDMAMTU), 0o600); err != nil {
				return err
			}

			routePath := a.routeScriptPath(item.Name)
			if err := a.writeManagedFile(routePath, renderRouteScript(item, a.Machine.RouteCIDR, a.Machine.RoutePriority), 0o755); err != nil {
				return err
			}
		}
	}

	if err := a.reconcileNetworkFiles(); err != nil {
		return err
	}
	if a.Bundle.ApplyNetworkImmediately() && !deferApply {
		if err := a.applyNetworkSettingsIfChanged(a.managedFileRevision != before); err != nil {
			return err
		}
	}
	if a.Bundle.RDMAExists() && !deferApply {
		a.enableRoCEAdaptiveRouting()
	}
	if err := a.persistUdevRules(); err != nil {
		return err
	}
	return nil
}

func (a *App) runNetworkManagerStage() error {
	before := a.managedFileRevision
	deferApply, err := a.prepareNetworkApply()
	if err != nil {
		return err
	}
	if err := a.ensureExplicitNetworkBackendService(); err != nil {
		return err
	}
	if err := a.relocateLegacyNetworkBackups(); err != nil {
		return err
	}
	if a.Bundle.BackupExistingNetwork() {
		if err := a.disableExistingIfcfg(); err != nil {
			return err
		}
	}
	if err := a.writeIfcfgNetworkFiles(); err != nil {
		return err
	}
	if a.Bundle.RDMAConfigureIPRoute() {
		for _, item := range a.Machine.RDMA {
			routePath := a.routeScriptPath(item.Name)
			if err := a.writeManagedFile(routePath, renderRouteScript(item, a.Machine.RouteCIDR, a.Machine.RoutePriority), 0o755); err != nil {
				return err
			}
		}
		if err := a.writeManagedFile(nmDispatcherFile, renderNetworkManagerDispatcher(a.Machine.RDMA), 0o755); err != nil {
			return err
		}
		if _, err := exec.LookPath("restorecon"); err != nil {
			a.logf("skip restorecon on %s: not installed", nmDispatcherFile)
		} else if err := a.runCmdAllowFailure("", nil, "restorecon", nmDispatcherFile); err != nil {
			return err
		}
	}
	if err := a.reconcileNetworkFiles(); err != nil {
		return err
	}
	if a.Bundle.ApplyNetworkImmediately() && !deferApply {
		if err := a.applyNetworkSettingsIfChanged(a.managedFileRevision != before); err != nil {
			return err
		}
	}
	if a.Bundle.RDMAExists() && !deferApply {
		a.enableRoCEAdaptiveRouting()
	}
	if err := a.persistUdevRules(); err != nil {
		return err
	}
	return nil
}

func (a *App) runLegacyNetworkStage() error {
	before := a.managedFileRevision
	deferApply, err := a.prepareNetworkApply()
	if err != nil {
		return err
	}
	if err := a.ensureExplicitNetworkBackendService(); err != nil {
		return err
	}
	if err := a.relocateLegacyNetworkBackups(); err != nil {
		return err
	}
	if a.Bundle.BackupExistingNetwork() {
		if err := a.disableExistingIfcfg(); err != nil {
			return err
		}
	}
	if err := a.writeIfcfgNetworkFiles(); err != nil {
		return err
	}
	if a.Bundle.RDMAConfigureIPRoute() {
		for _, item := range a.Machine.RDMA {
			routePath := a.routeScriptPath(item.Name)
			if err := a.writeManagedFile(routePath, renderRouteScript(item, a.Machine.RouteCIDR, a.Machine.RoutePriority), 0o755); err != nil {
				return err
			}
		}
	}
	if err := a.reconcileNetworkFiles(); err != nil {
		return err
	}
	if a.Bundle.ApplyNetworkImmediately() && !deferApply {
		if err := a.applyNetworkSettingsIfChanged(a.managedFileRevision != before); err != nil {
			return err
		}
	}
	if a.Bundle.RDMAExists() && !deferApply {
		a.enableRoCEAdaptiveRouting()
	}
	if err := a.persistUdevRules(); err != nil {
		return err
	}
	return nil
}

func (a *App) ensureNetplanRouteDispatcher() error {
	if !a.Bundle.RDMAConfigureIPRoute() || len(a.Machine.RDMA) == 0 {
		return nil
	}
	if a.DryRun {
		a.logf("dry-run: would ensure networkd-dispatcher is installed and enabled for RDMA route replay")
		return nil
	}
	if _, err := a.captureCmd("", nil, "dpkg", "-s", "networkd-dispatcher"); err != nil {
		if err := a.runCmd("", aptNonInteractiveEnv(nil), "apt-get", "update"); err != nil {
			return err
		}
		if err := a.runCmd("", aptNonInteractiveEnv(nil), "apt-get", "install", "-y", "networkd-dispatcher"); err != nil {
			return err
		}
	} else {
		a.logf("networkd-dispatcher is already installed")
	}
	enabled := false
	active := false
	if _, err := a.captureCmd("", nil, "systemctl", "is-enabled", "--quiet", "networkd-dispatcher"); err == nil {
		enabled = true
	}
	if _, err := a.captureCmd("", nil, "systemctl", "is-active", "--quiet", "networkd-dispatcher"); err == nil {
		active = true
	}
	if enabled && active {
		a.logf("networkd-dispatcher already enabled and active")
		return nil
	}
	return a.runCmd("", nil, "systemctl", "enable", "--now", "networkd-dispatcher")
}

func (a *App) prepareNetworkApply() (bool, error) {
	// Existing names do not prove the intended physical mapping. Review before
	// writing network configuration, including when the user wants to swap NICs.
	bindings, err := a.confirmedNICBindings()
	if err != nil {
		return false, err
	}
	if tx := a.networkTransaction; tx != nil {
		next := a.desiredNetworkTopology(bindings)
		for _, link := range append(append([]ownedNetworkLink(nil), tx.Old.Topology.Links...), next.Links...) {
			if !validTopologyLink(link) {
				return false, fmt.Errorf("invalid network topology link %+v", link)
			}
		}
		if tx.Phase != "prepared" && !reflect.DeepEqual(tx.Topology, next) {
			return false, fmt.Errorf("physical binding changed during unfinished network transaction; resume the recorded binding")
		}
		tx.Topology = next
		for _, link := range next.Links {
			old, exists := topologyLink(tx.Old.Topology, link.Name)
			if !exists {
				a.logf("network plan: add %s mac=%s address=%s master=%s bond=%t", link.Name, link.MAC, link.Address, link.Master, link.Bond)
			} else if !reflect.DeepEqual(old, link) {
				a.logf("network plan: change %s mac=%s->%s address=%s->%s gateway=%s->%s master=%s->%s", link.Name, old.MAC, link.MAC, old.Address, link.Address, old.Gateway, link.Gateway, old.Master, link.Master)
			}
		}
		for _, link := range tx.Old.Topology.Links {
			if _, exists := topologyLink(next, link.Name); !exists {
				a.logf("network plan: retire %s mac=%s address=%s master=%s bond=%t", link.Name, link.MAC, link.Address, link.Master, link.Bond)
			}
		}
		for _, link := range tx.Old.Topology.Links {
			current, ok := topologyLink(next, link.Name)
			if link.Role == "rdma" && (!ok || link.MAC != current.MAC) {
				a.logf("RDMA physical topology changed: %s; include mlxconfig,sysctl,post for hardware tuning reconciliation", link.Name)
			}
		}
		if err := a.preflightNetworkFiles(bindings); err != nil {
			return false, err
		}
		a.logf("network reconciliation: backend=%s, previous links=%d, desired links=%d, phase=%s", next.Backend, len(tx.Old.Topology.Links), len(next.Links), tx.Phase)
		if err := a.saveNetworkTransaction(); err != nil {
			return false, err
		}
		// Arm the automatic rollback before any live change, including when an
		// unfinished transaction is resumed.
		if err := a.startNetworkRollbackTimer(); err != nil {
			return false, err
		}
		if tx.Phase == "prepared" {
			if err := a.preflightNetworkTopology(next); err != nil {
				return false, err
			}
			if err := a.suspendOwnedRouteReplay(); err != nil {
				return false, err
			}
			if err := a.retireNetworkTopology(next); err != nil {
				return false, err
			}
			if a.Bundle.ApplyNetworkImmediately() {
				tx.Phase = "retired"
			}
			if err := a.saveNetworkTransaction(); err != nil {
				return false, err
			}
		}
		if a.Bundle.ApplyNetworkImmediately() && !a.DryRun {
			if err := atomicWriteFile(a.targetPath(networkChangingSentinel), []byte("network apply\n"), 0o600); err != nil {
				return false, err
			}
		}
	}
	temporaryBindings := bindings
	if !a.Bundle.ApplyNetworkImmediately() {
		a.logf("defer all live interface changes because apply_network_immediately=false")
		a.deferredNetworkApply = true
		temporaryBindings = nil
	} else if a.networkTransaction != nil {
		var err error
		temporaryBindings, err = a.withRetiredInterfaceNames(bindings)
		if err != nil {
			return false, err
		}
	}
	if err := a.renameInterfacesTemporarily(temporaryBindings); err != nil {
		return false, err
	}
	var renamed []string
	for _, binding := range temporaryBindings {
		if strings.TrimSpace(binding.CurrentName) != "" && strings.TrimSpace(binding.Name) != "" && strings.TrimSpace(binding.CurrentName) != strings.TrimSpace(binding.Name) {
			renamed = append(renamed, binding.Name)
		}
	}
	if len(renamed) > 0 {
		a.logf("temporarily renamed target interface names before applying network settings: %s", strings.Join(renamed, ", "))
	}
	return false, nil
}

func (a *App) applyNetworkSettings() error {
	switch a.networkBackend() {
	case "networkmanager":
		if err := a.runNetworkActivation("backend-reload", "networkmanager", "nmcli", "connection", "reload"); err != nil {
			return err
		}
		for _, iface := range a.networkManagerApplyInterfaces() {
			if err := a.runNetworkActivation("backend-up", iface, "nmcli", "connection", "up", "uuid", networkProfileUUID(iface)); err != nil {
				return err
			}
		}
		if a.configureManagementNetwork() && len(a.Machine.MgmtIfaces) > 1 {
			for _, iface := range a.Machine.MgmtIfaces {
				if err := a.runNetworkActivation("backend-up", iface, "nmcli", "connection", "up", "uuid", networkProfileUUID(iface)); err != nil {
					return err
				}
			}
		}
	case "network":
		for _, iface := range a.legacyNetworkApplyInterfaces() {
			if err := a.runNetworkActivation("ifup", iface, "ifup", iface); err != nil {
				return err
			}
		}
	default:
		if err := a.runNetworkActivation("backend-generate", "netplan", "netplan", "generate"); err != nil {
			return err
		}
		if err := a.runNetworkActivation("backend-apply", "netplan", "netplan", "apply"); err != nil {
			return err
		}
	}
	if a.Bundle.RDMAConfigureIPRoute() {
		for _, item := range a.Machine.RDMA {
			routePath := a.routeScriptPath(item.Name)
			if err := a.runNetworkActivationEnv("route-replay", item.Name, map[string]string{"ENVINIT_NETWORK_REPLAY": "1"}, "bash", routePath); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) applyNetworkSettingsIfChanged(changed bool) error {
	if a.networkTransaction != nil && !a.DryRun {
		if err := a.verifyNetworkTopology(a.networkTransaction.Topology); err != nil {
			a.logf("network runtime requires reconciliation: %v", err)
			changed = true
		}
		if !reflect.DeepEqual(a.networkTransaction.Old.Topology, a.networkTransaction.Topology) {
			changed = true
		}
		if a.networkTransaction.Next != nil && !reflect.DeepEqual(a.networkTransaction.Old.Files, a.networkTransaction.Next.Files) {
			changed = true
		}
	}
	if changed {
		return a.applyNetworkSettings()
	}
	a.logf("network files already satisfied; skip backend reload")
	if !a.Bundle.RDMAConfigureIPRoute() {
		return nil
	}
	for _, item := range a.Machine.RDMA {
		if err := a.runNetworkActivationEnv("route-replay", item.Name, map[string]string{"ENVINIT_NETWORK_REPLAY": "1"}, "bash", a.routeScriptPath(item.Name)); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) enableRoCEAdaptiveRouting() {
	for _, item := range a.Machine.RDMA {
		output, err := a.captureCmd("", nil, "ethtool", "-i", item.Name)
		if err != nil {
			a.logf("skip RoCE adaptive routing on %s: %v", item.Name, err)
			continue
		}
		busInfo, err := parseEthtoolBusInfo(output)
		if err != nil {
			a.logf("skip RoCE adaptive routing on %s: %v", item.Name, err)
			continue
		}
		current, err := a.captureCmd("", nil, "mlxreg", "-d", busInfo, "--reg_name", "ROCE_ACCL", "--get")
		if err == nil && mlxregFieldEquals(current, "adaptive_routing_forced_en", "0x1") {
			a.logf("RoCE adaptive routing already satisfied on %s", item.Name)
			continue
		}
		_ = a.runCmdAllowFailure("", nil, "mlxreg", "-d", busInfo, "--reg_name", "ROCE_ACCL", "--set", "adaptive_routing_forced_en=0x1", "--yes")
	}
}

func mlxregFieldEquals(output, key, want string) bool {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.TrimSuffix(fields[0], ":") == key && fields[len(fields)-1] == want {
			return true
		}
	}
	return false
}

func parseEthtoolBusInfo(output string) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) != "bus-info" {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			break
		}
		return value, nil
	}
	return "", errors.New("bus-info not found in ethtool output")
}

func (a *App) runUdevStage() error {
	if a.udevRulesPersisted {
		a.logf("skip udev: persistent NIC naming rules were already written by the network stage")
		return nil
	}
	return a.persistUdevRules()
}

func (a *App) persistUdevRules() error {
	before := a.managedFileRevision
	if !a.hasPersistentNICNamingTargets() && !a.interfaceBindingsConfirmed {
		a.logf("skip udev persistent naming: no management or RDMA NIC targets are configured")
		return nil
	}
	bindings, err := a.confirmedNICBindings()
	if err != nil {
		return err
	}
	if a.configureManagementNetwork() {
		content := renderUdevRulesForKind(bindings, "mgmt")
		if err := a.writeManagedFile(managementUdevFile, content, 0o644); err != nil {
			return err
		}
	}
	if a.Bundle.RDMAExists() || (a.networkTransaction != nil && a.networkTransaction.Old.Files[rdmaUdevFile] != "") {
		content := renderUdevRulesForKind(bindings, "rdma")
		if err := a.writeManagedFile(rdmaUdevFile, content, 0o644); err != nil {
			return err
		}
	}
	if a.managedFileRevision == before {
		a.logf("udev rules already satisfied; skip reload")
		a.udevRulesPersisted = true
		return nil
	}
	if err := a.runCmd("", nil, "udevadm", "control", "--reload-rules"); err != nil {
		return err
	}
	a.logf("udev rules reloaded; reboot is still required for persistent udev naming.")
	a.udevRulesPersisted = true
	return nil
}

func (a *App) confirmedNICBindings() ([]interfaceBinding, error) {
	if a.interfaceBindingsConfirmed {
		bindings := cloneInterfaceBindings(a.confirmedInterfaceBindings)
		if err := validateReviewBindings(bindings); err != nil {
			return nil, incompleteNICBindingError(err)
		}
		return bindings, nil
	}
	fingerprint, err := a.applyConfigurationFingerprint()
	if err != nil {
		return nil, err
	}
	reused, err := a.restoreBindingState(fingerprint)
	if err != nil {
		return nil, err
	}
	if reused {
		// The saved confirmation still matches this plan, so the operator is not
		// asked to confirm the same mapping again.
		bindings := cloneInterfaceBindings(a.confirmedInterfaceBindings)
		if err := validateReviewBindings(bindings); err != nil {
			return nil, incompleteNICBindingError(err)
		}
		a.interfaceBindingsConfirmed = true
		a.logf("reuse the NIC binding confirmed by a previous run; no manual review is needed")
		if err := a.persistSelectedRDMAInterfaces(bindings); err != nil {
			return nil, err
		}
		return bindings, nil
	}
	bindings, err := a.interfaceBindings()
	if err != nil {
		return nil, err
	}
	baseBindings := cloneInterfaceBindings(bindings)
	for {
		signalCtx, stopProbe := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		ctx, cancelTimeout := context.WithTimeout(signalCtx, probeCommandTimeout)
		bindings, err = a.probeNICBindings(ctx, cloneInterfaceBindings(baseBindings))
		cancelTimeout()
		stopProbe()
		if err != nil {
			return nil, err
		}
		bindings, err = a.confirmInterfaceBindings(bindings)
		if errors.Is(err, errRetryNICProbe) {
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	if err := validateReviewBindings(bindings); err != nil {
		return nil, incompleteNICBindingError(err)
	}
	if err := a.saveBindingState(fingerprint, bindings); err != nil {
		return nil, err
	}
	a.confirmedInterfaceBindings = cloneInterfaceBindings(bindings)
	a.interfaceBindingsConfirmed = true
	if err := a.persistSelectedRDMAInterfaces(bindings); err != nil {
		return nil, err
	}
	return cloneInterfaceBindings(bindings), nil
}

func incompleteNICBindingError(err error) error {
	return fmt.Errorf("NIC binding review did not produce complete bindings: %w; choose every NIC in the TUI or provide mgmt*_mac/rdma*_mac values in inventory for exact matching", err)
}

func (a *App) confirmInterfaceBindings(bindings []interfaceBinding) ([]interfaceBinding, error) {
	if a.DryRun {
		if bindingsNeedManualReview(bindings) {
			if a.InteractiveDryRunReview {
				return a.confirmInterfaceBindingsInteractively(bindings, true)
			}
			return nil, errors.New("manual NIC binding review is required because automatic discovery was ambiguous; run apply from an interactive terminal to choose NICs in the TUI, or provide mgmt*_mac/rdma*_mac values in inventory for exact matching")
		}
		return bindings, nil
	}
	return a.confirmInterfaceBindingsInteractively(bindings, false)
}

func (a *App) confirmInterfaceBindingsInteractively(bindings []interfaceBinding, dryRunReview bool) ([]interfaceBinding, error) {
	devices, err := a.discoverReviewNetDevices()
	if err != nil {
		return nil, err
	}
	if len(devices) == 0 {
		if bindingsNeedManualReview(bindings) {
			return nil, errors.New("manual NIC binding review is required, but no selectable NICs were discovered; check /sys/class/net visibility, or provide mgmt*_mac/rdma*_mac values in inventory for exact matching")
		}
		return bindings, nil
	}

	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		if bindingsNeedManualReview(bindings) {
			return nil, fmt.Errorf("manual NIC binding review is required because automatic discovery was ambiguous, but /dev/tty is not available; run from an interactive terminal to choose NICs in the TUI, or provide mgmt*_mac/rdma*_mac values in inventory for exact matching: %w", err)
		}
		a.logf("skip interactive NIC binding review: /dev/tty is not available; using automatic mapping")
		return bindings, nil
	}
	defer tty.Close()

	if bindingsNeedManualReview(bindings) {
		if dryRunReview {
			a.logf("open dry-run NIC binding TUI for %d target(s) and %d selectable NIC(s)", len(bindings), len(devices))
		} else {
			a.logf("open manual NIC binding TUI for %d target(s) and %d selectable NIC(s)", len(bindings), len(devices))
		}
	}
	review := newNICBindingReview(bindings, devices)
	confirmed, err := runNICBindingReview(tty, review)
	if err != nil {
		return nil, err
	}
	if err := syncConfirmedInterfaceBindings(a, confirmed); err != nil {
		return nil, err
	}
	return confirmed, nil
}

func bindingsNeedManualReview(bindings []interfaceBinding) bool {
	for _, binding := range bindings {
		if binding.NeedsReview {
			return true
		}
	}
	return false
}

// syncConfirmedInterfaceBindings writes the reviewed physical NICs back into the
// machine plan by target name. Matching by row index silently mis-assigns the
// MACs after the operator swaps two targets in the review TUI, and the wrong
// mapping would then be persisted.
func syncConfirmedInterfaceBindings(a *App, bindings []interfaceBinding) error {
	mgmtMACs := map[string]string{}
	rdmaMACs := map[string]string{}
	for _, binding := range bindings {
		name := strings.TrimSpace(binding.Name)
		if name == "" {
			return fmt.Errorf("confirmed NIC binding for %s has no target name (mac=%s); review the binding again", binding.Kind, binding.MAC)
		}
		switch binding.Kind {
		case "mgmt":
			if _, exists := mgmtMACs[name]; exists {
				return fmt.Errorf("confirmed NIC bindings contain management target %q twice; review the binding again", name)
			}
			mgmtMACs[name] = binding.MAC
		case "rdma":
			if _, exists := rdmaMACs[name]; exists {
				return fmt.Errorf("confirmed NIC bindings contain RDMA target %q twice; review the binding again", name)
			}
			rdmaMACs[name] = binding.MAC
		default:
			return fmt.Errorf("confirmed NIC binding %q has unknown kind %q", name, binding.Kind)
		}
	}
	for idx, name := range a.Machine.MgmtIfaces {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		mac, ok := mgmtMACs[name]
		if !ok {
			return fmt.Errorf("confirmed NIC bindings do not cover management target %q; review the binding again", name)
		}
		for len(a.Machine.MgmtMACs) <= idx {
			a.Machine.MgmtMACs = append(a.Machine.MgmtMACs, "")
		}
		a.Machine.MgmtMACs[idx] = mac
		delete(mgmtMACs, name)
	}
	for idx, item := range a.Machine.RDMA {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		mac, ok := rdmaMACs[name]
		if !ok {
			return fmt.Errorf("confirmed NIC bindings do not cover RDMA target %q; review the binding again", name)
		}
		a.Machine.RDMA[idx].MAC = mac
		delete(rdmaMACs, name)
	}
	if len(mgmtMACs) > 0 || len(rdmaMACs) > 0 {
		return fmt.Errorf("confirmed NIC bindings contain target name(s) that are not in the plan: %s", strings.Join(sortedBindingNames(mgmtMACs, rdmaMACs), ", "))
	}
	return nil
}

func sortedBindingNames(mgmtMACs, rdmaMACs map[string]string) []string {
	names := make([]string, 0, len(mgmtMACs)+len(rdmaMACs))
	for name := range mgmtMACs {
		names = append(names, name)
	}
	for name := range rdmaMACs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (a *App) persistSelectedRDMAInterfaces(bindings []interfaceBinding) error {
	if !a.Bundle.RDMAExists() {
		return nil
	}
	content := renderSelectedRDMAInterfaces(bindings)
	if strings.TrimSpace(content) == "" {
		return nil
	}
	before := a.managedFileRevision
	// State under /var/lib/envinit is private to root, like every other state
	// file; rdma.service reads it as root.
	if err := a.writeManagedFile(rdmaSelectedFile, content, 0o600); err != nil {
		return err
	}
	if err := a.ensureLegacyRDMASelectedLink(); err != nil {
		return err
	}
	if a.managedFileRevision != before && (a.pathExists("/lib/systemd/system/rdma.service") || a.pathExists("/etc/systemd/system/rdma.service") || a.pathExists("/etc/init.d/rdma")) {
		_ = a.runCmdAllowFailure("", nil, "systemctl", "restart", "rdma.service")
	}
	return nil
}

func (a *App) ensureLegacyRDMASelectedLink() error {
	legacy := a.targetPath(legacyRDMASelectedFile)
	primary := a.targetPath(rdmaSelectedFile)
	relativeTarget, err := filepath.Rel(filepath.Dir(legacy), primary)
	if err != nil {
		return fmt.Errorf("resolve legacy RDMA selected interface link: %w", err)
	}
	if current, err := os.Readlink(legacy); err == nil && current == relativeTarget {
		a.logf("unchanged compatibility link %s -> %s", legacyRDMASelectedFile, rdmaSelectedFile)
		return nil
	}

	a.logf("link %s -> %s for RDMA service compatibility", legacyRDMASelectedFile, rdmaSelectedFile)
	if a.DryRun {
		a.managedFileRevision++
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(legacy), err)
	}
	if _, err := os.Lstat(legacy); err == nil {
		if err := a.moveToBackup(legacy); err != nil {
			return fmt.Errorf("backup legacy RDMA selected interface file: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", legacyRDMASelectedFile, err)
	}
	if err := os.Symlink(relativeTarget, legacy); err != nil {
		return fmt.Errorf("link %s to %s: %w", legacyRDMASelectedFile, rdmaSelectedFile, err)
	}
	a.managedFileRevision++
	return nil
}

func (a *App) pathExists(systemPath string) bool {
	_, err := os.Stat(a.targetPath(systemPath))
	return err == nil
}

// nicBindingReviewRequired reports whether this run touches physical NIC
// mapping. Only the network and udev stages do; a standalone sysctl, mlxconfig,
// post or hostname run must not probe NICs, ask for confirmation, rewrite the
// selected-interface file, or restart rdma.service.
func (a *App) nicBindingReviewRequired() bool {
	if len(a.Stages) == 0 {
		return true
	}
	return a.stageEnabled("network") || a.stageEnabled("udev")
}
