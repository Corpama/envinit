# `env_init status` 只读状态诊断子命令 — 设计方案

> 状态：**已实现**。实现见 `internal/status/`（含测试）与 `cmd/envinit/main.go` 中的 status 接线；落地细节、与本文的偏离、以及仍需在 `main.go` 中落地的改动见 **§12 落地记录**。
>
> 最近核对：2026-12-17，基于 v0.4.12.0（main：6af41f6）+ 工作区未提交改动。
> 文中所有 `file:line` 均已对照上述工作区状态逐条 read 核对；`internal/runner/` 与 `internal/spec/` 下有 12 个未提交修改文件，落地前请重新核对行号。
> **`cmd/envinit/main.go` 的行号尤其需要重新核对**：删除 `--abandon-network-change` 之后，本文所有 `main.go:NNN` 引用都会整体前移。

---

## 1. 背景

### 1.1 问题：闸门分散，且大部分没有对应的清除参数

`envinit apply` 为了支持"失败后重跑"和"中断后续跑"，引入了大量持久化状态来记录步骤与结果、校验进度与操作。这些状态同时也是**闸门**：当记录与当前配置不一致、记录本身损坏、或上次改动没走完时，apply 会被硬拦住。

问题在于：

1. **闸门分散在二十来处**（下文 §5 有完整清单），横跨 `internal/runner/` 下十几个文件；
2. **报错文案分散在各个实现文件里**，运维被拦住时只看到一句 `error: ...`，不知道是哪一个状态在拦；
3. **绝大多数闸门根本没有对应的清除参数**。`plan`/`apply` 只有两个恢复类参数（均定义在共用的 `newRunFlagSet`）：
   - `--restart`
   - `--rerun-recorded`

   > 落地变更：原本的第三个恢复类参数 `--abandon-network-change` 已删除，其能力并入 `env_init reset-state network-transaction`，见 §12。

   这两个参数只能覆盖少数几种情况；其余闸门只能靠运维**手工 `rm`**，而运维并不知道该删哪个文件、删了会不会破坏别的记录。

这就是"pipeline 卡死感"的主要来源：**被拦住时既看不见全貌，也不知道出口在哪。**

### 1.2 目标

新增一个**纯只读**诊断子命令 `env_init status`，把这件事变成一眼可见。

用户对 `status` 的原始要求（逐字）：

> "列出 9 个状态文件，逐个给出：是否存在、记录的指纹 vs 当前配置指纹、是否构成阻塞、清除它的确切参数。全程不改任何东西。"

`status` 的职责边界：**只报告，不修复**。它不删除任何东西，不提示"要不要清除"，不做交互（见 §10）。

### 1.3 原口径"9 个状态文件"与实际清单的差异

用户原话是"9 个状态文件"。**"9" 是前期口头分析时粗算的概数**（当时只数了会硬拦 apply 的主要状态文件），用户是把这句话原样引用回来的；**它不是任何文档或代码里的规格**，仓库中确实没有写明这个数字的来源。

核查代码后，与 apply 恢复/门控相关的持久化状态实际是 **20 个条目、约 24 个具体路径**，其中包括 2 个 flock 锁、1 个 `/run` 哨兵、2 个 systemd unit、1 个状态目录、1 个日志文件。**实际清单远多于 9**，本文一律以 §4 的实际清单为准。

概数容易漏掉的类别：

| 容易被漏掉的类别 | 具体条目 |
| --- | --- |
| flock 锁（不是"文件内容"，但同样是闸门） | `/var/lib/envinit/apply.lock`、`/run/lock/envinit-routes.lock` |
| `/run` 下的哨兵 | `/run/envinit-network-changing` |
| 非 JSON 的摘要/文本状态 | `post-boot-physical.sha256`、`selected_interfaces`、`tmp-journal` |
| 目录型状态 | `/var/lib/envinit/operations/`、`/var/lib/envinit/network-rollback/` |
| systemd unit | `envinit-network-rollback`（`.timer`/`.service`）、`envinit-network-apply` |
| network worker 的三个文件 | `network-worker.json`、`network-worker-result.json`、`network-worker.log` |
| 容易遗忘的两个 JSON | `kernel-boot-config.json`、`mst-devices.json` |

---

## 2. 命令形态

### 2.1 建议的参数

```
env_init status [flags]

  --inventory string   Path to the inventory file (.csv/.tsv/.txt/.xlsx)
  --bundle string      Path to the offline installation bundle JSON
  --host string        hostname/mgmt_ip from the inventory; auto-detect when omitted
  --sheet string       Worksheet name for .xlsx inventories
  --json               Emit a machine-readable JSON document instead of text
```

**不提供** `--stages`（status 不执行任何 stage）、**不提供** `--restart` / `--rerun-recorded`（status 只读）、**不提供** `--plain`（status 没有交互式预览需要关闭，见 §11）。

### 2.2 为什么需要 `--inventory` 与 `--bundle`

阻塞判定里有一大类依赖"记录的指纹 vs 当前配置指纹"：

- `apply-progress.json` 的 `configuration_sha256`（`internal/runner/apply_progress.go:27`）
- `network-transaction.json` 的 `fingerprint`（`internal/runner/network_transaction.go:25`）
- `nic-bindings.json` 的 `configuration_sha256`（`internal/runner/binding_state.go:13`）
- `network-deferred.json` 的 `fingerprint`（`internal/runner/network_restore.go:31`）

这些指纹都由 `applyConfigurationFingerprint()`（`internal/runner/apply_progress.go:232-253`）算出，而它需要 `a.Bundle` 与 `a.Machine` / `a.applySourceRecord`：

```go
// apply_progress.go:232-253
func (a *App) applyConfigurationFingerprint() (string, error) {
	var source any = a.Machine
	if a.hasApplySourceRecord {
		source = a.applySourceRecord
	}
	applyBundle := a.Bundle
	applyBundle.Check = spec.CheckConfig{}
	applyBundle.ApplyTimeouts = spec.ApplyTimeouts{}
	applyBundle.StageChecks = nil
	payload := struct {
		Bundle any `json:"bundle"`
		Source any `json:"inventory_record"`
	}{Bundle: applyBundle, Source: source}
	data, err := json.Marshal(payload)
	...
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
```

没有 inventory 与 bundle 就**无法重算当前配置指纹**，也就无法判定"指纹是否一致"。

### 2.3 不给 `--inventory` / `--bundle` 时如何降级

status 必须在没有配置的情况下也能跑（这正是"机器被拦住、配置不在手边"的常见场景）。降级规则：

| 字段 | 有 inventory+bundle | 无 inventory / bundle |
| --- | --- | --- |
| 是否存在 | `exists: true/false` | `exists: true/false`（只 `stat`） |
| 关键字段摘要 | 解析 JSON / 文本后摘要 | 同左（不依赖配置） |
| 指纹是否与当前配置一致 | `match` / `mismatch` | **`unknown`** |
| 是否构成阻塞 | `yes` / `no` | 仅**不依赖配置**的闸门可判 `yes`/`no`（例如 JSON 损坏、未知 phase、哨兵存在、锁被占）；依赖配置的闸门一律 **`unknown`** |
| 清除命令 | 具体命令 | 具体命令（清除命令本身不依赖配置，除了需要补全 `--inventory`/`--bundle`） |

**明确要求**：降级模式下不得把"无法判定"渲染成"不阻塞"。文本输出必须显式打印 `unknown` 与原因（例如 `unknown: --inventory/--bundle not given, cannot recompute the current configuration fingerprint`）。

### 2.4 `--host` 与 `--sheet`

- `--host`：语义与 apply 一致。`matchMachine()`（`internal/runner/machine_match.go:15-69`）在未指定 host 时依次按 hostname / 本机 IPv4 / 本机 MAC 匹配，**匹配失败会返回错误**（`machine_match.go:68`）。status 必须把这种情况报告为"无法确定目标机器"，而不是崩溃。
- `--sheet`：仅 `.xlsx` inventory 需要，语义与 apply 一致。

### 2.5 权限与 TTY

- status **不要求 root**：读不到的状态文件（`/var/lib/envinit` 目录为 `0700`，状态文件为 `0600`）逐项标 `readable: false` + `read_error`，而不是整体失败。
- status **不要求 TTY**。apply 走 `requireApplyTTY()`（`internal/runner/app.go:261-268`），status 绝不能调用它。

---

## 3. 只读保证

`status` **绝不做**下列任何一件事：

| 类别 | 禁止项 | 理由 |
| --- | --- | --- |
| 文件系统 | 不创建、不写入、不删除、不 `rename`、不 `chmod` 任何路径（包括 `/var/lib/envinit` 下的临时文件） | 用户要求"全程不改任何东西" |
| 锁 | **不获取任何 flock**（既不 `LOCK_EX` 也不 `LOCK_SH`） | 取锁会与正在运行的 apply 互相干扰；持有者信息从文件内容读 |
| systemd | 不 `systemctl start/stop/restart/enable/disable/daemon-reload/reset-failed`；**只允许** `systemctl is-active`、`systemctl status`、`systemctl list-timers` 这类只读调用 | 停 timer 属于 `reset-state` 的职责 |
| 网卡探测 | 不调用 `ensureAutoManagementInterfaces()`（`internal/runner/nic_binding.go:96`）、`discoverNetDevices()`（`nic_binding.go:764`）、`probeNICBindings()`、`netDeviceByMAC()`（`nic_binding.go:634`） | 见 §8.1 |
| 交互 | 不打开 `/dev/tty`，不启动任何 bubbletea TUI（`selectManagementNICs`，`internal/runner/management_selection.go:13-38`；`confirmInterfaceBindings`；`confirmAction`，`internal/runner/post_stage.go:462`） | status 必须在非交互环境（CI、cron、SSH 无 TTY）下可用 |
| 网络/运行时 | 不执行 `ip link set`、`ip address add`、`sysctl -w`、`netplan apply`、`nmcli`、`ethtool -i`（`interfacePCI` 在非 DryRun 下会 fallback 到 `ethtool -i`，`internal/runner/mst_config.go:837-851`）、`udevadm control --reload-rules` | 只读诊断不得改变运行时状态 |
| 副作用入口 | 不调用 `App.Apply()`（`app.go:157`）、`runStage()`（`app.go:281`）、`runSelectedStages()`（`app.go:239`）、`recoverInterruptedProbe()`（`app.go:195`）、`recoverInterruptedNetworkChange()`（`app.go:205`）、`abandonNetworkChange()`（`network_restore.go:118`）、`sweepTempArtifacts()`（`temp_journal.go:93`）、`enableTempJournal()`（`temp_journal.go:41`） | 这些函数全部带写入/删除副作用 |
| 外部副作用 | 不发探测包、不重启服务、不触发 udev 事件 | — |

**特别提示（实现必须遵守）**：`sweepTempArtifacts()` 会 `os.RemoveAll` 临时产物并删除 `tmp-journal`（`temp_journal.go:114-116`）；`recoverInterruptedProbe()` 会 `ip link set ... down` 并 `os.Remove` `rdma-probe.json`（`probe_recovery_linux.go:70-77`）；`recoverInterruptedNetworkChange()` 会重写被挂起的 route 脚本并删除哨兵（`network_restore.go:56-88`）。这三者都是"看起来像诊断、实际会改机器"的函数，status 一律不得调用。

---

## 4. 状态项清单

### 4.1 与 `reset-state` 共享的 target 命名

下表 target 名称与 [envinit-reset-state-design.md](envinit-reset-state-design.md) **严格一致**（该文档由另一条 lane 同时编写，本文只做链接，不创建它）。

