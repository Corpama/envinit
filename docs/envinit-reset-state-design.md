# `env_init reset-state` 设计方案（讨论稿）

> 状态：**讨论稿，未实现**。本文只描述方案，代码尚未改动。
>
> 最近核对：2026-12-17，基于 v0.4.12.0（main：6af41f6）+ 工作区未提交改动。

本文所有 `file:line` 断言均在上述工作区上逐条 `read` 核对过；与任务书给出的行号有出入的地方，以本文标注的**实际行号**为准，并在 §12 列出差异。

---

## 1. 背景：为什么需要 `reset-state`

`envinit apply` 为了支持重跑/续跑，引入了大量持久化状态文件来"记录步骤与结果、校验进度与操作"，从而保护环境。代价是：这些状态同时也是**闸门**——一旦记录与当前配置不一致、记录损坏、或上次改动没走完，apply 就被硬拦住，而运维手里几乎没有合法的出口，只能手动 `rm`。

### 1.1 现有 3 个出口参数：互不正交、覆盖不全

`plan` / `apply` 共用 `newRunFlagSet`（`cmd/envinit/main.go:501-516`），其中与状态相关的只有 3 个：

| 参数 | 定义 | 实际行为 |
| --- | --- | --- |
| `--restart` | `main.go:509` | 清 `apply-progress.json` + `operations/*.json`（`internal/runner/apply_progress.go:41-49`：`removeApplyProgress()` + `clearOperationStates()`），然后全量重跑 |
| `--rerun-recorded` | `main.go:510` | **不删任何东西**，强制重跑已成功的操作（`internal/runner/operation_state.go:122-134`） |
| `--abandon-network-change` | `main.go:511` | `abandonNetworkChange()`（`internal/runner/network_restore.go:118-132`）：先 `restoreSuspendedNetworkFiles()`（把 `tx.RestoreFiles` 写回磁盘、删 `/run/envinit-network-changing`），再删 `network-transaction.json`，并把 `a.networkTransaction` 置 nil。**不动 apply progress，也不解除回滚定时器** |

三者的正交性问题：

1. `--restart` **不是"从头"**，只是"从头跑阶段"。它**不清** `network-transaction.json`、`rdma-probe.json`、`network-restore-todo.json`、`nic-bindings.json`、`network-files.json`、`sysctl-*`，也不解除回滚定时器。
2. `--restart` **要求 `--stages all`**（`main.go:547-549`），并且 **`plan` 直接拒绝**（`main.go:550-552`）。也就是说：为了清掉一个损坏的操作记录，运维必须重跑全流程，且不能先 `plan` 预览。
3. `--restart` / `--rerun-recorded` / `--abandon-network-change` 都是 `app.X = !dryRun && opts.X`（`main.go:564-566`），在 `plan` 下**静默失效**（`--restart` 除外，它被显式拒绝）。参数被解析、然后彻底丢弃。
4. `--rerun-recorded` 与 `--restart` 语义重叠但不包含：`--restart` 清记录 + 重跑阶段；`--rerun-recorded` 保留记录 + 只重跑已成功的操作。两者都**不能**只删记录而不跑。

### 1.2 覆盖矩阵：哪些状态有出口，哪些只能手 `rm`

`✔` = 该参数会清除/处理；`—` = 不碰；`✘` = 显式拒绝。

| 状态 / 闸门 | `--restart` | `--rerun-recorded` | `--abandon-network-change` | `reset-state`（本方案） |
| --- | --- | --- | --- | --- |
| `apply-progress.json` | ✔ | — | — | `progress` |
| `operations/*.json` | ✔ | —（不删，只重跑） | — | `operations` |
| `network-transaction.json` | — | — | ✔ | `network-transaction` |
| `/run/envinit-network-changing` | — | — | ✔ | `network-transaction` |
| `network-restore-todo.json` | — | — | ✔（恢复成功后删） | `network-transaction` |
| `rdma-probe.json` | — | — | — | `probe` |
| `network-files.json` | — | — | — | `network-ownership` |
| `network-deferred.json` | — | — | — | `network-deferred` |
| `nic-bindings.json` | — | — | — | `bindings` |
| `kernel-boot-config.json` | — | — | — | `kernel-boot` |
| `sysctl-transaction.json` | — | — | — | `sysctl-transaction` |
| `sysctl-ownership.json` | — | — | — | `sysctl-ownership` |
| `post-boot-physical.sha256` | — | — | — | `post-boot` |
| `mst-devices.json` | — | — | — | `mst` |
| `selected_interfaces` | — | — | — | `selected-interfaces` |
| 回滚定时器 `envinit-network-rollback.timer` | — | — | — | `rollback-timer` |
| `/var/lib/envinit/network-rollback/` | — | — | — | `rollback-snapshot` |
| network worker 请求/结果/日志 + unit | — | — | — | `network-worker` |
| `/var/lib/envinit/tmp-journal` | — | — | — | `tmp-journal` |
| 在 `plan` 下可用 | ✘ | 静默失效 | 静默失效 | 独立子命令，与 `plan` 无关 |
| 是否受 `--stages all` 限制 | 是 | 否 | 否 | **否**（无 `--stages`） |
| 是否只删不跑 | 否（清完就重跑） | 否（不删只重跑） | 否（会写回文件） | **是** |

### 1.3 完全没有出口、只能手动 `rm` 的闸门清单

以下每一项都会让 `apply` 硬失败，而现有 3 个参数**一个都覆盖不到**：

| # | 闸门 | 位置（已核对） | 现状 |
| --- | --- | --- | --- |
| 1 | `operations/*.json` 损坏 | `internal/runner/operation_state.go:89-91`（`has unreadable state`） | 硬报错，只能手 `rm` |
| 2 | `operations/*.json` ID / version 不符 | `operation_state.go:92-94`（`state identity mismatch`） | 硬报错，只能手 `rm` |
| 3 | `network-transaction.json` 解析失败 | `internal/runner/network_transaction.go:199-201` | 硬报错 |
| 4 | `network-transaction.json` fingerprint 与当前配置不符 | `network_transaction.go:202-204` | 硬报错；`--abandon-network-change` 可绕过，但要连带写回文件 |
| 5 | `network-transaction.json` phase 未知 | `network_transaction.go:231-235`（错误在 `:234`） | 硬报错 |
| 6 | `rdma-probe.json` 无法自动恢复 | `internal/runner/probe_recovery_linux.go:36`、`:39`、`:43`、`:46`、`:61`、`:66`（均为 `ErrManualIntervention`） | network/udev 阶段被拒（`internal/runner/app.go:283-285`，退出码 4） |
| 7 | `sysctl-transaction.json` 目标 / 物理绑定不符 | `internal/runner/sysctl_ownership.go:94-97`（错误在 `:96`） | 硬报错 |
| 8 | `/etc/sysctl.conf` 在 sysctl 事务期间被改 | `sysctl_ownership.go:98-100`（错误在 `:99`） | 硬报错 |
| 9 | `/run/envinit-network-changing` / `network-restore-todo.json` 恢复失败 | `internal/runner/network_restore.go:109-111`（`ErrManualIntervention`） | 硬报错 |
| 10 | 回滚定时器仍 armed | `internal/runner/network_rollback.go:111-118`（`reportPendingNetworkRollback`） | **不报错**，只打印提示；到点会静默回滚当前配置，只能裸 `systemctl stop envinit-network-rollback.timer` |
| 11 | network worker 异常 | `internal/runner/network_worker.go:86`、`:93`、`:109`、`:123` | 硬报错 |
| 12 | `kernel-boot-config.json` 损坏 | `internal/runner/stage_kernel.go:56-58`（`needs attention: invalid kernel boot configuration state`） | 硬报错，只能手 `rm` |
| 13 | `nic-bindings.json` 损坏 | `internal/runner/binding_state.go:29-31`（`cannot read saved NIC bindings`） | 硬报错，只能手 `rm` |
| 14 | `network-files.json` 损坏 / 版本不支持 | `internal/runner/network_ownership.go:43-45`、`:46-48`；`network_transaction.go:211-216` | 硬报错，只能手 `rm` |
| 15 | `apply-progress.json` 损坏 | `internal/runner/apply_progress.go:124-126` | 有出口（错误信息提示 `--restart`），但 `--restart` 要求 `--stages all` 且 `plan` 拒绝 |

第 12–14 项是本次核对中**新发现**的、任务书未列出的无出口闸门，一并纳入本方案。

---

## 2. 用户原始要求（逐字）

> "同时再加上一个，给一个env_init reset-state命令，在这个命令中要能实现让运维人员自行选择清除哪些限制，因为这属于手动清除了，不用再考虑所有的保护了，只不过给出相应的warn提示即可"

> "可以把--abandon-network-change去掉了，这部分我理解加入到env_init reset-state中即可了。"

关键语义：**运维手动清除，所以不再考虑保护，只给 warn 提示**。因此本方案：

