# env_init status 与 runner 的判定收敛方案

> **状态**：讨论稿，未实现。计划在独立 session 落位。
> **日期**：2026-12-18
> **前置**：`env_init status` 与 `env_init reset-state` 已落地并提交（`b4764b5`）。

---

## 1. 背景

### 1.1 现状

`internal/status` 是 `env_init status` 的实现。它**没有 import `internal/runner`**，而是自己带了一份只读副本：路径常量、磁盘记录结构体、以及约 24 处判定逻辑，分布在 6 个文件里。

当时的直接原因是写入范围：实现 status 时不允许改 `internal/runner/*`，所以只能复制。**这不是技术上的循环依赖**——`internal/runner` 不 import `internal/status`，反向依赖是合法的。

### 1.2 副本清单

`internal/status` 中所有标注了"replica / replicates / mirrors / kept identical"的位置：

| status 位置 | 副本内容 | runner 原件 | 读什么 | 纯函数 |
| --- | --- | --- | --- | --- |
| `env.go:23-26` | 全部状态文件路径常量 | `internal/runner` 各处 | — | 是 |
| `env.go:68` | `requiredKernelCmdline` | `stage_kernel.go` | — | 是 |
| `env.go:173-174` | 指纹变体 B（复制 App 后把 `ApplyNetworkImmediately` 置 nil 再哈希） | `network_transaction.go:189-195` | bundle + record | 是 |
| `env.go:229` | `applyFingerprint` | `apply_progress.go:232-253` | bundle + record | 是 |
| `env.go:300` | `matchMachine` | `machine_match.go:15-69` | inventory + 本机 IP/MAC | 需读 sysfs/网卡 |
| `env.go:365` | `matchesRecord` | `machine_match.go` | — | 是 |
| `env.go:407` | `recordMACs` | `machine_match.go` | record | 是 |
| `env.go:422` | `localInterfaceIndex` | `file_ops.go:37-66` | `/sys/class/net` | 需读 sysfs |
| `env.go:452` | `aggregateInterface` | `file_ops.go` | sysfs | 是（给定目录） |
| `env.go:461` | `readSysfsInterfaceMAC` | `file_ops.go` | sysfs | 是（给定目录） |
| `env.go:482` | `contentDigest` | runner 摘要工具 | — | 是 |
| `env.go:487` | `shortDigest` | runner 摘要工具 | — | 是 |
| `env.go:494` | `normalizedSysctlValue` | `sysctl_ownership.go` | — | 是 |
| `env.go:496` | `parseSysctlLine` | `sysctl_ownership.go` | — | 是 |
| `env.go:513` | `sysctlInterface` | `sysctl_ownership.go` | — | 是 |
| `env.go:529` | `ownedNetworkPath` | `network_ownership.go:436-453` | — | 是 |
| `env.go:570` | `configureManagementNetwork` | `summary.go:27-29` | bundle | 是 |
| `env.go:575-606` | `networkBackend` / `usesIfcfgNetwork` / `usesNetworkManager` / `explicitNetworkBackend` | `platform.go` | bundle | 是 |
| `env.go:608` | `routeScriptPath` | runner 路径拼装 | — | 是 |
| `env.go:616` | `ifcfgPath` | runner 路径拼装 | — | 是 |
| `commands.go:29` | `detectIfcfgNetworkBackend` | `platform.go:48-58` | 磁盘探测 | 需读文件 |
| `commands.go:75` | `interfaceAddresses` | `network_topology.go:110-134` | `ip -o -4 addr` | 需执行命令 |
| `gates.go:45` | `gateSysctlOwnedEdits` | `sysctl_ownership.go:138-145` | 归属记录 + `/etc/sysctl.conf` | 需读文件 |
| `gates.go:90` | `gateSysctlRetiredRuntime` | `sysctl_ownership.go:272-274` | 事务 + 运行时值 | 需读文件/执行命令 |
| `gates.go:166` | `gateSysctlOwnershipVersion` | `sysctl_ownership.go:130-132` | 归属记录 | 需读文件 |
| `gates.go:193` | `gateKernelBootState` | `stage_kernel.go:56-58` | boot 配置记录 | 需读文件 |
| `gates.go:285` | `approximateTopologyPreflight` | `network_topology.go:162-287` | 期望拓扑 + 实际链路 | 需读 sysfs/执行命令 |
| `gates.go:437` | `nonProbingBindings` | `describe.go:446-456` | record | 是 |
| `gates.go:462` | `networkProfileUUID` | `network_topology.go:35-38` | — | 是 |
| `gates.go:468` | `desiredNetworkTopology` | `network_topology.go:40-88` | bundle + record + bindings | 是（给定输入） |
| `gates.go:523` | `actualOwnedLink` | `network_topology.go:101-119` | sysfs / `ip link` | 需读 sysfs |
| `items.go:659` | `plannedOwnedPaths` | `reconcileNetworkFiles` 将拥有的文件集合 | bundle + record | 是 |
| `items.go:978` | `validateReviewBindings` | `nic_review.go:786-799` | bindings | 是 |
| `items.go:994` | `savedBindingsMatchPlan` | `binding_state.go:74-115` | 绑定文件 + record | 需读文件 |
| `items.go:1110` | `ensureGrubCmdline` | `render_config.go:587-631` | 字符串 | 是 |
| `items.go:1270` | `detectBootConfigCommand` | `stage_kernel.go:87-127` | 磁盘探测 | 需读文件 |
| `locks.go:164` | `processAlive` | `temp_journal.go:122-132` | `/proc` | 需读文件 |

