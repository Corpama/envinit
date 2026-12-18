# 操作记录指纹未校验 / 恢复类参数在 plan 下静默失效 — 修复方案

> 状态：**缺陷一、缺陷二已实现并通过全量校验（2026-12-17）**，落地记录、与本文方案的偏离、以及落地后新发现的风险见 §5。
> 本文其余待确认问题（§4）仍未决策。
>
> 最近核对：2026-12-17，基于 `v0.4.12.0`（`main`：`6af41f6`）+ 工作区未提交改动。
> 文中行号对应上述工作区状态；`internal/runner/` 下有未提交改动，落地前请重新核对行号。
>
> **2026-12-17 补充**：`recordedOperation.Input` 稳定性审查已完成，结论是**缺陷一的修复不能单独落地**，
> 必须先收敛 `internal/runner/vendor_state.go` 的 `Input` 构造。见 §1.4。

## 0. 背景

为了支持"失败后重跑"和"中断后续跑"，`envinit apply` 引入了两层持久化记录：

| 层 | 文件 | 作用 | 失效判定 |
| --- | --- | --- | --- |
| stage 级 | `/var/lib/envinit/apply-progress.json` | 记录哪些 stage 已完成，下次跳过 | **比较配置指纹**（`apply_progress.go:127`） |
| 操作级 | `/var/lib/envinit/operations/*.json` | 记录单个非幂等操作上次成功/失败/中断 | **只比较状态，不比较输入** |

两层的设计意图是一致的："记录必须能证明它对应的是**当前这次**要执行的内容，否则不能采信。"
stage 级做到了；操作级**没有做到**。

同时，为了让运维能从各种"记录拦路"的状态里出来，现有 `plan`/`apply` 共有三个恢复类参数
（`--restart`、`--rerun-recorded`、`--abandon-network-change`）。其中 `--restart` 在 `plan` 下被显式拒绝，
另外两个在 `plan` 下**既不报错也不提示，直接被忽略**。

本文记录两个缺陷的证据、后果与修复方案。两个缺陷互相独立，可以分开落地。

---

## 1. 缺陷一：操作记录的输入指纹写了但从不读取

### 1.1 证据

`internal/runner/operation_state.go`：

- `:34` 声明字段 `Fingerprint string \`json:"fingerprint"\``
- `:110-114` 计算 `sum = sha256(json.Marshal(op.Input))`
- `:154` 每次写入时赋值 `Fingerprint: hex.EncodeToString(sum[:])`
- `:35` / `:155` 同时把输入原文持久化为 `Input json.RawMessage \`json:"input,omitempty"\``
- **全仓库没有任何一处读取 `state.Fingerprint` 或 `state.Input` 做比较**
  （`grep -rn "Fingerprint\|Input" internal/runner/operation_state.go` 只命中声明与赋值）

存储路径也与之无关：`operationStatePath(id)`（`:75-78`）只用 **操作 ID** 的 sha256 命名文件。
因此"同一个操作 ID、不同输入"必然落到同一个文件。

跳过判定（`:120-134`）只看状态：

```go
previousOutcome := previous.outcome()          // :120  outcome() 只看 Status，见 :47-58
if previousOutcome == operationOutcomeSuccess && !op.AuditOnly {
    if a.RerunRecorded { ... } else {
        a.logf("operation %s already succeeded in an earlier run; skipping", op.ID)
        ...
        return nil                              // 直接跳过，输入是否变化完全不看
    }
}
```

`loadOperationState`（`:80-96`）只校验 `Version == 1` 和 `ID` 一致，不校验输入。

### 1.2 后果

场景：某台机器 apply 成功过，随后运维修改了 bundle 或 inventory（例如改了某个 RDMA 网关、
改了某个软件源版本、改了 `rdmaN_table`），再次 apply。