- **不做任何确认**（**已决策**，用户答复："不需要额外确认"）：没有 y/N 提示、没有"输入主机名/输入 target 名字"二次确认、没有高危 target 的额外确认层、没有 `--yes` 开关。命令**先打印将做什么，然后直接执行**；
- 但**每个 target 清除时必须打印它放弃了哪一层保护**（§5）。由于执行不再有确认，高危 target 的 warn 文案必须足够醒目（§5.5、§5.10 使用 `DANGER:` / `ATTENTION - IRREVERSIBLE:` 前缀）；
- **`--dry-run` 是唯一的"先看再做"手段**（§3.1、§6.1）：运维应当在执行前先跑一次 `--dry-run`。

---

## 3. 命令形态

```
env_init reset-state <target>[,<target>...] [flags]
```

target 列表用与 `--stages` / `--check-stage` 相同的分隔规则（逗号、分号、竖线、空白），复用 `splitListValues`（`cmd/envinit/main.go:442-445`）。未知 target → 参数错误（退出码 2），并打印全部合法 target。

### 3.1 参数设计

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `--dry-run` | `false` | **只打印将做什么，不执行任何删除/写回/动作**。由于执行不再有任何确认（§2、§6.1），**`--dry-run` 是唯一的"先看再做"手段**：运维必须在执行前先跑一次 `env_init reset-state <target> --dry-run` 核对计划与 warn 文案，再去掉 `--dry-run` 真正执行 |
| `--no-restore` | `false` | 仅对 `network-transaction` 生效：跳过把 `tx.RestoreFiles` 写回磁盘（**已决策：默认写回**，见 §4.2） |
| `--bundle <path>` | 空 | 可选。仅用于在清除后打印"哪些记录会与当前配置不一致"的提示；**清除本身不需要它**（**待确认**） |
| `--inventory <path>` / `--host <id>` / `--sheet <name>` | 空 | 可选，同上；**待确认** |

**不提供的参数：**

- **没有 `--yes`**（**已决策**）：既然不做任何确认，`--yes` 已无意义，实现时不要保留该 flag，也不要为"兼容"把它做成 no-op。
- **没有 `--force` / `--confirm-*` / `--i-know-what-i-am-doing`**：任何形式的额外确认开关都与"不需要额外确认"的决策冲突。

### 3.2 关于 `--inventory` / `--bundle` / `--host` 的建议（待确认）

**建议：全部可选，且都不参与清除决策。**

理由：`reset-state` 是纯删除/纯动作，不需要解析配置、不需要匹配主机、不需要计算配置指纹（`applyConfigurationFingerprint()`，`apply_progress.go:232-253`）。强制要求 `--inventory` / `--bundle` 会把"清一个损坏的 JSON"变成"必须先有一份合法配置"，而现场恰恰常常是配置已经变了才需要清状态。

如果给了 `--bundle`（可选），命令可以额外打印一段**只读提示**，例如：

- 清 `progress` 后：当前 bundle 指纹与已保存的 `configuration_sha256` 是否一致（一致也照样清，因为是手动清）；
- 清 `network-ownership` 后：`defaults.network_ownership` 的取值是 `enforce` 还是 `warn`（`internal/spec/spec.go:278-282`，默认 `warn`），从而预告下次 apply 是否会被拒；
- 清 `sysctl-ownership` 后：本次 bundle 会退役多少个 sysctl key，而这些 key 的 `original_runtime` 已经无从恢复。

这段提示**不改变任何清除行为**，只是让 warn 更具体。是否实现列为待确认。

### 3.3 权限

`/var/lib/envinit/**` 是 root 私有（`0600` / `0700`），`rollback-timer` / `network-worker` 需要 `systemctl`。因此非 root 直接拒绝，返回配置错误（退出码 2），与 `prune-backups` 的处理一致（`cmd/envinit/main.go:308-310`）。`--dry-run` 是否允许非 root 列为待确认（建议允许只读打印，便于运维先看再 sudo）。

### 3.4 与执行锁的关系（待确认）

**建议：`reset-state` 在执行前非阻塞获取 `/var/lib/envinit/apply.lock`**，与 `apply` 用同一把锁（`internal/runner/execution_lock.go:26-49`），拿不到就打印 `describeLockHolder()`（`execution_lock.go:87-102`）并拒绝。

这样可以避免"正在 apply 的同时删它的状态文件"。注意：`apply.lock` **不是 target**（见 §5.18）。

---

## 4. 语义边界（最重要）

### 4.1 `reset-state` 是纯删除 / 纯动作（`network-transaction` 是唯一例外）

**除 `network-transaction` 这一个 target 之外，`reset-state` 不做任何回滚、不做任何恢复、不写回任何被 envinit 管理过的文件。**

它只做两类事：

1. **删除**指定的路径（文件 / 目录 / 目录下的 `*.json`）；
2. **执行一个动作**（仅 `rollback-timer` 停 timer；`network-worker` 额外要求 unit 不在跑）。

**唯一例外（已决策：默认写回）**：`network-transaction` target 除删除三个路径外，**还会先把 `tx.RestoreFiles` 里的被挂起 route replay 脚本写回磁盘**（复用 `restoreSuspendedNetworkFiles()`，`internal/runner/network_restore.go:56-88`）。写回的**确切范围**见 §4.2.1，它**不覆盖**持久化网络配置文件、udev 规则与 live 寻址。

它**不**：

- 不回滚网络配置（不改 `ip link` / `ip route` / `ip rule`，不 reload 后端）；
- 不回滚 sysctl 运行时值；
- 不把网卡 down；
- 不重跑任何 stage；
- 不重新生成任何记录。

### 4.2 `network-transaction` target 的确切语义（已决策：默认写回）

用户答复："写回"。因此 `reset-state network-transaction` **完全覆盖**原 `--abandon-network-change` 的能力，语义无损失。

#### 4.2.1 该 target 做什么

`env_init reset-state network-transaction` 按顺序做四件事：

| # | 动作 | 实现依据 |
| --- | --- | --- |
| 1 | **写回 `tx.RestoreFiles`**（被挂起的 route replay 脚本） | 复用 `restoreSuspendedNetworkFiles()`（`network_restore.go:56-88`），实际写盘在 `:68`：`atomicWriteFile(a.targetPath(path), []byte(tx.RestoreFiles[path]), 0o755)` |
| 2 | **删除 `/run/envinit-network-changing`** | `restoreSuspendedNetworkFiles()` 内部，`:75`（`fs.ErrNotExist` 容忍） |
| 3 | **删除 `/var/lib/envinit/network-restore-todo.json`** | `restoreSuspendedNetworkFiles()` 内部，`:84`（仅在无 pending 时删；见 §4.2.3） |
| 4 | **删除 `/var/lib/envinit/network-transaction.json`** | 由 `reset-state` 自己执行，对应原 `abandonNetworkChange()` 的 `network_restore.go:126-128` |

`--no-restore` 只关闭第 1 步（以及随之而来的"恢复成功才删 todo"语义），第 2–4 步照常执行。

#### 4.2.2 写回的确切范围（核实结果）

`tx.RestoreFiles` 在整个代码库中**只有一个写入点**：`suspendOwnedRouteReplay()`（`internal/runner/network_transaction.go:524-571`）的 `:558-566`。因此写回范围可以被精确界定：

**写回什么（`RestoreFiles` 里可能出现的路径）**——`network_transaction.go:547-550` 的过滤条件决定了候选集只来自 `tx.Old.Files`（即 `network-files.json` 归属清单）中满足以下之一者：

| 路径模式 | 常量 | 定义 |
| --- | --- | --- |
| `/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes` | `nmDispatcherFile` | `internal/runner/app.go:21` |
| `/etc/networkd-dispatcher/routable.d/config_rt_*.sh` | `routeDir` | `app.go:22` |
| `/usr/local/sbin/kunlun-config_rt_*.sh` | `localSbinDir` | `app.go:23` |

写入条件（`network_transaction.go:551-566`）：文件必须**存在于磁盘**（不存在则 skip，`:552-554`）；且该 path 尚未保存过（`:558`）；且磁盘内容的摘要必须**等于归属清单记录的摘要**（`:559-561`，不等则直接报错 `route replay file %s changed before suspension`，不保存）。保存的是**挂起前磁盘上的旧内容**（`:551` 读取、`:562` 存入 `tx.RestoreFiles[path] = string(data)`），随后该文件被覆盖成 `#!/bin/sh\n# envinit network transaction in progress\nexit 0\n`、mode `0755`（`:567`）。

此外 `suspendOwnedRouteReplay()` 有两个短路：

- `tx == nil || a.DryRun || !a.Bundle.ApplyNetworkImmediately()` → 直接 return nil（`:526`）。**延迟应用模式（`apply_network_immediately=false`）下 `RestoreFiles` 永远为空**，写回是 no-op；
- 拓扑与运行时路由都未变（`unchanged`，`:532-546`）→ 在写完 sentinel 后直接 return nil，`RestoreFiles` 仍为空。

**写回不覆盖什么（明确边界）**：