此外还复制了这些磁盘记录的**结构体定义**：`networkTopology`、`ownedNetworkLink`、`interfaceBinding`、sysctl 归属/事务记录、kernel boot 配置记录、network transaction、deferred record、apply progress、nic bindings、probe、tmp journal。

### 1.3 漂移的具体后果

副本不会自动跟着原件走。runner 改了闸门条件、指纹算法或路径常量之后，`env_init status` 会**继续按旧逻辑给结论**，而且不会报错：

- 闸门放松了 → status 报"阻塞"，运维按提示清了状态，apply 却根本没被拦。
- 闸门收紧了 → status 报"不阻塞"，运维以为可以跑，apply 却被拦在门外。
- 指纹算法变了 → status 报"指纹一致"，实际 apply 会判不一致并丢弃进度。

也就是说，status 现在是**一份会静默过期的文档**，而不是"当前代码会怎么判"的镜像。这和 status 的整个价值主张（"列出什么在拦 apply、清除它的确切参数"）直接冲突。

`docs/envinit-status-design.md` §12.2 已把这条记为"最值得后续收敛的偏离"。

### 1.4 现状的可缓解部分

副本的每一处都在代码注释和 status 输出的 `source` 字段里标了 runner 的 `file:line`。这让漂移**可发现**（review 时能对照），但不能**防止**。

---

## 2. 目标与非目标

**目标**

1. `env_init status` 的每一个判定都来自 runner 实际使用的那份代码，不存在第二份实现。
2. status 的只读性质由结构保证，而不是靠"不写错"。
3. 收敛过程不改变 runner 任何闸门的行为。

**非目标**

1. 不重写闸门逻辑、不调整判定条件、不改错误文案。
2. 不把 status 变成 apply 的干跑（`plan` 已经是了）。
3. 不追求 status 与 apply 在"实时状态"上完全一致——status 不探测网卡这一点是设计选择，见 §5.3。

---

## 3. 为什么不让 status 直接 import `internal/runner`

这是最省事的做法，但有两个问题：

**3.1 只读保证会从"结构上不可能"退化成"靠人不写错"**

`internal/runner` 里有写入、删除、`systemctl`、原子替换等全部副作用入口。status import 它之后，一次手滑就能让一个"只读诊断命令"删掉状态文件。现状下 status 的只读是**物理上**成立的（包里没有写调用），这个性质值得保留。

**3.2 有几个判定依赖 status 无法正当构造的 App 状态**

拓扑类闸门需要"期望拓扑"，而期望拓扑需要已解析的网卡绑定；解析绑定要探测网卡，那是有副作用的。status 只能走"不探测"的变体（现在 `nonProbingBindings` 就是在做这件事）。所以"直接构造一个真 App 然后问它"这条路走不通，必须把判定本身抽出来。