| target | 覆盖路径 | 是否闸门 |
| --- | --- | --- |
| `progress` | `/var/lib/envinit/apply-progress.json` | 是 |
| `operations` | `/var/lib/envinit/operations/*.json` | 是 |
| `probe` | `/var/lib/envinit/rdma-probe.json` | 是 |
| `network-transaction` | `/var/lib/envinit/network-transaction.json` + `/run/envinit-network-changing` + `/var/lib/envinit/network-restore-todo.json` | 是 |
| `network-ownership` | `/var/lib/envinit/network-files.json` | 是 |
| `network-deferred` | `/var/lib/envinit/network-deferred.json` | 否（信息/归属来源） |
| `bindings` | `/var/lib/envinit/nic-bindings.json` | 间接（强制重新人工确认） |
| `kernel-boot` | `/var/lib/envinit/kernel-boot-config.json` | 是（仅 JSON 损坏时） |
| `sysctl-transaction` | `/var/lib/envinit/sysctl-transaction.json` | 是 |
| `sysctl-ownership` | `/var/lib/envinit/sysctl-ownership.json` | 是（仅版本不支持/外部改动时） |
| `post-boot` | `/var/lib/envinit/post-boot-physical.sha256` | 否 |
| `mst` | `/var/lib/envinit/mst-devices.json` | 是 |
| `selected-interfaces` | `/var/lib/envinit/selected_interfaces` | 否 |
| `rollback-timer` | systemd unit `envinit-network-rollback.timer`（动作：停 timer） | 间接（N 秒后静默回滚） |
| `rollback-snapshot` | `/var/lib/envinit/network-rollback/`（`snapshot.json`、`rollback.sh`、`files/`） | 否 |
| `network-worker` | `/var/lib/envinit/network-worker.json`、`network-worker-result.json`、`network-worker.log` + unit `envinit-network-apply` | 是 |
| `tmp-journal` | `/var/lib/envinit/tmp-journal` | 否 |
| **（无 target）** | `/var/lib/envinit/apply.lock` | 是，但 **不是** reset-state 的 target |
| **（无 target）** | `/run/lock/envinit-routes.lock` | 是，但 **不是** reset-state 的 target（见 §11） |

> **本表只覆盖"文件型闸门"。** 表中每一行都对应一个可删的记录文件或一个可停的定时器，因此 `reset-state` 能处理。
> **现场型闸门（§4.3 的 12 条）不在本表内，也无法进入本表**：它们拦的是"外部已经建好的 bond / 已被占用的接口名 / 被外部改动的 sysctl 键"这类现场状态，`reset-state` 只能删记录、停定时器，**清不掉现场**。这类闸门的出口是人工处理现场。
> 一句话：**文件型闸门可用 `reset-state` 清除；现场型闸门（§4.3）不可。**

### 4.2 逐项说明

> 说明："清除命令"一栏写 `env_init apply ...` 的，都是**必须走 apply** 的参数；两个恢复类参数在 `plan` 下全部无效（`--restart` 被显式拒绝；`--rerun-recorded` 被静默忽略，均为 `!dryRun && ...`）。
>
> 写"**当前无参数，需手动 rm**"的，指的是 **apply 侧没有参数**；落地后这些缺口由 `env_init reset-state <target>` 补齐，见 §12。

---

#### (1) `/var/lib/envinit/apply.lock` — 主机锁

- **target**：无（flock 不可删，**不是** reset-state 的 target）
- **用途**：`apply` 的主机级互斥锁（`internal/runner/app.go:171-186`）。描述符持有锁，进程崩溃自动释放，**删除文件不能解决占用**（`internal/runner/execution_lock.go:21`）。
- **关键字段**：文件内 JSON `executionLockHolder`（`execution_lock.go:14-19`）：`pid`、`started_at`、`version`、`stage`。`updateLockHolderStage()`（`execution_lock.go:70-85`）在每个 stage 开始时更新 `stage`。
- **阻塞判定**：`flock(LOCK_EX|LOCK_NB)` 失败 → `EWOULDBLOCK`/`EAGAIN`（`execution_lock.go:34-38`）。
- **原始报错**：`another envinit operation holds %s%s`（`execution_lock.go:37`），其中 `%s` 追加 `describeLockHolder()` 的 ` (holder pid=%d stage=%s since=%s version=%s)`（`execution_lock.go:100-101`）。另有 `cannot lock %s; the filesystem may not support flock: %w`（`execution_lock.go:39`）。
- **清除命令**：**无参数**。只能等持有进程结束（`kill` 持有者 pid 是运维决策，status 只报告 pid/stage/since/version，不建议也不执行）。

#### (2) `/run/lock/envinit-routes.lock` — 路由锁

- **target**：无（见 §11）
- **用途**：网络拓扑退役/恢复期间的第二把 flock（`internal/runner/network_topology.go:298`、`network_topology.go:592`）；渲染出的 route 脚本也会自行 `flock -x` 同一路径（`internal/runner/render_config.go:305`）。
- **关键字段**：**无**。`acquireExecutionLock()` 传入空 holder（`execution_lock.go:22-24`），不写任何 JSON。
- **阻塞判定**：同 (1)。
- **原始报错**：同 (1)，但 `describeLockHolder()` 返回空串（`execution_lock.go:93-95`），因此**报错里没有任何持有者信息**。
- **清除命令**：**无参数**。status 只能报告"被占用/空闲"。

#### (3) `/var/lib/envinit/apply-progress.json` — stage 级进度

- **target**：`progress`
- **用途**：记录全流程 apply 的已完成 stage，供续跑跳过（`internal/runner/apply_progress.go:20`）。
- **关键字段**：`applyProgress`（`apply_progress.go:24-34`）：`version`、`host_id`、`configuration_sha256`、`resolved_nics`、`completed_stages`、`current_stage`、`status`、`last_error`、`updated_at`。
- **指纹算法**：`applyConfigurationFingerprint()` 的**原样 App 变体**（`apply_progress.go:37`）。见 §8.2。
- **阻塞判定**：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| JSON 解析失败 | `apply_progress.go:124-126` | **硬报错** |
| `version`/`host_id`/`configuration_sha256` 不符 | `apply_progress.go:127-130` | **不报错**，静默丢弃进度，从 software 重来 |
| `resolved_nics` 与当前不同 | `apply_progress.go:131-142` | **不报错**，静默丢弃进度 |

- **原始报错**：
  - `parse apply progress %s: %w; use --restart to discard it`（`apply_progress.go:125`）
  - 日志：`ignore saved apply progress because the version, host, or resolved configuration changed; start from software`（`apply_progress.go:128`）
  - 日志：`ignore saved apply progress because the resolved physical NIC mapping changed; start from software`（`apply_progress.go:139`）
- **清除命令**：`env_init apply --inventory <inv> --bundle <bdl> --restart`
  - 约束：`--restart` 只能与 `--stages all` 一起用（`cmd/envinit/main.go:547-548`），且 `plan` 不支持（`main.go:550-551`）。`--restart` 同时清空 operations（`apply_progress.go:41-49`）。
  - 注意：`--restart` 只在 `runStagesWithProgress()` 内生效，而该函数只在 `a.ResumeApply && !a.DryRun && a.Stages["all"]` 时被调用（`app.go:240-242`）。显式 `--stages xxx` 的 apply **既不读也不写** progress。
- **status 限制**：`resolved_nics` 的比较需要 `a.fingerprintNICs()`（`apply_progress.go:275-296`），它会调用 `a.discoverNetDevices()`（`apply_progress.go:284`）。status **不得**调用，因此 `resolved_nics` 一项标 `unknown`（原因：不探测网卡）。

#### (4) `/var/lib/envinit/operations/*.json` — 操作级记录

- **target**：`operations`
- **用途**：记录单个非幂等操作上次是成功/失败/中断，决定本次跳过还是重跑（`internal/runner/operation_state.go:16`）。
- **关键字段**：`operationState`（`operation_state.go:31-43`）：`version`、`id`、`fingerprint`、`input`、`completion_check`、`status`、`verification`、`updated_at`、`error`、`attempts`、`first_success_at`。
- **文件名**：`operationStatePath(id)` = `sha256(操作 ID)` 的 hex（`operation_state.go:75-78`）。**从文件名反推不出操作名**，只能读文件里的 `id` 字段。
- **指纹**：`fingerprint` 字段在 `operation_state.go:154` 写入（`op.Input` 的 JSON 的 sha256），但**全仓库从不读取**（已核对：`grep -n "\.Fingerprint" internal/runner/*.go` 只命中 `binding_state.go:32`、`network_restore.go:137`、`network_transaction.go:202`、`stage_kernel.go:59`，均非 operation 记录）。详见 [operation-record-fingerprint-bugfix.md](operation-record-fingerprint-bugfix.md)。
- **阻塞判定**：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| JSON 解析失败 | `operation_state.go:89-91` | **硬报错** |
| `version != 1` 或 `id` 与文件名对应的 ID 不符 | `operation_state.go:92-94` | **硬报错** |
| `status` 归一为 success | `operation_state.go:120-134` | 跳过（不是阻塞，但会让 apply "什么都没做"） |

  `outcome()` 归一化（`operation_state.go:47-58`）：`success`/`verified`/`unverified` → success；`failed`/`unknown` → failed；`running` → interrupted；其他 → unknown（unknown 会重跑，不阻塞）。
- **原始报错**：
  - `operation %s has unreadable state: %w`（`operation_state.go:90`）
  - `operation %s state identity mismatch in %s`（`operation_state.go:93`）
  - 跳过日志：`operation %s already succeeded in an earlier run; skipping`（`operation_state.go:126`）+ `to run it again: add --rerun-recorded, or delete %s and rerun`（`operation_state.go:130`）
- **清除命令**：
  - 整体清空：`env_init apply --inventory <inv> --bundle <bdl> --restart`（`clearOperationStates()`，`operation_state.go:205-228`）
  - 单条重跑（仅对 success 记录有效）：`env_init apply ... --rerun-recorded`（`operation_state.go:123`）
  - **损坏 / identity mismatch：无参数**，只能手动 `rm /var/lib/envinit/operations/<sha256>.json`（apply 自己的提示也只给了"delete ... and rerun"，`operation_state.go:130`）

#### (5) `/var/lib/envinit/network-transaction.json` — 网络事务日志

- **target**：`network-transaction`
- **用途**：网络改动的预写日志，记录旧归属、待写文件、已退役对象、拓扑与动作（`internal/runner/network_transaction.go:17`）。
- **关键字段**：`networkTransaction`（`network_transaction.go:23-41`）：`version`、`fingerprint`、`phase`（`prepared`/`retired`/`files-written`/`awaiting-runtime`）、`old`、`next`、`writes`、`retired`、`adopted`、`topology`、`planned_files`、`restore_files`、`actions`。
- **指纹算法**：`beginNetworkTransaction()` 先 `copyApp := *a` 并置 `copyApp.Bundle.Defaults.ApplyNetworkImmediately = nil`，**再**调 `applyConfigurationFingerprint()`（`network_transaction.go:189-195`）。**与 progress 的指纹不是同一个输入**，见 §8.2。
- **阻塞判定**：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| JSON 解析失败 | `network_transaction.go:199-201` | **硬报错**，无参数 |
| `version != 1` 或 `fingerprint` 不符 | `network_transaction.go:202-204` | **硬报错** |
| `phase` 未知 | `network_transaction.go:231-235`（`default` 分支，错误在 `:234`） | **硬报错**，无参数 |
| 旧归属文件被外部改动 | `network_transaction.go:243-261`（enforce 分支在 `:256-258`） | `network_ownership=enforce` 时**硬报错**；`warn` 时备份后接管 |
| 待写文件被外部改动 | `network_transaction.go:262-280`（enforce 分支在 `:275-277`） | 同上 |
| 目标路径已被未知内容占用 | `network_transaction.go:297-304`（错误在 `:301`）、`network_transaction.go:436-441`（错误在 `:438`） | enforce 时**硬报错** |
| 归属路径不在白名单 | `network_transaction.go:244-246`、`:263-265` | **硬报错**，无参数 |
| 旧 manifest 版本不支持 | `network_transaction.go:214-216` | **硬报错**，无参数 |
| `awaiting-runtime` + `apply_network_immediately` | `network_transaction.go:239-241` | 不阻塞，phase 回落为 `prepared` |