1. stage 级：`applyConfigurationFingerprint()` 变化 → `apply_progress.go:127-130` 判定
   "version, host, or resolved configuration changed"，**丢弃全部进度**，从 `software` 重新开始。
2. 操作级：`operations/*.json` **不受任何影响**（`clearOperationStates()` 只在 `--restart` 时调用，
   见 `apply_progress.go:46`；而 `--restart` 要求 `--stages all`，见 `main.go:547`，且 `plan` 直接拒绝，见 `main.go:550`）。
3. 于是重新跑到那个操作时，`executeRecordedOp` 看到上次 `success` → **跳过**，
   即使它的输入已经变了。

净效果：**"改了配置重跑"实际是半重跑**。stage 全部重跑，但真正被改动的那个操作被静默跳过，
机器上留下的是旧配置，而日志里没有任何异常提示。这比"卡死"更危险——它不报错。

与 `recordedOperation` 三个开关的关系：

- `AlwaysRun`（`:106-109`）：完全绕过记录机制，不受影响；
- `AuditOnly`（`:71-72`）：只写记录、从不跳过，不受影响；
- 默认路径（既非 `AlwaysRun` 也非 `AuditOnly`）：**受本缺陷影响**。

### 1.3 修复方案

**比较对象用持久化的 `Input` 原文，而不是 `Fingerprint`。** 理由：

1. `Input` 已经持久化（`:35`、`:155`），不需要新增字段；
2. 对 `Fingerprint` 为空的历史记录仍然有效（只要它有 `input` 字段）；
3. 可以在审计日志里直接打印差异，而不只是两个哈希。

`Fingerprint` 继续写入，保持向后兼容与人工可读性，但不再作为判定依据。

在 `executeRecordedOp` 的跳过判定之前插入输入比较：

1. 当前输入已序列化为 `data`（`:110`）。
2. 若 `previous.ID != ""`（确实读到历史记录）且 `!bytes.Equal(previous.Input, data)`：
   - 打印审计日志，包含操作 ID、记录的输入摘要、当前输入摘要（建议截断到合理长度，或打印首个差异字段）；
   - **不跳过**，继续走正常执行路径（重跑）。
3. 输入一致 → 保持现有跳过行为与现有日志文案不变。
4. `previous.Input` 为空（见 1.4(c)）→ 无法证明一致 → 决策见待确认问题 Q1。
5. `AlwaysRun` / `AuditOnly` 路径不变。

建议日志文案（待定稿）：

```
operation <id> input changed since the recorded success; rerunning
  recorded: <前 N 字节或首个差异字段>
  current:  <前 N 字节或首个差异字段>
```

### 1.4 阻断项：`Input` 构造必须先收敛（审查已完成）

2026-12-17 对全仓库所有 `recordedOperation{...}` 构造点做了审查。生产调用点共 4 处：

| # | 调用点 | ID | `Input` | 稳定? | 开关 |
| --- | --- | --- | --- | --- | --- |
| 1 | `internal/runner/vendor_state.go:47-54`（经 `runVendorStage`，被 ofed/xre/xdr/firmware 四个 stage 复用） | `"vendor/" + stage`（`:48`） | 匿名 struct `{MaterialSHA256, Material, Kernel string; Devices []netDevice; Check string; Options any}`（`:38-43`） | ❌ **不稳定（阻断）** | 均未置位 |
| 2 | `internal/runner/post_stage.go:84-90` | `"post/power"` | `string`（已 normalize 的 action） | ✅ | `AuditOnly: true` |
| 3 | `internal/runner/post_stage.go:126-132` | `"post/power"` | 同上 | ✅ | `AuditOnly: true` |
| 4 | `internal/runner/post_stage.go:241-251` | `postTaskOperationID(task)`（`:302-308`） | `spec.PostTask`（纯 string/bool） | ✅ 稳定，但**过度失效** | `AlwaysRun: task.AlwaysRun` |