---

## 4. 方案：抽出共享的纯判定包

### 4.1 包边界

新建一个包（暂名 `internal/stateeval`），只放三类东西：

1. **路径常量**——全仓唯一一份。
2. **磁盘记录的结构体定义**——全仓唯一一份。
3. **纯判定函数**——所有文件/命令访问通过注入的 reader 接口完成，包自身不产生副作用。

依赖方向：

```
internal/runner ──┐
                  ├──> internal/stateeval  （只读：常量 / 结构体 / 纯函数）
internal/status ──┘
```

`stateeval` 不 import `runner`，也不 import `status`。

### 4.2 reader 注入

判定函数需要的外部读取统一走接口，例如：

- 文件读取（返回内容 / 不存在 / 不可读三种结果，**"不可读"必须与"不存在"区分**——status 现有实现已经遵守这一点，收敛时要保留）
- sysfs 目录读取
- 命令执行（`ip -o -4 addr`、`ip link` 等只读查询）

runner 用真实实现，status 用同样的真实实现（status 本来就要读真实系统）。测试用替身。

### 4.3 什么不进这个包

- 任何写入/删除/原子替换。
- `systemctl` 动作。
- 依赖 `*App` 内部可变状态的方法——这类要先把函数体抽成"接收显式参数"的纯函数，原方法保留成薄包装（见 §5.2）。

---

## 5. 分阶段实施

每阶段结束都必须 `gofmt -l internal cmd` 无输出、`go build ./...` exit 0、`go vet ./...` exit 0、`go test -count=1 ./...` exit 0。

### 5.1 阶段 0：盘点（不改行为）

产出 §1.2 那张表的完整版，逐条标注：status 符号 → runner 原件 → 读什么 → 纯否 → 目标位置。

这一步的产出是后续每一步的检查表，也是"哪些副本已经删掉"的验收依据。

### 5.2 阶段 1：只搬常量和结构体

把路径常量与记录结构体搬进 `stateeval`，runner 改为引用（类型完全相同，行为不变），status 删掉自己的副本。

风险最低，靠现有 runner 测试兜底。

**注意**：runner 侧改结构体定义位置会牵动 JSON 序列化——必须确认 json tag 与字段顺序完全不变，否则已有状态文件会读不出来。

### 5.3 阶段 2：逐个搬纯函数

一次只搬一个，每搬完跑一次全量测试。顺序按风险从低到高：

1. 格式小工具：`parseSysctlLine`、`normalizedSysctlValue`、`sysctlInterface`、`ownedNetworkPath`、`ifcfgPath`、`routeScriptPath`、`contentDigest`、`shortDigest`、`ensureGrubCmdline`
2. sysfs 只读读取：`localInterfaceIndex`、`aggregateInterface`、`readSysfsInterfaceMAC`、`actualOwnedLink`
3. 机器匹配：`matchMachine`、`matchesRecord`、`recordMACs`
4. 指纹：`applyFingerprint`（变体 A）、变体 B 的构造方式
5. sysctl 闸门判定（3 个）
6. kernel boot 闸门判定
7. 绑定校验：`validateReviewBindings`、`savedBindingsMatchPlan`
8. 拓扑判定：`networkProfileUUID`、`desiredNetworkTopology`、`nonProbingBindings`

**搬法**：runner 里凡是 `*App` 上的方法，把函数体抽成"接收显式参数"的包级函数，原方法保留成薄包装调用它。这样 runner 的调用点一行不用改，现有测试照样走同一条代码路径。

**每一步的验证**：

- 跑 `go test -count=1 ./internal/runner/ ./internal/status/`
- 对搬走的每个闸门做一次 mutation check：故意把判定改坏，必须有 runner 测试失败；改回必须通过。只搬不改逻辑的前提下，这能证明"搬完还是原来那个判定"。

### 5.4 阶段 3：收敛拓扑闸门的"近似"

现在 status 的拓扑闸门标着 `近似，非 apply 的实际判定`，原因有两层：逻辑是重写的，而且不能探测实时链路。