- **原始报错**（逐条）：
  - `read network transaction: %w`（`:200`）
  - `unfinished network transaction has a different configuration; resume its original inventory/bundle before changing targets (%s)`（`:203`）
  - `unknown network transaction phase %q`（`:234`）
  - `network file %s has external edits; review before changing network`（`:257`）
  - `pending network file %s has external edits`（`:276`）
  - `network target %s exists without ownership; review before replacement`（`:301` 与 `:438`）
  - `invalid network ownership path %s`（`:245`）、`invalid pending network path %s`（`:264`）
  - `unsupported network manifest version %d`（`:215`）
- **清除命令**：
  - 指纹不符 / 整体放弃：`env_init reset-state network-transaction`（默认先把 `tx.RestoreFiles` 写回磁盘，`--no-restore` 关闭；写回失败时**保留** `network-transaction.json` 并返回 4，因此不会留下"记录没了但被挂起的脚本也没恢复"的状态）
  - **JSON 损坏 / 未知 phase / 路径不在白名单 / manifest 版本不支持**：apply 侧**无参数**。`env_init reset-state network-transaction` 可以清除，但 `--dry-run` 只列出将删除的路径与将写回的 `tx.RestoreFiles`，不会替你判断这份记录是否该留。

#### (6) `/var/lib/envinit/network-files.json` — 网络文件归属清单

- **target**：`network-ownership`
- **用途**：记录 envinit 拥有的网络文件及其内容摘要、角色与运行时路由对象（`network_transaction.go:18`；结构 `networkManifest`，`internal/runner/network_ownership.go:16-22`）。
- **关键字段**：`version`（1 或 2）、`files`（path → sha256）、`roles`（path → `mgmt`/`rdma`）、`runtime`（owned route objects）、`topology`。
- **阻塞判定**（`reconcileNetworkFiles()`，`network_ownership.go:36-178`）：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| JSON 解析失败 | `network_ownership.go:43-45` | **硬报错**，无参数 |
| `version` 不是 1 或 2 | `network_ownership.go:46-48`（错误在 `:47`） | **硬报错**，无参数 |
| 归属路径不在白名单 | `network_ownership.go:105-107` | **硬报错**，无参数 |
| 角色缺失 | `network_ownership.go:118-120` | **硬报错**，无参数 |
| 陈旧文件被外部改动 | `network_ownership.go:129-134`（enforce 错误在 `:131`） | enforce 时**硬报错**；warn 时备份后退役 |

- **原始报错**：`stale network file %s has external edits; review before network reload`（`:131`）、`invalid owned network path %s`（`:106`）、`missing ownership role for %s`（`:119`）、`unsupported network ownership manifest version %d`（`:47`）。
- **清除命令**：apply 侧**无参数**。`env_init reset-state network-ownership` 只删 `network-files.json`；它与 `network-transaction` 是两个独立 target，需要分别清除。
- **status 注意**：`reconcileNetworkFiles()` 会 `moveToBackup()`（`network_ownership.go:141`），**status 不得调用**，只能复用其"读取 + 比较"部分。

#### (7) `/var/lib/envinit/network-deferred.json` — 延后生效记录

- **target**：`network-deferred`
- **用途**：标记一次**已完成**的延后网络改动（文件已最终化，运行时收敛等重启），并保留这些文件的归属（`internal/runner/network_restore.go:17`；结构 `deferredNetworkRecord`，`network_restore.go:29-36`）。
- **关键字段**：`version`、`fingerprint`、`completed_at`、`files`、`roles`、`runtime`。
- **指纹算法**：直接继承 `tx.Fingerprint`，即 §8.2 的 **network-tx 变体**（`network_restore.go:137`）。
- **阻塞判定**：**不阻塞**。`adoptDeferredNetworkRecord()`（`network_restore.go:160-192`）在读取失败时只打日志（`:167`），版本不是 1 时直接返回（`:170-172`）。
- **原始报错**：无（仅日志 `ignore unreadable deferred network record %s: %v`，`network_restore.go:167`）。
- **清除命令**：**当前无参数，需手动 rm**。删掉它会让下一次 apply 失去对这些文件的归属（`adoptDeferredNetworkRecord` 不再把它们并入 `tx.Old.Files`），从而把 envinit 自己写的文件误判为外部内容。**status 应就这一点给出明确警告。**

#### (8) `/var/lib/envinit/network-restore-todo.json` — 未完成的恢复待办

- **target**：`network-transaction`
- **用途**：自动恢复没走完时，记录需要人工处理的项目（`network_restore.go:16`；结构 `networkRestoreTodo`，`network_restore.go:20-25`）。
- **关键字段**：`version`、`updated_at`、`reason`、`pending`（`"path: error"` 字符串数组）。
- **阻塞判定**：`recoverInterruptedNetworkChange()`（`network_restore.go:99-114`）在任何 stage 之前运行；哨兵或本文件存在即触发恢复，恢复失败 → 包装 `ErrManualIntervention`（`network_restore.go:109-111`）→ 退出码 4（`cmd/envinit/main.go:59`）。
- **原始报错**：`restore incomplete; these items need manual inspection: %s (recorded in %s)`（`network_restore.go:82`），外层包 `ErrManualIntervention`（`network_restore.go:110`）。
- **清除命令**：
  - `env_init reset-state network-transaction`（本文件与 `network-transaction.json`、`/run/envinit-network-changing` 同属该 target，一次清除三个；默认先跑 `restoreSuspendedNetworkFiles()`，失败时保留记录并返回 4）
  - **恢复失败时**：先人工修复 `pending` 里列出的路径，再执行上面的命令；直接 `rm` 会绕过被挂起 route 脚本的恢复
- **status 注意**：`rollback.sh` 在自动回滚失败时也会写这个文件（`internal/runner/network_rollback.go:274-278`）。

#### (9) `/run/envinit-network-changing` — 改网哨兵

- **target**：`network-transaction`
- **用途**：标记"正在改网"，让 route replay 脚本与外部组件知道当前不应重放路由（`network_restore.go:15`；写入点 `network_transaction.go:529`）。
- **关键字段**：无结构，内容为固定文本 `network apply\n`。
- **阻塞判定**：存在即触发 `recoverInterruptedNetworkChange()`（`network_restore.go:103-107`），恢复失败 → exit 4。
- **原始报错**：同 (8)。
- **清除命令**：
  - `env_init reset-state network-transaction`（与 (8) 同属一个 target）
  - 自动回滚脚本也会 `rm -f` 它（`network_rollback.go:203`）
  - **无独立参数**；手动 `rm` 是最后手段（会绕过被挂起 route 脚本的恢复）

#### (10) `/var/lib/envinit/rdma-probe.json` — 被打断的 RDMA 探测

- **target**：`probe`
- **用途**：记录"仅为了网关探测而被临时拉起的网卡"，以便下次运行时撤销（`internal/runner/probe_existing.go:11`；结构 `probeRecovery`，`internal/runner/probe_recovery_linux.go:18-23`）。
- **关键字段**：`version`、`interface`、`mac`、`restore_down`。
- **阻塞判定**：`recoverInterruptedProbe()`（`probe_recovery_linux.go:25-78`）在 apply 启动时运行；失败只置 `a.probeBlocked`（`app.go:195-199`），**只有 `network` 与 `udev` stage 被拒**（`stageNeedsProbedNIC()`，`app.go:272-279`；拒绝点在 `app.go:283-285`）。

| 情形 | 位置 |
| --- | --- |
| JSON 解析失败 | `probe_recovery_linux.go:35-37` |
| `version != 1` 或 `interface`/`mac` 为空 | `probe_recovery_linux.go:38-40` |
| 网卡不存在 | `probe_recovery_linux.go:41-44` |
| MAC 不匹配 | `probe_recovery_linux.go:45-47` |
| 网卡已被外部接管（有 master） | `probe_recovery_linux.go:59-62` |
| 网卡新增了非 link-local 地址 | `probe_recovery_linux.go:63-68` |

- **原始报错**：`%w: invalid RDMA probe recovery state %s: %w`（`:36`）、`%w: invalid RDMA probe recovery identity in %s`（`:39`）、`%w: cannot recover probe interface %s: %w`（`:43`）、`%w: probe recovery MAC mismatch for %s`（`:46`）、`%w: %s changed after interrupted probe; refusing to bring it down`（`:61`）、`%w: %s gained address %s after interrupted probe; refusing to bring it down`（`:66`）。
  stage 拒绝文案：`%w: stage %s needs the NIC left behind by an interrupted RDMA probe (%v); fix the interface and delete %s, or rerun with stages that do not touch RDMA NICs`（`app.go:284`）。
- **清除命令**：**无参数**。apply 自己的提示就是"fix the interface and delete `<path>`"（`app.go:284`；启动时也提示 `app.go:198`）。手动 `rm` 前必须先确认网卡状态，否则会留下一个本该被 down 掉的临时 up 状态。
- **status 注意**：非 Linux 平台 `recoverInterruptedProbe()` 是空实现（`internal/runner/probe_recovery_other.go`），status 应按平台标注"本平台不执行探测恢复"。

#### (11) `/var/lib/envinit/nic-bindings.json` — 已确认的网卡绑定

- **target**：`bindings`
- **用途**：保存操作员确认过的物理网卡映射，配置未变时免去二次人工确认（`internal/runner/binding_state.go:11-15`；`restoreBindingState()`，`binding_state.go:20-70`）。
- **关键字段**：`version`、`configuration_sha256`、`bindings`（`interfaceBinding` 数组）。
- **指纹算法**：`confirmedNICBindings()` 用的是 `a.applyConfigurationFingerprint()` 的**原样 App 变体**（`internal/runner/stage_network.go:511`），与 progress 同算法、与 network-transaction 不同。
- **阻塞判定**：**都不硬报错**，但会让 apply 强制重新人工确认——在自动化下会卡在交互 TUI：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| JSON 解析失败 | `binding_state.go:29-31` | **硬报错**（唯一一个） |
| `version != 1` 或指纹不符 | `binding_state.go:32-35` | 丢弃，重新人工确认 |
| 绑定不完整/重复 | `binding_state.go:36-39` | 丢弃，重新人工确认 |
| 与当前计划不符 | `binding_state.go:40-43`（`savedBindingsMatchPlan`，`:74-115`） | 丢弃，重新人工确认 |
| 保存的 MAC 在本机已不存在 | `binding_state.go:48-60` | 丢弃，重新人工确认 |

- **原始报错**：`cannot read saved NIC bindings: %w`（`:30`）；日志 `saved NIC bindings invalidated by configuration change`（`:33`）、`saved NIC bindings invalidated because the physical mapping is incomplete or duplicated: %v`（`:37`）、`saved NIC bindings invalidated: %v`（`:41`、`:62`）、`saved NIC %s is absent; require binding review`（`:57`）。
- **清除命令**：**无参数**，需手动 `rm`（删掉等价于"从未确认过"，下次 apply 必然进交互 TUI）。
- **status 注意**：`restoreBindingState()` 会调 `a.netDeviceByMAC()`（`binding_state.go:44`）→ `discoverNetDevices()`。**status 不得调用**，因此"与当前计划是否相符"只能做**纯计划侧**比较（`savedBindingsMatchPlan` 的 `binding_state.go:74-115` 只读 `a.Machine`，可以复用），"MAC 是否仍存在于本机"标 `unknown`。

