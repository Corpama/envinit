# env_init status ↔ runner 副本清单（阶段 0 盘点）

本文是 `docs/envinit-status-runner-convergence.md` §5.1 阶段 0 的产出：把 `internal/status`
里与 `internal/runner` 重复的**路径常量**、**磁盘记录结构体**、**判定函数**逐条列出来，
并给出阶段 1 的实际落地位置。阶段 2（搬纯函数）不在本文的落地范围内，只标注目标位置。

## 0. 约定

- **行号基准**：表中 `status 位置` 与 `runner 原件` 的行号都是 **commit `d89a832`（阶段 1 之前）**
  的行号，用 `git show HEAD:<file>` 复核。阶段 1 搬走定义后这些行号会失效，因此本文同时给出
  落地后的 `stateeval` 位置。
- **"读什么"**：该符号在运行时读取的外部输入（文件、目录、命令、网卡、已解析的 bundle/record）。
  只读已加载到内存的 `e.bundle` / `e.machine` 记为"bundle + record"。
- **"纯否"**：**是** = 只依赖入参/内存数据，无文件、进程、网络、时钟访问；**否** = 会访问文件系统、
  执行命令、读网卡或读时钟（只读也算不纯，因为要靠注入 reader 才能共享）。
- **"目标位置"**：`stateeval` = 单一副本放进 `internal/stateeval`；`留在 status` = status 独有，
  没有 runner 原件；`待定（阶段 2）` = 需要先注入 reader 或确认语义才能搬。

## 1. 完整性如何验证

本表不是从 §1.2 抄来的，而是用下面这些检索穷举出来的；每一条都给出命令与命中数，便于复核。

| 检索目的 | 命令 | 结果 |
| --- | --- | --- |
| status 全部顶层声明 | `git show HEAD:internal/status/env.go \| grep -n "^type \|^const \|^var \|^\s*\w* = \""`（对 `items.go` / `locks.go` / `gates.go` / `commands.go` / `remedy.go` 同理） | 37 个路径/单元常量 + 1 个 `var requiredKernelCmdline` + 22 个记录结构体（另有 1 个 worker 结果的匿名结构体）+ status 自有类型（`env`、`readResult`、`itemBuilder`、`lockState`、`procLockEntry`、`Options`/`Report` 等） |
| status 全部函数 | `git show HEAD:internal/status/*.go \| grep -n "^func "`（排除 `_test.go`） | 逐个判定，见 §4/§5 |
| status 自述的副本 | `grep -rn "replica\|replicates\|mirrors\|kept identical" internal/status` | 22 处注释，全部在 §2–§4 有对应行 |
| runner 全部常量/结构体 | `git show HEAD:internal/runner/*.go \| grep -n "^type \|^const \|^\s*\w* = \""`（排除 `_test.go`） | 25 个 `type ... struct` 声明（24 个磁盘记录 + 内嵌 `*App` 的 `networkWorkerInput`）+ 全部路径常量，见 §2/§3 |
| 路径字面量是否还有第二份 | `grep -rn '"/var/lib/envinit\|"/run/lock\|"/run/envinit\|"/etc/' internal/status/*.go`（排除 `_test.go`） | 阶段 1 后 **0 命中**；runner 侧剩余字面量只有 `internal/runner/render_config.go` 渲染进 shell 脚本的那一份（不属于 Go 常量，未动） |
| status 是否会**序列化**记录结构体 | `grep -rn "json.Marshal" internal/status/*.go`（排除 `_test.go`） | 只有 `env.go` 的指纹 payload、`render.go:10` 的 `Report`、`render.go:236` 的 `formatValue`；`formatValue` 的入参在 `items.go` 里是标量、字符串、切片或 `map[string]any`（锁持有者摘要），**没有任何记录结构体被 status 序列化** |
| runner 侧结构体是否被改坏 | `internal/stateeval/records_json_test.go` | 字段名 + 字段顺序 + json tag 全量断言 + 真实文档逐字节 round-trip |