1. **不写回持久化网络配置文件**。`/etc/netplan/00-kunlun-*.yaml`、`10-kunlun-*.yaml`、`/etc/sysconfig/network-scripts/ifcfg-*` / `route-*` / `rule-*` 都被 `:547-550` 的过滤排除，永远不会进入 `RestoreFiles`。它们的内容仍记录在 `tx.Writes` / `tx.Next.Files` 里，写回完全不管。
2. **不写回 udev 规则**。`managementUdevFile`（`/etc/udev/rules.d/70-kunlun-management-net.rules`，`app.go:24`）与 `rdmaUdevFile`（`/etc/udev/rules.d/71-kunlun-rdma-net.rules`，`app.go:25`）同样不在过滤范围内。
3. **不恢复 live 寻址**。`restoreSuspendedNetworkFiles()` 的函数注释（`network_restore.go:53-55`）明确写着 *"never touches live addressing; the automatic rollback timer owns runtime recovery"*。不改 `ip link` / `ip addr` / `ip route` / `ip rule`，不 reload 网络后端。
4. **不恢复拓扑 / 链路 / bond**。`tx.Old.Topology` 不被应用。
5. **不恢复 sysctl**（运行时值与 `/etc/sysctl.conf` 都不动）。
6. **不碰 `network-files.json` / `network-deferred.json`**（那是 `network-ownership` / `network-deferred` target 的范围）。
7. **不解除回滚定时器**。`envinit-network-rollback.timer` 仍由 `rollback-timer` target 独立处理（§5.14）。
8. **不删除 `network-transaction.json`**——第 4 步由 `reset-state` 自己删，`restoreSuspendedNetworkFiles()` 只读它（`:42`、`:61`）。
9. **写回不备份当前磁盘内容**。`atomicWriteFile` → `AtomicReplacer.Replace` → `atomicReplace`（`internal/runner/atomic_replace.go:14-66`）只做"临时文件 → fsync → rename → 目录 fsync"，**不调用 `copyToBackup()`**（`internal/runner/atomic_file.go:19-75`）。也就是说，写回会**无备份地覆盖**这些路径上当前的 `exit 0` 空壳（或运维手工改过的内容）。
10. **权限位固定为 `0755`**（`network_restore.go:68`），不保留原文件的 mode。
11. **写回的是"挂起前的旧脚本"，不是"envinit 的目标新脚本"**。`tx.Next` 里的新内容不会被写入。

#### 4.2.3 写回失败时的行为（实现必须照抄）

`restoreSuspendedNetworkFiles()`（`network_restore.go:78-86`）的失败语义**不是"忽略错误继续"**：

- 任何一项写回失败或 sentinel 删除失败 → 收集进 `pending`（`:69`、`:76`）；
- `len(pending) > 0` → **写** `network-restore-todo.json`（`writeNetworkRestoreTodo("automatic restore did not complete", pending)`，`:79`），然后**返回错误**（`:80-82`）；
- 只有 `pending` 为空时才**删除** `network-restore-todo.json`（`:84`）。

因此 `reset-state network-transaction` 在写回失败时**不应该继续删 `network-transaction.json`**——那会同时丢掉 `tx.RestoreFiles`（唯一的恢复依据）和待办记录。实现必须：写回失败 → 保留 `network-transaction.json`、保留新写的 todo、把该 target 标记为失败（退出码 4）。

#### 4.2.4 `network-transaction.json` 损坏时的写回是 no-op

`restoreSuspendedNetworkFiles()` 通过 `readNetworkTransactionFile()`（`network_restore.go:38-51`）取事务；该函数在 **JSON 解析失败时返回 nil**（`:47-49`），`tx == nil` 时整个写回块被跳过（`:61`），只剩"删 sentinel + 删 todo"。

这正好覆盖 §1.3 第 3 项（`network-transaction.json` 解析失败 → 硬报错）这个无出口闸门：**清掉损坏的事务文件本身不需要写回**，但运维要清楚此时被挂起的脚本**不会**被恢复（warn 见 §5.4）。

#### 4.2.5 `--dry-run` 必须真正不写盘

`restoreSuspendedNetworkFiles()` 在 `a.DryRun` 时**第一件事就是 `return nil`**（`network_restore.go:57-59`）——即 dry-run 下它**既不写回、也不删 sentinel、不删 todo**，整段逻辑被跳过。

因此 `reset-state --dry-run` 的实现约束是：

- **不能**简单地把 `App{DryRun: true}` 传给 `restoreSuspendedNetworkFiles()` 然后继续执行第 2–4 步——那样 dry-run 会**真的删掉** sentinel / todo / `network-transaction.json`，与 §3.1 的承诺冲突；
- dry-run 必须是一条**独立的只读代码路径**：读取并打印 §6.1 要求的计划与 warn（含 `restore_files` 条目数与将被写回的路径列表），然后**直接返回**，不调用任何 `os.Remove` / `atomicWriteFile` / `systemctl`；
- 由于执行阶段已无任何确认（§6.1），`--dry-run` 是运维唯一的"先看再做"手段，这条约束是硬性的。

### 4.3 不做的事（明确排除）

- 不做自动修复（不重试、不重算指纹、不迁移旧 schema）；
- **除 `network-transaction` 的 suspended 文件写回之外，不做任何回滚或恢复**（见 §4.1、§4.2.2 的"写回不覆盖什么"）：不改 `ip link` / `ip route` / `ip rule`、不 reload 网络后端、不恢复 sysctl 运行时值、不 down 网卡、不写回持久化网络配置文件与 udev 规则、不恢复拓扑；
- **不做任何确认**（**已决策**）：没有 y/N 提示、没有输入名字二次确认、没有高危 target 的额外确认层、没有 `--yes`（见 §2、§3.1、§6.1）；
- 不替代 `--rerun-recorded`（见 §8.3）。

---

## 5. 每个 target 的 warn 文案

**每个 target 在执行前必须打印它放弃了哪一层保护。** 文案统一前缀 `WARN reset-state <target>:`，写到 stderr（保持 stdout 可解析），与 `printPlanningAdvisories`（`cmd/envinit/main.go:156-164`）的风格一致。

### 5.1 `progress`

- 路径：`/var/lib/envinit/apply-progress.json`（`internal/runner/apply_progress.go:20`；结构 `apply_progress.go:24-34`）
- warn：

```
WARN reset-state progress: 放弃"按 checkpoint 续跑"的保护。
WARN reset-state progress: 下一次 apply 会从 hostname 阶段重新执行全部 stage，已完成的阶段不再跳过；
WARN reset-state progress: 其中包含非幂等操作与 ipmitool 电源动作，这些动作会重新执行。
WARN reset-state progress: 注意 network/sysctl/mlxconfig/kernel 阶段本来就会在续跑时重新校验运行时
                            （apply_progress.go:60-65），所以清除 checkpoint 不会额外增加这四个阶段的风险。
```

### 5.2 `operations`

- 路径：`/var/lib/envinit/operations/*.json`（`internal/runner/operation_state.go:16`；文件名是操作 ID 的 sha256，`operation_state.go:75-78`）
- warn：

```
WARN reset-state operations: 放弃"上次已成功的操作不再重跑"的保护。
WARN reset-state operations: 所有记录为 success 的操作（厂商安装、固件、自定义命令、电源动作）都会在
                             下一次 apply 中重新执行；其中包含非幂等操作。
WARN reset-state operations: 正在运行/被中断的记录（status=running）本来就会重跑，清除它们不改变行为。
```

### 5.3 `probe`

- 路径：`/var/lib/envinit/rdma-probe.json`（`internal/runner/probe_existing.go:11`）
- warn：

```
WARN reset-state probe: 放弃"自动把探测网卡恢复原状"的保护。
WARN reset-state probe: 该记录表示一次 RDMA 网关探测被中断，网卡可能仍处于探测临时状态
                        （已被 ip link set up，但没有配置地址；prepareProbeLink，probe_recovery_linux.go:80-101）。
WARN reset-state probe: 本命令不会把该网卡 down，也不会撤销任何已做的 ip link 操作。
WARN reset-state probe: 清除后 network / udev 阶段不再被拒绝（app.go:283-285），但网卡状态需要你自行确认。
```

### 5.4 `network-transaction`

- 路径：`/var/lib/envinit/network-transaction.json`（`internal/runner/network_transaction.go:17`）
  + `/run/envinit-network-changing`（`internal/runner/network_restore.go:15`）
  + `/var/lib/envinit/network-restore-todo.json`（`network_restore.go:16`）
- 动作（**已决策：默认写回**，见 §4.2）：写回 `tx.RestoreFiles` + 删除上述三个路径
- warn：