#### (12) `/var/lib/envinit/kernel-boot-config.json` — 内核启动配置状态

- **target**：`kernel-boot`
- **用途**：记录上次生成 boot 配置时的 `/etc/default/grub` 内容指纹，避免重复 `update-grub`/`grub2-mkconfig`（`internal/runner/stage_kernel.go:18`；结构 `kernelBuildState`，`stage_kernel.go:20-23`）。
- **关键字段**：`version`、`fingerprint`。
- **指纹算法**：**完全不同的算法**——`sha256(grub 文件当前内容 + "\x00" + command + "\x00" + args)`（`stage_kernel.go:46-51`）。**与 `applyConfigurationFingerprint()` 无关。**
- **阻塞判定**：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| JSON 解析失败 | `stage_kernel.go:56-58`（错误在 `:57`） | **硬报错**，无参数 |
| `version == 1` 且指纹相符 | `stage_kernel.go:59-62` | 跳过，不阻塞 |
| 指纹不符 | `stage_kernel.go:59`（条件不成立，落空） | 重新生成，不阻塞 |

- **原始报错**：`needs attention: invalid kernel boot configuration state: %w`（`stage_kernel.go:57`）。
- **清除命令**：**无参数**。指纹不符时无需清除（会重新生成）；JSON 损坏时只能手动 `rm`。
- **status 注意**：要判定"指纹是否一致"，status 需要重算 `sha256(grub 内容 + command + args)`，其中 command/args 来自 `detectBootConfigCommand()`（`stage_kernel.go:87-100`），它只做 `exec.LookPath` + `pathExists`，**只读**，可以安全复用。

#### (13) `/var/lib/envinit/sysctl-transaction.json` — sysctl 事务

- **target**：`sysctl-transaction`
- **用途**：sysctl 改动的预写事务（`internal/runner/sysctl_ownership.go:13`；结构 `sysctlTransaction`，`sysctl_ownership.go:29-36`）。
- **关键字段**：`version`、`desired_digest`、`before`（改动前 `/etc/sysctl.conf` 全文）、`content`（目标全文）、`old`、`next`。
- **指纹算法**：**又是另一种**——`desired_digest = contentDigest(json{Values, Identities})`（`sysctl_ownership.go:76-85`），其中 `Identities` 来自 `sysctlIdentity()` → `a.readMAC(iface)`（`sysctl_ownership.go:62-69`），**依赖本机实时 MAC**。
- **阻塞判定**：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| `version != 0` 且（`version != 1` 或 `desired_digest` 不符） | `sysctl_ownership.go:94-97`（错误在 `:96`） | **硬报错**，无参数 |
| `/etc/sysctl.conf` 在事务期间被改 | `sysctl_ownership.go:98-100`（错误在 `:99`） | **硬报错**，无参数 |
| 事务缺失（`applyOwnedSysctl`） | `sysctl_ownership.go:229-231`（错误在 `:231`） | **硬报错**（内部顺序问题） |
| 事务缺失（`finalizeDeferredSysctl`） | `sysctl_ownership.go:342-344`（错误在 `:343`） | **硬报错** |
| 退役键的运行时值被外部改动 | `sysctl_ownership.go:272-274`（错误在 `:273`） | **硬报错**，无参数 |

- **原始报错**：`unfinished sysctl transaction has different targets or physical bindings; resume original configuration`（`:96`）、`%s changed during unfinished sysctl transaction`（`:99`）、`missing prepared sysctl transaction`（`:231` 与 `:343`）、`retired sysctl %s runtime changed externally`（`:273`）。
- **清除命令**：**当前无参数，需手动 rm**。
- **status 注意**：`desired_digest` 的重算需要 `a.readMAC()`（只读 sysfs，可接受）**且**需要 `desiredSysctlLines(a.Machine)`（纯函数）。但 `Identities` 依赖实时 MAC，**与 apply 当时记录的 MAC 可能已不同**（网卡重命名后），因此 status 重算出的 digest 不一致**不必然等于阻塞**——应标 `unknown` 并注明原因。

#### (14) `/var/lib/envinit/sysctl-ownership.json` — sysctl 归属

- **target**：`sysctl-ownership`
- **用途**：记录 envinit 拥有的 sysctl 键、原始行、原始运行时值与物理 MAC（`sysctl_ownership.go:12`；结构 `sysctlOwnership`，`sysctl_ownership.go:23-27`）。
- **关键字段**：`version`、`entries`（key → `{value, original_lines, original_runtime, mac, legacy_inferred}`）、`unowned`。
- **阻塞判定**：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| 文件不存在（老部署） | `sysctl_ownership.go:109-115` | **不阻塞**，降级为"保留现有参数、人工复核退役键" |
| `version != 1` | `sysctl_ownership.go:130-132`（错误在 `:131`） | **硬报错**，无参数 |
| 已拥有键被外部改动 | `sysctl_ownership.go:138-145`（错误在 `:142`） | **硬报错**，无参数 |

- **原始报错**：`unsupported sysctl ownership version %d`（`:131`）、`owned sysctl %s has external edits`（`:142`）；降级日志 `sysctl ownership history is missing; preserve existing parameters and review retired keys manually`（`:114`）。
- **清除命令**：**当前无参数，需手动 rm**。注意：删掉会触发 `legacyOwnershipMissing` 降级路径（`sysctl_ownership.go:109-129`），把现有键标为 `unowned`，**改变退役语义**——status 应警告。

#### (15) `/var/lib/envinit/post-boot-physical.sha256` — post-boot 物理指纹

- **target**：`post-boot`
- **用途**：记录 post-boot 脚本 + RDMA 网卡物理身份的摘要，用于判断是否需要重启 `kunlun-post-boot.service`（`internal/runner/post_stage.go:401`）。
- **关键字段**：单行 hex 字符串（无 JSON）。
- **指纹算法**：`postBootPhysicalFingerprint()`（`post_stage.go:437-445`）= `contentDigest(渲染后的脚本 + 每个 RDMA 网卡的 name/mac/pci)`。
- **阻塞判定**：**不阻塞**。仅在 `changed || physicalChanged` 时重启 unit（`post_stage.go:424-429`）。
- **原始报错**：无。
- **清除命令**：**当前无参数，需手动 rm**（删掉会强制重启一次 post-boot service）。
- **status 注意**：重算该指纹需要渲染 post-boot 脚本（`renderPostBootScriptWithExistingCustom()`，`post_stage.go:447-457`，会读 `/usr/local/sbin/kunlun-post-boot.sh`）并调用 `a.readMAC()` / `a.interfacePCI()`（`interfacePCI` 在非 DryRun 下会 fallback 到 `ethtool -i`，`mst_config.go:837-851`）。**建议 status 只报存在性与已记录值，指纹一致性标 `unknown`**，避免引入外部命令依赖。

#### (16) `/var/lib/envinit/mst-devices.json` — MST 设备选择

- **target**：`mst`
- **用途**：保存操作员在 MST Device Review 中选定的 mlxconfig 设备（`internal/runner/mst_config.go:19`；结构 `mstSelection`，`mst_config.go:31-36`）。
- **关键字段**：`schema_version`、`rdma_interfaces`、`rdma_macs`、`mlxconfig_devices`（`{mst, pci, net}`）。
- **阻塞判定**（`loadValidatedMSTSelection()` / `validateMSTSelection()`，`mst_config.go:260-...`）：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| 文件读取失败 | `mst_config.go:262-264` | 视调用方而定（读不到即报错） |
| JSON 解析失败 | `mst_config.go:267-269`（错误在 `:268`） | **硬报错**，无参数 |
| `schema_version < 2` | `mst_config.go:282-284`（错误在 `:283`） | **硬报错**，无参数 |
| `mlxconfig_devices` 为空 | `mst_config.go:285-287`（错误在 `:286`） | **硬报错**，无参数 |
| 空路径 / 重复设备 | `mst_config.go:296`、`:299` | **硬报错**，无参数 |

- **原始报错**：`parse %s: %w`（`:268`）、`%s uses legacy schema and cannot be validated against current MST NET/PCI state`（`:283`）、`%s does not contain any mlxconfig devices`（`:286`）、`persisted MST selection contains an empty device path`（`:296`）、`persisted MST selection contains duplicate device %s`（`:299`）。
- **清除命令**：**当前无参数，需手动 rm**（删掉会强制重新进 MST Device Review TUI）。
- **status 注意**：`validateMSTSelection` 还需要当前 `candidates`（来自实时 MST 状态查询），status 不应执行该查询；只做**结构性**校验（JSON 可解析、`schema_version >= 2`、设备非空/不重复），并把"设备是否仍匹配当前 MST NET/PCI"标 `unknown`。

#### (17) `/var/lib/envinit/selected_interfaces` — RDMA 选中网卡

- **target**：`selected-interfaces`
- **用途**：写给 `rdma.service` 用的选中网卡清单（`internal/runner/app.go:26`；写入点 `stage_network.go:720`），并与旧路径 `/etc/rdma/rdma_conf/selected_interfaces` 建立兼容符号链接（`stage_network.go:734-760`）。
- **关键字段**：纯文本（网卡名列表）。
- **阻塞判定**：**不阻塞**。它是 `persistSelectedRDMAInterfaces()` 的产物。
- **原始报错**：无（符号链接失败时报 `link %s to %s: %w`，`stage_network.go:760`，属于写入路径）。
- **清除命令**：**当前无参数，需手动 rm**。
- **status 建议**：作为**信息项**列出（存在性 + 内容摘要 + 兼容符号链接是否指向它），不计入阻塞。

#### (18) `/var/lib/envinit/network-rollback/` + systemd unit `envinit-network-rollback`

- **target**：`rollback-snapshot`（目录）、`rollback-timer`（动作：停 timer）
- **用途**：在改动网络**之前**捕获快照，并 armed 一个进程无关的自动回滚定时器（`internal/runner/network_rollback.go:15-20`；`startNetworkRollbackTimer()`，`network_rollback.go:44-100`）。
- **关键字段**：`networkRollbackSnapshot`（`network_rollback.go:22-30`）：`version`、`created_at`、`backend`、`deadline_seconds`、`files`、`links`、`routes`。目录内还有 `rollback.sh`（`network_rollback.go:18`）与 `files/`（`network_rollback.go:60-74`）。
- **阻塞判定**：**不报错**，但**定时器仍 armed 时会在 N 秒后静默把机器改回去**：

  - `reportPendingNetworkRollback()`（`network_rollback.go:111-118`）只打日志：
    - `the automatic network rollback is still armed and will restore the previous configuration in %d seconds`（`:115`）
    - `  restore immediately: systemctl start %s.service`（`:116`）
    - `  cancel it:           systemctl stop %s.timer`（`:117`）
  - N 来自 `networkRollbackSeconds()` → `a.Bundle.Defaults.EffectiveNetworkRollbackSeconds()`（`network_rollback.go:37-39`）。
- **清除命令**：
  - 停定时器：`systemctl stop envinit-network-rollback.timer`（`network_rollback.go:117` 的原文提示）→ target `rollback-timer`
  - 立即回滚：`systemctl start envinit-network-rollback.service`（`network_rollback.go:116`）
  - 目录本身：**无参数**，需手动 `rm -rf` → target `rollback-snapshot`