结论：阶段 1 之后，`internal/status` 与 `internal/runner` 之间**不再存在重复的路径常量或记录结构体**；
剩下的重复全部是判定函数（§4），属于阶段 2。

## 2. 路径常量（阶段 1 已全部收敛）

status 侧原位置全部在 `internal/status/env.go`（HEAD `env.go:26-66`）。"读什么"一列说明该常量指向的状态文件。

| status 符号 | status 位置 | runner 原件 | 读什么 | 纯否 | 目标位置（阶段 1 实际） |
| --- | --- | --- | --- | --- | --- |
| `applyLockFile` | `env.go:27` | 无命名常量，字面量 `app.go:170`、`app.go:281`、`network_worker.go:103`、`network_worker.go:158`、`reset_state.go:63` | apply 互斥锁 | 是 | `stateeval.ApplyLockFile` |
| `routesLockFile` | `env.go:28` | 字面量 `network_topology.go:298`、`network_topology.go:592` | 路由锁 | 是 | `stateeval.RoutesLockFile` |
| `applyProgressFile` | `env.go:29` | `apply_progress.go:20` | 进度记录 | 是 | `stateeval.ApplyProgressFile` |
| `operationsDir` | `env.go:30` | `operation_state.go:18` | 操作记录目录 | 是 | `stateeval.OperationsDir` |
| `networkTxFile` | `env.go:31` | `network_transaction.go:17` | 网络事务 | 是 | `stateeval.NetworkTransactionFile` |
| `networkManifestPath` | `env.go:32` | `network_transaction.go:18` + 字面量 `network_ownership.go:40` | 归属清单 | 是 | `stateeval.NetworkManifestFile` |
| `networkDeferred` | `env.go:33` | `network_restore.go:17` | 延迟记录 | 是 | `stateeval.NetworkDeferredFile` |
| `networkRestoreTodoPath` | `env.go:34` | `network_restore.go:16` | 恢复待办 | 是 | `stateeval.NetworkRestoreTodoFile` |
| `networkSentinel` | `env.go:35` | `network_restore.go:15` + 字面量 `network_transaction.go:529` | 变更哨兵 | 是 | `stateeval.NetworkChangingSentinel` |
| `probeRecoveryFile` | `env.go:36` | `probe_existing.go:11` | 探测恢复记录 | 是 | `stateeval.ProbeRecoveryFile` |
| `nicBindingsFile` | `env.go:37` | `reset_state_targets.go:49` + 字面量 `apply_progress.go:300`、`binding_state.go:21`、`binding_state.go:121`、`network_migration.go:15` | 绑定确认 | 是 | `stateeval.NICBindingsFile` |
| `kernelBootFile` | `env.go:38` | `stage_kernel.go:18` | kernel boot 记录 | 是 | `stateeval.KernelBootStateFile` |
| `sysctlTxFile` | `env.go:39` | `sysctl_ownership.go:13` | sysctl 事务 | 是 | `stateeval.SysctlTransactionFile` |
| `sysctlOwnerFile` | `env.go:40` | `sysctl_ownership.go:12` | sysctl 归属 | 是 | `stateeval.SysctlOwnershipFile` |
| `postBootFile` | `env.go:41` | `reset_state_targets.go:50` + 字面量 `post_stage.go:401` | post-boot 指纹 | 是 | `stateeval.PostBootStateFile` |
| `mstSelectionFile` | `env.go:42` | `mst_config.go:19` | MST 选择 | 是 | `stateeval.MSTSelectionFile` |
| `selectedIfacesFile` | `env.go:43` | `app.go:26`（`rdmaSelectedFile`） | 选中网卡列表 | 是 | `stateeval.SelectedInterfacesFile` |
| `legacySelectedFile` | `env.go:44` | `app.go:28`（`legacyRDMASelectedFile`） | 旧版列表路径 | 是 | `stateeval.LegacySelectedInterfacesFile` |
| `rollbackDir` | `env.go:45` | `network_rollback.go:17`（`networkRollbackDirPath`） | 回滚目录 | 是 | `stateeval.NetworkRollbackDir` |
| `rollbackSnapshot` | `env.go:46` | `network_rollback.go:17` + `:19` 拼接 | 回滚快照 | 是 | `stateeval.NetworkRollbackDir + "/" + stateeval.NetworkRollbackStateName` |
| `rollbackScript` | `env.go:47` | `network_rollback.go:17` + `:18` 拼接；另有一处裸字面量 `items.go:1655` | 回滚脚本 | 是 | `stateeval.NetworkRollbackDir + "/" + stateeval.NetworkRollbackScriptName` |
| `workerRequestFile` | `env.go:48` | `network_worker.go:14` | worker 请求 | 是 | `stateeval.NetworkWorkerRequestFile` |
| `workerResultFile` | `env.go:49` | `network_worker.go:15` | worker 结果 | 是 | `stateeval.NetworkWorkerResultFile` |
| `workerLogFile` | `env.go:50` | `network_worker.go:16` | worker 日志 | 是 | `stateeval.NetworkWorkerLogFile` |
| `tempJournalFile` | `env.go:51` | `temp_journal.go:20` | tmp journal | 是 | `stateeval.TempJournalFile` |
| `sysctlConfFile` | `env.go:53` | `app.go:29`（`sysctlFile`） | `/etc/sysctl.conf` | 是 | `stateeval.SysctlConfFile` |
| `grubConfigFile` | `env.go:54` | `app.go:30`（`grubFile`） | `/etc/default/grub` | 是 | `stateeval.GrubConfigFile` |
| `rollbackTimerUnit` | `env.go:56` | `network_rollback.go:16` + 调用点追加 `.timer` | systemd timer | 是 | `stateeval.NetworkRollbackUnit + ".timer"` |
| `rollbackService` | `env.go:57` | `network_rollback.go:16` + 调用点追加 `.service` | systemd service | 是 | `stateeval.NetworkRollbackUnit + ".service"` |
| `networkWorkerUnit` | `env.go:58` | `network_worker.go:17` | worker unit | 是 | `stateeval.NetworkWorkerUnit` |
| `netplanDir` | `env.go:59` | `app.go:19` | `/etc/netplan` | 是 | `stateeval.NetplanDir` |
| `networkScriptsDir` | `env.go:60` | `app.go:20` | ifcfg 目录 | 是 | `stateeval.NetworkScriptsDir` |
| `localSbinDir` | `env.go:61` | `app.go:23` | `/usr/local/sbin` | 是 | `stateeval.LocalSbinDir` |
| `routeDir` | `env.go:62` | `app.go:22` | networkd dispatcher 目录 | 是 | `stateeval.RouteDir` |
| `nmDispatcherFile` | `env.go:63` | `app.go:21` | NM dispatcher 脚本 | 是 | `stateeval.NMDispatcherFile` |
| `managementUdevFile` | `env.go:64` | `app.go:24` | udev 规则 | 是 | `stateeval.ManagementUdevFile` |
| `rdmaUdevFile` | `env.go:65` | `app.go:25` | udev 规则 | 是 | `stateeval.RDMAUdevFile` |