已确认：`Input` 构造中**没有** `time.Now()` / `rand.` / `os.Getpid()` / `MkdirTemp` / `CreateTemp`；
`netDevice` 数组经 `sortNetDevices`（`nic_binding.go:843-864`）排序，顺序是确定的，不是 map 迭代问题。

#### (a) 【阻断】`vendor_state.go:40` 的 `Devices []netDevice` 会自失效

`netDevice`（`nic_binding.go:42-59`）由 `discoverNetDevicesWithOptions`（`nic_binding.go:772-831`）**现场探测**填充。
其中这些字段跨运行不稳定：

| 字段 | 来源 | 为什么不稳定 |
| --- | --- | --- |
| `Name` | `/sys/class/net` 目录名（`:783`） | `network` stage 会改名（`pendingInterfaceRename`，`nic_binding.go:34-40`） |
| `SpeedMbps` | `sysfs .../speed`（`:803`） | 实时链路；down 时为 `-1`/`0` |
| `MaxSpeedMbps` | `ethtool` 解析（`:804-807`） | 实时；`ethtool` 不可用时回退成 `speed` |
| `MTU` | `sysfs .../mtu`（`:808`） | `network` stage 会把 RDMA MTU 改成 9000 |
| `OperState` | `sysfs .../operstate`（`:821`） | 实时 |
| `CarrierUp` / `CarrierKnown` | `detectLinkState`（`:809`，先 `exec ethtool` 再读 sysfs） | 实时，且"ethtool 是否可用"本身是运行时条件 |
| `HasInfiniband` | `device/infiniband` 是否存在（`:824`） | **取决于 IB 驱动是否已加载 → OFED 安装前后必然不同** |
| `Driver` | `device/driver` 符号链接（`:791-797`） | 驱动未绑定时为空 |

稳定字段：`MAC`、`PCI`、`VendorID`、`DeviceID`、`DevPort`、`HasDevPort`、`PhysPortName`。

**后果不是"偶发抖动"，而是必然自失效**：

1. 记录写入的是**安装前**的探测值（`HasInfiniband=false`、`MaxSpeedMbps` 可能为 0、`Driver` 可能为空）；
   下一次 apply 在**安装后**探测 → 输入必然不同 → 重跑。
2. `stageOrder`（`app.go:45-58`）是 `hostname, software, ofed, network, xre, xdr, firmware, ...`。
   `network` 在 `ofed` 之后、`xre/xdr/firmware` 之前，会改 MTU、改接口名、改 operstate/carrier，
   因此 `xre`/`xdr`/`firmware` 的输入在其后必然变化 → 同样永远重跑。
3. 纯环境噪声（拔插线缆、交换机重启、对端 down、`ethtool` 被卸载、临时网卡增删）也会触发重跑。

**重跑的代价不是幂等廉价操作**：`runFirmwareStage` 是 `bash auto_update.sh`（刷固件，`stage_install.go:535`），
`runXREStage` 会重跑 installer + `rmmod`/`modprobe` + `sleep 10`（`stage_install.go:351-381`），
`runOFEDStage` 重跑 `mlnxofedinstall` / `installDOCAHostRPM`（`stage_install.go:146-153`）。

**结论：在收敛这个 `Input` 之前，缺陷一的修复会让每次 apply 都重装 OFED、重刷固件。**

#### (b) 【应修】`vendor_state.go:41,43` 的 `Check` 与 `Options` 属于过度失效

- `Check = a.Bundle.StageChecks[stage]`（`:19`）。它只是**诊断用**检查（`:44-46` 明说"installer 退出码单独决定"），
  却被算进输入。修复后**改一行检查脚本 → 重装整个 OFED / 重刷固件**。
  注意 `applyConfigurationFingerprint()` 显式清空 `Bundle.StageChecks`（`apply_progress.go:242`），
  既有原则就是"诊断项不参与失效判定"，这里与之冲突。