- **status 注意**：判定"是否仍 armed"需要只读查询（`systemctl is-active envinit-network-rollback.timer` / `systemctl list-timers`）。**这是 status 唯一允许的 systemd 调用类别。**

#### (19) `/var/lib/envinit/network-worker.json` / `network-worker-result.json` / `network-worker.log` + unit `envinit-network-apply`

- **target**：`network-worker`
- **用途**：SSH 场景下把 network stage 交给独立的 systemd unit 执行，使 SSH 断开不影响改动（`internal/runner/network_worker.go:14-17`；`runDetachedNetworkStage()`，`network_worker.go:32-131`）。
- **关键字段**：
  - `network-worker.json`：`networkWorkerInput`（`network_worker.go:19-24`）：`app`（**整个 App 序列化**）、`bindings`、`source_record`、`has_source`
  - `network-worker-result.json`：`networkWorkerOutput`（`network_worker.go:26-28`）：`error`
  - `network-worker.log`：worker 的全部日志
- **阻塞判定**：

| 情形 | 位置 | 表现 |
| --- | --- | --- |
| unit 已结束但没有结果文件 | `network_worker.go:81-87`（错误在 `:86`） | **硬报错**，无参数 |
| 超时 | `network_worker.go:91-93`（错误在 `:93`） | **硬报错** |
| 结果存在但 apply 锁未释放 | `network_worker.go:102-112`（错误在 `:109`） | **硬报错** |
| 结果文件读不到 | `network_worker.go:114-117` | **硬报错** |
| 结果文件 JSON 损坏 | `network_worker.go:118-121` | **硬报错** |
| worker 报告失败 | `network_worker.go:122-124`（错误在 `:123`） | **硬报错** |
| 请求文件权限不是 0600 | `network_worker.go:169-175`（错误在 `:174`） | **硬报错**，无参数 |
| 请求缺 `app` | `network_worker.go:184-186`（错误在 `:185`） | **硬报错** |

- **原始报错**：`network worker unit %s is %s but no result file %s was written; inspect %s and %s`（`:86`）、`network worker did not finish within %s; inspect %s and %s`（`:93`）、`network worker result exists but apply lock is still held; inspect %s: %w`（`:109`）、`network worker failed: %s; see %s`（`:123`）。
- **清除命令**：**当前无参数，需手动 rm**（`network-worker.json` 在 worker 成功时会被自行删除，`network_worker.go:212-214`；`network-worker-result.json` 在每次 `runDetachedNetworkStage()` 开始时被删除，`network_worker.go:51-53`）。
- **status 注意**：`network-worker.json` 内含完整 App 序列化，**可能很大**；status 只应摘要 `bindings` 数量与 `has_source`，不整份打印。

#### (20) `/var/lib/envinit/tmp-journal` — 临时产物日志

- **target**：`tmp-journal`
- **用途**：在创建临时文件**之前**记录其路径，使被杀掉的运行留下的临时产物能在下次启动时被清扫（`internal/runner/temp_journal.go:20`；`registerTempArtifact()`，`temp_journal.go:62-78`）。
- **关键字段**：每行 `pid\tpath`（`temp_journal.go:77`）。
- **阻塞判定**：**不阻塞**。`sweepTempArtifacts()`（`temp_journal.go:93-117`）在 apply 持锁后清扫，仍存活的 pid 的产物会被保留（`:111-113`）。
- **原始报错**：无（清扫失败静默忽略，`:114`）。
- **清除命令**：**无参数**。下次 `apply` 会自动清扫（`app.go:189`）。手动 `rm` 只会让残留临时产物失去被清扫的机会——**status 应警告这一点**。
- **status 注意**：**status 绝不能调用 `sweepTempArtifacts()`**（它会 `os.RemoveAll` 并删日志，`temp_journal.go:114-116`）。

### 4.3 额外发现：调用方清单之外的闸门

核查中发现以下闸门**不在**原始清单里，但同样会硬拦 apply，且**既没有对应的 CLI 参数，也基本没有对应的 `reset-state` target**（原因见下方说明）。本文建议一并纳入 status：

| 闸门 | 位置 | 原始报错 |
| --- | --- | --- |
| 已拥有 sysctl 键被外部改动 | `sysctl_ownership.go:138-145`（错误在 `:142`） | `owned sysctl %s has external edits` |
| 退役 sysctl 运行时值被外部改动 | `sysctl_ownership.go:272-274`（错误在 `:273`） | `retired sysctl %s runtime changed externally` |
| sysctl ownership 版本不支持 | `sysctl_ownership.go:130-132`（错误在 `:131`） | `unsupported sysctl ownership version %d` |
| kernel-boot-config JSON 损坏 | `stage_kernel.go:56-58`（错误在 `:57`） | `needs attention: invalid kernel boot configuration state: %w` |
| 网络拓扑：切换 backend 但保留管理网 | `network_topology.go:167-172`（错误在 `:170`） | `cannot switch network backend while preserving management network` |
| 网络拓扑：接口有外部 master | `network_topology.go:190-192`（错误在 `:191`） | `interface %s has external master %s` |
| 网络拓扑：接口有未纳管地址 | `network_topology.go:197-200`（错误在 `:199`） | `interface %s has unmanaged address %s; cannot retire its topology` |
| 网络拓扑：bond 含未纳管成员 | `network_topology.go:216` | `bond %s contains unmanaged member %s` |
| 网络拓扑：目标物理口有未纳管 master | `network_topology.go:240` | `target physical port %s has unmanaged master %s` |
| 网络拓扑：目标物理口有未纳管地址 | `network_topology.go:249` | `target physical port %s has unmanaged address %s` |
| 网络拓扑：目标名被未纳管物理口占用 | `network_topology.go:272` | `target interface name %s is occupied by unowned physical port %s; free the name before changing the network` |
| 网络拓扑：bond 目标无拓扑归属 | `network_topology.go:283` | `bond target %s exists without topology ownership` |

> **这 12 个闸门基本都不是"文件型状态"，`reset-state` 清不掉它们。**
>
> `reset-state` 只能**删记录 / 停定时器**。它删不掉"外部已经建好的 bond"、"目标接口名已被未纳管物理口占用"、"已拥有 sysctl 键被外部改动"这类**现场状态**。这些闸门的出口是**人工处理现场**（例如释放被占用的接口名、移除外部创建的 bond、还原被外部改动的 sysctl 键），不是清记录。
>
> 因此 status 报告这些闸门时，"清除它的确切命令"一栏必须明确写 **"无 reset-state target；需人工处理现场"**，**不得**留空，也**不得**指向某个 target——否则运维会误以为 `reset-state` 能解决。
>
> **特别标注 `network_topology.go:283`（bond 目标无拓扑归属）**：它**不受 `defaults.network_ownership` 门控**，即使设为 `warn` 也硬报错，是已知缺口。
>
> **status 的限制**：`preflightNetworkTopology()`（`network_topology.go:162-287`）需要 `next networkTopology`，而它由 `desiredNetworkTopology(bindings)`（`network_topology.go:40`）从**已确认的 NIC 绑定**算出。status 不做探测/交互，因此这些拓扑闸门应标 `unknown`（原因：需要已确认的 NIC 绑定）。
> `internal/runner/describe.go:446-456` 已有一个**不探测**的近似构造（直接从 `a.Machine.MgmtIfaces/MgmtMACs` 与 `a.Machine.RDMA` 拼 `bindings`），status 可以复用它给出**近似**判定，但必须显式标注"近似，非 apply 的实际判定"。
>
> **准确性补充（落地前请复核）**：上表 12 条里，有 2 条严格来说是**文件型**闸门，对应的记录文件确实有 `reset-state` target：
>
> | 闸门 | 对应 target | 删记录能否解决 |
> | --- | --- | --- |
> | `sysctl_ownership.go:131`（`unsupported sysctl ownership version`） | `sysctl-ownership` | 能。删掉后 `old` 回到初始 `Version: 1`（`sysctl_ownership.go:103-106`），不再触发 `:130-132`；但会落入 `legacyOwnershipMissing` 降级路径（`:109-129`），改变退役语义 |
> | `stage_kernel.go:57`（`needs attention: invalid kernel boot configuration state`） | `kernel-boot` | 能。删掉后 `os.ReadFile` 返回 `ErrNotExist`，被 `:63` 吞掉，落到重新生成 boot 配置 |
>
> 另有 3 条**技术上可以靠删记录绕过、但不是真正的修复**，status 同样不得把它们写成"reset-state 能解决"：
>
> | 闸门 | 绕过方式 | 为什么不是修复 |
> | --- | --- | --- |
> | `sysctl_ownership.go:142`（`owned sysctl %s has external edits`） | 删 `sysctl-ownership.json` | `old.Entries` 变空后 `:138-145` 的循环不再执行，但外部改动仍在 `/etc/sysctl.conf` 里，且归属证据丢失 |
> | `sysctl_ownership.go:273`（`retired sysctl %s runtime changed externally`） | 删 `sysctl-transaction.json` | 只是丢弃事务；外部改动的运行时值仍在，需重新 prepare |
> | `network_topology.go:170`（`cannot switch network backend while preserving management network`） | 删 `network-ownership` / `network-transaction` | 只是让 `tx.Old.Topology` 变空从而跳过 `:168-172` 的循环；backend 冲突本身没解决 |
>
> 其余 7 条（`network_topology.go:191`、`:199`、`:216`、`:240`、`:249`、`:272`、`:283`）读的是**实时接口状态**（`interfaceMaster`、`interfaceAddresses`、`interfaceExists`、`readMAC`、`/sys/class/net/*/bonding/slaves`）与已拥有拓扑的对比，**没有任何记录可删**——现场不恢复，闸门就一直在。

### 4.4 不纳入 status 的非状态类产物

以下路径是产物/报告，不是闸门。status **不纳入**阻塞判定，最多作为信息列出（或完全不提）：

| 路径 | 说明 |
| --- | --- |
| `/var/lib/envinit/backups` | 备份根目录（`internal/runner/app.go:27`），由 `prune-backups` 管理 |
| `/var/lib/envinit/check-reports/` | `check` 子命令的报告目录（`internal/checker/report.go:133`） |
| `/var/lib/envinit/check-runtime/...` | `check` 的运行时目录（`internal/checker/xccl.go:23`） |

---

## 5. 输出格式

### 5.1 人类可读示例