搬完之后两层只剩一层：两边跑同一个比较函数，runner 传探测到的实际链路状态，status 传 sysfs 推导出的实际链路状态。

标签应当随之改准确——从"逻辑是抄的"改成"实际链路状态来源不同（不探测）"。`blocking` 仍然填 `unknown`。

如果某个比较确实无法共享（因为 runner 版本内联了探测），就把**比较**抽成接收 `(desired, actual)` 的纯函数，探测留在各自一侧。

### 5.5 阶段 4：把只读变成可强制的

加两个测试：

1. 扫描 `internal/stateeval`，出现 `os.WriteFile` / `os.Remove` / `os.Rename` / `os.RemoveAll` / `exec.Command` / 原子写相关调用就失败。（只读命令允许的只读查询要走注入的 reader，不允许直接 `exec.Command`。）
2. 断言 `internal/status` 不 import `internal/runner`。

这样"status 是只读的"由 CI 保证，而不是靠约定。

### 5.6 阶段 5：清理

- 删除所有 `replica / replicates / mirrors / kept identical` 注释与"write scope forbids editing internal/runner"说明。
- 更新 `docs/envinit-status-design.md` §12.2，把这条偏离标记为已收敛。
- status 输出里的 `source` 字段从"runner 的 file:line"改为指向 `stateeval` 的实际位置（若判定仍在 runner 侧则保留原样）。

---

## 6. 风险与缓解

| 风险 | 后果 | 缓解 |
| --- | --- | --- |
| 搬运过程中改动了判定语义 | 闸门被悄悄放松（允许覆盖外来配置）或过度拦截 | 只搬不改；保留方法包装让现有测试走同一路径；每个闸门做 mutation check |
| 结构体搬动改变 JSON 形状 | 已有状态文件读不出来，机器被拦 | 阶段 1 单独做；逐字段核对 json tag 与顺序；用真实状态文件做回归 |
| 收敛做了一半 | 副本与原件并存，漂移面比现在更大 | 阶段 2 严格一次一个，每步可独立回滚 |
| reader 抽象漏掉"不可读"与"不存在"的区分 | status 给出虚假的"已清除/不存在"保证 | reader 接口把三种结果写进类型；阶段 0 的表里逐条标注 |

**前置条件**：本方案要动的 `network_topology.go` / `network_ownership.go` / `network_transaction.go` / `spec.go` 在 `b4764b5` 之前都有在途未提交改动，现已随该提交入库，工作树是干净的。请在干净树上开始。

---

## 7. 验收标准

1. `internal/status` 中不再有任何 `replica / replicates / mirrors / kept identical` 标注。
2. 路径常量与记录结构体在全仓只有一份定义。
3. §5.5 的两个测试存在且通过。
4. 全量测试通过，且每个搬走的闸门都做过 mutation check。
5. `env_init status` 的输出内容与收敛前一致（除 `source` 字段指向变化外）——用同一台机器、同一份 bundle/inventory 的收敛前后输出做 diff 验证。

---

## 8. 附带修复：`/run/envinit-network-changing` 的语义

这一节与上面无关，是同一批工作里发现的独立小问题，可单独实施。

### 8.1 三个文件各自的角色

| 文件 | 角色 | 生命周期 |
| --- | --- | --- |
| `/run/envinit-network-changing` | 标记"本次开机期间网络正在或曾经被改过" | 易失（`/run` 是内存盘，重启即消失） |
| `/var/lib/envinit/network-transaction.json` | 事务记录：改了什么、**挂起的路由重放脚本的原始内容** | 持久 |
| `/var/lib/envinit/network-restore-todo.json` | 待办记录：自动恢复没做完，列出还差什么 | 持久 |

**sentinel 的设计用途正是"上一次改动失败或被终止了"**：网络改动开始时创建（`stage_network.go:312`），事务正常结束时删除（`network_transaction.go:381`），回滚脚本也会删（`network_rollback.go:203`）。任何 stage 开跑前会检查它（`network_restore.go:103`），存在即认为上次跑到一半死了，先恢复再继续，拒绝在半个改动上再叠一个。

