package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// resetStateSummary is the read-only description printed before anything is
// touched. plan() must never create, modify or remove anything: --dry-run
// depends on that invariant.
type resetStateSummary struct {
	present bool
	lines   []string
}

func (s *resetStateSummary) line(format string, args ...any) {
	s.lines = append(s.lines, fmt.Sprintf(format, args...))
}

// resetStateTarget describes one selectable target.
//
// precheck runs before the "already absent" short circuit, so a target can
// refuse even when there is nothing to delete (network-worker refuses while its
// unit is still running). apply is never called in --dry-run.
type resetStateTarget struct {
	paths    []string
	precheck func(r *resetStateRun) error
	plan     func(r *resetStateRun) resetStateSummary
	apply    func(r *resetStateRun) error
	warnings func(r *resetStateRun) []string
}

// resetStateProbeRecord mirrors the on-disk rdma-probe.json shape. It is
// declared here because probeRecovery lives in a linux-only file.
type resetStateProbeRecord struct {
	Version     int    `json:"version"`
	Interface   string `json:"interface"`
	MAC         string `json:"mac"`
	RestoreDown bool   `json:"restore_down"`
}

const (
	resetStateBindingsFile   = "/var/lib/envinit/nic-bindings.json"
	resetStatePostBootFile   = "/var/lib/envinit/post-boot-physical.sha256"
	resetStateDangerPrefix   = "DANGER:"
	resetStateAttentionLabel = "ATTENTION - IRREVERSIBLE:"
)

// resetStateTargets is the single registry of selectable targets. The names are
// the contract shared with `env_init status`.
var resetStateTargets = map[string]resetStateTarget{
	"progress":            resetStateProgressTarget(),
	"operations":          resetStateOperationsTarget(),
	"probe":               resetStateProbeTarget(),
	"network-transaction": resetStateNetworkTransactionTarget(),
	"network-ownership":   resetStateNetworkOwnershipTarget(),
	"network-deferred":    resetStateNetworkDeferredTarget(),
	"bindings":            resetStateBindingsTarget(),
	"kernel-boot":         resetStateKernelBootTarget(),
	"sysctl-transaction":  resetStateSysctlTransactionTarget(),
	"sysctl-ownership":    resetStateSysctlOwnershipTarget(),
	"post-boot":           resetStatePostBootTarget(),
	"mst":                 resetStateMSTTarget(),
	"selected-interfaces": resetStateSelectedInterfacesTarget(),
	"rollback-timer":      resetStateRollbackTimerTarget(),
	"rollback-snapshot":   resetStateRollbackSnapshotTarget(),
	"network-worker":      resetStateNetworkWorkerTarget(),
	"tmp-journal":         resetStateTmpJournalTarget(),
}

// ---------------------------------------------------------------- helpers ---

func (r *resetStateRun) pathLine(systemPath string) string {
	p := r.app.targetPath(systemPath)
	info, err := os.Stat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("path: %s (absent)", p)
	case err != nil:
		return fmt.Sprintf("path: %s (unreadable: %v)", p, err)
	default:
		return fmt.Sprintf("path: %s (size=%d mode=%s)", p, info.Size(), info.Mode().Perm())
	}
}

// present reports whether a path can be observed. An unreadable path counts as
// present: claiming "already absent" for a file we could not stat would be a
// false assurance, and in execute mode root can always read it.
func (r *resetStateRun) present(systemPath string) bool {
	_, err := os.Stat(r.app.targetPath(systemPath))
	return !errors.Is(err, fs.ErrNotExist)
}

// readJSON decodes a state file without ever failing the run: a corrupt file is
// exactly what reset-state exists for, so it is reported, not treated as an
// error.
func (r *resetStateRun) readJSON(systemPath string, value any) (present bool, note string) {
	data, err := os.ReadFile(r.app.targetPath(systemPath))
	if errors.Is(err, fs.ErrNotExist) {
		return false, ""
	}
	if err != nil {
		return true, fmt.Sprintf("unreadable: %v", err)
	}
	if err := json.Unmarshal(data, value); err != nil {
		return true, fmt.Sprintf("unparseable: %v", err)
	}
	return true, ""
}