```
env_init status  (v0.4.12.0)
target: node-01 (hostname=node-01)  root=/
inventory: /opt/kunlun/inventory.xlsx (sheet="Sheet1")
bundle:    /opt/kunlun/bundle.json

fingerprints
  apply                 3f2a…c91d   (apply-progress.json / nic-bindings.json)
  network-transaction   9b7e…04aa   (network-transaction.json / network-deferred.json)
  note: kernel-boot-config.json, post-boot-physical.sha256 and
        sysctl-transaction.json use their own digests (see below)

BLOCKING (2)
────────────
[1] network-transaction  /var/lib/envinit/network-transaction.json
    exists: yes   readable: yes   version: 1   phase: files-written
    fingerprint: recorded 1d04…77fe  current 9b7e…04aa  -> MISMATCH
    BLOCKS  internal/runner/network_transaction.go:202-204
            unfinished network transaction has a different configuration; resume its
            original inventory/bundle before changing targets
            (/var/lib/envinit/network-transaction.json)
    CLEAR   env_init reset-state network-transaction
    LOOK    env_init reset-state network-transaction --dry-run
    target  network-transaction

[2] probe  /var/lib/envinit/rdma-probe.json
    exists: yes   readable: yes   version: 1
    interface: ens3f0  mac: aa:bb:cc:dd:ee:01  restore_down: true
    fingerprint: n/a (this record carries no configuration fingerprint)
    BLOCKS  internal/runner/probe_recovery_linux.go:45-47 (stage gate: app.go:283-285)
            manual intervention required: probe recovery MAC mismatch for ens3f0
            stage network needs the NIC left behind by an interrupted RDMA probe (...);
            fix the interface and delete /var/lib/envinit/rdma-probe.json, or rerun
            with stages that do not touch RDMA NICs
    CLEAR   no flag — manual: fix the interface, then
            rm /var/lib/envinit/rdma-probe.json
    target  probe

NOT BLOCKING (5)
────────────────
  progress            /var/lib/envinit/apply-progress.json
                      exists: yes  version: 1  host_id: node-01
                      completed: hostname,software,ofed  current: network  status: failed
                      last_error: "stage network failed; progress saved ..."
                      fingerprint: recorded 3f2a…c91d  current 3f2a…c91d -> MATCH
                      note: a match means the saved progress WILL be resumed; it is not
                            a blocker, but --restart is what discards it
  operations          /var/lib/envinit/operations/  (7 files)
                      7 record(s); 5 success, 1 failed, 1 interrupted
                      note: fingerprints are written but never read (see
                            docs/operation-record-fingerprint-bugfix.md)
  network-deferred    /var/lib/envinit/network-deferred.json
                      exists: yes  completed_at: 2026-12-01T03:11:02Z  files: 12
                      fingerprint: recorded 9b7e…04aa  current 9b7e…04aa -> MATCH
  post-boot           /var/lib/envinit/post-boot-physical.sha256
                      exists: yes  recorded 6ac1…2f08
                      fingerprint: UNKNOWN (recomputing needs script rendering + ethtool)
  selected-interfaces /var/lib/envinit/selected_interfaces
                      exists: yes  content: ens3f0,ens3f1
                      compat link /etc/rdma/rdma_conf/selected_interfaces -> ok

UNKNOWN (3)
───────────
  bindings   /var/lib/envinit/nic-bindings.json
             exists: yes  version: 1  bindings: 4
             fingerprint: recorded 3f2a…c91d  current 3f2a…c91d -> MATCH
             plan match: yes (binding_state.go:74-115)
             BLOCKS: UNKNOWN — "saved MAC still present on this host" needs NIC discovery,
                     which status never performs
  topology   (no file; live gates in network_topology.go:162-287)
             BLOCKS: UNKNOWN — preflightNetworkTopology needs operator-confirmed NIC
                     bindings; status does not probe or prompt
             approximation (not apply's verdict): bond target bond0 exists without
                     topology ownership (network_topology.go:283)
  apply.lock /var/lib/envinit/apply.lock
             exists: yes  HELD
             holder pid=41922 stage=network since=2026-12-17T09:41:07Z version=v0.4.12.0
             note: flock is released by the kernel when the holder exits; deleting the
                   file does not release it. apply.lock is NOT a reset-state target.

summary: 20 items, 12 present, 2 blocking, 3 unknown
exit code: 1
```

### 5.2 `--json` 字段结构草案

```jsonc
{
  "schema_version": 1,
  "generated_at": "2026-12-17T10:00:00Z",
  "tool_version": "v0.4.12.0",
  "root": "/",

  "target": {
    "host_id": "node-01",
    "hostname": "node-01",
    "inventory": "/opt/kunlun/inventory.xlsx",
    "bundle": "/opt/kunlun/bundle.json",
    "sheet": "Sheet1",
    "host_source": "auto|flag",          // matchMachine auto-match vs --host
    "resolved": true,
    "resolve_error": ""
  },

  "fingerprints": {
    "apply": {
      "value": "3f2a…c91d",
      "available": true,
      "reason": "",                       // e.g. "inventory/bundle not given"
      "used_by": ["progress", "bindings"]
    },
    "network_transaction": {
      "value": "9b7e…04aa",
      "available": true,
      "reason": "",
      "used_by": ["network-transaction", "network-deferred"]
    }
  },

  "items": [
    {
      "name": "progress",                 // == reset-state target name when it has one
      "path": "/var/lib/envinit/apply-progress.json",
      "kind": "file",                     // file | dir | glob | lock | unit | derived
      "exists": true,
      "readable": true,
      "read_error": "",

      "summary": {                        // key fields only; never the whole document
        "version": 1,
        "host_id": "node-01",
        "completed_stages": ["hostname", "software", "ofed"],
        "current_stage": "network",
        "status": "failed",
        "last_error": "stage network failed; progress saved and the next apply will retry this stage: …",
        "updated_at": "2026-12-17T09:41:07Z"
      },

      "fingerprint": {
        "field": "configuration_sha256",
        "algorithm": "applyConfigurationFingerprint",
        "recorded": "3f2a…c91d",
        "current": "3f2a…c91d",
        "match": "match",                 // match | mismatch | unknown | n/a
        "note": ""
      },

      "blocking": "no",                   // yes | no | unknown
      "blockers": [
        {
          "gate": "progress-parse",
          "source": "internal/runner/apply_progress.go:124-126",
          "message": "parse apply progress /var/lib/envinit/apply-progress.json: …; use --restart to discard it"
        }
      ],

      "remedy": {
        "kind": "flag",                   // flag | manual | none | automatic
        "command": "env_init apply --inventory … --bundle … --restart",
        "reset_state_target": "progress", // null when there is no target (locks)
        "note": "--restart requires --stages all and is rejected by plan (main.go:547-551)"
      }
    }
  ],

  "summary": { "total": 20, "present": 12, "blocking": 2, "unknown": 3 },
  "exit_code": 1
}
```

**约定**：

- `blocking` 只有三态：`yes` / `no` / `unknown`。**禁止**把"无法判定"降级成 `no`。
- `blockers[].message` 必须是**真实 apply 会打印的原文**，不是 status 自己重写的一句概括（见 §8.3）。
- `remedy.kind == "none"` 表示"当前无参数"——这正是本文要暴露的缺口，JSON 里必须能直接统计出来。

---

## 6. 退出码语义

| 退出码 | 含义 |
| --- | --- |
| `0` | 没有阻塞项（可能存在 `unknown` 项，见下） |
| `1` | 存在至少一个阻塞项（`blocking == "yes"`） |
| `2` | 配置错误：`--inventory` / `--bundle` 读不了、参数非法、`matchMachine` 无法确定目标机器 |

**理由**：

- 现有退出码（`cmd/envinit/main.go:28-34`）是 `0` 成功 / `1` stage failure / `2` 配置错误 / `3` 用户取消 / `4` 需人工介入。status 不执行 stage，因此复用 `1` 表示"有阻塞"不会与 stage failure 混淆（status 永远不会产生 stage failure）；复用 `2` 保持"配置问题"语义一致，便于脚本用同一套判断。
- `0` / `1` 的二分让 CI 与巡检脚本可以直接用 `env_init status --json; [ $? -eq 0 ]` 判断"这台机器现在能不能 apply"。
- **不新增退出码**：不引入 `4`（需人工介入）——status 的 `blocking == "yes"` 已经等价于"需要人处理"，再区分只会让脚本更复杂。

**`unknown` 是否影响退出码**：建议**不影响**（`unknown` 只在 `--json` 的 `summary.unknown` 里体现），并提供 `--strict` 让 `unknown` 也返回 `1`。这一点列入 §11 待确认。

---

## 7. 实现要点

### 7.1 status 绝不能触发网卡探测或交互

`runner.New()`（`internal/runner/app.go:104-148`）里对 `ensureAutoManagementInterfaces()` 的调用已被门控为：

```go
// app.go:137-146
if app.configureManagementNetwork() && app.nicBindingReviewRequired() {
	if err := app.ensureAutoManagementInterfaces(); err != nil {
		return nil, err
	}
}
```

但 `nicBindingReviewRequired()`（`internal/runner/stage_network.go:775-780`）在 `len(a.Stages) == 0` 时**返回 true**：

```go
// stage_network.go:775-780
func (a *App) nicBindingReviewRequired() bool {
	if len(a.Stages) == 0 {
		return true
	}
	return a.stageEnabled("network") || a.stageEnabled("udev")
}
```

因此 **status 若用空 stages 构造 App，会触发网卡发现甚至交互式选择**。后果链条：

`ensureAutoManagementInterfaces()`（`nic_binding.go:96`）→ `a.discoverNetDevices()`（`nic_binding.go:764`）→ 若候选 > 2 则 `selectManagementNICs()`（`management_selection.go:13-38`）→ **打开 `/dev/tty` 并启动 bubbletea TUI**（`management_selection.go:14-23`）；无 TTY 时报 `management NIC selection requires a TUI; fill inventory/physical binding information`。

**方案要求（二选一，建议同时实现）**：

1. **传一个非空且不含 `network` / `udev` 的 stage 集合**，例如 `map[string]bool{"hostname": true}`。这样 `nicBindingReviewRequired()` 返回 false，`New()` 不会探测。
   - 注意：`parseStages`（`cmd/envinit/main.go:993-1007`）对空 `--stages` 是错误（`:995-997`），status 根本不应该暴露 `--stages`，而是在内部直接构造这个集合。
2. **新增一个不做解析的构造路径**（例如 `runner.NewForStatus(bundle, records, host, root, out)`），显式跳过 `ensureAutoManagementInterfaces()`。

**关键补充（核查后确认，比原设想更好）**：`applyConfigurationFingerprint()` 的 `Source` 在 `hasApplySourceRecord` 为 true 时用的是 `a.applySourceRecord`（`apply_progress.go:233-236`），而 `applySourceRecord` 由 `New()` 从 `matchMachine()` 直接赋值（`app.go:112-115`、`app.go:133-134`），**不经过 `ensureAutoManagementInterfaces()`**。因此：

> **跳过网卡解析不会改变 `applyConfigurationFingerprint()` 的结果。**

但 status 仍必须保证 `hasApplySourceRecord == true` 且 `applySourceRecord` 被正确赋值，否则会退回到用 `a.Machine` 计算（`apply_progress.go:233`），得到与真实 apply 不同的指纹。

**另外必须避免的探测入口**：

| 函数 | 位置 | 为什么 status 不能调 |
| --- | --- | --- |
| `fingerprintNICs()` | `apply_progress.go:275-296` | 内部调用 `a.discoverNetDevices()`（`:284`） |
| `restoreBindingState()` | `binding_state.go:20-70` | 内部调用 `a.netDeviceByMAC()`（`:44`） |
| `confirmedNICBindings()` | `stage_network.go:504-565` | 会进探测与 TUI（`:542-548`） |
| `savedBindings()` | `apply_progress.go:299-309` | **安全**（只 `os.ReadFile` + `json.Unmarshal`），可复用 |

### 7.2 network-transaction 的指纹与 progress 的指纹不是同一个算法输入

`beginNetworkTransaction()`（`network_transaction.go:189-195`）：

```go
copyApp := *a
copyApp.Bundle.Defaults.ApplyNetworkImmediately = nil
fingerprint, err := copyApp.applyConfigurationFingerprint()
```

而 `runStagesWithProgress()`（`apply_progress.go:37`）用的是**未改动的 App**。

**因此 status 在比较"记录的指纹 vs 当前配置指纹"时，必须按目标文件分别构造对应的指纹变体**，否则会对 `network-transaction.json` 产生假的不一致。