```
WARN reset-state network-transaction: 放弃"未完成的网络改动必须先恢复或续跑"的保护。
WARN reset-state network-transaction: 一次未完成的网络改动记录将被丢弃，下一次 apply 会按当前配置
                                      重新开始一次新的网络事务，不会续跑旧事务。
WARN reset-state network-transaction: 本命令不会等待确认，打印完即执行。

WARN reset-state network-transaction: 将被写回的只有"被挂起的 route replay 脚本"，来源是
                                      tx.RestoreFiles（network_transaction.go:558-566 唯一写入点），
                                      范围仅限 /etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes、
                                      /etc/networkd-dispatcher/routable.d/config_rt_*.sh、
                                      /usr/local/sbin/kunlun-config_rt_*.sh（network_transaction.go:547-550）。
WARN reset-state network-transaction: 写回不会恢复已经被替换的持久化网络配置文件
                                      （/etc/netplan/*.yaml、ifcfg-*、route-*、rule-* 都不在写回范围），
                                      也不会写回 udev 规则（70-kunlun-management-net.rules、
                                      71-kunlun-rdma-net.rules）。
WARN reset-state network-transaction: 写回不会动 live 寻址：不改 ip link / ip addr / ip route / ip rule，
                                      不 reload 网络后端，不恢复拓扑与 bond
                                      （restoreSuspendedNetworkFiles 的注释明确 "never touches live
                                      addressing"，network_restore.go:53-55）。
WARN reset-state network-transaction: 写回会无备份地覆盖这些路径当前的 exit 0 空壳
                                      （atomicWriteFile 不调用 copyToBackup，
                                      atomic_replace.go:14-66、atomic_file.go:19-75），权限位固定 0755。
WARN reset-state network-transaction: /run/envinit-network-changing 标记会被删除，因此自动回滚脚本
                                      （network_rollback.go:203）与下一次 apply 都不会再尝试恢复被挂起的文件。
WARN reset-state network-transaction: 本命令不解除回滚定时器；若 envinit-network-rollback.timer 仍 armed，
                                      它会在到点时恢复"改动前"的配置，与本次清除无关
                                      （定时器由 rollback-timer target 独立处理）。
WARN reset-state network-transaction: 若 network-transaction.json 已损坏，写回是 no-op
                                      （readNetworkTransactionFile 解析失败返回 nil，
                                      network_restore.go:47-49），被挂起的脚本不会被恢复。
```

写回失败时（`restoreSuspendedNetworkFiles()` 返回错误，`network_restore.go:78-86`）追加：

```
WARN reset-state network-transaction: 写回未完成；network-transaction.json 与新写的
                                      network-restore-todo.json 都被保留（tx.RestoreFiles 是唯一恢复依据），
                                      本 target 标记为失败。请人工检查后再决定是否重试。
```

`--no-restore` 时追加：

```
WARN reset-state network-transaction: --no-restore：tx.RestoreFiles 不会写回，被挂起的 route replay 脚本
                                      将保持 "#!/bin/sh / exit 0" 空壳，RDMA 路由在重启或后端 reload 后
                                      不会被重新下发。
```

### 5.5 `network-ownership`（高危）

- 路径：`/var/lib/envinit/network-files.json`（`internal/runner/network_transaction.go:18`；读取与版本校验 `internal/runner/network_ownership.go:40-51`）
- **本命令不会等待确认，执行即生效**（已决策：不做任何确认，见 §2、§6.1）。因此本 target 的 warn 使用大写 `DANGER:` 前缀，并**必须完整打印，不得折叠、不得截断、不得受 `--quiet` 影响**。
- warn：

```
DANGER: reset-state network-ownership —— 本命令不会等待确认，执行即生效。
DANGER: 放弃"envinit 知道自己写过哪些网络文件"的保护，此操作不可逆（无备份、无 undo）。

ATTENTION - IRREVERSIBLE: 删除归属清单后，envinit 此前写过的所有网络文件
        （/etc/netplan/00-kunlun-*、10-kunlun-*、ifcfg-*、route-*、rule-*、
        /usr/local/sbin/kunlun-config_rt_*.sh、
        /etc/networkd-dispatcher/routable.d/config_rt_*.sh、
        /etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes）
        都会被当作外部内容。
ATTENTION - IRREVERSIBLE: 下一次 apply 在 defaults.network_ownership=enforce 下会拒绝覆盖这些文件：
        network_transaction.go:256-258（已归属路径被外部改动）、
        :275-277（待写路径被外部改动）、
        :300-302（目标路径无归属却已存在）、
        :437-439（预渲染阶段目标路径无归属）、
        network_ownership.go:130-132（退役路径被外部改动）。
ATTENTION - IRREVERSIBLE: 已知缺口：network_topology.go:283 的 bond 归属检查
        （"bond target %s exists without topology ownership"）与
        :272 的物理端口占用检查都不受 network_ownership 开关门控，
        清除归属清单后仍可能拦住 apply，且无法用 warn 模式绕过。
ATTENTION - IRREVERSIBLE: 本命令不删除、不备份、不还原这些网络文件本身；
        想先看清楚，请改用 --dry-run（本命令唯一的"先看再做"手段）。
```

### 5.6 `network-deferred`

- 路径：`/var/lib/envinit/network-deferred.json`（`internal/runner/network_restore.go:17`；结构 `network_restore.go:29-36`；认领逻辑 `adoptDeferredNetworkRecord`，`network_restore.go:160-192`）
- warn：

```
WARN reset-state network-deferred: 放弃"认领已完成但等待重启生效的网络改动"的保护。
WARN reset-state network-deferred: 这些文件已经是最终内容，但运行时收敛要等重启；清除记录后下一次事务
                                   不会再认领它们（network_restore.go:182-191），它们会被当作外部内容，
                                   风险与 network-ownership 相同（enforce 下会被拒）。
WARN reset-state network-deferred: 本命令不删除、不还原这些文件。
```

### 5.7 `bindings`

- 路径：`/var/lib/envinit/nic-bindings.json`（`internal/runner/binding_state.go:21`、`:121`；结构 `binding_state.go:11-15`）
- warn：

```
WARN reset-state bindings: 放弃"复用运维已确认的物理网卡映射"的保护。
WARN reset-state bindings: 下一次 apply 必须重新执行交互式 NIC Binding Review；
                           无人值守 / 无 TTY 的运行会因此失败（apply 要求 TTY，app.go:165-167）。
WARN reset-state bindings: 本命令不改变任何网卡命名、MAC 绑定或 udev 规则。
```

### 5.8 `kernel-boot`

- 路径：`/var/lib/envinit/kernel-boot-config.json`（`internal/runner/stage_kernel.go:18`；读取与校验 `stage_kernel.go:52-65`）
- warn：

```
WARN reset-state kernel-boot: 放弃"引导配置已生成、无需重复生成"的保护。
WARN reset-state kernel-boot: 下一次 apply 的 kernel 阶段会重新执行 update-grub / grub2-mkconfig
                              （detectBootConfigCommand，stage_kernel.go:87+），即使 /etc/default/grub 未变。
WARN reset-state kernel-boot: 本命令不修改 /etc/default/grub，也不回退已生成的引导配置。
```

### 5.9 `sysctl-transaction`

- 路径：`/var/lib/envinit/sysctl-transaction.json`（`internal/runner/sysctl_ownership.go:13`）
- warn：

```
WARN reset-state sysctl-transaction: 放弃"sysctl 事务必须先完成或续跑"的保护。
WARN reset-state sysctl-transaction: 已准备好的事务被丢弃；/etc/sysctl.conf 保持当前内容，
                                     它可能既不是 tx.Before 也不是 tx.Content（半成品）。
WARN reset-state sysctl-transaction: 本命令不恢复任何运行时 sysctl 值，也不重写 /etc/sysctl.conf。
WARN reset-state sysctl-transaction: sysctl-ownership.json 未被清除，被退役参数的原始运行时值仍然可恢复；
                                     若也要放弃那一层，请显式加上 sysctl-ownership。
```

### 5.10 `sysctl-ownership`（高危）

- 路径：`/var/lib/envinit/sysctl-ownership.json`（`internal/runner/sysctl_ownership.go:12`）
- **本命令不会等待确认，执行即生效**（已决策：不做任何确认，见 §2、§6.1）。因此本 target 的 warn 使用大写 `DANGER:` 前缀，并**必须完整打印，不得折叠、不得截断、不得受 `--quiet` 影响**。
- warn：

```
DANGER: reset-state sysctl-ownership —— 本命令不会等待确认，执行即生效。
DANGER: 放弃"能恢复被退役 sysctl 参数原始运行时值"的保护，此操作不可逆（无备份、无 undo）。

ATTENTION - IRREVERSIBLE: 删除后无法再恢复被退役 sysctl 参数的原始运行时值：
        applyOwnedSysctl 的退役恢复循环（sysctl_ownership.go:239-278）依赖
        old.OriginalRuntime；缺失时只能"仅退役持久化条目"
        （sysctl_ownership.go:260-263）。
ATTENTION - IRREVERSIBLE: 缺失归属历史会走 legacyOwnershipMissing 分支（sysctl_ownership.go:108-129）：
        /etc/sysctl.conf 中已存在且与模板同名的 key 会被标记为 unowned 并保留，
        不会被 envinit 接管，也不会被退役。
ATTENTION - IRREVERSIBLE: 本命令不恢复任何运行时 sysctl 值，也不重写 /etc/sysctl.conf；
        想先看清楚，请改用 --dry-run（本命令唯一的"先看再做"手段）。
```