func (r *resetStateRun) removePath(systemPath string) error {
	if err := os.Remove(r.app.targetPath(systemPath)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (r *resetStateRun) warnLines(name string, messages ...string) []string {
	out := make([]string, 0, len(messages))
	for _, message := range messages {
		out = append(out, fmt.Sprintf("WARN reset-state %s: %s", name, message))
	}
	return out
}

func shortResetStateDigest(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	if len(value) > 12 {
		return value[:12]
	}
	return value
}

// --------------------------------------------------------------- progress ---

func resetStateProgressTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{applyProgressFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var saved applyProgress
			present, note := r.readJSON(applyProgressFile, &saved)
			s.present = present
			s.line("%s", r.pathLine(applyProgressFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("host_id=%q configuration_sha256=%s", saved.HostID, shortResetStateDigest(saved.ConfigurationSHA256))
			s.line("completed_stages=[%s] current_stage=%q status=%q", strings.Join(saved.CompletedStages, ","), saved.CurrentStage, saved.Status)
			s.line("resolved_nics=%d updated_at=%s", len(saved.ResolvedNICs), saved.UpdatedAt)
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(applyProgressFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("progress",
				`放弃"按 checkpoint 续跑"的保护。`,
				"下一次 apply 会从 hostname 阶段重新执行全部 stage，已完成的阶段不再跳过；其中包含非幂等操作与 ipmitool 电源动作。",
				"network/sysctl/mlxconfig/kernel 阶段本来就会在续跑时重新校验运行时（apply_progress.go:60-65），清除 checkpoint 不额外增加这四个阶段的风险。",
			)
		},
	}
}

// ------------------------------------------------------------- operations ---

func resetStateOperationsTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{operationsDir},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			dir := r.app.targetPath(operationsDir)
			s.line("%s", r.pathLine(operationsDir))
			entries, err := os.ReadDir(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return s
			}
			if err != nil {
				s.present = true
				s.line("unreadable: %v", err)
				return s
			}
			var total int64
			statuses := map[string]int{}
			unparseable := 0
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
					continue
				}
				s.present = true
				info, statErr := entry.Info()
				if statErr == nil {
					total += info.Size()
				}
				raw, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
				var state operationState
				if readErr != nil || json.Unmarshal(raw, &state) != nil {
					unparseable++
					continue
				}
				statuses[state.Status]++
			}
			if !s.present {
				return s
			}
			s.line("records: %d file(s), %d byte(s) total", countResetStateOperations(dir), total)
			if len(statuses) > 0 {
				keys := make([]string, 0, len(statuses))
				for key := range statuses {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				parts := make([]string, 0, len(keys))
				for _, key := range keys {
					parts = append(parts, fmt.Sprintf("%s=%d", key, statuses[key]))
				}
				s.line("status: %s", strings.Join(parts, " "))
			}
			if unparseable > 0 {
				s.line("unparseable records: %d", unparseable)
			}
			return s
		},
		apply: func(r *resetStateRun) error {
			dir := r.app.targetPath(operationsDir)
			entries, err := os.ReadDir(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
					continue
				}
				if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return fmt.Errorf("remove operation record %s: %w", entry.Name(), err)
				}
			}
			return nil
		},
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("operations",
				`放弃"上次已成功的操作不再重跑"的保护。`,
				"所有记录为 success 的操作（厂商安装、固件、自定义命令、电源动作）都会在下一次 apply 中重新执行；其中包含非幂等操作。",
				"正在运行/被中断的记录（status=running）本来就会重跑，清除它们不改变行为。",
			)
		},
	}
}

func countResetStateOperations(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			count++
		}
	}
	return count
}

// ------------------------------------------------------------------ probe ---

func resetStateProbeTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{probeRecoveryFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var record resetStateProbeRecord
			present, note := r.readJSON(probeRecoveryFile, &record)
			s.present = present
			s.line("%s", r.pathLine(probeRecoveryFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("interface=%q mac=%s restore_down=%t", record.Interface, record.MAC, record.RestoreDown)
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(probeRecoveryFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("probe",
				`放弃"自动把探测网卡恢复原状"的保护。`,
				"该记录表示一次 RDMA 网关探测被中断，网卡可能仍处于探测临时状态（已被 ip link set up，但没有配置地址）。",
				"本命令不会把该网卡 down，也不会撤销任何已做的 ip link 操作。",
				"清除后 network / udev 阶段不再被拒绝（app.go:283-285），但网卡状态需要你自行确认。",
			)
		},
	}
}

// ---------------------------------------------------- network-transaction ---

func resetStateNetworkTransactionTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{networkTransactionFile, networkChangingSentinel, networkRestoreTodoFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			s.present = r.present(networkTransactionFile) || r.present(networkChangingSentinel) || r.present(networkRestoreTodoFile)
			for _, p := range []string{networkTransactionFile, networkChangingSentinel, networkRestoreTodoFile} {
				s.line("%s", r.pathLine(p))
			}
			var tx networkTransaction
			present, note := r.readJSON(networkTransactionFile, &tx)
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("phase=%q fingerprint=%s writes=%d retired=%d", tx.Phase, shortResetStateDigest(tx.Fingerprint), len(tx.Writes), len(tx.Retired))
			s.line("restore_files=%d (these are the scripts that will be written back unless --no-restore)", len(tx.RestoreFiles))
			paths := make([]string, 0, len(tx.RestoreFiles))
			for path := range tx.RestoreFiles {
				paths = append(paths, path)
			}
			sort.Strings(paths)
			for _, path := range paths {
				s.line("  will restore: %s", path)
			}
			return s
		},
		apply: func(r *resetStateRun) error {
			if r.opts.noRestore {
				if err := r.clearNetworkChangeMarkers(); err != nil {
					return err
				}
			} else if err := r.app.restoreSuspendedNetworkFiles(); err != nil {
				// Hard constraint: tx.RestoreFiles is the only copy of the
				// suspended scripts. Deleting the transaction here would destroy
				// it together with the pending-work record
				// restoreSuspendedNetworkFiles just wrote, so the run stops and
				// the target is reported as failed.
				return fmt.Errorf("restoring suspended network files failed; %s was kept so the restore can be retried: %w", networkTransactionFile, err)
			}
			if err := r.removePath(networkTransactionFile); err != nil {
				return fmt.Errorf("remove unfinished network transaction: %w", err)
			}
			return nil
		},
		warnings: func(r *resetStateRun) []string {
			lines := r.warnLines("network-transaction",
				`放弃"未完成的网络改动必须先恢复或续跑"的保护。`,
				"一次未完成的网络改动记录将被丢弃，下一次 apply 会按当前配置重新开始一次新的网络事务，不会续跑旧事务。",
				"本命令不会等待确认，打印完即执行。",
				`将被写回的只有"被挂起的 route replay 脚本"，来源是 tx.RestoreFiles（network_transaction.go:558-566 唯一写入点），范围仅限 /etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes、/etc/networkd-dispatcher/routable.d/config_rt_*.sh、/usr/local/sbin/kunlun-config_rt_*.sh（network_transaction.go:547-550）。`,
				"写回不会恢复已经被替换的持久化网络配置文件（/etc/netplan/*.yaml、ifcfg-*、route-*、rule-* 都不在写回范围），也不会写回 udev 规则（70-kunlun-management-net.rules、71-kunlun-rdma-net.rules）。",
				`写回不会动 live 寻址：不改 ip link / ip addr / ip route / ip rule，不 reload 网络后端，不恢复拓扑与 bond（network_restore.go:53-55）。`,
				"写回会无备份地覆盖这些路径当前的 exit 0 空壳（atomicWriteFile 不调用 copyToBackup），权限位固定 0755。",
				"/run/envinit-network-changing 标记会被删除，因此自动回滚脚本与下一次 apply 都不会再尝试恢复被挂起的文件。",
				"本命令不解除回滚定时器；若 envinit-network-rollback.timer 仍 armed，它会在到点时恢复改动前的配置（定时器由 rollback-timer target 独立处理）。",
				"若 network-transaction.json 已损坏，写回是 no-op（readNetworkTransactionFile 解析失败返回 nil），被挂起的脚本不会被恢复。",
			)
			if r.opts.noRestore {
				lines = append(lines, r.warnLines("network-transaction",
					`--no-restore：tx.RestoreFiles 不会写回，被挂起的 route replay 脚本将保持 "#!/bin/sh / exit 0" 空壳，RDMA 路由在重启或后端 reload 后不会被重新下发。`,
				)...)
			}
			return lines
		},
	}
}