**未搬的常量/列表**（不属于"路径常量"，留待阶段 2）：

| status 符号 | status 位置 | runner 原件 | 说明 |
| --- | --- | --- | --- |
| `requiredKernelCmdline` | `env.go:69`（`var []string`） | `stage_kernel.go:16` | 是 `[]string` 变量而非常量，phase 1 的 `stateeval` 只允许常量与类型定义，因此保留两份 |
| `resetStateTargets` | `remedy.go:11`（`var []string`，17 个名字） | `reset_state_targets.go:46-64` 注册表 | 同上；`status_test.go:162` 直接读 runner 源文件校验名字，仍有效 |

## 3. 磁盘记录结构体（阶段 1 已全部收敛）

status 侧原位置在 `internal/status/items.go` 与 `internal/status/locks.go`。
"读什么"= 该结构体解码的文件。全部**无未导出字段**（`records_json_test.go` 对每个字段断言 `IsExported`）。

| status 符号 | status 位置 | runner 原件 | 读什么 | 纯否 | 目标位置（阶段 1 实际） |
| --- | --- | --- | --- | --- | --- |
| `applyProgress` | `items.go:145` | `apply_progress.go:24`（字段与 tag 完全一致） | `apply-progress.json` | 是（纯类型） | `stateeval.ApplyProgress` |
| `operationState` | `items.go:232` | `operation_state.go:33`（**超集**：多 `CompletionCheck`、`Verification`） | `operations/<sha256>.json` | 是（runner 侧带方法 `outcome()`） | `stateeval.OperationState` |
| `ownedRouteObject` | `items.go:344` | `network_ownership.go:24` | 归属清单里的 runtime 路由 | 是 | `stateeval.OwnedRouteObject` |
| `ownedNetworkLink` | `items.go:353` | `network_topology.go:22` | 拓扑里的一条链路 | 是 | `stateeval.OwnedNetworkLink` |
| `networkTopology` | `items.go:366` | `network_topology.go:17` | 事务/清单里的拓扑 | 是 | `stateeval.NetworkTopology` |
| `networkManifest` | `items.go:371` | `network_ownership.go:16` | `network-files.json` | 是 | `stateeval.NetworkManifest` |
| `networkAction` | `items.go:379` | `network_transaction.go:43`（**超集**：多 `Command`、`Before`、`After`、`Attempts`） | 事务里的动作日志 | 是 | `stateeval.NetworkAction` |
| `networkTransaction` | `items.go:387` | `network_transaction.go:23` | `network-transaction.json` | 是 | `stateeval.NetworkTransaction` |
| `deferredNetworkRecord` | `items.go:733` | `network_restore.go:29` | `network-deferred.json` | 是 | `stateeval.DeferredNetworkRecord` |
| `networkRestoreTodo` | `items.go:792` | `network_restore.go:20` | `network-restore-todo.json` | 是 | `stateeval.NetworkRestoreTodo` |
| `probeRecovery` | `items.go:881` | `probe_recovery_linux.go:18`（`//go:build linux`）；runner 另有第三份 `reset_state_targets.go:41` 的 `resetStateProbeRecord` | `rdma-probe.json` | 是 | `stateeval.ProbeRecovery`（三份合一） |
| `interfaceBinding` | `items.go:949`（只有 4 个字段） | `nic_binding.go:17`（**超集**：14 个字段，全部无 json tag） | `nic-bindings.json` 的一条绑定 | 是 | `stateeval.InterfaceBinding` |
| `bindingState` | `items.go:956` | `binding_state.go:11` | `nic-bindings.json` | 是 | `stateeval.BindingState` |
| `kernelBuildState` | `items.go:1105` | `stage_kernel.go:20` | `kernel-boot-config.json` | 是 | `stateeval.KernelBuildState` |
| `ownedSysctl` | `items.go:1320` | `sysctl_ownership.go:15` | 归属记录里的一条 key | 是 | `stateeval.OwnedSysctl` |
| `sysctlOwnership` | `items.go:1328` | `sysctl_ownership.go:23` | `sysctl-ownership.json` | 是 | `stateeval.SysctlOwnership` |
| `sysctlTransaction` | `items.go:1334` | `sysctl_ownership.go:29` | `sysctl-transaction.json` | 是 | `stateeval.SysctlTransaction` |
| `mstDevice` | `items.go:1480`（3 个字段） | `mst_config.go:21`（**超集**：多 `Recommended`、`Reason`，均 `json:"-"`） | `mst-devices.json` 的一条设备 | 是 | `stateeval.MSTDevice` |
| `mstSelection` | `items.go:1486` | `mst_config.go:29` | `mst-devices.json` | 是 | `stateeval.MSTSelection` |
| `rollbackFile` | `items.go:1623` | `network_rollback.go:32` | 回滚快照里的一条文件 | 是 | `stateeval.RollbackFile` |
| `networkRollbackSnapshot` | `items.go:1628` | `network_rollback.go:22` | `network-rollback/snapshot.json` | 是 | `stateeval.NetworkRollbackSnapshot` |
| `lockHolder` | `locks.go:29` | `execution_lock.go:14`（`executionLockHolder`） | `apply.lock` / `envinit-routes.lock` | 是 | `stateeval.ExecutionLockHolder` |
| 匿名 `struct{ Error string }` | `items.go:1720-1722` | `network_worker.go:26`（`networkWorkerOutput`） | `network-worker-result.json` | 是 | `stateeval.NetworkWorkerOutput` |