- `Options = a.Bundle.Artifacts`（`:43`）把整个 `spec.Artifacts`（`spec.go:366-374`，含 `ContainerPackages`、`WorkDir`）塞进去。
  改 `container_packages` 会让 ofed 阶段重跑。跨运行稳定，但属于不必要的过度失效。

#### (c) 【应修】`vendor_state.go:40` 的 `Material` 是 `resolvePath` 后的绝对路径

`material = a.resolvePath(material)`（`:20`）。若 bundle 挂载点每次不同（`/run/media/<user>/ISO-x` vs `/mnt/dvd`），
输入就会变 → 重跑。建议存配置原值而非解析后的绝对路径。

#### (d) 【建议同批】`post_stage.go:243` 的 `Input: task`

`spec.PostTask`（`spec.go:745-761`）字段全为 string/bool，**跨运行稳定**。但：

- `CheckCommand` 在输入里，同时又被 `LogCheck` 单独携带（`:244`）→ 改诊断检查会让 cmd 任务重跑（与 (b) 同类）；
- `Mode`/`Source`/`Target`/`Path` 对 `cmd` 类型无意义却参与指纹 → 无关字段改动触发重跑；
- `postTaskOperationID`（`:302-308`）在无 `name` 时用 `Command` 摘要做 ID，
  所以"改命令"表现为换 ID 而非"同 ID 变输入"——这条路径上输入变化基本观察不到。

#### (e) 收敛建议（待确认，见 Q2）

`vendor_state.go` 的输入投影为稳定硬件身份，例如：

```go
input := struct {
    MaterialSHA256, Material, Kernel string
    Devices []struct {
        MAC, PCI, VendorID, DeviceID, PhysPortName string
        DevPort int
    }
}{...}
```

即剔除 `SpeedMbps` / `MaxSpeedMbps` / `MTU` / `OperState` / `CarrierUp` / `CarrierKnown` /
`HasInfiniband` / `Driver`，并**用 `MAC` 作主键而不是 `Name`**（`Name` 会被 `network` stage 改名）。
同时移除 `Check`、把 `Options` 收窄到本 stage 相关的那一个归档路径、`Material` 存配置原值。

> `Name` 是否保留需要产品决策：它是"目标拓扑"的一部分，但改名发生在 `network` stage，
> 而 `ofed` 在 `network` 之前、`xre/xdr/firmware` 在其之后，所以保留 `Name` 会让这四个 stage 行为不一致。

#### (f) 短期折中方案（不推荐）

给 vendor stage 的 `recordedOperation` 加一个 `IgnoreInputChange` 开关，让它保持"只看 installer 退出码"。
这等于承认该输入不可信，不如按 (e) 收敛。仅在 (e) 排期紧张时考虑。

### 1.5 影响面

- **行为变更**：以前被跳过的操作会开始重跑。对幂等操作无影响；对非幂等操作（安装、刷固件、写配置）
  这正是期望行为（目标变了就该重做），但会改变已有机器的 apply 时长与日志。
- **升级后第一轮重跑**：如果历史记录无法证明输入一致（`input` 字段缺失或为空），按"重跑"处理会让
  **所有机器升级后的第一次 apply 重跑全部 vendor stage**。这是重量级副作用，必须在 release notes 中
  显式预告，并给运维一个明确的预期。决策见 Q1。
- 需要在 release notes 中说明。

### 1.6 验证方式

- 新增单元测试（`internal/runner/`）：
  - 相同 ID + 相同 Input + 历史 `success` → 跳过（保持现状）；
  - 相同 ID + 不同 Input + 历史 `success` → 执行，且日志含 "input changed";
  - 历史 `Input` 为空 + `success` → 按 Q1 的决策断言；
  - `AlwaysRun` / `AuditOnly` 行为不变;
  - 历史 `failed` / `running` 行为不变;
  - **收敛后的 vendor 输入在"安装前后探测值不同"时仍然稳定**（这是回归测试的重点）。