// clearNetworkChangeMarkers removes the in-progress marker and the pending-work
// record without writing tx.RestoreFiles back. It is the --no-restore path.
func (r *resetStateRun) clearNetworkChangeMarkers() error {
	if err := r.removePath(networkChangingSentinel); err != nil {
		return fmt.Errorf("remove %s: %w", networkChangingSentinel, err)
	}
	if err := r.removePath(networkRestoreTodoFile); err != nil {
		return fmt.Errorf("remove %s: %w", networkRestoreTodoFile, err)
	}
	return nil
}

// ------------------------------------------------------ network-ownership ---

func resetStateNetworkOwnershipTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{networkManifestFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var manifest networkManifest
			present, note := r.readJSON(networkManifestFile, &manifest)
			s.present = present
			s.line("%s", r.pathLine(networkManifestFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("version=%d files=%d roles=%d runtime=%d", manifest.Version, len(manifest.Files), len(manifest.Roles), len(manifest.Runtime))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(networkManifestFile) },
		warnings: func(r *resetStateRun) []string {
			return []string{
				"DANGER: reset-state network-ownership —— 本命令不会等待确认，执行即生效。",
				"DANGER: 放弃\"envinit 知道自己写过哪些网络文件\"的保护，此操作不可逆（无备份、无 undo）。",
				resetStateAttentionLabel + " 删除归属清单后，envinit 此前写过的所有网络文件（/etc/netplan/00-kunlun-*、10-kunlun-*、ifcfg-*、route-*、rule-*、/usr/local/sbin/kunlun-config_rt_*.sh、/etc/networkd-dispatcher/routable.d/config_rt_*.sh、/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes）都会被当作外部内容。",
				resetStateAttentionLabel + " 下一次 apply 在 defaults.network_ownership=enforce 下会拒绝覆盖这些文件：network_transaction.go:256-258、:275-277、:300-302、:437-439、network_ownership.go:130-132。",
				resetStateAttentionLabel + " 已知缺口：network_topology.go:283 的 bond 归属检查与 :272 的物理端口占用检查都不受 network_ownership 开关门控，清除归属清单后仍可能拦住 apply，且无法用 warn 模式绕过。",
				resetStateAttentionLabel + " 本命令不删除、不备份、不还原这些网络文件本身；想先看清楚，请改用 --dry-run（本命令唯一的\"先看再做\"手段）。",
			}
		},
	}
}

// ------------------------------------------------------- network-deferred ---

func resetStateNetworkDeferredTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{networkDeferredFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var record deferredNetworkRecord
			present, note := r.readJSON(networkDeferredFile, &record)
			s.present = present
			s.line("%s", r.pathLine(networkDeferredFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("version=%d fingerprint=%s files=%d roles=%d runtime=%d completed_at=%s",
				record.Version, shortResetStateDigest(record.Fingerprint), len(record.Files), len(record.Roles), len(record.Runtime), record.CompletedAt)
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(networkDeferredFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("network-deferred",
				`放弃"认领已完成但等待重启生效的网络改动"的保护。`,
				"这些文件已经是最终内容，但运行时收敛要等重启；清除记录后下一次事务不会再认领它们，它们会被当作外部内容，风险与 network-ownership 相同（enforce 下会被拒）。",
				"本命令不删除、不还原这些文件。",
			)
		},
	}
}

// --------------------------------------------------------------- bindings ---

func resetStateBindingsTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{resetStateBindingsFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var state bindingState
			present, note := r.readJSON(resetStateBindingsFile, &state)
			s.present = present
			s.line("%s", r.pathLine(resetStateBindingsFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("version=%d configuration_sha256=%s bindings=%d", state.Version, shortResetStateDigest(state.Fingerprint), len(state.Bindings))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(resetStateBindingsFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("bindings",
				`放弃"复用运维已确认的物理网卡映射"的保护。`,
				"下一次 apply 必须重新执行交互式 NIC Binding Review；无人值守 / 无 TTY 的运行会因此失败（apply 要求 TTY）。",
				"本命令不改变任何网卡命名、MAC 绑定或 udev 规则。",
			)
		},
	}
}

// ------------------------------------------------------------ kernel-boot ---

func resetStateKernelBootTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{kernelBuildStateFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var state kernelBuildState
			present, note := r.readJSON(kernelBuildStateFile, &state)
			s.present = present
			s.line("%s", r.pathLine(kernelBuildStateFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("version=%d fingerprint=%s", state.Version, shortResetStateDigest(state.Fingerprint))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(kernelBuildStateFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("kernel-boot",
				`放弃"引导配置已生成、无需重复生成"的保护。`,
				"下一次 apply 的 kernel 阶段会重新执行 update-grub / grub2-mkconfig，即使 /etc/default/grub 未变。",
				"本命令不修改 /etc/default/grub，也不回退已生成的引导配置。",
			)
		},
	}
}

// ------------------------------------------------------ sysctl-transaction ---

func resetStateSysctlTransactionTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{sysctlTransactionFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var tx sysctlTransaction
			present, note := r.readJSON(sysctlTransactionFile, &tx)
			s.present = present
			s.line("%s", r.pathLine(sysctlTransactionFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("version=%d desired_digest=%s old.entries=%d next.entries=%d",
				tx.Version, shortResetStateDigest(tx.DesiredDigest), len(tx.Old.Entries), len(tx.Next.Entries))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(sysctlTransactionFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("sysctl-transaction",
				`放弃"sysctl 事务必须先完成或续跑"的保护。`,
				"/etc/sysctl.conf 保持当前内容，它可能既不是 tx.Before 也不是 tx.Content（半成品）。",
				"本命令不恢复任何运行时 sysctl 值，也不重写 /etc/sysctl.conf。",
				"sysctl-ownership.json 未被清除，被退役参数的原始运行时值仍然可恢复；若也要放弃那一层，请显式加上 sysctl-ownership。",
			)
		},
	}
}

// -------------------------------------------------------- sysctl-ownership ---

func resetStateSysctlOwnershipTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{sysctlOwnershipFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var ownership sysctlOwnership
			present, note := r.readJSON(sysctlOwnershipFile, &ownership)
			s.present = present
			s.line("%s", r.pathLine(sysctlOwnershipFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			withRuntime := 0
			for _, entry := range ownership.Entries {
				if strings.TrimSpace(entry.OriginalRuntime) != "" {
					withRuntime++
				}
			}
			s.line("version=%d entries=%d unowned=%d entries_with_original_runtime=%d",
				ownership.Version, len(ownership.Entries), len(ownership.Unowned), withRuntime)
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(sysctlOwnershipFile) },
		warnings: func(r *resetStateRun) []string {
			return []string{
				"DANGER: reset-state sysctl-ownership —— 本命令不会等待确认，执行即生效。",
				"DANGER: 放弃\"能恢复被退役 sysctl 参数原始运行时值\"的保护，此操作不可逆（无备份、无 undo）。",
				resetStateAttentionLabel + " 删除后无法再恢复被退役 sysctl 参数的原始运行时值：applyOwnedSysctl 的退役恢复循环（sysctl_ownership.go:239-278）依赖 old.OriginalRuntime，缺失时只能\"仅退役持久化条目\"（sysctl_ownership.go:260-263）。",
				resetStateAttentionLabel + " 缺失归属历史会走 legacyOwnershipMissing 分支（sysctl_ownership.go:108-129）：/etc/sysctl.conf 中已存在且与模板同名的 key 会被标记为 unowned 并保留，不会被 envinit 接管，也不会被退役。",
				resetStateAttentionLabel + " 本命令不恢复任何运行时 sysctl 值，也不重写 /etc/sysctl.conf；想先看清楚，请改用 --dry-run（本命令唯一的\"先看再做\"手段）。",
			}
		},
	}
}

// -------------------------------------------------------------- post-boot ---

func resetStatePostBootTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{resetStatePostBootFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			s.line("%s", r.pathLine(resetStatePostBootFile))
			raw, err := os.ReadFile(r.app.targetPath(resetStatePostBootFile))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return s
			case err != nil:
				s.present = true
				s.line("unreadable: %v", err)
				return s
			}
			s.present = true
			s.line("physical_fingerprint=%s", shortResetStateDigest(strings.TrimSpace(string(raw))))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(resetStatePostBootFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("post-boot",
				`放弃"物理指纹未变则不重启 post-boot 服务"的保护。`,
				"下一次 apply 的 post 阶段会判定 physicalChanged=true 并 systemctl restart kunlun-post-boot.service，即使脚本与硬件都没有变化。",
				"若机器已在承载业务，这是一次计划外的 tuning 服务重启。",
			)
		},
	}
}

// -------------------------------------------------------------------- mst ---

func resetStateMSTTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{mstSelectionFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			var selection mstSelection
			present, note := r.readJSON(mstSelectionFile, &selection)
			s.present = present
			s.line("%s", r.pathLine(mstSelectionFile))
			if note != "" {
				s.line("%s", note)
				return s
			}
			if !present {
				return s
			}
			s.line("schema_version=%d devices=%d rdma_interfaces=[%s]",
				selection.SchemaVersion, len(selection.Devices), strings.Join(selection.RDMAInterfaces, ","))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(mstSelectionFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("mst",
				`放弃"复用已校验的 MST mlxconfig 设备选择"的保护。`,
				"下一次 apply 的 mlxconfig 阶段会重新进入交互式 MST Device Review。",
				"该文件损坏/旧 schema 本身不是硬闸门（现状是打一行 ignore 提示后回退到交互确认）；清除它只是把这条回退路径变成必然。",
			)
		},
	}
}

// ---------------------------------------------------- selected-interfaces ---

func resetStateSelectedInterfacesTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{rdmaSelectedFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			s.line("%s", r.pathLine(rdmaSelectedFile))
			raw, err := os.ReadFile(r.app.targetPath(rdmaSelectedFile))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return s
			case err != nil:
				s.present = true
				s.line("unreadable: %v", err)
				return s
			}
			s.present = true
			s.line("interfaces=[%s]", strings.Join(strings.Fields(string(raw)), ","))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(rdmaSelectedFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("selected-interfaces",
				`放弃"rdma.service 知道该配置哪些 RDMA 接口"的保护。`,
				"/etc/rdma/rdma_conf/selected_interfaces 是指向本文件的兼容符号链接；删除本文件会让该链接悬空。",
				"在下一次 apply 重写本文件之前，rdma.service 可能不会配置预期的 RDMA 接口。",
				"本命令不删除该符号链接，也不重启 rdma.service。",
			)
		},
	}
}