### 5.11 `post-boot`

- 路径：`/var/lib/envinit/post-boot-physical.sha256`（`internal/runner/post_stage.go:401`）
- warn：

```
WARN reset-state post-boot: 放弃"物理指纹未变则不重启 post-boot 服务"的保护。
WARN reset-state post-boot: 下一次 apply 的 post 阶段会判定 physicalChanged=true
                            （post_stage.go:406）并 systemctl restart kunlun-post-boot.service
                            （post_stage.go:424-428），即使脚本与硬件都没有变化。
WARN reset-state post-boot: 若机器已在承载业务，这是一次计划外的 tuning 服务重启。
```

### 5.12 `mst`

- 路径：`/var/lib/envinit/mst-devices.json`（`internal/runner/mst_config.go:19`）
- warn：

```
WARN reset-state mst: 放弃"复用已校验的 MST mlxconfig 设备选择"的保护。
WARN reset-state mst: 下一次 apply 的 mlxconfig 阶段会重新进入交互式 MST Device Review
                      （mst_config.go:63-70 找不到有效记录后走 confirmMSTDevices）。
WARN reset-state mst: 说明：该文件损坏/旧 schema 本身不是硬闸门，现状是打一行
                      "ignore persisted MST mlxconfig device selection" 后回退到交互确认
                      （mst_config.go:67-69）；清除它只是把这条回退路径变成必然。
```

### 5.13 `selected-interfaces`

- 路径：`/var/lib/envinit/selected_interfaces`（`internal/runner/app.go:26`；写入 `internal/runner/stage_network.go:709-730`，实际写盘在 `:720`）
- warn：

```
WARN reset-state selected-interfaces: 放弃"rdma.service 知道该配置哪些 RDMA 接口"的保护。
WARN reset-state selected-interfaces: /etc/rdma/rdma_conf/selected_interfaces 是指向本文件的兼容符号链接
                                      （app.go:28、stage_network.go:732-761）；删除本文件会让该链接悬空。
WARN reset-state selected-interfaces: 在下一次 apply 重写本文件之前，rdma.service 可能不会配置预期的 RDMA 接口。
WARN reset-state selected-interfaces: 本命令不删除该符号链接，也不重启 rdma.service。
```

### 5.14 `rollback-timer`（动作，不是删文件）

- 目标：systemd unit `envinit-network-rollback.timer`（unit 基名 `internal/runner/network_rollback.go:16`，实际命令见 `:83`、`:106`）
- 动作：`systemctl stop envinit-network-rollback.timer`（必要时追加 `systemctl reset-failed`）
- warn：

```
WARN reset-state rollback-timer: 放弃"到点自动恢复改动前网络配置"的保护。
WARN reset-state rollback-timer: 停止定时器后，当前（可能不完整的）网络配置将保留，不再自动回滚。
WARN reset-state rollback-timer: 本命令不恢复任何配置；/var/lib/envinit/network-rollback/ 快照保持原样，
                                 仍可手动 systemctl start envinit-network-rollback.service 恢复。
```

### 5.15 `rollback-snapshot`

- 路径：`/var/lib/envinit/network-rollback/`（`network_rollback.go:17`；`snapshot.json` `:19`，`rollback.sh` `:18`，文件副本在 `files/` 子目录 `:60-74`）
- warn：

```
WARN reset-state rollback-snapshot: 放弃"自动回滚能力"的保护。
WARN reset-state rollback-snapshot: 删除快照后失去自动回滚能力：snapshot.json 与 rollback.sh 都不再存在，
                                    即使重新 arm 定时器也无内容可恢复；
                                    systemctl start envinit-network-rollback.service 将失败或空跑。
WARN reset-state rollback-snapshot: 本命令不恢复任何网络配置；已生效的改动保持原样。
```

### 5.16 `network-worker`

- 路径：`/var/lib/envinit/network-worker.json`（`internal/runner/network_worker.go:14`）、`network-worker-result.json`（`:15`）、`network-worker.log`（`:16`）+ unit `envinit-network-apply`（`:17`）
- **前置检查（必须）**：先用 `networkWorkerUnitAlive()`（`network_worker.go:233-247`）确认 unit **不在** `active` / `activating` / `reloading` / `deactivating`。若仍在跑 → **拒绝该 target**，打印 unit 状态，不删任何文件。
- warn：

```
WARN reset-state network-worker: 放弃"前台与后台 worker 状态一致"的保护。
WARN reset-state network-worker: 若 unit 仍在运行，清除其请求/结果文件会让正在跑的 worker 与本次运行状态不一致；
                                 前台会一直等到超时（network_worker.go:92-93）。
WARN reset-state network-worker: 本命令不会 stop / kill envinit-network-apply；unit 状态由你自行确认。
WARN reset-state network-worker: network-worker.log 是排障依据，删除后无法回溯上一次失败原因。
```

### 5.17 `tmp-journal`

- 路径：`/var/lib/envinit/tmp-journal`（`internal/runner/temp_journal.go:20`）
- warn：

```
WARN reset-state tmp-journal: 放弃"下次启动清扫被中断运行遗留临时产物"的保护。
WARN reset-state tmp-journal: 下一次 apply 不会再清扫被中断运行遗留的临时产物
                              （.envinit-atomic-*、.envinit-move-*、.envinit-dir-*、.envinit-backup-*、
                              .envinit-old-*、.apply-progress-*，temp_journal.go:25-32），
                              它们会留在 /etc、/usr/local/sbin 等系统目录。
WARN reset-state tmp-journal: 本命令只删除日志文件本身，不删除这些临时产物（sweepTempArtifacts 的语义是
                              "读日志 → 删产物 → 删日志"，temp_journal.go:93-117；这里只做最后一步）。
```

### 5.18 **不是** target：`/var/lib/envinit/apply.lock`

`apply.lock` **不提供** `reset-state` target，理由：

- 它是 flock 锁文件，锁由**文件描述符**持有，进程崩溃时内核自动释放，**删文件毫无作用**（`internal/runner/execution_lock.go:21` 的注释：`The descriptor owns the lock; a crash releases it without deleting the inode.`；加锁在 `:34`，释放在 `:41`）；
- 唯一有意义的操作是"确认没有别的 envinit 在跑"，这已经由 §3.4 的"执行前获取同一把锁"覆盖；
- 文件内容是 `executionLockHolder`（`execution_lock.go:14-19`），仅用于 `describeLockHolder()`（`:87-102`）打印持有者信息，删掉只会丢失排障线索。

文档明确：**`env_init reset-state apply-lock` 不存在**；遇到 `another envinit operation holds /var/lib/envinit/apply.lock` 时应按提示里的 `holder pid=... stage=... since=...` 去排查那个进程，而不是删文件。

### 5.19 **不是** target：`/run/lock/envinit-routes.lock`

`/run/lock/envinit-routes.lock` 同样**不提供** `reset-state` target。它是 `network_topology.go:298` 用 `acquireExecutionLock` 取得的 flock 锁文件，语义与 `apply.lock` 完全相同：锁由文件描述符持有，进程崩溃时内核自动释放，**删文件毫无作用**。与 `apply.lock` 的唯一区别是它只覆盖拓扑探测这一段，不是全局执行锁，因此 §3.4 的"执行前获取 `apply.lock`"并不能替代它。按 `docs/envinit-status-design.md` 的约定，`status` 只报告这把锁的占用情况，不提供任何清除出口。

文档明确：**`env_init reset-state routes-lock` 不存在**。

---

## 6. 行为约定

### 6.1 默认流程：先打印，再**直接执行**（无任何确认）

**已决策：不做任何确认。** 命令**先打印将做什么，然后直接执行，不等待任何输入**。

明确排除：

- **没有 y/N 提示**（不读 stdin，不需要 TTY）；
- **没有"输入主机名 / 输入 target 名字"二次确认**；
- **没有高危 target 的额外确认层**（`network-ownership` / `sysctl-ownership` 只把 warn 印得更醒目，见 §5.5、§5.10）；
- **没有 `--yes`**（已无意义，见 §3.1）。

流程：

1. **解析 target** → 未知 target 立即报错（退出码 2），不执行任何动作。
2. **权限检查** → 非 root 报错（退出码 2）。
3. **获取 apply.lock**（§3.4，待确认）。
4. **逐 target 打印计划**，每项包含：
   - 路径（`a.targetPath()` 解析后的真实路径）；
   - 是否存在；不存在 → `already absent`；
   - 大小 / 条目数（`operations` 打印 `*.json` 文件数与总字节；`rollback-snapshot` 打印 `files/` 下副本数；`network-ownership` 打印 `files` / `roles` / `runtime` 条目数）；
   - 关键字段摘要（`progress`：`host_id`、`configuration_sha256` 前 12 位、`completed_stages`、`current_stage`、`status`；`network-transaction`：`phase`、`fingerprint` 前 12 位、`writes` / `retired` / `restore_files` 条目数——`restore_files` 条目数即"将被写回的脚本数"，必须打印；`sysctl-transaction`：`desired_digest` 前 12 位、`old.entries` / `next.entries` 条目数；`bindings`：`configuration_sha256` 前 12 位、绑定条数）；
   - 该 target 的 warn 文案（§5）。