注意它只能发现**同一次开机内**的中断；跨重启的中断由持久的事务记录、deferred 记录和回滚定时器覆盖。

### 8.2 现状与设计意图不符的地方

`restoreSuspendedNetworkFiles()`（`network_restore.go:56-88`）把"把挂起的脚本写回去"和"删 sentinel"放在同一遍里做，而且**删 sentinel 是无条件的**——它不等着看脚本有没有写成功。只有"删 sentinel 这个动作本身失败"才计入 pending。

而 `reset-state network-transaction` 在外面加了硬约束：恢复步骤报错时**不删事务**（事务里存着脚本原文，是唯一恢复依据）。

于是写回失败时的组合是：

- 脚本只恢复了一部分
- sentinel **被删了**（等于宣称"改完了"）
- 事务**还在**（等于宣称"没放弃"）
- 待办记录写上了（这是唯一还在说"没做完"的东西）

按 §8.1 的设计意图，"恢复没做完"正属于 sentinel 应该继续存在的场景。现状之所以仍然安全，是因为开跑前的检查是"sentinel **或** 待办任一存在即触发恢复"（`network_restore.go:103-107`），待办记录兜住了。但"标记说完成、事务说没放弃"这个组合本身是错的。

### 8.3 建议改法

把 sentinel 的删除改成**只在写回全部成功时进行**：

```
写回全部 RestoreFiles
if 没有 pending {
    删 sentinel（删失败则计入 pending）
}
if 有 pending { 写 todo；返回错误 }
删 todo
```

### 8.4 影响面

- **恢复触发不变**：开跑前检查的是 sentinel 或 todo 二者之一，todo 仍然会写。
- **`reset-state network-transaction` 的报告更一致**：三个文件任一存在即判为 present，sentinel 保留时不会被报成"已清除"。
- **回滚脚本不变**：它无条件删 sentinel，行为不受影响。
- **正常成功路径不变**：现有测试（`network_restore_test.go:42`、`:58` 断言恢复后 sentinel 不存在）仍然通过。
- **已核对现有测试与 §8.3 不冲突**：
  - `TestResetStateNetworkTransactionKeepsTransactionWhenWriteBackFails`（`reset_state_test.go:475`）只断言退出码 4、事务文件逐字节保留、待办记录已写，**没有断言 sentinel 的状态**，因此改成失败时保留 sentinel 不会让它失败。
  - `network_restore_test.go:18-46` 与 `:48-62` 断言的是**成功**恢复后 sentinel 必须消失，§8.3 保持这一行为。
- **风险**：改的是"阻止 apply 的那条恢复链"上的代码。改动本身只有几行，但必须跑全量 runner 测试。

### 8.5 已决策与落地记录

**已决策（2026-12-18，用户拍板）：按 §8.3 改成失败时保留 sentinel。**

已落地：`internal/runner/network_restore.go` 的 `restoreSuspendedNetworkFiles()` 只在写回没有 pending 时才删 sentinel；sentinel 自身的删除失败仍计入 pending。函数注释写明了理由。

新增测试 `TestRestoreKeepsMarkerWhenASuspendedFileCannotBeWritten`（`internal/runner/network_restore_test.go`）：写回目标不可写时，sentinel、事务、待办记录三者都必须还在。

**mutation check**：把门控改成无条件删除后，该测试以 `the in-progress marker was cleared by an incomplete restore` 失败；改回通过。既有测试不受影响：`TestRestoreTodoIsWrittenWhenARestoreFails`（sentinel 是目录、删不掉）仍写入待办；`TestRestoreSuspendedNetworkFilesRestoresScriptsAndClearsMarker` 与 `TestStartupRecoveryRestoresAndReportsPendingWork`（成功路径）仍要求 sentinel 消失。

**reset-state 的表现随之更一致**：它在写回失败时本来就提前返回、一个文件都不删（`reset_state_targets.go:349-356`），现在 sentinel 也不会被 `restoreSuspendedNetworkFiles()` 顺手删掉，于是三个文件一致地都还在。