// ---------------------------------------------------------- rollback-timer ---

func resetStateRollbackTimerTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			active, state := r.env.timerActive()
			s.present = active
			s.line("unit: %s.timer (state=%s)", networkRollbackUnit, state)
			return s
		},
		apply: func(r *resetStateRun) error { return r.env.stopTimer() },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("rollback-timer",
				`放弃"到点自动恢复改动前网络配置"的保护。`,
				"停止定时器后，当前（可能不完整的）网络配置将保留，不再自动回滚。",
				"本命令不恢复任何配置；/var/lib/envinit/network-rollback/ 快照保持原样，仍可手动 systemctl start envinit-network-rollback.service 恢复。",
			)
		},
	}
}

// ------------------------------------------------------- rollback-snapshot ---

func resetStateRollbackSnapshotTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{networkRollbackDirPath},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			dir := r.app.targetPath(networkRollbackDirPath)
			s.line("path: %s", dir)
			_, err := os.ReadDir(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return s
			}
			if err != nil {
				s.present = true
				s.line("unreadable: %v", err)
				return s
			}
			s.present = true
			s.line("snapshot.json=%t rollback.sh=%t", r.present(filepath.Join(networkRollbackDirPath, networkRollbackState)), r.present(filepath.Join(networkRollbackDirPath, networkRollbackScript)))
			s.line("captured file copies: %d", countResetStateRollbackCopies(dir))
			return s
		},
		apply: func(r *resetStateRun) error {
			if err := os.RemoveAll(r.app.targetPath(networkRollbackDirPath)); err != nil {
				return err
			}
			return nil
		},
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("rollback-snapshot",
				`放弃"自动回滚能力"的保护。`,
				"删除快照后失去自动回滚能力：snapshot.json 与 rollback.sh 都不再存在，即使重新 arm 定时器也无内容可恢复；systemctl start envinit-network-rollback.service 将失败或空跑。",
				"本命令不恢复任何网络配置；已生效的改动保持原样。",
			)
		},
	}
}

