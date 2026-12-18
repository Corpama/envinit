package runner

import (
	"os/exec"
	"strings"

	"envinit/internal/spec"
	"envinit/internal/stateeval"
)

// liveBackendQuery is the live stateeval.BackendSystemQuery: it resolves
// executables on PATH and asks systemd whether a service is active. Both are
// read-only queries; nothing here starts, stops or reconfigures a service.
type liveBackendQuery struct{}

func (liveBackendQuery) CommandAvailable(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func (liveBackendQuery) ServiceIsActive(service string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", service).Run() == nil
}

func (a *App) usesYum() bool {
	return strings.EqualFold(strings.TrimSpace(a.Bundle.Platform.PackageManager), "yum")
}

func (a *App) usesNetworkManager() bool {
	return stateeval.UsesNetworkManager(liveBackendQuery{}, a.Bundle.Platform.NetworkBackend)
}

func (a *App) usesIfcfgNetwork() bool {
	return stateeval.UsesIfcfgNetwork(liveBackendQuery{}, a.Bundle.Platform.NetworkBackend)
}

func (a *App) networkBackend() string {
	return stateeval.NetworkBackend(liveBackendQuery{}, a.Bundle.Platform.NetworkBackend)
}

func (a *App) explicitNetworkBackend() (string, bool) {
	return stateeval.ExplicitNetworkBackend(a.Bundle.Platform.NetworkBackend)
}

func (a *App) detectIfcfgNetworkBackend() string {
	return stateeval.DetectIfcfgNetworkBackend(liveBackendQuery{})
}

func serviceActive(service string) bool {
	return stateeval.ServiceActive(liveBackendQuery{}, service)
}

func (a *App) ensureExplicitNetworkBackendService() error {
	backend, explicit := a.explicitNetworkBackend()
	if !explicit {
		return nil
	}
	switch backend {
	case "networkmanager":
		return a.convergeExclusiveNetworkService("NetworkManager", "network")
	case "network":
		return a.convergeExclusiveNetworkService("network", "NetworkManager")
	default:
		return nil
	}
}

func (a *App) convergeExclusiveNetworkService(target, other string) error {
	if a.DryRun {
		if err := a.runCmdAllowFailure("", nil, "systemctl", "disable", "--now", other); err != nil {
			return err
		}
		return a.runCmd("", nil, "systemctl", "enable", "--now", target)
	}
	if _, err := a.captureCmd("", nil, "systemctl", "is-active", "--quiet", other); err == nil {
		if err := a.runCmdAllowFailure("", nil, "systemctl", "disable", "--now", other); err != nil {
			return err
		}
	} else if _, err := a.captureCmd("", nil, "systemctl", "is-enabled", "--quiet", other); err == nil {
		if err := a.runCmdAllowFailure("", nil, "systemctl", "disable", other); err != nil {
			return err
		}
	}
	enabledErr := error(nil)
	if _, err := a.captureCmd("", nil, "systemctl", "is-enabled", "--quiet", target); err != nil {
		enabledErr = err
	}
	activeErr := error(nil)
	if _, err := a.captureCmd("", nil, "systemctl", "is-active", "--quiet", target); err != nil {
		activeErr = err
	}
	if enabledErr == nil && activeErr == nil {
		a.logf("network service %s already satisfied", target)
		return nil
	}
	return a.runCmd("", nil, "systemctl", "enable", "--now", target)
}

func (a *App) describeExplicitNetworkBackendServiceSwitch() []string {
	backend, explicit := a.explicitNetworkBackend()
	if !explicit {
		return nil
	}
	switch backend {
	case "networkmanager":
		return []string{
			"disable and stop network service when present: systemctl disable --now network",
			"enable and start NetworkManager: systemctl enable --now NetworkManager",
		}
	case "network":
		return []string{
			"disable and stop NetworkManager when present: systemctl disable --now NetworkManager",
			"enable and start network service: systemctl enable --now network",
		}
	default:
		return nil
	}
}

func (a *App) offlineRepoConfig() spec.OfflineAPTConfig {
	return a.Bundle.EffectiveOfflineRepo()
}

func (a *App) routeScriptPath(iface string) string {
	return stateeval.RouteScriptPath(liveBackendQuery{}, a.Bundle.Platform.NetworkBackend, iface)
}