**没有引入新的卡死状态**：开跑前的检查是 sentinel 或 todo 任一存在即触发恢复（`network_restore.go:103-107`），原先 todo 已经在兜底，现在只是多了一个同样指向"没做完"的信号。

---

## 9. 待确认问题

**已决策（2026-12-18，用户逐条拍板）**：

| # | 问题 | 决策 |
| --- | --- | --- |
| 1 | 共享包的名字与位置 | **新建 `internal/stateeval`**，不挂既有包。塞进 `internal/runner` 等于让 status import runner（正是要避免的）；塞进 `internal/spec` 会把"状态文件判定"和"配置解析"混在一起。 |
| 2 | 阶段 2 的搬运顺序 | **按 §5.3 的风险从低到高**（格式小工具 → sysfs 只读 → 机器匹配 → 指纹 → 闸门判定）。闸门和指纹的漂移后果最严重，但也最不适合当这套"抽函数 + 薄包装 + mutation check"流程的第一个试验品。 |
| 3 | §8 的 sentinel 修复是否同期实施 | **单独一次提交，先做**。它与收敛无关、改动小、影响面明确；混进收敛会让那次大改的 diff 更难审。已落地，见 §8.5。 |
| 4 | `source` 字段收敛后指向哪 | **指向判定现在真正所在的位置**：搬走的指向 `stateeval`，留在 runner 的（拓扑那类内联了探测的）继续指向 runner。**并加防陈旧检查**：`internal/status` 现在有 123 处手写的 runner `file:line` 字符串，runner 一改行号就静默失效，运维照着翻会翻到错的行。 |
| 5 | 是否加"副本残留"的持续检查 | **加，但不用"扫描 replica 标注"做判据**（现在有 21 处这类注释，靠注释判断等于靠自觉）。改成三条结构性检查：`internal/status` 不 import `internal/runner`；`internal/stateeval` 里不出现写操作与 `exec.Command`；第 4 条的行号有效性（文件存在、行号不超出文件长度）。 |

本方案的实施（§5 的阶段 0-5）在 sentinel 提交之后进行。

---

## 10. 落地记录（2026-12-18）

§5 的阶段 0-5 全部完成。本节记录实际做了什么、与方案的出入、以及**尚未验证的部分**。

### 10.1 提交

sentinel 修复（§8.5）先单独提交，随后是收敛本身：

| 提交 | 内容 |
| --- | --- |
| `d89a832` | sentinel 语义修复（§8.5，与收敛无关） |
| `5695a17` / `b38f19d` / `4fea8ec` | 阶段 0-1：建包、盘点、JSON 结构往返测试 |
| （wave 1） | 阶段 2 前半：25 个纯叶子判定 |
| （wave 2） | 阶段 2 后半：28 个观测型判定 + preflight 抽取 + 旧状态读取顺序 |
| `33dccfb` | `internal/status/reader.go`（492 行）+ `reader_test.go`（820 行，26 个测试）：stateeval 全部 18 个窄能力接口的 status 侧适配器 |
| `e88d380` / `be1e2a7` | 阶段 4 的前两条结构性测试 |
| `6a1a36f` | wave 3-A：`internal/status/env.go` + `commands.go` |
| `a8f9fb0` | wave 3-B：`internal/status/items.go` + `locks.go` |
| `7800ee5` | wave 3-C：`internal/status/gates.go` |
| `2109e65` / `ddf8694` / `a5c0879` | 三条 lane 分支 `--no-ff` 合并 |
| `477cc80` | 阶段 4 的第三条结构性测试 `internal/status/source_reference_test.go` |
| `c04931b` | 阶段 5 清理（§10.5） |

`33dccfb..HEAD` 的净改动：`commands.go` 91、`env.go` 406、`gates.go` 549、`items.go` 474、`locks.go` 18、`status_test.go` 556 行（+1050 / −1044）。**未推送、未打 tag、未写 release notes。**

### 10.2 现在的形状

- `internal/stateeval`：25 个源文件、23 个测试文件、100 个测试函数。37 个路径常量与 24 个记录类型全仓**只有一份定义**。
- `internal/status`：61 个测试函数。`internal/status` 不 import `internal/runner`（传递性也检查）。
- `internal/status` 里的 `internal/{runner,stateeval}/<file>.go:<line>` 引用共 **132 处**（stateeval 55、runner 77），全部通过 `source_reference_test.go` 的有效性断言。