func countResetStateRollbackCopies(dir string) int {
	entries, err := os.ReadDir(filepath.Join(dir, "files"))
	if err != nil {
		return 0
	}
	return len(entries)
}

// ---------------------------------------------------------- network-worker ---

func resetStateNetworkWorkerTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{networkWorkerRequest, networkWorkerResult, networkWorkerLog},
		precheck: func(r *resetStateRun) error {
			alive, state := r.env.workerAlive()
			if alive {
				return fmt.Errorf("unit %s is %s; refusing to clear its request/result files while it is running (stop it first)", networkWorkerUnit, state)
			}
			return nil
		},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			for _, p := range []string{networkWorkerRequest, networkWorkerResult, networkWorkerLog} {
				s.line("%s", r.pathLine(p))
				if r.present(p) {
					s.present = true
				}
			}
			alive, state := r.env.workerAlive()
			s.line("unit: %s (state=%s alive=%t)", networkWorkerUnit, state, alive)
			return s
		},
		apply: func(r *resetStateRun) error {
			for _, p := range []string{networkWorkerRequest, networkWorkerResult, networkWorkerLog} {
				if err := r.removePath(p); err != nil {
					return err
				}
			}
			return nil
		},
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("network-worker",
				`放弃"前台与后台 worker 状态一致"的保护。`,
				"若 unit 仍在运行，清除其请求/结果文件会让正在跑的 worker 与本次运行状态不一致；前台会一直等到超时。",
				"本命令不会 stop / kill envinit-network-apply；unit 仍在运行时本 target 直接失败（退出码 4），其余 target 照常执行。",
				"network-worker.log 是排障依据，删除后无法回溯上一次失败原因。",
			)
		},
	}
}

// ------------------------------------------------------------- tmp-journal ---

func resetStateTmpJournalTarget() resetStateTarget {
	return resetStateTarget{
		paths: []string{tempJournalFile},
		plan: func(r *resetStateRun) resetStateSummary {
			s := resetStateSummary{}
			s.line("%s", r.pathLine(tempJournalFile))
			raw, err := os.ReadFile(r.app.targetPath(tempJournalFile))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return s
			case err != nil:
				s.present = true
				s.line("unreadable: %v", err)
				return s
			}
			s.present = true
			paths := map[string]bool{}
			for _, line := range strings.Split(string(raw), "\n") {
				_, path, found := strings.Cut(line, "\t")
				if !found {
					continue
				}
				if path = strings.TrimSpace(path); path != "" {
					paths[path] = true
				}
			}
			s.line("journal entries: %d distinct artifact path(s); these artifacts are NOT removed by this target", len(paths))
			return s
		},
		apply: func(r *resetStateRun) error { return r.removePath(tempJournalFile) },
		warnings: func(r *resetStateRun) []string {
			return r.warnLines("tmp-journal",
				`放弃"下次启动清扫被中断运行遗留临时产物"的保护。`,
				"下一次 apply 不会再清扫被中断运行遗留的临时产物（.envinit-atomic-*、.envinit-move-*、.envinit-dir-*、.envinit-backup-*、.envinit-old-*、.apply-progress-*），它们会留在 /etc、/usr/local/sbin 等系统目录。",
				"本命令只删除日志文件本身，不删除这些临时产物（清扫是 sweepTempArtifacts 的职责，它有只删匹配前缀、跳过存活进程的安全判定）。",
			)
		},
	}
}