**为什么超集不影响行为**：status 只 `json.Unmarshal` 这些记录，从不序列化（见 §1 的 `json.Marshal` 检索）；
`Summary` 里放的是标量、字符串、切片或 `map[string]any`，没有把记录结构体交给 `formatValue`。runner 侧字段顺序以
runner 原件为准，`records_json_test.go` 逐字段钉死。

**唯一带方法的记录类型**：`operationState.outcome()`（`operation_state.go:49`，调用点
`operation_state.go:169`、`post_stage.go:100`）。类型变成 `stateeval.OperationState` 的别名后
不能在本包再声明方法，因此改为包级函数 `operationOutcome(s operationState) string`，
两处调用点同步改为 `operationOutcome(previous)`；函数体与返回常量一字未改。

## 4. 判定函数（阶段 2 的检查表，本阶段不动）

| status 符号 | status 位置 | runner 原件 | 读什么 | 纯否 | 目标位置 |
| --- | --- | --- | --- | --- | --- |
| `applyFingerprint` | `env.go:234` | `apply_progress.go:232`（`applyConfigurationFingerprint`） | bundle + record | 是 | `stateeval`（阶段 2） |
| 指纹变体 B | `env.go:173-181` | `network_transaction.go:189-195` | bundle（`ApplyNetworkImmediately=nil`）+ record | 是 | `stateeval`（阶段 2） |
| `resolveTargetPath` | `env.go:253` | `file_ops.go:29` | root + 系统路径 | 是 | `stateeval`（阶段 2） |
| `matchMachine` | `env.go:306` | `machine_match.go:15` | inventory + `os.Hostname` + 本机 IP/MAC | 否 | 待定（阶段 2；runner 版多收 `root`/`localMACs` 参数） |
| `matchesRecord` | `env.go:365` | `machine_match.go:71` | record | 是 | `stateeval`（阶段 2） |
| `localIPv4s` | `env.go:384` | `machine_match.go:90` | `net.Interfaces()` | 否 | 待定（阶段 2） |
| `recordMACs` | `env.go:407` | `machine_match.go:113` | record | 是 | `stateeval`（阶段 2） |
| `localInterfaceIndex` | `env.go:425` | `file_ops.go:37` | `/sys/class/net` 目录 | 否 | 待定（阶段 2） |
| `aggregateInterface` | `env.go:452` | `file_ops.go:69` | sysfs 目录 `os.Stat` | 否（给定目录内容后确定） | 待定（阶段 2） |
| `readSysfsInterfaceMAC` | `env.go:461` | `file_ops.go:80` | sysfs 文件 | 否（给定目录内容后确定） | 待定（阶段 2） |
| `contentDigest` | `env.go:482` | `network_transaction.go:165` | 入参字节 | 是 | `stateeval`（阶段 2） |
| `normalizedSysctlValue` | `env.go:494` | `sysctl_ownership.go:38` | 入参字符串 | 是 | `stateeval`（阶段 2） |
| `parseSysctlLine` | `env.go:496` | `render_config.go:521` | 入参字符串 | 是 | `stateeval`（阶段 2） |
| `sysctlInterface` | `env.go:513` | `sysctl_ownership.go:54` | 入参字符串 | 是 | `stateeval`（阶段 2） |
| `readOptionalTrim` | `env.go:521` | `nic_binding.go:960` | 文件 | 否 | 待定（阶段 2） |
| `ownedNetworkPath` | `env.go:530` | `network_ownership.go:436` | 入参路径 + 6 个路径常量（已在 `stateeval`） | 是 | `stateeval`（阶段 2） |
| `interfaceExists` | `env.go:549` | `interface_ready.go:35` | `/sys/class/net/<iface>` | 否 | 待定（阶段 2） |
| `interfaceMaster` | `env.go:554` | `network_topology.go:121` | sysfs `master` 符号链接 | 否 | 待定（阶段 2） |
| `readMAC` | `env.go:562` | `nic_binding.go:626` | sysfs | 否 | 待定（阶段 2） |
| `configureManagementNetwork` | `env.go:571` | `summary.go:27` | bundle + record | 是 | `stateeval`（阶段 2） |
| `explicitNetworkBackend` | `env.go:578` | `platform.go:37` | bundle | 是 | `stateeval`（阶段 2） |
| `networkBackend` | `env.go:589` | `platform.go:25` | bundle + `systemctl is-active` | 否 | 待定（阶段 2） |
| `usesIfcfgNetwork` | `env.go:601` | `platform.go:20` | 同上 | 否 | 待定（阶段 2） |
| `usesNetworkManager` | `env.go:606` | `platform.go:16` | 同上 | 否 | 待定（阶段 2） |
| `routeScriptPath` | `env.go:608` | `platform.go:139` | 同上（经 `usesIfcfgNetwork`） | 否 | 待定（阶段 2） |
| `ifcfgPath` | `env.go:616` | `render_config.go:85` | 入参 + 路径常量 | 是 | `stateeval`（阶段 2） |
| `ifcfgRoutePath` | `items.go:723` | `render_config.go:89` | 入参 + 路径常量 | 是 | `stateeval`（阶段 2） |
| `ifcfgRulePath` | `items.go:727` | `render_config.go:93` | 入参 + 路径常量 | 是 | `stateeval`（阶段 2） |
| `detectIfcfgNetworkBackend` | `commands.go:30` | `platform.go:48` | `systemctl is-active` + `exec.LookPath` | 否 | 待定（阶段 2） |
| `serviceActive` | `commands.go:22` | `platform.go:61` | `systemctl is-active` | 否 | 待定（阶段 2） |
| `interfaceAddresses` | `commands.go:77` | `network_topology.go:129` | `ip -j addr show` | 否 | 待定（阶段 2） |
| `sysctlRuntime` | `commands.go:107` | 无同名原件（runner 直接调 `sysctl`） | `sysctl -n` | 否 | 待定（阶段 2） |
| `gateSysctlOwnedEdits` | `gates.go:45` | `sysctl_ownership.go:138-145`（错误串 `:142`） | 归属记录 + `/etc/sysctl.conf` | 否 | 待定（阶段 2；需先把 runner 的判定抽成谓词） |
| `gateSysctlRetiredRuntime` | `gates.go:90` | `sysctl_ownership.go:272-274`（错误串 `:273`） | 事务 + sysfs + `sysctl -n` | 否 | 待定（阶段 2） |
| `gateSysctlOwnershipVersion` | `gates.go:166` | `sysctl_ownership.go:130-132`（错误串 `:131`） | 归属记录 | 否 | 待定（阶段 2） |
| `gateKernelBootState` | `gates.go:193` | `stage_kernel.go:56-58`（错误串 `:57`） | boot 记录 + grub 文件 + 引导命令探测 | 否 | 待定（阶段 2） |
| `approximateTopologyPreflight` | `gates.go:288` | `network_topology.go:162-287` | 期望拓扑 + sysfs + `ip` | 否 | 待定（阶段 3，§5.4） |
| `ownedTopology` | `gates.go:427` | 无同名原件（复刻 `beginNetworkTransaction` 的读取顺序） | 事务 / 清单 | 否 | 待定（阶段 2） |
| `nonProbingBindings` | `gates.go:438` | `describe.go:446-456` | record（runner 用已确认绑定） | 是 | 待定（阶段 2；输入语义不同） |
| `topologyLink` | `gates.go:453` | `network_topology.go:92` | 入参拓扑 | 是 | `stateeval`（阶段 2） |
| `networkProfileUUID` | `gates.go:463` | `network_topology.go:35` | 入参字符串 | 是 | `stateeval`（阶段 2） |
| `desiredNetworkTopology` | `gates.go:469` | `network_topology.go:40` | bundle + record + bindings + backend | 否（经 `networkBackend` 执行命令） | 待定（阶段 2） |
| `actualOwnedLink` | `gates.go:524` | `network_topology.go:101` | sysfs | 否 | 待定（阶段 2） |
| `plannedOwnedPaths` | `items.go:661` | `network_ownership.go:36-178`（`reconcileNetworkFiles` 的文件集合） | bundle + record + 逐个 `os.ReadFile` | 否 | 待定（阶段 2） |
| `netplanBackupTargets` | `items.go:688` | `file_ops.go:114` | bundle + record + 路径常量 | 是 | `stateeval`（阶段 2） |
| `ifcfgBackupTargets` | `items.go:702` | `file_ops.go:227` | bundle + record + 路径常量 | 是 | `stateeval`（阶段 2） |
| `bindingSlotLabel` | `items.go:962` | `nic_review.go:809` | 入参绑定 | 是 | `stateeval`（阶段 2） |
| `validateReviewBindings` | `items.go:979` | `nic_review.go:786` | 入参绑定 | 是 | `stateeval`（阶段 2） |
| `savedBindingsMatchPlan` | `items.go:996` | `binding_state.go:74` | record + 入参绑定（不读文件） | 是 | `stateeval`（阶段 2） |
| `operationOutcome` | `items.go:244`（收 `string`） | `operation_state.go:49`（收 `operationState`） | 入参状态串 | 是 | `stateeval`（阶段 2；需统一签名） |
| `ensureGrubCmdline` | `items.go:1112` | `render_config.go:587` | grub 文件内容 | 否（`os.ReadFile`） | 待定（阶段 2） |
| `containsString` | `items.go:1153` | `network_topology.go:152` | 入参切片 | 是 | `stateeval`（阶段 2） |
| `detectBootConfigCommand` | `items.go:1272` | `stage_kernel.go:87` | `exec.LookPath` + 磁盘探测 | 否 | 待定（阶段 2） |
| `detectGrubOutputPath` | `items.go:1286` | `stage_kernel.go:105` | `filepath.Glob` + `os.Stat` | 否 | 待定（阶段 2） |
| `relativeToRoot` | `items.go:1310` | `stage_kernel.go:131` | root + 入参路径 | 是 | `stateeval`（阶段 2） |
| `processAlive` | `locks.go:166` | `temp_journal.go:122` | `syscall.Kill(pid, 0)` | 否 | 待定（阶段 2） |