- 变异检查：把输入比较条件替换成 `false`，对应测试必须 FAIL；恢复后 PASS。
- 全量：`go build ./...`、`go vet ./...`、`go test -count=1 ./...`、`gofmt -l internal cmd`。

---

## 2. 缺陷二：恢复类参数在 `plan` 下静默失效

### 2.1 证据

`cmd/envinit/main.go:563-567`：

```go
app.ResumeApply          = !dryRun && stages["all"]
app.ResetApplyProgress   = !dryRun && opts.restart
app.RerunRecorded        = !dryRun && opts.rerunRecorded
app.AbandonNetworkChange = !dryRun && opts.abandonNetwork
app.ConfirmAll           = !dryRun && opts.confirmAll
```

`--restart` 在 `plan` 下被显式拒绝（`main.go:550-551`，返回 configError / exit 2）。
`--rerun-recorded` 与 `--abandon-network-change` **没有任何拦截**：

- `plan` 根本不读进度：`runSelectedStages()` 只在 `a.ResumeApply && !a.DryRun` 时走
  `runStagesWithProgress()`（`internal/runner/app.go:239-241`）；
- `executeRecordedOp` 在 `DryRun` 下直接执行并打印 `dry-run: recorded operation %s`
  （`operation_state.go:102-105`），`RerunRecorded` 永远不会被读到；
- `abandonNetworkChange()` 在 `DryRun` 下只打印一行 `dry-run: would abandon ...` 就返回
  （`network_restore.go:119-122`），且 `Apply()` 里的 `if a.AbandonNetworkChange` 分支
  （`app.go:200-203`）位于 `if !a.DryRun { ... }` 块内部，**根本不会进入**。

所以 `plan --abandon-network-change` 的实际效果是：参数被解析、然后彻底丢弃，
连 `dry-run: would abandon` 那行日志都不会打印。运维以为"验证过了可以放弃"，apply 时照样被拦。

### 2.2 后果

`plan` 的定位是"只读预演"。一个在 `plan` 下**语义上不可能生效**的参数，
静默接受会让运维误以为预演覆盖了这个动作。这是典型的静默失败。

### 2.3 修复方案

`plan` 下对这两个参数显式报错（`asConfigError`，exit 2），与 `--restart` 的处理方式一致：

```
--rerun-recorded is supported only by apply, not plan
--abandon-network-change is supported only by apply, not plan
```

理由：`plan` 是只读的，任何"改变状态"的参数在 `plan` 下都没有意义，
报错比"打印 would-do"更安全——后者仍然会让运维以为预演验证了这条路径。

> **与 reset-state 的关系**：如果 [env_init reset-state](envinit-reset-state-design.md) 落地，
> `--abandon-network-change` 会被移除，其能力并入 `reset-state network-transaction`。
> 若两者同期落地，本条只需覆盖 `--rerun-recorded`；`--abandon-network-change` 的 plan 拦截
> 随参数一起删除。**落地顺序需确认，见 Q5。**

### 2.4 影响面

现有脚本若在 `plan` 时带了这两个参数，会从 exit 0 变为 exit 2。这是有意的破坏性变更，
需要在 release notes 中显式说明。

### 2.5 验证方式

- `plan --rerun-recorded ...` → exit 2 且错误文案包含 `supported only by apply`;
- `plan --abandon-network-change ...` → 同上（若该参数仍存在）;
- `apply --rerun-recorded ...` 行为不变;
- `plan` 不带这两个参数 → 行为不变。

---

## 3. 不在本文范围内

以下相关问题已识别，但**不属于**本次 bugfix，方案见对应文档：

- 状态文件缺少统一诊断手段 → [env_init status 设计](envinit-status-design.md);
- 恢复类参数覆盖不全、缺少 probe / sysctl / worker 等出口 → [env_init reset-state 设计](envinit-reset-state-design.md);
- `--abandon-network-change` 的移除 → 同上;
- `network_ownership=warn` 未覆盖 `network_topology.go:283` 的 bond 归属检查（现场 cloud-init 场景的根因）→ 另议。