5. **`--dry-run` 到此为止**，不执行任何删除/写回/动作。
6. **否则立即执行**，逐项报告结果。**中间不插入任何交互**。

> **`--dry-run` 是唯一的"先看再做"手段。** 由于执行阶段不再有确认，运维**必须**先跑一次
> `env_init reset-state <target> --dry-run` 核对计划与 warn 文案，确认无误后再去掉 `--dry-run` 真正执行。
> 文档、`--help` 与每条 warn 都应提示这一顺序（§3.1、§5.5、§5.10）。

### 6.2 幂等与部分成功

- 目标不存在 → 打印 `already absent`，**不算失败**（幂等）。
- 每个 target 独立成败，**不因前一项失败而跳过后面**（避免"清到一半停住、还得再猜一次"）。
- 结束时打印汇总：`cleared: <n>`、`already absent: <n>`、`failed: <n>`，并逐项列出失败的 target 与原因。

### 6.3 输出通道

- 计划与结果 → stdout（便于 `tee` 留档）；
- warn 文案 → stderr（与 `printPlanningAdvisories` 一致，`cmd/envinit/main.go:541`）。

### 6.4 `network-worker` 的特殊处理

该 target 在"计划阶段"就做 unit 存活检查；unit 仍在跑 → 该 target 标记为 `skipped: unit envinit-network-apply is <state>`，**不删任何文件**，其余 target 照常执行。是否把这种情况算作失败（退出码 4）列为待确认；建议算失败，因为它与"运维明确要求清除"不符。

---

## 7. 退出码

建议沿用 `cmd/envinit/main.go:28-34` 的常量，不新增退出码：

| 退出码 | 常量 | 场景 | 理由 |
| --- | --- | --- | --- |
| 0 | `exitOK` | 全部 target 成功或 `already absent` | 幂等：目标已不存在是成功 |
| 2 | `exitConfigError` | 未知 target、缺少 target 参数、flag 解析失败、非 root | 都是"调用方式/环境不对"，与 `prune-backups` 的 root 检查一致（`main.go:308-310`）；`exitCode()` 已把 `configError` 映射到 2（`main.go:54-55`） |
| 4 | `exitManualIntervention` | 有 target 清除失败（含 `network-transaction` 写回失败、`network-worker` unit 仍在跑） | "需要人介入"正是 `ErrManualIntervention` 的定义（`internal/runner/errors.go:14-16`）；逐项报告哪些成功哪些失败，运维可只重跑失败的 target |

**`exitUserCanceled`（3）不再使用。** 已决策不做任何确认（§2、§6.1），命令从不读 stdin，因此不存在"用户取消"这一状态；`usage()` 里已写死的退出码说明（`main.go:1119`）无需为 `reset-state` 改动，但本命令自身不会返回 3。

**为什么不用 1（`exitStageFailure`）**：`reset-state` 没有 stage，1 会与"某个 stage 执行失败"混淆，自动化脚本无法区分"初始化失败"与"清理失败"。

**为什么不用 5+**：新增退出码会破坏 `usage()` 里已写死的说明（`main.go:1119`），且现有语义已经够用。

---

## 8. 与现有参数的关系

### 8.1 删除 `--abandon-network-change`（用户明确要求）

能力并入 `reset-state network-transaction`。需要改动的位置（均已 `read` 核对）：

| 位置 | 内容 | 处理 |
| --- | --- | --- |
| `cmd/envinit/main.go:511` | `fs.BoolVar(&opts.abandonNetwork, "abandon-network-change", ...)` | 删除该 flag 定义 |
| `cmd/envinit/main.go:496` | `runOptions.abandonNetwork` 字段 | 删除 |
| `cmd/envinit/main.go:566` | `app.AbandonNetworkChange = !dryRun && opts.abandonNetwork` | 删除 |
| `internal/runner/app.go:81` | `AbandonNetworkChange bool` 字段 | 删除 |
| `internal/runner/app.go:200-204` | `Apply()` 里的 `if a.AbandonNetworkChange { abandonNetworkChange() }` 分支 | 删除（块为 `:200-204`，任务书给的 `:200-203` 少一行右花括号） |
| `internal/runner/network_restore.go:118-132` | `abandonNetworkChange()`（注释 `:116-117`，函数 `:118-132`） | 删除函数；**`restoreSuspendedNetworkFiles()`（`:56-88`）必须保留**，供 `reset-state network-transaction` 与 `recoverInterruptedNetworkChange()`（`:99-114`）复用 |
| `internal/runner/network_restore_test.go:63-79` | `TestAbandonNetworkChangeClearsUnfinishedTransaction`（任务书给的 `:63-78` 少一行右花括号） | 改写为 `reset-state network-transaction` 的等价测试，或删除 |
| `README.md:456` | 参数表里的 `--abandon-network-change` 行 | 改为指向 `env_init reset-state network-transaction` |
| `README.md:884` | "确认旧配置可以放弃时加 `--abandon-network-change`" | 改写 |
| `README.md:2363` | 附录 A 里的 `sudo ./env_init apply ... --abandon-network-change` | 改写 |
| `cmd/envinit/main.go:1068-1101` | `commandSpecs()` | **新增** `reset-state` 条目（当前 6 个条目不含它） |
| `cmd/envinit/main.go:84-107` | `main()` 的 `switch os.Args[1]` | **新增** `case "reset-state":` |

同时注意：`docs/operation-record-fingerprint-bugfix.md:171` 已经写明"`--abandon-network-change` 会被移除，其能力并入 `reset-state network-transaction`"，两份文档的结论一致（该文件为工作区未跟踪文件，本方案不修改它）。

**遗留问题**：`--abandon-network-change` 目前在 `plan` 下静默失效（`main.go:566` 的 `!dryRun &&`），而 `docs/operation-record-fingerprint-bugfix.md:164` 提议过"`--abandon-network-change is supported only by apply, not plan`"。删除该参数后，这条 plan 拦截自然消失（`reset-state` 是独立子命令，与 `plan` 无关）。

### 8.2 `--restart`（待确认）

三个选项：

| 选项 | 说明 |
| --- | --- |
| **A. 保留（建议）** | 语义清晰："清记录 + 全量重跑"，与 `reset-state` 的"只清不跑"是两种不同意图，运维两个都需要 |
| B. 改为 `reset-state progress,operations` 的别名 | 会丢掉"清完立刻重跑"这个意图；且 `reset-state` 不接受 `--stages`，别名会引入语义歧义 |
| C. 删除 | 破坏现有运维手册与自动化脚本 |

**建议 A（保留）**，但要求在文档与 `--help` 里写清两者差异：

- `--restart`：清 `progress` + `operations`，**然后立即重跑全部 stage**；要求 `--stages all`；`plan` 拒绝。
- `reset-state progress,operations`：只清，**不跑任何东西**；无 `--stages` 限制；可用于"先清干净、再单独 `plan` 预览、最后 `apply`"。

### 8.3 `--rerun-recorded`（建议保留，待确认）

语义与 `reset-state` **本质不同**：

- `--rerun-recorded`：**不删记录**，只强制重跑已成功的操作（`operation_state.go:122-134`），跳过判定被绕过，记录仍会被更新（`attempts`、`first_success_at` 保留，`operation_state.go:136`、`:180-184`）；
- `reset-state operations`：**删记录**，下次 apply 走"无记录"路径，`attempts` 从 1 重新计数，`first_success_at` 丢失。

`reset-state` **不替代** `--rerun-recorded`。建议保留，并列为待确认。

### 8.4 关键改进：`reset-state operations` 不受 `--stages all` 限制

`--restart` 目前要求 `--stages all`（`main.go:547-549`），所以"为了清一个损坏的操作记录必须重跑全流程"这个别扭问题仍在。

`reset-state` 是独立子命令，**没有 `--stages` 参数**，因此：

- `env_init reset-state operations` 可以只清记录，不触发任何执行；
- 之后运维可以先 `env_init plan ...` 预览，再决定 `apply --stages <某几个>`；
- 这正是本方案相对 `--restart` 的核心增量之一。

---

## 9. 与 `status` 的关系

配套文档：[`docs/envinit-status-design.md`](envinit-status-design.md)（由另一条 lane 同时编写；本方案**不创建**该文件，仅做链接）。

约定：

1. `env_init status` 报告每个状态文件的**存在性、关键字段、它当前是否构成闸门**；
2. 当某个状态构成闸门时，`status` 给出的"清除它的确切命令"**应当就是** `env_init reset-state <target>`；
3. 两份文档共用**同一套 target 命名**（§5 的 17 个 target），不得各自发明别名；
4. `status` 只读，`reset-state` 只删/只动作；两者都不回滚、不修复。