### 10.3 结构性检查（§5.5、§9 第 5 条）

| 检查 | 文件 | 判据 |
| --- | --- | --- |
| status ↛ runner | `internal/status/import_boundary_test.go` | 传递性 import 断言 |
| stateeval 只读 | `internal/stateeval/readonly_test.go` | 按**直接 import 与源码**扫描，不出现写操作与 `exec.Command`。**不用 `go list -deps`**：`path/filepath` 会传递性地把 `os` 带进来 |
| 引用不陈旧 | `internal/status/source_reference_test.go` | 文件存在、`1 ≤ start ≤ end ≤ 文件长度`、`error at` 落在区间内；一条都找不到时也算失败 |

三条都做过变异验证（把被检查的代码改坏 → 测试 FAIL → 还原 → PASS）。

第三条测试**在收敛前的树上就抓到 6 处已经陈旧的引用**（`machine_match.go:15-69`、`network_ownership.go:436-453`、`network_restore.go:142-174`、`binding_state.go:74-115`、`render_config.go:587-631`、`stage_kernel.go:87-127`，行号都超出文件长度），已全部修正。这说明"运维照着 source 翻会翻到错的行"不是假想风险。

### 10.4 收敛带来的 status 输出变化

**收敛不是纯重构。** 原来 status 的手抄件并不都忠实于 runner，下列行为变了（收敛到 runner 语义 = apply 实际跑的那份）：

**拓扑闸门（`gates.go`）**
- preflight 现在**只报第一处**违规（stateeval 遇第一处即返回；旧副本收集全部）。
- 读/探测出错现在**中止比较**（无 findings + "无法判定"），旧副本是静默跳过。
- "旧拓扑"的解析改用 apply 的口径：事务指纹不符或版本 ≠ 1、事务损坏/不可读、清单版本不是 1/2 → "无法判定"。
- 两个状态文件都不存在时，现在按**空**旧拓扑比较，于是 `target-*` / `name-occupied` / `bond-unowned` 可能触发，旧实现此时什么都不报。
- 记录的 MAC 不再 `TrimSpace`；`RetiredSysctlKey` 查 `byMAC` 前不再转小写 → 记录里带空白或大写的 MAC 会失配，对应闸门不再触发。

**sysctl 闸门**
- `sysctl-owned-edits`：`/etc/sysctl.conf` 缺失现在是 `blocking: no`（apply 当作空）；conf 不可读的检查提到 ownership/事务之前；sysctl 事务无法解析 → `unknown`；多个被改键时命名的键按 stateeval 的 map 顺序而非 `sortedKeys`。
- `sysctl-retired-runtime`：键的遍历顺序改为 stateeval 的 map 顺序；不可读时的消息形状变了（闸门仍是 `unknown`）。
- `sysctl-ownership-version`：**没有** `version` 字段的记录现在被接受（`no`）；旧实现报 `yes` "unsupported sysctl ownership version 0"。

**其它**
- `--root` 非 `/` 时 `addressQuery` 拒绝执行 `ip`，`topology-unmanaged-address` / `topology-target-address` 不再能产出 finding（`blocking` 仍强制 `unknown`，不会变成"无问题"）。
- `interfaceAddresses` / `sysctlRuntime` 现在拒绝空、以 `-` 开头、或含 `/`、NUL、换行、制表符、空格的 operand。
- `network-ownership` 的 unknown 原因不再套 status 自己的格式串，改为 stateeval 的原始读错误。
- 80 处 `blockers[].source` / `notes[]` 引用字符串改为指向判定现在所在的位置。
- `approximationLabel` 改写为：比较逻辑与 apply 共用（`internal/stateeval.TopologyPreflight`），但实际链路状态来源不同——status 不探测网卡，只按 sysfs 与只读查询推导，因此结论不等于 apply 的实际判定。

`remedy.go` 未动；12 条清单外闸门仍是 `remedy.kind: manual` + `reset_state_target: null`；拓扑闸门仍是 `blocking: unknown`；JSON schema、`schema_version`、退出码未变。