| 目标文件 | 应使用的指纹变体 | 依据 |
| --- | --- | --- |
| `apply-progress.json` | **变体 A**：`a.applyConfigurationFingerprint()` 原样 | `apply_progress.go:37` |
| `nic-bindings.json` | **变体 A** | `stage_network.go:511` |
| `network-transaction.json` | **变体 B**：`copyApp.Bundle.Defaults.ApplyNetworkImmediately = nil` 后再算 | `network_transaction.go:190-192` |
| `network-deferred.json` | **变体 B**（继承 `tx.Fingerprint`） | `network_restore.go:137` |
| `kernel-boot-config.json` | **无关**：`sha256(grub 内容 + "\x00" + command + "\x00" + args)` | `stage_kernel.go:46-51` |
| `post-boot-physical.sha256` | **无关**：`contentDigest(脚本 + RDMA name/mac/pci)` | `post_stage.go:437-445` |
| `sysctl-transaction.json` | **无关**：`contentDigest(json{Values, Identities})` | `sysctl_ownership.go:76-85` |
| `operations/*.json` | **不比较**：`fingerprint` 字段写了但从不读取 | `operation_state.go:34`、`:154` |

**另一个必须写进实现说明的点**：`applyConfigurationFingerprint()`（`apply_progress.go:232-253`）在计算前会把

- `Bundle.Check` 置空（`:238`）
- `Bundle.ApplyTimeouts` 置空（`:241`）
- `Bundle.StageChecks` 置 nil（`:242`）

因此**这三类字段的变化不影响指纹**。status 报告"指纹一致"时，不应让运维误以为"改了 `apply_timeouts` 会让进度失效"——恰恰相反，改它们**不会**让进度失效（设计注释见 `apply_progress.go:239-240`）。

### 7.3 如何复用现有报错文案，而不是复制一份判定逻辑

**风险**：如果 status 自己重新实现一遍判定条件，它会与真实 apply 的判定漂移——最坏情况是 status 说"不阻塞"而 apply 硬拦，或者反过来。判定条件本身还在演进（工作区就有 12 个未提交改动），漂移几乎必然发生。

**方案**：把每个闸门拆成"**纯判定**"与"**副作用**"两段，status 与 apply 共用前者。

具体做法：

1. **新增纯判定函数**，返回 `error`（即真实 apply 会返回的那个 error），由 apply 与 status 共同调用。例如：

   ```go
   // 目标形态（示意，未实现）
   func checkNetworkTransactionRecord(tx *networkTransaction, fingerprint string) error
   func checkNetworkTransactionPhase(tx *networkTransaction) error
   func checkNetworkFileOwnership(tx *networkTransaction, ownership string, read func(string) ([]byte, error)) error
   ```

2. **apply 侧改为调用同一函数**，把自己原来的内联判定替换掉，副作用（`saveNetworkTransaction()`、`moveToBackup()`、`writeManagedFile()` 等）留在调用方。

3. **status 侧**对每个闸门调用判定函数，把返回的 `err.Error()` 原样放进 `blockers[].message`。这样 status 打印的**就是** apply 会打印的文案。

**可以直接复用（无副作用）的现有代码段**：

| 段 | 位置 | 说明 |
| --- | --- | --- |
| progress 读取与校验 | `apply_progress.go:113-161`（`loadApplyProgress`） | 只读；`fingerprintNICs()` 分支需跳过（见 §7.1） |
| network tx 读取与校验 | `network_transaction.go:197-235` | 只读（`beginNetworkTransaction` 的写入在 `:286-287`，在判定段之后） |
| network tx 外部改动检测 | `network_transaction.go:243-280` | 只读（`os.ReadFile` + 摘要比较） |
| network manifest 读取与版本校验 | `network_ownership.go:40-51` | 只读 |
| 陈旧文件外部改动检测 | `network_ownership.go:121-134` | 只读（`moveToBackup` 在 `:141`，在判定之后） |
| binding 计划侧比较 | `binding_state.go:74-115`（`savedBindingsMatchPlan`） | 只读 `a.Machine` |
| kernel 指纹重算 | `stage_kernel.go:46-51` + `detectBootConfigCommand()`（`:87-100`） | 只读（`LookPath` + `pathExists`） |
| sysctl tx 校验 | `sysctl_ownership.go:94-100` | 只读 |
| MST 结构性校验 | `mst_config.go:282-302` | 只读（但 `candidates` 需置空/标 unknown） |
| 锁持有者读取 | `execution_lock.go:87-102`（`describeLockHolder`） | 只读 |
| worker unit 存活判定 | `network_worker.go:233-247`（`networkWorkerUnitAlive`） | 只读（`systemctl is-active`） |

**必须拆分后才能复用的（当前与副作用耦合）**：

| 函数 | 耦合的副作用 | 处理 |
| --- | --- | --- |
| `beginNetworkTransaction()` | 末尾 `a.saveNetworkTransaction()`（`:286-287`） | 拆出 `:197-235` 的判定段 |
| `reconcileNetworkFiles()` | `moveToBackup()`（`:141`）、`removeOwnedRouteObject()`（`:161`）、写 manifest（`:177`） | 只复用 `:40-51` 与 `:121-134` |
| `preflightNetworkTopology()` | 无写入，但需要 `next`（来自已确认绑定） | status 标 `unknown`，或用 `describe.go:446-456` 的近似构造并显式标注 |
| `applyOwnedSysctl()` / `finalizeDeferredSysctl()` | `sysctl -w`、写 ownership、删 tx | 只复用 `:94-100` / `:226-232` 的判定段 |
| `recoverInterruptedProbe()` | `ip link set ... down`、`os.Remove` | status 只做**只读预检**（JSON 可解析？`version`/`interface`/`mac` 完整？`net.InterfaceByName` 存在？MAC 相符？），**不执行** down 与 remove |
| `recoverInterruptedNetworkChange()` | 重写 route 脚本、删哨兵、删 todo | status 只报"哨兵/todo 是否存在 + `pending` 列表" |

4. **加一条防漂移的测试约束**（落地时）：对每个闸门，断言 status 判定函数与 apply 判定函数是**同一个函数**（编译期保证），而不是两份实现。

### 7.4 锁状态的只读判定

`apply.lock` 与 `envinit-routes.lock` 的占用判定**不能靠试取锁**：

- `flock(LOCK_EX|LOCK_NB)` 成功再立刻释放，会在极短窗口内**阻塞并发的 apply**（`execution_lock.go:34`），违反"全程不改任何东西"的精神；
- `flock(LOCK_SH|LOCK_NB)` 同样会与 `LOCK_EX` 冲突。

**建议**：只读解析 `/proc/locks`，按 inode + device 匹配目标文件，判断是否存在 `FLOCK` 且 `WRITE` 锁。

**备选**（若 `/proc/locks` 不可用）：读 `apply.lock` 内的 `pid`，用 `processAlive(pid)`（`temp_journal.go:122-132`，`Signal(0)`，只读）判断持有者是否仍存活——但这只是**启发式**，不能作为权威判定，输出里必须标注。

> `/proc/locks` 的可用性与字段格式**未在本机（macOS）验证**，列入 §8 未核实清单。

---

## 8. 与 `reset-state` 的关系

`status` 与 `env_init reset-state` 是一对互补命令：

| | `status`（本文） | `reset-state`（[envinit-reset-state-design.md](envinit-reset-state-design.md)） |
| --- | --- | --- |
| 读写 | **纯只读** | 写入/删除 |
| 职责 | 报告"哪个状态在拦、指纹是否一致、阻塞与否" | 清除指定 target |
| 交互 | 无 | （由该文档定义） |
| target 命名 | **只引用，不定义** | **定义** |

**约定**：

1. status 输出里的 `name` / `remedy.reset_state_target` **必须**使用 reset-state 文档定义的 target 名称（见 §4.1 表）。两份文档的 target 名称必须保持一致；如需新增 target，必须同时修改两份文档。
2. status **不修复、不清除、不提示"是否要清除"**（见 §9）。它只在 `remedy` 里**如实写出**"当前有没有参数、没有的话该手动做什么"。
3. `apply.lock` **不是** reset-state 的 target（flock 不可删），status 只报告持有者。该约定与 [envinit-reset-state-design.md](envinit-reset-state-design.md) §5.18 一致（已核对）。
4. `/run/lock/envinit-routes.lock` 同样不是 target；reset-state 文档目前**未提及**这把锁，是否补写需两份文档同步决定（见 §11）。
5. **清除能力有边界，status 不得含糊**：**文件型闸门**（§4.1 表中每一行）可用 `reset-state` 清除；**现场型闸门**（§4.3 的 12 条）**不可**——`reset-state` 只能删记录/停定时器，删不掉"外部已建好的 bond"、"已被占用的接口名"、"被外部改动的 sysctl 键"。status 报告 §4.3 的闸门时，`remedy.reset_state_target` 必须为 `null`，`remedy.kind` 必须为 `manual`，并明确写 **"无 reset-state target；需人工处理现场"**，不得留空或指向任何 target。

---

## 9. 不在范围内

`status` 明确**不做**下列任何一件事：

1. **不修复**：不删除、不重写、不移动任何状态文件或产物。
2. **不清除**：不代替 `reset-state`，不代替 `--restart` / `--rerun-recorded`。
3. **不提示"是否要清除"**：不询问、不建议、不给出"我帮你清掉"的选项。`remedy` 字段只是**事实陈述**（"当前无参数，需手动 rm"），不是行动建议。
4. **不做交互**：不打开 TTY，不启动 TUI，不等待任何输入。
5. **不取锁**：不获取任何 flock。
6. **不改变运行时**：不执行 `systemctl start/stop/restart`、`ip link set`、`sysctl -w`、`netplan apply`、`nmcli`、`udevadm control --reload-rules`。
7. **不探测网卡**：不调用 `discoverNetDevices()` / `probeNICBindings()` / `ensureAutoManagementInterfaces()`。
8. **不替代 apply 的判定**：`blocking` 只在能复用 apply 真实判定函数时给 `yes`/`no`，否则一律 `unknown`。
9. **不作为 apply 的前置门**：status 的退出码不改变 apply 的行为；apply 不读取 status 的任何输出。
10. **不覆盖 `check`**：性能检查、报告生成属于 `env_init check`。

---

## 10. 待确认问题

| 问题 | 我的建议 |
| --- | --- |
| `unknown` 是否应影响退出码？ | **不影响**（退出码只看 `blocking == "yes"`），`unknown` 通过 `--json` 的 `summary.unknown` 暴露；另提供 `--strict` 让 `unknown` 也返回 `1`。 |
| 是否需要 `--plain`？ | **不需要**。status 没有交互式预览需要关闭，默认就是纯文本；`plan --plain` 的存在是因为 plan 有 TUI 预览。 |
| 是否需要 `--root`（离线查看另一台机器的状态目录）？ | **建议提供**，所有状态路径都经过 `a.targetPath()`（`internal/runner/system_ops.go:21-23`），加 `--root` 成本很低且便于测试与离线诊断；但需明确：`--root` 下**不做**锁判定（`/proc/locks` 匹配的是本机 inode）。 |
| `/run/lock/envinit-routes.lock` 是否应成为 reset-state 的 target？ | **不应**（与 `apply.lock` 同类，flock 不可删）。已核对 [envinit-reset-state-design.md](envinit-reset-state-design.md)：该文档只在 §5.18 声明 `apply.lock` **不是** target，**全文未提及** `envinit-routes.lock`。建议两份文档都补一句"不是 target，status 只报告占用"，避免出现"reset-state 文档里查不到这把锁"的空白。 |
| 拓扑类闸门（`network_topology.go:162-287`）status 能否给近似判定？ | **可以给，但必须显式标注"近似，非 apply 的实际判定"**。复用 `describe.go:446-456` 的非探测 bindings 构造；`blocking` 仍填 `unknown`。 |
| 是否需要把 `sysctl_ownership.go:142`、`:273`、`:131` 与 `stage_kernel.go:57` 这几个"清单外"的闸门纳入？ | **纳入**。它们都会硬拦 apply 且都没有参数，正是 status 要暴露的缺口（见 §4.3）。 |
| `network-worker.json` 内含完整 App 序列化，status 如何处理？ | 只摘要（`bindings` 数量、`has_source`、文件大小），不整份解析打印；`--json` 里也只放摘要。 |
| 是否需要 status 报告 `/var/lib/envinit/backups` 等非状态类产物的体积？ | **不需要**。保持 status 聚焦闸门；备份由 `prune-backups` 管理。 |
| 锁占用判定用 `/proc/locks` 还是"读 pid + `processAlive`"？ | **优先 `/proc/locks`**（权威且完全只读）；`processAlive` 仅作 fallback，并在输出中标注"启发式"。 |