## 5. status 独有（没有 runner 原件，留在 status）

这些不是副本，列出来是为了说明"没搬"是结论而不是遗漏：

- 锁观测：`lockState`（`locks.go:36`）、`procLockEntry`（`locks.go:47`，含未导出字段）、`parseProcLocks`、
  `writeFlockHolder`、`fileIdentity`、`procLocksHeld`、`observeLock`。runner 没有对应的只读锁诊断。
- worker 请求的部分解析：`summarizeWorkerRequest`（`items.go:1760`）、`skipJSONValue`（`items.go:1811`）。
  runner 侧对应的是 `networkWorkerInput`（`network_worker.go:19`），它内嵌 `*App`，**不可能**搬进
  `stateeval`（会反向依赖 runner），status 也只做流式部分解析，因此两边保持各自实现。
- status 自身的输出类型：`Options`、`Target`、`Fingerprint(s)`、`ItemFingerprint`、`Blocker`、`Remedy`、
  `Item`、`Gate`、`Summary`、`Report`、`ConfigError`，以及 `env`、`readResult`、`itemBuilder`。
- `shortDigest`（`env.go:487`）：`grep -rn "shortDigest" internal/runner` **无命中**，是 status 独有的展示截断。
- `unitActiveState`（`commands.go:44`）、`timerArmed`（`commands.go:60`）、`lookPath`（`commands.go:20`）：
  status 的 systemd 查询封装，runner 用的是别的调用方式。