---

## 4. 待确认问题

| # | 问题 | 我的建议 |
| --- | --- | --- |
| Q1 | 历史记录无法证明输入一致时（`input` 字段缺失/为空）如何处理？ | **重跑**，但必须在 release notes 中预告"升级后第一次 apply 会重跑全部 vendor stage"，并建议运维在维护窗口执行。若无法接受，备选是"跳过"（无回归但对旧记录无改善）。 |
| Q2 | `vendor_state.go` 的 `Input` 收敛范围：`Devices` 投影成哪些字段？`Name` 是否保留？`Check` / `Options` / `Material` 如何处理？ | 按 §1.4(e)：`Devices` 只保留 `MAC`/`PCI`/`VendorID`/`DeviceID`/`PhysPortName`/`DevPort`，**用 MAC 作主键、剔除 Name**；移除 `Check`；`Options` 收窄到本 stage 归档路径；`Material` 存配置原值。 |
| Q3 | `post_stage.go:243` 的 `Input: task` 是否同批收窄到 `Type`/`Command`/`Name`？ | 建议同批收窄，去掉 `CheckCommand` 与对 `cmd` 类型无意义的字段。 |
| Q4 | 缺陷二的 `plan` 拦截是"报错"还是"打印 would-do"？ | 报错。理由见 2.3。 |
| Q5 | 缺陷一、缺陷二、reset-state 三者的落地顺序？ | 缺陷一（含 §1.4 收敛）→ 缺陷二 → reset-state。缺陷一是正确性前提；缺陷二可随时单独落地；若 reset-state 先落地，`--abandon-network-change` 移除后缺陷二只需覆盖 `--rerun-recorded`。 |
| Q6 | 是否需要为"升级后第一轮重跑"提供一个显式逃生（例如 `reset-state operations` 或文档化的手动清理步骤）？ | 需要。至少在 release notes 给出确切命令。 |

---

## 5. 落地记录（2026-12-17）

> 缺陷一、缺陷二已实现并通过全量校验（`gofmt -l internal cmd` 无输出；`go build ./...`、`go vet ./...`、
> `go test -count=1 ./...` 均 exit 0，12 个包 `ok`，无 FAIL）。
> 落地后 `internal/runner/` 与 `cmd/envinit/` 的行号已变化，本文正文（§1、§2）的行号引用仍以
> `v0.4.12.0`（`6af41f6`）工作区为准。

### 5.1 已实现

| 项 | 文件 | 内容 |
| --- | --- | --- |
| 缺陷一 | `internal/runner/operation_state.go` | `executeRecordedOp` 在跳过判定前比较持久化 `Input`；新增 `recordedInputMatches`（两侧 `json.Compact` 后 `bytes.Equal`）与 `truncateOperationInputForLog`（按 rune 边界截断到 200 字节）；跳过分支的唯一改动是追加 `&& !inputChanged` |
| §1.4 收敛 | `internal/runner/vendor_state.go` | 新增 `vendorInputDevice` / `vendorInputRecord` / 纯函数 `vendorOperationInput`；`Devices` 只保留 `MAC`/`PCI`/`VendorID`/`DeviceID`/`PhysPortName`/`DevPort` 并按稳定字段排序（不用 `sortNetDevices`，其末级 tiebreak 是 `Name`）；移除 `Check`；`Material` 存配置原值 |
| 缺陷二 | `cmd/envinit/main.go` | `plan` 下 `--rerun-recorded`、`--abandon-network-change` 显式报错（`asConfigError`，exit 2），位置在 `--bundle is required` 之后、`loadPlanningForExecution` 之前 |