---

## 11. 本次核对中无法核实的断言

以下内容**未能在本机验证**（工作区为 macOS，目标平台为 Linux）：

1. `/proc/locks` 的字段格式与可用性（§7.4 的锁判定方案）。
2. `systemctl is-active envinit-network-rollback.timer` / `systemctl list-timers` 在目标发行版上的输出格式（§4.2 (18)）。
3. `interfacePCI()` 在非 DryRun 下 fallback 到 `ethtool -i`（`internal/runner/mst_config.go:837-851`）的实际行为——代码已核对，但未在目标机执行。
4. "9 个状态文件"这一口径的**原始成员**——已确认它只是前期口头分析的概数、非规格（见 §1.3），无需再核实；本文以 §4 的实际清单为准。
5. `docs/envinit-reset-state-design.md` 的**具体行为约定**（删除顺序、WARN 文案、是否获取 `apply.lock`、退出码）——本文只核对了它的 **target 命名表**（§1.2 覆盖矩阵与 §5.1-§5.17）与 §5.18"apply.lock 不是 target"的结论，确认与本文 §4.1 完全一致；其余章节未逐条核对。该文件在本次核对**开始时**尚不存在，写作过程中由另一条 lane 创建。

---

## 12. 落地记录

> 本节记录 2026-12-18 的实际落地：实现了什么、与本文的偏离、以及仍需在 `cmd/envinit/main.go` 中落地的改动。

### 12.1 已落地

- 新增包 `internal/status/`（8 个源文件 + 1 个测试文件，约 4900 行），实现 `env_init status`。
- `cmd/envinit/main.go` **只**增加 status 接线：`envinit/internal/status` import、`case "status": os.Exit(runStatus(os.Args[2:]))`、`commandSpecs()` 条目、`statusOptions` / `newStatusFlagSet` / `runStatus`。**未改动** `newRunFlagSet`、`loadPlanning*` 与任何 `--restart` / `--rerun-recorded` 代码。
- 实际提供的参数（与 §2.1 一致）：`--inventory`、`--bundle`、`--host`、`--sheet`、`--root`（默认 `/`）、`--json`、`--strict`。
- `--abandon-network-change` 已从 `cmd/envinit/main.go` 删除，**其能力并入 `env_init reset-state network-transaction`**。status 的任何输出（人类可读与 `--json`）都**不出现**该参数；所有出口一律写 `env_init reset-state <target>`，需要"先看再动"时给 `env_init reset-state <target> --dry-run`。
- §10 的 9 个待确认问题全部按本文建议落地；用户另确认：12 条清单外闸门**没有** reset-state 出口，`remedy` 一律是 `manual` + 现场人工处理；两份文档都声明 `envinit-routes.lock` **不是** target，status 只报告占用；提供 `--root`；`unknown` 不算失败，另加 `--strict`。

### 12.2 与本文的偏离

| # | 本文 | 实际落地 | 原因 |
| --- | --- | --- | --- |
| 1 | §4.2 共 20 项 | **21 项** | (18) 同时覆盖 `rollback-timer` 与 `rollback-snapshot` 两个独立 reset-state target；合成一项会让 `reset_state_target` 只能填一个。拆成 `rollback-timer`（systemd unit）与 `rollback-snapshot`（目录）两项，各自对应唯一 target。 |
| 2 | §5.2 把 12 条清单外闸门放进 `items` | 顶层新增 `gates` 数组 | 清单外闸门没有 `reset_state_target`，混进 `items` 会让"每项都有 target"这个不变量失效。`summary.gates` / `gates_blocking` / `gates_unknown` 单独计数。 |
| 3 | §5.2 `remedy.kind` 含 `none` | 取值只有 `flag` / `reset-state` / `manual` / `automatic`，**从不输出 `none`** | `none` 的原意是"没有 CLI 参数"，等价于 `manual` + `has_cli=false`。新增 `remedy.has_cli` 与 `remedy.dry_run`，并用 `summary.gaps` 统计没有 CLI 出口的条目。 |
| 4 | §7.3：新增纯判定函数，apply 与 status 共用 | **已按 §7.3 收敛**：`internal/status` 不 import `internal/runner`，判定搬进新包 `internal/stateeval`，两侧共用同一份实现 | 落地记录见 `docs/envinit-status-runner-convergence.md` §10。原先"携带只读副本"的偏离已消除。 |
| 5 | §6 退出码 | 与 §6 一致，并按 §10 建议加了 `--strict` | `0` 无阻塞；`1` 存在 `blocking == "yes"`，或 `--strict` 下存在任何 `unknown`；`2` 配置错误。实测见 §12.6。 |
| 6 | §10：`--root` 下不做锁判定 | 已实现 | 非 `/` 的 root 下锁判定 `method: skipped`、`held: unknown`；同时不做自动机器匹配（需 `--host`），依赖实时网卡 / systemd 的闸门降级为 `unknown`。 |

### 12.3 只读保证的实际边界

- 不写、不创建、不重命名、不删除任何文件；**不获取任何 flock**（锁占用只解析 `/proc/locks`，从不 `flock(LOCK_EX|LOCK_NB)`）；不 reload 后端；不停任何 unit。
- 允许的外部命令只有 `systemctl is-active` / `systemctl status` / `systemctl list-timers`、`ip -j -4 address show`、`sysctl -n`，且仅在 sysfs / `/proc` 无法判定时使用。§3 禁止的 `ethtool -i`、`nmcli`、`ip link set`、`sysctl -w`、`netplan apply`、`udevadm control --reload-rules` 一律不调用。
- 测试 `TestCollectNeverWritesToTheObservedRoot` 对整个观测 root 做前后快照比对（文件集合、大小、mode、mtime），确认 `Collect()` 不改动任何东西。
- **这些边界现在由结构保证，不靠约定**（2026-12-18 收敛后新增）：
  - `internal/status/import_boundary_test.go` 断言 `internal/status` 不 import `internal/runner`（传递性也检查）。
  - `internal/stateeval/readonly_test.go` 断言 `internal/stateeval` 里不出现写操作与 `exec.Command`（按**直接 import 与源码**扫描，不用 `go list -deps`——`path/filepath` 会传递性地把 `os` 带进来）。
  - 上面那几个只读命令全部经 `runReadOnlyQuery` 走**精确 argv 白名单**（`ip -j -4 address show dev <operand>` 正好 6 个参数、`sysctl -n <operand>` 正好 2 个，operand 另由 `queryOperandAllowed` 校验），其它命令名一律拒绝；`--root` 非 `/` 时直接拒绝执行并报 `unknown`。
  - `internal/status/source_reference_test.go` 断言每一处手写的 `internal/{runner,stateeval}/<file>.go:<line>` 引用都指向真实存在的文件、且行号不超出文件长度。

### 12.4 `/proc/locks` 解析（补充 §11 第 1 条）

§11 记录"本机（macOS）无法核实 `/proc/locks` 字段格式"。落地时按内核 `fs/locks.c` 的 `lock_get_status()` 输出格式实现并写进测试：

- 设备号 `MAJOR:MINOR` 用 `%02x`（**十六进制**），`INODE` 用 `%lu`（十进制）。按十进制解析会漏掉含 `a-f` 的设备号并误判其余——落地过程中正是这条断言先失败。
- 被阻塞的等待者单独成行，前缀 `-> `；它**不是**持有者，判定占用时必须跳过。
- inode 已消失的锁不打印身份字段，无法与路径匹配，直接丢弃；任何无法解析的行一律丢弃，**不读作"空闲"**。
- `/proc/locks` 不可读时降级到 `processAlive()` 启发式，并在输出里标注 `method: heuristic`。

### 12.5 `cmd/envinit/main.go` 的后续改动（已完成）

本节原先列出"仍需 owner 落地"的改动——删掉 `--abandon-network-change` 的四处引用，并同步 `cmd/envinit/plan_recovery_flags_test.go`。**这些现在都已落地**：

- `cmd/envinit/main.go` 里 `runOptions.abandonNetwork`、flag 注册、plan 下的显式拒绝、`app.AbandonNetworkChange` 赋值四处都已删除。
- `plan_recovery_flags_test.go` 已同步：`TestPlanRecoveryRejectsAbandonNetworkChangeUnderPlan` / `TestPlanRecoveryRejectsBothRecoveryFlagsUnderPlan` 合并为 `TestPlanRecoveryRejectsRemovedAbandonNetworkChangeFlag`（断言该 flag 现在被当作**未定义参数**拒绝），`TestPlanRecoveryDoesNotRejectApplyRecoveryFlags` 的 flag 列表里去掉了它。

`go build ./...`、`go vet ./cmd/envinit/`、`go test -count=1 ./cmd/envinit/` 现在退出码均为 `0`。

### 12.6 验证

`internal/status` 共 16 个测试，全部通过。自检命令与**原样**退出码：

| 命令 | 退出码 | 说明 |
| --- | --- | --- |
| `gofmt -l internal cmd` | `0`（无输出） | |
| `go test -count=1 ./internal/status/` | `0` | `ok envinit/internal/status` |
| `go build ./...` | `1` | 阻塞于 §12.5 第 1 条（`main.go:584`） |
| `go vet ./internal/status/ ./cmd/envinit/` | `1` | 同上 |
| `go test -count=1 ./internal/status/ ./cmd/envinit/` | `1` | `internal/status` ok；`cmd/envinit` build failed，同上 |

用 `-overlay`（只替换 `cmd/envinit/main.go` 与 `cmd/envinit/plan_recovery_flags_test.go`，**不写入仓库**）模拟 §12.5 落地后的状态，同一套命令全部通过：`go build` `0`、`go vet` `0`、`go test -count=1 ./internal/status/ ./cmd/envinit/` `0`。

> 上表与本段记录的是**接线当天**的状态（`go build ./...` 当时为 `1`）。§12.5 现已落地，`gofmt -l internal cmd` / `go build ./...` / `go vet ./...` / `go test -count=1 ./...` 现在全部退出码 `0`；`internal/status` 的测试数也已远超 16 个（含收敛后新增的 reader、import 边界、source 引用有效性等结构性测试）。

实测退出码（`--root` 指向临时目录）：空 root `0`；存在一个 `blocking == "yes"` 的项 `1`（加 `--strict` 仍为 `1`）；只有 `unknown` 时 `0`、加 `--strict` 为 `1`；`--bundle` 缺 `--inventory` 为 `2`；未知参数为 `2`；`--help` 为 `0`。

变异检查（改一处关键判定 → 确认 FAIL → 还原并校验 sha256 → 确认 PASS）：

| 变异 | 变异后 | 还原后 |
| --- | --- | --- |
| `exitCodeFor`：`Blocking > 0 \|\| GatesBlocking > 0` → `&&` | FAIL | PASS |
| `resetStateTargets` 去掉 `tmp-journal` | FAIL（`target()` 的未知 target 断言触发） | PASS |
| `writeFlockHolder`：不再跳过 `-> ` 阻塞行 | FAIL | PASS |