## 6. 与 §1.2 那张表的差异

阶段 0 的产出必须是权威版，因此记录 §1.2 与实际代码不一致的地方：

1. §1.2 只列了 `env.go:23-26` 一行"全部状态文件路径常量"，实际是 **37 个**独立常量（§2 逐条列出）。
2. §1.2 漏掉的副本：`ifcfgRoutePath`、`ifcfgRulePath`、`netplanBackupTargets`、`ifcfgBackupTargets`、
   `localIPv4s`、`resolveTargetPath`、`readOptionalTrim`、`interfaceExists`、`interfaceMaster`、`readMAC`、
   `topologyLink`、`ownedTopology`、`containsString`、`detectGrubOutputPath`、`relativeToRoot`、
   `bindingSlotLabel`、`operationOutcome`、`serviceActive`、`sysctlRuntime`。
3. §1.2 标"纯函数：是"但实际会读文件/执行命令的：`plannedOwnedPaths`（逐个 `os.ReadFile`）、
   `ensureGrubCmdline`（`os.ReadFile`）、`aggregateInterface` / `readSysfsInterfaceMAC`（读 sysfs）、
   `networkBackend` 家族（`systemctl is-active`）。
4. §1.2 标 `savedBindingsMatchPlan`"需读文件"，实际函数体只读已解析的 record 与入参绑定，**是纯函数**
   （`items.go:996-1037` 与 `binding_state.go:74-115` 逐行相同，仅接收者不同）。