新增测试：`internal/runner/operation_input_change_test.go`（11 个）、
`internal/runner/vendor_input_stability_test.go`（8 个）、
`cmd/envinit/plan_recovery_flags_test.go`（6 个）。三处均做了变异检查（把判定条件替换为 `false` /
把 `Name` 加回投影 → 对应测试 FAIL；恢复 → PASS）。

审计日志最终文案：

```
operation <id> input changed since the recorded success; rerunning
  recorded: <前 ≤200 字节，按 rune 边界截断>... (N bytes total)
  current:  <同上>
operation <id> has a recorded success but no stored input; it cannot prove it matches this run; rerunning
```

### 5.2 与本文方案的偏离

1. **`Options` 未按 §1.4(b)/(e) 收窄**，仍为整个 `spec.Artifacts`。理由：`runXREStage` 读取
   `Artifacts.XREArgs` 与 `Bundle.XRE.CardModel`（`stage_install.go:349-381`），二者都无法从 `material`
   推导；收窄会引入**新的静默跳过**（改了 XRE 参数却不重跑）。欠失效比过失效危险。
2. **Q3（收窄 `post_stage.go:243` 的 `Input: task`）未实现**。理由：收窄会让升级后所有 `post/cmd/*`
   记录字节不一致，从而**重跑运维自己写的任意 shell 命令**。缺陷一的修复不需要收窄 post 就能成立。
   `post/power` 为 `AuditOnly`，本就不跳过，不受影响。
3. **比较前做了 `json.Compact` 归一化**（§1.3 原文是 `bytes.Equal` 直比）。理由：记录用
   `json.MarshalIndent` 写出，会重新缩进内嵌的 raw input，而 `json.Unmarshal` 到 `json.RawMessage`
   会保留该缩进；直比会让任何**复合**输入在每次运行都判为"已变化"，永久重跑（标量输入恰好字节一致，
   只测标量会掩盖这个问题）。`json.Compact` 只去无关空白、不动字符串转义，比较仍是字节级的。
4. **`inputChanged` 以 `!op.AuditOnly` 为前提**，因此 `AuditOnly` 操作即使输入变化也不打印审计日志
   （它们本来就不跳过）。是否要额外暴露其记录陈旧性，属产品决策，未做。

### 5.3 落地后新发现的风险（本文未覆盖）

`PhysPortName`（`nic_binding.go:820`）与 `DevPort`（`:802`）读自 `/sys/class/net/<name>/`，属于
**驱动暴露属性**，与被剔除的 `Driver` / `HasInfiniband` 同类：OFED 安装前驱动未绑定时可能不存在。
更进一步，设备**集合**来自 `/sys/class/net`（`:773-790`），RDMA 网卡在 OFED 安装前可能根本没有 netdev。

后果有界但真实：`ofed` 阶段在全新机器上记录的是"安装前"探测值，**第二次 apply 会再重装一次 OFED**，
第三次起稳定。已升级的机器因 Input 形状变化本来就要重跑一次，那次写下的就是安装后的稳定值，因此只多一次。

字段投影无法消除这一点（集合变化不是字段问题）。要彻底消除需要决定"`Devices` 是否该进 `ofed` 的 input"，
属 Q2 的产品决策，**尚未决策**。

### 5.4 升级代价（必须在 release notes 预告）

vendor `Input` 形状已变，**升级后第一次 apply 必然重跑 `ofed` / `xre` / `xdr` / `firmware`**
（重装 OFED、重刷固件）。`post/power`（`AuditOnly`）与 `post/cmd/*`（未收窄）不受影响。
请在维护窗口执行。

另：`plan --restart --rerun-recorded` 现在报的是 `--rerun-recorded` 那条错误（新的两个检查位于加载之前、
`--restart` 检查之前）；`plan --restart` 单独使用行为不变。以前给 `plan` 带这两个参数的脚本，
现在从 exit 0 变为 exit 2（§2.4 已预告的破坏性变更）。
