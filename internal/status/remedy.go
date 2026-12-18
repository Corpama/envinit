package status

import "fmt"

// resetStateTargets is the exact target vocabulary of `env_init reset-state`
// (docs/envinit-reset-state-design.md §5.1-§5.17, implemented by
// internal/runner/reset_state_targets.go). status only references these names;
// it never defines or extends them. Every reset_state_target this package emits
// is either null or one of these seventeen names, which
// TestResetStateTargetsAreFromTheRegistry asserts.
var resetStateTargets = []string{
	"progress",
	"operations",
	"probe",
	"network-transaction",
	"network-ownership",
	"network-deferred",
	"bindings",
	"kernel-boot",
	"sysctl-transaction",
	"sysctl-ownership",
	"post-boot",
	"mst",
	"selected-interfaces",
	"rollback-timer",
	"rollback-snapshot",
	"network-worker",
	"tmp-journal",
}

func validResetStateTarget(name string) bool {
	for _, candidate := range resetStateTargets {
		if candidate == name {
			return true
		}
	}
	return false
}

func target(name string) *string {
	if name == "" {
		return nil
	}
	if !validResetStateTarget(name) {
		// A typo here would silently invent a target reset-state does not have.
		panic("status: unknown reset-state target " + name)
	}
	value := name
	return &value
}

// Remedy kinds.
//
//	flag         an env_init apply flag clears it (--restart, --rerun-recorded)
//	reset-state  `env_init reset-state <target>` clears it
//	automatic    the next apply clears it by itself
//	manual       no CLI exit at all; an operator has to act by hand
//
// The design draft's "none" is not emitted: it meant "no CLI parameter", which
// is exactly kind "manual" with HasCLI=false. Summary.Gaps counts those.
const (
	RemedyFlag       = "flag"
	RemedyResetState = "reset-state"
	RemedyManual     = "manual"
	RemedyAutomatic  = "automatic"
)

// resetStateFacts is appended to every reset-state remedy so the operator sees
// the real contract instead of a guess. It is stated once here so it cannot
// drift between items.
const resetStateFacts = "reset-state 需要 root（--dry-run 可非 root）；退出码 0 成功或本就不存在，2 配置错误（未知 target、缺 target、非 root），4 任一 target 失败或拿不到 apply.lock，从不返回 3；没有任何确认提示。"

const resetStateDryRunFacts = "--dry-run 不获取 apply.lock（获取会创建文件），因此检测不到并发的 envinit 运行。"

// applyCommand renders the apply invocation that carries the real flags.
func (e *env) applyCommand(extra string) string {
	cmd := "env_init apply"
	if e.haveBundle {
		if e.bundlePath != "" {
			cmd += " --bundle " + e.bundlePath
		}
		if e.inventoryPath != "" {
			cmd += " --inventory " + e.inventoryPath
		}
	}
	if extra != "" {
		cmd += " " + extra
	}
	return cmd
}

func flagRemedy(command, resetTarget, note string) Remedy {
	return Remedy{
		Kind:             RemedyFlag,
		Command:          command,
		ResetStateTarget: target(resetTarget),
		HasCLI:           true,
		DryRun:           "",
		Note:             note,
	}
}

// resetStateRemedy is the primary exit for every item that has a target.
func resetStateRemedy(resetTarget, note string) Remedy {
	full := resetStateFacts
	if note != "" {
		full = note + " " + resetStateFacts
	}
	return Remedy{
		Kind:             RemedyResetState,
		Command:          "env_init reset-state " + resetTarget,
		ResetStateTarget: target(resetTarget),
		HasCLI:           true,
		DryRun:           "env_init reset-state " + resetTarget + " --dry-run",
		Note:             full + " " + resetStateDryRunFacts,
	}
}

func automaticRemedy(resetTarget, note string) Remedy {
	return Remedy{
		Kind:             RemedyAutomatic,
		Command:          "",
		ResetStateTarget: target(resetTarget),
		HasCLI:           false,
		DryRun:           "env_init reset-state " + resetTarget + " --dry-run",
		Note:             note,
	}
}

func manualRemedy(command, resetTarget, note string) Remedy {
	if note == "" {
		note = ManualSiteNote
	}
	return Remedy{
		Kind:             RemedyManual,
		Command:          command,
		ResetStateTarget: target(resetTarget),
		HasCLI:           false,
		Note:             note,
	}
}

// siteRemedy is the mandatory shape for every gate with no reset-state exit:
// null target, kind "manual", and the exact ManualSiteNote text.
func siteRemedy(command, note string) Remedy {
	full := ManualSiteNote
	if note != "" {
		full = ManualSiteNote + "。" + note
	}
	return Remedy{
		Kind:             RemedyManual,
		Command:          command,
		ResetStateTarget: nil,
		HasCLI:           false,
		Note:             full,
	}
}

func rmCommand(paths ...string) string {
	if len(paths) == 0 {
		return ""
	}
	out := "rm"
	for _, path := range paths {
		out += " " + path
	}
	return out
}

func blockerf(gate, source, format string, args ...any) Blocker {
	return Blocker{Gate: gate, Source: source, Message: fmt.Sprintf(format, args...)}
}