5. §1.2 标 `shortDigest` 复制自"runner 摘要工具"，runner 中不存在该函数。
6. §1.2 的结构体清单不完整：漏了 `ownedRouteObject`、`networkAction`、`rollbackFile`、
   `networkRollbackSnapshot`、`lockHolder`、worker 结果的匿名结构体。

## 7. 阶段 1 落地对照

- 新增 `internal/stateeval/paths.go`（仅常量）与 `internal/stateeval/records.go`（仅类型定义，
  只 import `encoding/json` 与 `time`，无 I/O、无函数、不 import `runner`/`status`）。
- `internal/runner/stateeval.go` 与 `internal/status/stateeval.go` 用 `const x = stateeval.X` /
  `type x = stateeval.X` 别名引用，调用点名字不变。
- status 侧 37 个常量、22 个记录结构体、worker 结果匿名结构体已删除；runner 侧对应的常量与结构体
  定义已删除，改为别名；runner 里重复的路径**字面量**（`apply.lock`、`envinit-routes.lock`、
  `nic-bindings.json`、`post-boot-physical.sha256`、`network-files.json`、`/run/envinit-network-changing`）
  全部改用 `stateeval` 常量。
- `internal/runner/render_config.go` 里渲染进 shell 脚本的路径字面量**未动**（它属于生成物，不是 Go 常量）。
- `internal/stateeval/records_json_test.go` 钉住每个类型的字段名、字段顺序与 json tag，并对 23 份真实形态的
  文档做逐字节 round-trip。