### 10.5 阶段 5 清理

- `internal/status` 里的 `replica / replicates / mirrors / kept identical` 注释全部删除（唯一残留是 `import_boundary_test.go` 里解释"为什么不用注释做判据"的那句）。
- `docs/envinit-status-design.md` §12.2 第 4 条改为"已按 §7.3 收敛"；§12.3 补上三条结构性保证；§12.5 标为已完成。
- 删除收敛后无引用的包装：`internal/runner` 的 `serviceActive`、`(*App).detectIfcfgNetworkBackend`、`(*App).detectGrubOutputPath`、`(*App).relativeToRoot`；`internal/status` 的 `(*env).detectGrubOutputPath`。
- **删除 `stateeval.Reader`**：零实现者、零使用者、零测试引用。它的 `Run(name, args ...string)` 是一个不受约束的命令入口，与 status 的精确 argv 只读白名单直接冲突，留在那里只会诱导下一个人把只读边界绕开。`Outcome` / `Result` 保留（两侧仍在用）。

### 10.6 保留的 status-only 行为（每条都有理由）

status 只读、离线，这些是它**本来就该有**的，不收敛：

- `matchMachine` 的 `--root` 守卫（离线根下不做自动机器匹配）。
- status 里的 `serviceActive`：它**就是** `BackendSystemQuery.ServiceIsActive` 这个能力方法的实现；改写成 `stateeval.ServiceActive(backendSystemQuery{}, …)` 会无限递归。判定在 stateeval，这里只是观测——与 runner 的分工一致。
- `lookPath`、`shortDigest`、`pathExists` / `unitActiveState` / `timerArmed`、`env.readFile` / `readResult`（与 `observeStateFile` 两条读路径不混用）。
- `locks.go` 的全部锁观测助手。
- `gateSysctlRetiredRuntime` 的 `--root` 拒绝。
- status 自己选"旧拓扑从哪来"（先事务、否则已提交的清单）——这是读取策略，不是判定。
- `!haveBundle || !haveMachine` 与 `apply_network_immediately=false` 的提前返回。
- `nonProbingBindings`：**runner 里没有这个函数**，且两边都不是 apply 的真实输入（apply 调的是 `desiredNetworkTopology(a.confirmedNICBindings())`），收敛无从谈起。
- 凡是 apply 会中止的地方，status 一律报 `unknown`。

### 10.7 验收标准（§7）逐条

| # | 标准 | 结果 |
| --- | --- | --- |
| 1 | 无 replica 标注 | ✅ |
| 2 | 常量与结构体只有一份定义 | ✅ |
| 3 | §5.5 两个测试存在且通过 | ✅（另加第三条，见 §10.3） |
| 4 | 全量测试通过，每个搬走的闸门做过 mutation check | ✅ 每个 lane ≥3 处变异检查，均"改坏→FAIL→还原→PASS" |
| 5 | 收敛前后 `env_init status` 输出 diff | ❌ **未做** |

### 10.8 尚未处理 / 未验证

- **§7 第 5 条未验证**：没有在真实机器上对同一份 bundle/inventory 做收敛前后的 `envinit status` 输出 diff。§10.4 的全部差异来自**逐条比对旧副本与新实现的源码**，不是实测输出。
- **`internal/runner` 缺少 `network-transaction.json` 不可读/损坏的测试**。这条安全关键路径目前只被 `internal/stateeval` 的新测试覆盖。这是**收敛之前就存在**的缺口，不是本次引入的，但值得补。
- 基线上就已无引用、本次未动的死代码（不在范围内，仅记录）：`internal/status/remedy.go` 的 `manualRemedy` / `rmCommand` / `blockerf`，`internal/status/status.go` 的 `Unwrap`，`internal/runner` 的 `app.go CanonicalStage`、`file_ops.go aggregateInterface`、`machine_match.go matchesRecord` + `recordMACs`、`stage_kernel.go GlobBelowRoot`。
- 各 lane 分支 `omos/stateeval-*` 仍存在（提交已并入 `main`），删除需另行批准。