`status` 侧的示例输出（供对齐用，非本方案实现范围）：

```
network-transaction  BLOCKING  /var/lib/envinit/network-transaction.json (phase=retired)
                              clear it: env_init reset-state network-transaction
probe                BLOCKING  /var/lib/envinit/rdma-probe.json (interface=xgbe1)
                              clear it: env_init reset-state probe
apply.lock           HELD      holder pid=12345 stage=network  (not a reset-state target)
```

---

## 10. 不在范围内

明确排除，避免实现时范围膨胀：

- **不做自动修复**：不重试、不重算指纹、不迁移旧 schema、不补写缺失字段；
- **不做回滚**：不改 `ip link` / `ip route` / `ip rule`、不 reload 网络后端、不恢复 sysctl 运行时值、不 down 网卡、不重启任何服务（`post-boot` / `selected-interfaces` 的 warn 已说明"本命令不重启"）。**唯一例外是 `network-transaction` 的 suspended route replay 脚本写回**（§4.2），它不是回滚，也不覆盖持久化配置文件与 live 寻址；
- **不做任何确认**（**已决策**，用户答复："不需要额外确认"）：用户明确要求"不用再考虑所有的保护了，只不过给出相应的 warn 提示即可"。不设计 y/N 提示、"输入主机名确认"、"输入 target 名字确认"、"高危 target 需要额外 flag"、"两次确认"；**不提供 `--yes`**。所有保护都退化为 warn 文案，`--dry-run` 是唯一的"先看再做"手段；
- **不替代 `--rerun-recorded`**（§8.3）；
- **不替代 `--restart`**（§8.2，保留）；
- **不提供 `apply.lock` target**（§5.18）；
- **不删除 envinit 写过的受管文件本身**（`network-ownership` / `network-deferred` / `selected-interfaces` / `post-boot` 只删记录，不删内容；`network-transaction` 只写回 §4.2.2 列出的三类 route replay 脚本）；
- **不清理 `/var/lib/envinit/backups/`**（那是 `prune-backups` 的职责，`main.go:293-320`）；
- **不提供 target 之间的依赖推导**（例如"清 `network-transaction` 自动带上 `network-deferred`"）——运维自行选择，命令只负责 warn。

---

## 11. 待确认问题

> **已决策（2026-12-17，用户拍板）**：第 1、2、10 条。决策内容见下表"决策"列；相关章节已同步更新（§2、§3.1、§4.1、§4.2、§4.3、§5.4、§5.5、§5.10、§6.1、§7、§10）。
>
> 其余条目仍为**待确认**。

| # | 状态 | 问题 | 决策 / 我的建议 |
| --- | --- | --- | --- |
| 1 | **已决策** | `reset-state network-transaction` 是否默认把 `tx.RestoreFiles` 写回磁盘（原 `abandonNetworkChange()` 的行为，`network_restore.go:123`）？不写回的话，被挂起的 route replay 脚本会永久保持 `exit 0` 空壳（`network_transaction.go:567`），RDMA 路由在重启/后端 reload 后不会重新下发。 | **已决策：默认写回**（用户答复："写回"）。复用 `restoreSuspendedNetworkFiles()`，保留 `--no-restore` 作为关闭开关。写回的**确切范围与不覆盖范围**见 §4.2.2；失败语义见 §4.2.3；`--dry-run` 约束见 §4.2.5。 |
| 2 | **已决策** | 是否保留执行前的单次 y/N 确认？ | **已决策：不做任何确认**（用户答复："不需要额外确认"）。没有 y/N 提示、没有输入名字二次确认、没有高危 target 的额外确认层；**`--yes` 参数移除**；先打印计划后直接执行。`--dry-run` 成为唯一的"先看再做"手段。见 §2、§3.1、§6.1。 |
| 3 | 待确认 | `--restart` 保留 / 改为 `reset-state progress,operations` 的别名 / 删除？ | **保留**。它语义清晰（清记录 + 全量重跑），与 `reset-state` 的"只清不跑"是两种意图；改为别名会丢掉"清完立刻重跑"并引入 `--stages` 语义歧义。 |
| 4 | 待确认 | `--rerun-recorded` 是否保留？ | **保留**。它不删记录、只强制重跑已成功操作（`operation_state.go:122-134`），与 `reset-state operations` 的"删记录"本质不同，`reset-state` 不替代它。 |
| 5 | 待确认 | 是否需要 `--inventory` / `--bundle` / `--host`？ | **全部可选，且不参与清除决策**。纯删除不需要配置指纹；强制要求会把"清一个损坏的 JSON"变成"必须先有合法配置"。给了 `--bundle` 可额外打印"清除后哪些记录会与当前配置不一致"的只读提示，不改变行为。 |
| 6 | 待确认 | `reset-state` 是否在执行前获取 `/var/lib/envinit/apply.lock`？ | **建议获取（非阻塞）**，拿不到就打印 `describeLockHolder()` 并拒绝，避免与正在跑的 apply 竞争。`apply.lock` 本身不是 target（§5.18）。 |
| 7 | 待确认 | `network-worker` target 在 unit 仍在运行时，是"拒绝并算失败（退出码 4）"还是"跳过并算成功"？ | **算失败（4）**，因为这与运维"明确要求清除"不符；其余 target 照常执行，逐项报告。 |
| 8 | 待确认 | `reset-state tmp-journal` 是否也清扫日志里记录的临时产物？ | **否，只删日志文件本身**。清扫产物是 `sweepTempArtifacts()`（`temp_journal.go:93-117`）的职责，它有"只删匹配前缀 + 跳过存活进程"的安全判定；`reset-state` 只做最后一步（删日志），并在 warn 里说明产物会残留。 |
| 9 | 待确认 | `reset-state selected-interfaces` 是否也处理 `/etc/rdma/rdma_conf/selected_interfaces` 兼容符号链接（`app.go:28`）？ | **不处理**，只删 `/var/lib/envinit/selected_interfaces`，并在 warn 里说明链接会悬空、rdma.service 在下次 apply 前可能不配置预期接口。理由：不在 `/var/lib/envinit` 下的受管文件不属于"状态"。 |
| 10 | **已决策** | 是否为高危 target（`network-ownership`、`sysctl-ownership`）提供更强的提示？ | **已决策：只加强 warn 文案，不加强确认流程**（与用户"不需要额外确认"一致）。§5.5 / §5.10 已改用大写 `DANGER:` / `ATTENTION - IRREVERSIBLE:` 前缀，明确写出"本命令不会等待确认，执行即生效"，并列出具体会被拒的代码位置（含 `network_topology.go:283` 的已知缺口）。 |
| 11 | 待确认 | `--dry-run` 是否允许非 root？ | **建议允许**只读打印（便于运维先看再 sudo），执行模式仍要求 root。由于 `--dry-run` 现在是唯一的"先看再做"手段，放开非 root 的价值更高。 |
| 12 | 待确认 | 部分成功时是否仍返回非 0？ | **返回 4**（`exitManualIntervention`），逐项列出成功/失败，运维可只重跑失败项。不用 1，因为 `reset-state` 没有 stage。 |
| 13 | 待确认 | `reset-state` 是否需要 `--target` 之外的 `--all`？ | **不提供**。用户要求"自行选择清除哪些限制"；`--all` 会绕过"选择"这一步，且 17 个 target 里有多个高危项。在"无任何确认"的决策下 `--all` 的风险更高，建议直接不做。 |

---

## 12. 与任务书行号的差异（核对记录）

任务书给出的行号与实际 `read` 结果不一致的地方，以本文为准：

| 断言 | 任务书 | 实际 |
| --- | --- | --- |
| `--restart` 清 progress + operations | `apply_progress.go:41-48` | `apply_progress.go:41-49`（多一行右花括号） |
| `Apply()` 里的 `AbandonNetworkChange` 分支 | `app.go:200-203` | `app.go:200-204` |
| probe 阻塞 network/udev | `app.go:282-286` | 错误返回在 `app.go:284`，块为 `:283-285` |
| `network-transaction.json` phase 未知 | `network_transaction.go:234-238` | 错误返回在 `:234`，`switch` 块为 `:231-235` |
| sysctl 事务目标/绑定不符 | `sysctl_ownership.go:94-96` | 错误返回在 `:96`，块为 `:94-97` |
| `sysctl.conf` 事务期间被改 | `sysctl_ownership.go:99-101` | 错误返回在 `:99`，块为 `:98-100` |
| sysctl 降级逻辑 | `sysctl_ownership.go:112-118` | 归属缺失分支为 `:108-129`（`logf` 在 `:114`）；原始运行时值恢复依赖在 `:239-278`（缺失时 `:260-263`） |
| `network-ownership` enforce 检查 | `network_transaction.go:249-278,293-303` | enforce 判断在 `:256-258`、`:275-277`、`:300-302`、`:437-439`，另有 `network_ownership.go:130-132` |
| `binding_state.go` 结构 | `binding_state.go:10-14` | `binding_state.go:11-15`（路径在 `:21`、`:121`） |
| `TestAbandonNetworkChangeClearsUnfinishedTransaction` | `network_restore_test.go:63-78` | `network_restore_test.go:63-79` |
| `rollback-timer` unit | `network_rollback.go:16` | `:16` 是基名 `envinit-network-rollback`，实际 unit 为 `<基名>.timer`（`:83`、`:106`） |
| `network-worker` 硬报错 | `network_worker.go:86,93,109,123` | 一致 |
| `network_topology.go:283` bond 归属检查不受开关门控 | `:283` | 一致；已用 grep 确认 `network_topology.go` 内除该错误文案外无任何 `Ownership` 引用 |

---

## 13. 落地记录（实现完成后的实际情况）

实现位置：

- 入口：`internal/runner/reset_state.go` 的 `runner.RunResetState(args []string, stdout, stderr io.Writer) int`（返回退出码，不调用 `os.Exit`）；
- 17 个 target 的注册表、plan/apply/warnings：`internal/runner/reset_state_targets.go`；
- 测试：`internal/runner/reset_state_test.go`（22 个用例）。

### 13.1 与本文档的差异（全部为实现侧收敛，理由如下）

| # | 差异 | 理由 |
| --- | --- | --- |
| 1 | `--dry-run` **不获取** `apply.lock`（§3.4 写的是"执行前获取同一把锁"） | `acquireExecutionLock` 会 `O_CREATE` 出锁文件并 `MkdirAll` 父目录，这与 §4.2.5 的"dry-run 真正不写盘"直接冲突。dry-run 因此也不会发现并发 envinit，命令会打印一行 note 说明这一点 |
| 2 | 参数可以写在 target 之后（`reset-state network-transaction --dry-run`） | Go 的 `flag` 包遇到第一个位置参数就停止解析，不做处理会把 `--dry-run` 当成 target。实现为"每消费一个位置参数就重新 Parse 剩余部分" |
| 3 | 写回失败时，`/run/envinit-network-changing` 仍然会被删除 | 这是 `restoreSuspendedNetworkFiles()` 的既有行为（`network_restore.go:75-77` 先删 sentinel，再判断 pending）。本命令只在它之上追加"**不删** `network-transaction.json`"这一条硬约束，并保留它刚写出的 `network-restore-todo.json` |
| 4 | 状态文件损坏（JSON 解析失败）不算失败 | reset-state 的存在目的就是清理这类残留。plan 阶段打印 `unparseable: ...` / `unreadable: ...`，apply 照常删除，退出码仍为 `0` |
| 5 | 路径 `stat` 失败（权限等）计为"present"，不报 `already absent` | 对一个读不到的文件声称"本来就不存在"是虚假保证；执行模式是 root，一定能读到 |
| 6 | `--bundle` 读不到时只打 note，不报错 | §11 #5 已决定它只提供只读提示，因此它失败不影响任何清除行为 |
| 7 | `operations` 只删 `*.json`，保留目录本身与非 JSON 文件 | 与 `operationStatePath()` 的记录形态一致，避免误删目录里的其它排障文件 |
| 8 | `rollback-snapshot` 用 `os.RemoveAll` 删整个目录 | 快照目录里除 `snapshot.json` / `rollback.sh` 外还有 `files/` 下的逐文件副本，只删两个文件会留下半截快照 |

### 13.2 实际行为速查（17 个 target）

| target | 实际删除 / 动作 | 额外副作用 |
| --- | --- | --- |
| `progress` | `/var/lib/envinit/apply-progress.json` | 无 |
| `operations` | `/var/lib/envinit/operations/*.json` | 目录与非 JSON 文件保留 |
| `probe` | `/var/lib/envinit/rdma-probe.json` | 不 down 网卡、不撤销任何 `ip link` |
| `network-transaction` | 写回 `tx.RestoreFiles` → 删 `/run/envinit-network-changing`、`/var/lib/envinit/network-restore-todo.json`、`/var/lib/envinit/network-transaction.json` | 写回失败则**保留** transaction 文件与新写的 todo，target 失败 |
| `network-ownership` | `/var/lib/envinit/network-files.json` | 高危 warn；不删/不备份任何网络文件 |
| `network-deferred` | `/var/lib/envinit/network-deferred.json` | 不删/不还原已写文件 |
| `bindings` | `/var/lib/envinit/nic-bindings.json` | 不改命名/MAC/udev |
| `kernel-boot` | `/var/lib/envinit/kernel-boot-config.json` | 不改 `/etc/default/grub` |
| `sysctl-transaction` | `/var/lib/envinit/sysctl-transaction.json` | 不恢复运行时 sysctl、不重写 `/etc/sysctl.conf` |
| `sysctl-ownership` | `/var/lib/envinit/sysctl-ownership.json` | 高危 warn；被退役参数的原始运行时值永久不可恢复 |
| `post-boot` | `/var/lib/envinit/post-boot-physical.sha256` | 无 |
| `mst` | `/var/lib/envinit/mst-devices.json` | 无 |
| `selected-interfaces` | `/var/lib/envinit/selected_interfaces` | `/etc/rdma/rdma_conf/selected_interfaces` 符号链接**悬空**（不删链接、不重启 `rdma.service`） |
| `rollback-timer` | `systemctl stop envinit-network-rollback.timer` + `reset-failed` | 仅在 timer 处于 active/activating/reloading/deactivating 时执行；否则报 `already absent`；快照不动 |
| `rollback-snapshot` | 整个 `/var/lib/envinit/network-rollback/` | 失去自动回滚能力 |
| `network-worker` | `network-worker.json`、`network-worker-result.json`、`network-worker.log` | unit 存活时 precheck 直接失败（退出码 4），其余 target 照常执行 |
| `tmp-journal` | `/var/lib/envinit/tmp-journal` | **不**清扫它记录的临时产物 |

退出码：`0`（全部成功 / 全部 already absent）、`2`（未知或缺失 target、参数解析失败、非 root 执行）、`4`（任一 target 失败，或拿不到 `apply.lock`）。不使用 `3`（`exitUserCanceled`），因为本命令不读 stdin。

### 13.3 `--dry-run` 只读路径的保证

代码位置：`internal/runner/reset_state.go` 的 `runResetState()` —— dry-run 分支在打印计划后 `return resetStateExitOK`，**第二阶段（mutation）整段不可达**；同时 dry-run 分支不调用 `env.acquireLock`。`resetStateRun.app` 的 `App.DryRun` 始终为 `false`，即不依赖 `restoreSuspendedNetworkFiles()` 里的 `a.DryRun` 早退（`network_restore.go:57-59`）来"顺带"抑制写入——那样仍然会删 sentinel/todo/transaction。

测试：`TestResetStateDryRunWritesAndDeletesNothing` 在跑命令前后对整个 root 做逐文件快照（mode + size + sha256），断言零差异，并额外断言 `apply.lock` 未被创建、`stopTimer` 未被调用。该用例已通过变异检查验证：去掉 dry-run 的提前 `return` 后测试 FAIL（同时报出 created 与 removed），恢复后 PASS。

### 13.4 写回失败不删 transaction 的保证

代码位置：`internal/runner/reset_state_targets.go` 的 `resetStateNetworkTransactionTarget().apply` —— `restoreSuspendedNetworkFiles()` 返回错误时立即 `return`，不执行后面的 `removePath(networkTransactionFile)`。

测试：`TestResetStateNetworkTransactionKeepsTransactionWhenWriteBackFails`（把 restore 目标的父目录做成普通文件，使 `atomicReplace` 的 `MkdirAll` 必然失败，对 root 同样成立）。断言退出码 4、`network-transaction.json` 字节级未变、`network-restore-todo.json` 已写入。该用例已通过变异检查验证：把 `return` 改成忽略错误后测试 FAIL（退出码变成 0），恢复后 PASS。

### 13.5 `--abandon-network-change` 的移除

已删除：`internal/runner/app.go` 的 `AbandonNetworkChange` 字段（原 `:81`）与 `Apply()` 分支（原 `:200-204`）；`internal/runner/network_restore.go` 的 `abandonNetworkChange()`（原 `:118-132`）；`internal/runner/network_restore_test.go` 的 `TestAbandonNetworkChangeClearsUnfinishedTransaction`（原 `:63-79`，等价覆盖已迁到 `reset_state_test.go`）。`restoreSuspendedNetworkFiles()` 原样保留。

`cmd/envinit/main.go` 不在本次改动范围内：其中的 `--abandon-network-change` flag 定义、`plan` 分支校验与 `app.AbandonNetworkChange = ...` 赋值需由 CLI 侧一并删除，`reset-state` 子命令也需在 `switch os.Args[1]` 中注册为 `runner.RunResetState`。在这三处落地之前，`go build ./...` 会因 `app.AbandonNetworkChange undefined` 报错（`internal/runner` 自身可独立编译、vet、测试通过）。

README 已同步：`--abandon-network-change` 的三处提及全部删除，并新增 `### 5.11 reset-state：手动清除状态闸门`。
