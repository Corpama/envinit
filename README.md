# envinit 现场使用手册

开发交接与会话决策见 [分类索引](docs/session-summary.md)，其中区分当前源码、待实施建议和实机验收事项。

在下载电脑上，用 `downloader config --project ./env_tool` 初始化或编辑规划文件；在目标 Linux 机器上，用 `env_init config` 打开同一个编辑器。两个入口都可离线使用。downloader 的普通下载命令仍负责选择 profile、下载校验材料和组装交付目录。命令示例见 [config 模板准备](docs/envinit-config.md)。

## 1. 用途

`envinit` 用于在离线环境中初始化昆仑芯服务器。它读取两份规划文件：

- `bundle.json`：一批机器共用的安装参数、离线物料路径和默认值。
- `planning.csv`：逐台机器的管理网和 RDMA 网卡规划。

代码仓库当前提供的规划表文件名是 `env_tool/planning/inventory.csv`。它和本文所说的 `planning.csv` 是同一种文件，命令行参数统一写为 `--inventory`。现场可以继续使用现有文件名，也可以复制后改名为 `planning.csv`。

当前交付只保留两个 x86_64 profile：

| Profile | 系统 | 包管理 | 网络后端 | Bundle 样例 |
| --- | --- | --- | --- | --- |
| `ubuntu22.04-x86_64` | Ubuntu 22.04 | `apt` | `netplan` | `examples/bundle.ubuntu22.sample.json` |
| `kylin10sp3-x86_64` | Kylin V10 SP3 | `yum` | `auto`，运行时在 NetworkManager 和 legacy network 间选择 | `examples/bundle.kylin10sp3.sample.json` |

工具提供六个子命令：

| 子命令 | 用途 | 是否修改系统 |
| --- | --- | --- |
| `plan` | 解析规划文件，通过按 stage 浏览的 TUI 预览目标机器、写入文件和执行动作；非交互终端或 `--plain` 时输出纯文本 | 否 |
| `config` | 离线准备 bundle/inventory 模板，编辑常用策略、导入表格、预览并事务保存；允许正常待填项 | 是，仅保存本地规划文件；`--check-only` 全程只读 |
| `apply` | 按 stage 执行初始化 | 是，需要 `root` |
| `discover` | 在本机或通过 SSH 自动发现管理网和 RDMA 网络信息，并写回规划表 | 是，修改规划表文件，不修改目标机系统配置 |
| `check` | 执行 RDMA 带宽、大包 ping，以及可选的单机/多机 XCCL 集合通信检查 | 标准 bandwidth/ping 只产生测试流量；XCCL 会创建并在结束时清理临时运行时、临时 SSH key 和本轮授权行 |
| `prune-backups` | 清理 `defaults.backup_root` 下最旧的备份集，只保留最新的 `--keep` 份 | 是，只删除 envinit 自己生成的备份目录；`--dry-run` 只列出 |

推荐阅读顺序：第一次交付先看第 2～4 节完成下载和规划，再看第 5～7 节理解 apply 和配置字段，最后按第 8 节执行 discover/check；遇到报错先查第 9 节。所有命令都可以使用 `--help` 查看当前二进制实际支持的参数；`--help` 属于成功请求，退出码为 `0`，完整退出码见 [4.7 退出码](#47-退出码)。顶层用法文本由各子命令的真实参数集合自动生成，不会与实际参数脱节。

## 2. 文件放置

U 盘挂载到 `/mnt/usb` 后，推荐保留以下结构。`data/` 必须和执行目录同级，原因是 bundle 样例中的物料路径使用了 `data/...` 相对路径。

```text
/mnt/usb/
└── env_tool/
    ├── env_init
    ├── env_init_arch
    ├── run1.sh
    ├── run2.sh
    ├── planning/
    │   ├── bundle.json
    │   └── inventory.csv
    └── data/
        ├── apt-repo/              # Ubuntu profile
        ├── rpm-repo/              # Kylin profile
        ├── hca/mellanox/
        ├── xpu_driver/
        ├── xpu_firmware/p800/
        ├── xpu_container_toolkit/
        ├── xpu_exporter/
        ├── misc/
        ├── single_deb/            # Ubuntu 可选单包
        └── single_rpm/            # Kylin 可选单包
```

二进制选择：

- `env_init`：x86-64 机器。
- `env_init_arch`：ARM64 / aarch64 兼容构建。当前 release 没有 ARM64 系统物料 profile，不能把 x86-64 OFED/XRE/XDR 包直接用于 ARM 服务器；只有另行准备匹配物料和 bundle 后才能使用该二进制。

首次执行前确认二进制可执行：

```bash
cd /mnt/usb/env_tool
chmod +x env_init run1.sh run2.sh
```

必须从 `env_tool/` 目录执行：

```bash
cd /mnt/usb/env_tool
sudo ./env_init apply --inventory planning/inventory.csv --bundle planning/bundle.json --host node1
```

如果在其他目录执行绝对路径命令，例如 `/mnt/usb/env_tool/env_init --bundle /mnt/usb/env_tool/planning/bundle.json`，当前工作目录下没有 `data/` 时，`data/...` 物料路径会找不到。

仓库本地准备 profile 物料时，目录结构建议和发布 profile 保持一致：

```text
data/profiles/
├── ubuntu22.04-x86_64/
│   ├── apt-repo/
│   ├── hca/mellanox/
│   ├── xpu_driver/
│   ├── xpu_firmware/p800/
│   ├── xpu_container_toolkit/
│   ├── xpu_exporter/
│   ├── misc/
│   └── single_deb/
└── kylin10sp3-x86_64/
    ├── rpm-repo/
    ├── hca/mellanox/
    ├── xpu_driver/
    ├── xpu_firmware/p800/
    ├── xpu_container_toolkit/
    ├── xpu_exporter/
    ├── misc/
    └── single_rpm/
```

### 2.1 自行编译与版本号注入

现场需要自行编译时，在仓库根目录执行。`env_init` 的版本号**不是**环境变量，而是通过 `-ldflags -X` 注入的包级变量 `main.releaseVersion`（`cmd/envinit/main.go`）。不注入时默认值为 `development`：

```bash
# 不注入版本号
go build -o env_init ./cmd/envinit
./env_init --version            # → env_init development

# 注入版本号
go build -ldflags "-X main.releaseVersion=v1.2.3" -o env_init ./cmd/envinit
./env_init --version            # → env_init v1.2.3
```

版本值不做格式校验，可任意指定。用 Git 描述作为版本号时：

```bash
go build -ldflags "-X main.releaseVersion=$(git describe --tags --always --dirty)" -o env_init ./cmd/envinit
```

工作区有未提交改动时，`git describe --dirty` 会带 `-dirty` 后缀，可据此判断二进制并非来自干净 tag。

目标机是 Linux，macOS/Windows 上需交叉编译：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath \
    -ldflags "-X main.releaseVersion=$(git describe --tags --always --dirty)" \
    -o env_init ./cmd/envinit
```

- `CGO_ENABLED=0`：产出静态二进制，避免目标机 glibc 版本不一致。
- `-trimpath`：去掉本地构建路径，避免把开发机目录编进二进制；发布脚本 `scripts/github-release.sh` 同样使用该参数。
- ARM64 把 `GOARCH=amd64` 换成 `GOARCH=arm64`、输出名改为 `env_init_arch`。可编译不等于可交付：当前正式 profile 只有 Ubuntu/Kylin **x86_64**，不能把 x86-64 的 OFED/XRE/XDR 包用于 ARM 服务器。

`env_init --version` 和 `-version` 都会打印版本并以退出码 `0` 结束（见 [4.7 退出码](#47-退出码)）。发布脚本在构建后会用 `test "$(./env_init --version)" = "env_init ${RELEASE_TAG}"` 断言注入生效。

长期物料位于腾讯云 COS 的 `env_init/data/profiles/<profile>/`。发版时只列举对象元数据，为每个 profile 生成带 SHA256 摘要的 `materials.json` 索引，不下载或重新打包大文件。

新 downloader 通过腾讯云 COS Go SDK 匿名读取 base、规划模板、索引和物料，按索引将文件组装到 `data/`。现场只需能通过 HTTPS 访问 `wxq-1318169049.cos.ap-guangzhou.myqcloud.com`，无需桶的列举权限或 AList 账号。仅旧 manifest 继续使用 AList。

## 3. 下载器和 profile 选择

`downloader` 和 `env_init` 在交互终端显示启动页。进度按当前命令已完成的准备步骤计算：例如 `plan` 加载 bundle 和机器规划表，downloader 读取并解析发布清单。准备完成后显示「启动就绪」；启动页至少展示约 1 秒，加载较慢时等到实际完成再进入命令。物料下载进度在下载阶段单独显示。裸跑 `env_init`（无参数，直接打印用法）、帮助、列出 profile、纯文本模式和管道/重定向会跳过启动页。设置 `ENVINIT_NO_SPLASH=1` 可关闭启动页。

发布包中的下载器会读取内置 manifest，让用户选择本次交付要拉取的系统 profile。交互式环境下直接运行下载器，会进入统一的 Bubble Tea TUI：可用方向键选择 profile，Enter 开始下载，界面会显示当前阶段、目录、总体进度、物料字节数和文件数。使用 `--profile`、管道或自动化环境时继续使用文本模式：

```text
请选择本次交付系统 profile:
1. Ubuntu 22.04 x86_64 - Ubuntu apt/deb material profile
2. Kylin V10 SP3 x86_64 - Kylin yum/rpm material profile
请输入序号或 profile ID:
```

先根据执行 downloader 的电脑选择发布资产。这里选择的是下载和组装物料所用电脑的系统，不是最终服务器系统；最终服务器系统由 `--profile` 决定：

| 执行电脑 | 发布资产 |
| --- | --- |
| Linux x86-64 | `env_tool_downloader-linux-amd64` |
| Linux ARM64 | `env_tool_downloader-linux-arm64` |
| Intel Mac | `env_tool_downloader-darwin-amd64` |
| Apple Silicon Mac | `env_tool_downloader-darwin-arm64` |
| Windows x86-64 | `env_tool_downloader-windows-amd64.exe` |
| Windows ARM64 | `env_tool_downloader-windows-arm64.exe` |

Linux/macOS 可以保留发布文件名，也可以重命名为 `downloader`。首次运行前增加执行权限：

```bash
chmod +x env_tool_downloader-linux-amd64
./env_tool_downloader-linux-amd64 --list-profiles
```

运行前应把文件摘要与 release 中的 `SHA256SUMS` 对照。Linux 使用 `sha256sum <文件>`，macOS 使用 `shasum -a 256 <文件>`，Windows PowerShell 使用 `Get-FileHash <文件> -Algorithm SHA256`。macOS 若在摘要确认无误后仍因下载隔离属性拒绝运行，可执行 `xattr -d com.apple.quarantine <文件>`，再重新运行；这会修改本地下载文件属性，不影响目标服务器。

也可以用命令行直接指定：

```bash
# 默认在当前工作目录下创建 kunlun_env_init/ 并组装整套交付文件
./downloader --profile ubuntu22.04-x86_64

# 自定义路径即交付根目录，缺失的父目录也会自动创建
./downloader --profile kylin10sp3-x86_64 --output-dir /mnt/usb/env_tool

# 网络或存储端承载较低时可降低并发数
./downloader --profile kylin10sp3-x86_64 --output-dir /mnt/usb/env_tool --jobs 3
```

下载成功后，终端会给出可直接复制的配置命令，使用本次运行的下载器和实际交付目录。例如，使用默认目录的 Apple Silicon Mac 会看到 `./env_tool_downloader-darwin-arm64 config -project kunlun_env_init`。不带 `-project` 时，配置编辑器会在当前目录查找 `planning/bundle.json`。

常用参数：

| 参数 | 说明 |
| --- | --- |
| `--list-profiles` | 只列出内置 manifest 中支持的 profile，不下载 |
| `--profile <id>` | 指定 profile，适合非交互环境 |
| `--output-dir <dir>` | 交付根目录，默认 `./kunlun_env_init`。使用自定义路径时直接组装到该目录，不额外嵌套一层。 |
| `--jobs <n>` | profile 物料并发下载数，默认 6，最大 32 |
| `--output <path>` | 仅兼容旧版“单归档 downloader”；当前内置 manifest/profile 的 release 不使用该参数，请使用 `--output-dir` |

下载完成后只保留所选系统的 `planning/bundle.json` 和可编辑的 `planning/inventory.csv`。`data/` 只包含所选 profile 索引中的文件。发布时除 `.DS_Store`、AppleDouble 和 `Thumbs.db` 外，整个 profile 前缀下的文件都进入索引，不会按 bundle 自动过滤历史版本、源码或备用包；请先将 COS 前缀整理成可交付的物料集合。

`--output-dir` 建议指向一个新的空目录，或者此前由同一 profile 组装的目录。同一 profile 重复运行是安全的，下载器会续传或跳过已完成文件；不要直接在 Ubuntu 已完成目录上改选 Kylin，下载器不会删除新 profile 中不存在的旧文件，否则两个系统的物料会混在一起。需要切换 profile 时请使用另一个输出目录，或先人工确认并清空旧交付目录。

下载器会先校验并自动解包轻量 base，再把所选 profile 的 bundle 写为 `planning/bundle.json`、把统一规划表写为 `planning/inventory.csv`，最后递归组装 profile 物料。它不依赖目标电脑预装 `tar`；Linux、macOS 和 Windows 分别使用对应的权限或文件属性处理逻辑，脚本和 `.run` 文件会恢复为可执行文件。目录遍历会忽略 `.DS_Store`、AppleDouble 和 `Thumbs.db` 等系统杂项文件。

base、bundle、inventory 和物料索引使用内置 manifest 中的 SHA256 校验。物料按索引中的 ETag 和大小检查；若 COS 返回 SHA256 元数据或 CRC64，还会校验完整文件（包括续传前已有的部分）。完成标记保存在 `.envinit-downloads/`。中断后保留 `.part`，用同一输出目录重跑即可续传或跳过已完成文件。

profile 物料开始组装后会显示聚合进度，而不是为 1000 多个文件分别刷屏：

```text
Material [===========                   ]  37.42%  2.67 GiB/7.14 GiB  183.60 MiB/s  641/1529 files
```

百分比按 profile 索引的总字节数计算，速度只统计本轮实际收到的字节，不把已完成文件或已有 `.part` 算入下载速度。

新清单固定发版时的物料列表，但不复制物料本身。后来新增的文件要到下次发版才会列入；索引内的对象若被删除或替换，下载会报错。需要复现某次交付时，请保留已组装的完整目录。

## 4. 推荐工作流

### 4.1 准备规划文件

先编辑：

```text
/mnt/usb/env_tool/planning/bundle.json
/mnt/usb/env_tool/planning/inventory.csv
```

编写原则：

- 整批机器一致的参数写入 `bundle.json`，例如 MTU、离线仓库路径、软件包和固件路径。
- 每台机器不同的参数写入 `planning.csv`，例如 hostname、管理模式、管理/RDMA IP、prefix、网关和 MAC。
- 网卡名可能随 BIOS、内核和发行版变化。正式交付时建议在 `planning.csv` 中填写 MAC。
- 同一批机器中，`rdma1` 到 `rdmaN` 的物理端口顺序必须保持一致。

### 4.2 先执行预览

在每台目标机上运行：

```bash
cd /mnt/usb/env_tool
./env_init plan \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --host node1
```

将 `node1` 替换为当前机器在规划表中的 `hostname` 或 `mgmt_ip`。旧表也兼容 `host_id`，但新表应使用 `hostname`。`plan` 默认打开交互式预览界面：

- `Up/Down` 或 `j/k`：切换 stage
- `PgUp` 或 `b`：向上滚动当前 stage 的动作列表
- `PgDn`、`f` 或空格：向下滚动当前 stage 的动作列表
- `Home/End`：跳到当前 stage 动作列表开头或结尾
- `q` 或 `Esc`：退出预览

需要一次性打印文本时加 `--plain`：

```bash
./env_init plan \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --host node1 \
  --plain
```

`plan` 参数：

| 参数 | 必需/默认 | 说明 |
| --- | --- | --- |
| `--inventory <path>` | 必需 | CSV/TSV/TXT/XLSX 规划表 |
| `--bundle <path>` | 必需 | bundle JSON |
| `--host <id>` | 自动匹配本机 | 可写 `hostname` 或 `mgmt_ip`；旧表兼容 `host_id`，现场建议显式指定 |
| `--sheet <name>` | 第一张表 | XLSX 工作表名 |
| `--stages <list>` | `all` | 只预览指定 stage；分隔符统一为逗号、分号、竖线或空白；留空会直接报错，不再静默按 `all` 处理 |
| `--plain` | `false` | 输出纯文本，不打开 Plan Preview TUI |

不传 `--host` 时工具会尝试根据当前 hostname、IP 或本机 MAC 自动匹配。现场首次操作建议显式传入 `--host`。`plan` 本身不会修改 hostname，只会显示 apply 将执行的 `hostnamectl set-hostname` 动作；真正修改发生在 `apply`。

bundle 路径约定：物料**源**写成相对路径（例如 `data/hca/...`、`data/rpm-repo`），相对当前执行目录解析；落盘**目标**写成被配置机器上的绝对路径（例如 `artifacts.work_dir = /opt/kunlun`、`offline_repo.copy_to = /opt/kunlun-rpm-repo`）。`plan` 与 `apply` 使用同一套解析规则，因此预览里看到的就是正式执行会做的事。

### 4.3 执行初始化

完整执行：

```bash
sudo ./env_init apply \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --host node1
```

默认顺序固定为：

```text
hostname -> software -> ofed -> network -> xre -> xdr -> firmware
-> container -> mlxconfig -> sysctl -> kernel -> post
```

`hostname` 是独立 stage：只有显式传入 `--host`、且当前 hostname 与规划不一致时才会执行 `hostnamectl set-hostname`（系统没有 `hostnamectl` 时改写 `/etc/hostname` 并执行 `hostname`），然后再进入后续 stage。它受 stage 进度和超时保护，可以单独重跑（`--stages hostname`），也可以在预览里单独查看。

仓库也提供了分两段执行脚本：

```bash
sudo ./run1.sh
sudo ./run2.sh
```

`run1.sh` 执行 `software ofed`，`run2.sh` 执行剩余 stage。适合先安装依赖和 OFED，确认状态后再继续。也可以手工选择 stage：

```bash
sudo ./env_init apply \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --host node1 \
  --stages network sysctl kernel
```

`post` 的电源动作默认需要人工确认：只要显式配置了 `post_power_action.action`，`confirm` 就默认为 `true`，必须在 `/dev/tty` 上输入完整的 `yes`。没有可用终端又必须确认时，工具会直接报错并以退出码 `4` 结束，而不是静默跳过电源动作；无人值守场景请显式加 `--confirm-all`。电源动作是否执行只以 BMC 的真实电源状态为准；`cycle`（含别名 `power_cycle`、`reboot`）是硬 BMC 电源循环，会在日志中明确标注。完整规则见 [7.9](#79-post_packagespost_tasks-和-post_power_action)。

`apply` 必须在交互式 TTY 中运行。不要使用不分配 TTY 的 SSH 远程命令或批处理方式直接执行初始化；工具会在启动阶段拒绝这类运行方式，避免 MST 设备确认、网卡绑定确认等高风险步骤在无人确认时继续执行。

网络改动的安全网见 [5.10 网络自动回滚与延迟生效](#510-网络自动回滚与延迟生效)：默认 `apply_network_immediately=false`（只落文件、延迟生效）；显式打开立即生效时，会在动网络之前先启动一个独立的自动回滚定时任务。

### 4.4 发现并补齐 check 网络信息

`discover` 用于读取目标机当前管理网和 RDMA 网络状态，经过自动筛选与人工确认后，补齐 inventory 中供 `check` 使用的 `mgmt_ip`、`rdmaN_name`、`rdmaN_ip`。允许一次处理一台或多台机器：

```bash
sudo ./env_init discover \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node1=192.168.32.11
```

左侧 `node1` 是要更新的 inventory 身份，右侧是本次可达的 SSH 地址。只有临时 IP 时也可直接写 `--hosts 192.168.32.11`，工具会读取远端 hostname：存在对应行就更新，没有对应行就以 hostname 自动新增。无人值守自动接受候选时追加 `--yes`；只验证发现结果、不写文件时追加 `--dry-run`。完整的目标绑定、候选来源、排序规则、review 操作和写回范围见 8.1 节。

多台机器示例：

```bash
sudo ./env_init discover \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node1=192.168.32.11,node2=192.168.32.12 \
  --yes
```

### 4.5 初始化后检查

默认检查带宽、RDMA 大包连通性，并在 bundle 启用 XCCL 时执行集合通信检查：

```bash
sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node1,node2
```

只检查某一项：

```bash
sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node1,node2 \
  --check-stage rdma-ping
```

`bandwidth` 和 `rdma-ping` 至少需要两台机器；`xccl` 支持单机 smoke test。完整的总体流程、参数优先级、拓扑映射、交叉矩阵、计数器判定和 XCCL 临时运行时原理见第 8 节。

### 4.6 清理备份：prune-backups

apply 每次覆盖既有文件都会在 `defaults.backup_root`（默认 `/var/lib/envinit/backups`）下生成一个带时间戳的备份集。备份只保留最近 5 份，其余由 `prune-backups` 清理：

```bash
# 只列出将被删除的备份集
sudo ./env_init prune-backups --bundle planning/bundle.json --dry-run

# 保留最新 3 份
sudo ./env_init prune-backups --bundle planning/bundle.json --keep 3
```

| 参数 | 必需/默认 | 说明 |
| --- | --- | --- |
| `--bundle <path>` | 必需 | 只用于读取 `defaults.backup_root` |
| `--keep <n>` | `5` | 保留最新的 n 份备份集，必须 `>= 1` |
| `--dry-run` | `false` | 只列出将被删除的备份集，不删除 |

`prune-backups` 只删除 envinit 自己生成的备份集目录，不触碰活动配置文件；非 dry-run 需要 root。

### 4.7 退出码

| 退出码 | 含义 |
| --- | --- |
| `0` | 成功，包括 `--help` 和 `--version` |
| `1` | 某个 stage 或检查项失败 |
| `2` | 配置错误（参数、bundle、inventory、规划表校验） |
| `3` | 用户取消或被信号中断 |
| `4` | 需要人工介入（例如必须确认的电源动作没有可用终端，或电源动作失败后需要人工确认） |

`--stages` 与 `--check-stage` 的分隔符统一为逗号、分号、竖线和空白；传空值会直接报配置错误（退出码 `2`），不会静默按“全部”执行。

### 4.8 config 的老清单迁移与显式模板

`env_init config` 打开规划编辑器时新增两条规则：

- **老格式迁移**：保存会把使用 `host_id` 的老 inventory 迁移为新格式，网卡名会重命名、部分自动推导字段会消失。非交互保存必须显式加 `--migrate-legacy`，否则报错并列出将要发生的改动；交互模式会先逐项确认。
- **显式模板不会被静默忽略**：目标文件已存在、又显式传了 `--bundle-template`/`--inventory-template` 时，非交互模式必须加 `--replace` 明确替换（原文件会保留备份），否则直接报错；`--check-only` 只读模式下会明确提示“沿用旧文件，未使用模板”。

## 5. apply 具体执行内容

### 5.1 执行规则

`apply` 会先读取 `bundle.json` 和规划表，匹配当前机器，再按固定顺序执行所选 stage：

```text
hostname -> software -> ofed -> network -> xre -> xdr -> firmware
-> container -> mlxconfig -> sysctl -> kernel -> post
```

使用 `--host node1` 显式指定机器时，工具会把规划表中的 `hostname` 作为准确信息。如果当前 hostname 不一致，会先在 `hostname` stage 执行：

```bash
hostnamectl set-hostname node1
```

如果只希望执行部分操作，可以使用 `--stages`：

```bash
sudo ./env_init apply \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --host node1 \
  --stages network sysctl
```

`apply` 必须使用 `root` 权限。正式执行前建议先将 `apply` 替换为 `plan`，在预览界面中逐个 stage 检查将要执行的动作。

#### 5.1.1 apply 参数

| 参数 | 必需/默认 | 说明 |
| --- | --- | --- |
| `--inventory <path>` | 必需 | CSV/TSV/TXT/XLSX 规划表 |
| `--bundle <path>` | 必需 | bundle JSON |
| `--host <id>` | 自动匹配本机 | 可写 `hostname` 或 `mgmt_ip`；旧表兼容 `host_id`，现场建议显式指定，避免选错行 |
| `--sheet <name>` | 第一张表 | XLSX 工作表名 |
| `--stages <list>` | `all` | 执行全部或指定 stage；分隔符统一为逗号、分号、竖线或空白，留空报错；`udev` 是单独修复持久化网卡命名规则的 stage |
| `--restart` | `false` | 仅可和 `--stages all` 使用；清空全流程 checkpoint **和** `/var/lib/envinit/operations/` 下的操作记录，然后从 `hostname` 重新检查 |
| `--rerun-recorded` | `false` | 忽略此前已成功的操作记录（厂商安装、固件、自定义命令、电源动作），重新执行这些操作 |
| `--confirm-all` | `false` | 对所有确认提示（当前只有电源动作）自动回答 yes，用于无人值守；没有它且没有可用终端时会以退出码 `4` 报错 |

#### 5.1.2 失败断点续跑

默认执行或使用 `--stages all` 时，`apply` 会把全流程进度原子写入：

```text
/var/lib/envinit/apply-progress.json
```

每个 stage 开始前先记录 `current_stage`，成功后再加入 `completed_stages`。某个 stage 返回错误、进程异常退出或机器重启后，下一次执行同一条默认 `apply` 命令会跳过此前成功的 stage，从未完成的 stage 重新执行，然后继续后续流程。例如第一次在 `xdr` 失败：

```text
software -> ofed -> network -> xre -> xdr (FAIL)
```

再次运行时会得到：

```text
resume: skip completed stage software
resume: skip completed stage ofed
resume: skip completed stage network
resume: skip completed stage xre
==> stage: xdr
```

状态文件包含 host、解析后配置的 SHA256、已完成 stages、当前 stage、最后错误和更新时间，权限为 `0600`，所在目录权限为 `0700`。bundle、inventory 解析结果、目标 host 或状态版本变化时，旧进度会自动失效，并从 `hostname` 重新检查，避免在配置已经改变后错误跳过操作。

厂商安装（`ofed`/`xre`/`xdr`/`firmware`）、`post` 自定义命令和电源动作使用独立的操作记录，判定规则只有一条：**安装命令的退出码**，`stage_checks` 只写日志、不参与判定。

| 上一次结果 | 本次行为 |
| --- | --- |
| 成功 | 跳过，并打印手工安装提示、`--rerun-recorded` 提示和记录文件的完整路径 |
| 失败 | 重新执行，并打印上次错误和本次是第几次尝试 |
| 被中断或状态未知（例如进程被强杀后残留 `running`） | 重新执行 |

工具不做版本升级检测：材料或指纹变化时按新指纹重新记录，但不会因为“装过了更高版本”而阻止重跑。`--restart` 会连同 `/var/lib/envinit/operations/` 一起清空；只想重做某一个已成功的操作时使用 `--rerun-recorded`，不要手工编辑记录文件。

需要主动从头完整重跑时使用：

```bash
sudo ./env_init apply \
  --inventory planning/inventory.csv \
  --bundle planning/bundle.json \
  --host node1 \
  --restart
```

显式指定部分 stage，例如 `--stages network sysctl`，表示人工强制执行这些 stage：不会读取、跳过或改写全流程 checkpoint。`plan` 也不会读取或修改 apply 进度，始终展示所选 stage 的完整动作。部分 stage 模式会完全跳过网卡绑定复核和 `rdma.service` 重启，避免在不完整的流程里改动网卡命名。

电源动作另有规则：`cycle`、`reset`、`status` 成功后永不自动重复，失败或被中断后必须人工确认才允许再次执行（退出码 `4`）；`soft`/`off`/`on` 以 BMC 实际电源状态为准，已经处于目标状态就不再执行。确认安全后加 `--rerun-recorded` 重跑。

### 5.2 Stage 总览

| Stage | 主要操作 | 作用 | 典型写入位置或命令 |
| --- | --- | --- | --- |
| `hostname` | 按规划表修正主机名 | 让机器身份与规划一致，避免后续按 hostname 匹配出错 | `hostnamectl set-hostname <hostname>` |
| `software` | 复制离线软件源、配置 apt/yum 源、安装依赖包 | 在无外网环境中准备后续编译和安装需要的软件 | `/opt/kunlun-apt-repo`、`/opt/kunlun-rpm-repo`、`apt-get install`、`yum install` |
| `ofed` | 安装 MLNX_OFED 或 DOCA OFED | 安装 RDMA 网卡驱动和用户态工具，使 400G 网卡可用于 RoCE/RDMA | `mlnxofedinstall` 或从 DOCA 本地仓库安装 `doca-ofed` |
| `network` | 确认网卡绑定、临时重命名、写入并应用管理网/RDMA 网络配置、写入持久化命名规则 | 配置管理面连通性，让每张 RDMA 网卡使用独立地址和路由表，并固化规划网卡名 | `/etc/netplan/`、`/etc/sysconfig/network-scripts/`、`/etc/udev/rules.d/70-kunlun-management-net.rules`、`/etc/udev/rules.d/71-kunlun-rdma-net.rules`、`netplan apply`、`nmcli`、`ifup` |
| `udev` | 兼容/修复 stage，单独重新生成持久化命名规则 | 在需要修复规则文件时复用 NIC Binding Review TUI，不负责临时重命名和网络配置；管理网和 RDMA 规则使用独立文件 | `/etc/udev/rules.d/70-kunlun-management-net.rules`、`/etc/udev/rules.d/71-kunlun-rdma-net.rules`、`udevadm control --reload-rules` |
| `xre` | 安装 XRE 驱动，并按卡型执行必要调优 | 让操作系统识别和管理昆仑芯 XPU | `bash <xre_installer>` |
| `xdr` | 编译并安装 XDR 内核模块 | 提供 XDR 数据通路，支持相关高速传输能力 | `build.sh`、`install.sh` |
| `firmware` | 解压并升级算力卡固件 | 将算力卡固件更新到配套版本 | `bash auto_update.sh` |
| `container` | 安装 XPU 容器相关离线包 | 让容器运行时能够向容器暴露 XPU 设备和工具 | `dpkg -i`、`yum localinstall -y` |
| `mlxconfig` | 配置 Mellanox 网卡参数 | 将网卡固件参数设置为集群要求的值 | `mst start`、`mlxconfig set` |
| `sysctl` | 追加内核网络参数并立即生效 | 增大网络缓冲区并调整多网卡主机的 ARP、反向路径检查行为 | `/etc/sysctl.conf`、`sysctl -p` |
| `kernel` | 补充 grub 内核启动参数并刷新 grub | 固化启动参数，为设备访问和性能调优准备内核启动环境 | `/etc/default/grub`、`update-grub` |
| `post` | 写入开机 RDMA 调优服务，执行附加任务和可选电源动作 | 保证重启后自动恢复 RDMA 性能参数，并完成现场收尾 | `kunlun-post-boot.service`、`ipmitool power` |

Kylin 和 Ubuntu 使用同一组 stage。差异只在包管理器、网络后端和少数平台命令：

| Stage/功能 | Kylin yum 路径 | Ubuntu apt 路径 |
| --- | --- | --- |
| `software` | 写入/启用 `offline_repo`，执行 `yum makecache`、`yum install -y` | 写入/启用 `offline_repo`，按 apt 格式执行 `apt-get update`、`apt-get install -y` |
| `ofed` 前置依赖 | 内置检查 `elfutils-devel`，缺失时 `yum install -y elfutils-devel` | 内置检查 `linux-headers-$(uname -r)`、`build-essential`、`debhelper`、`fakeroot`，缺失时安装 |
| `network` 管理网/RDMA | 自动选择 NetworkManager 或 legacy `network`；写 ifcfg、route、rule；NetworkManager 路径写 dispatcher 脚本 | 使用 netplan/networkd；写 netplan 和 `/etc/networkd-dispatcher/routable.d/` 路由重放脚本，并确保 `networkd-dispatcher` 已安装启用 |
| `container`/`post_packages` | `yum localinstall -y <rpm>` | `dpkg -i <deb>` |
| `xre`/`xdr`/`firmware`/`mlxconfig`/`sysctl`/`kernel`/`post` | 功能一致，按平台默认内核头文件路径和 grub 命令执行 | 功能一致，按平台默认内核头文件路径和 grub 命令执行 |

### 5.3 software：配置离线软件源和软件包

`software` 会按当前平台自动选择 apt 或 yum 路径。

Ubuntu/Debian 路径下，当 `offline_repo.enabled=true` 时，工具会：

1. 将 U 盘中的离线仓库复制到目标机，例如 `data/apt-repo -> /opt/kunlun-apt-repo`。
2. 按需备份已有 apt 源。
3. 写入离线 apt 源文件。
4. 执行 `apt-get update` 和 `apt-get install -y`。

生成的 `/etc/apt/sources.list.d/kunlun-offline.list` 类似：

```text
deb [trusted=yes] file:/opt/kunlun-apt-repo jammy main
```

`software` 阶段会自动把当前平台的内核开发包加入安装列表并去重：Ubuntu 使用 `linux-headers-{{uname_r}}`，Kylin 使用 `kernel-devel-{{uname_r}}`，无需在 `packages` 中重复填写。占位符会展开为目标机当前内核版本，例如：

```text
linux-headers-5.15.0-100-generic
```

关键命令作用：

| 命令 | 作用 |
| --- | --- |
| `apt-get update` | 从离线 apt 源刷新软件包索引 |
| `apt-get install -y <packages>` | 安装内核头文件、编译工具和后续 stage 依赖的软件 |

Kylin 路径下，工具会使用 `offline_repo` 生成 yum repo 文件，执行 `yum makecache` 和 `yum install -y <packages>`。因此命令行 stage 名统一使用 `software`，不再暴露成某个发行版专属的名称。

### 5.4 ofed 和 network：安装驱动并固定网卡名

`ofed` 按 `artifacts.ofed_archive` 的文件后缀选择安装流程，无需配置安装模式。对于 `.tar`、`.tar.gz`、`.tgz` 等归档，先解压，再执行：

```bash
./mlnxofedinstall \
  --without-fw-update \
  --add-kernel-support \
  -k "$(uname -r)" \
  --skip-distro-check \
  --force
```

`ofed` 阶段会先内置检查并安装构建 OFED 所需的前置包，不需要在 `bundle.json` 里额外控制：

- Ubuntu/apt 路径：检查 `linux-headers-$(uname -r)`、`build-essential`、`debhelper`、`fakeroot`；缺失时先执行 `apt-get update`，再 `apt-get install -y <缺失包>`。
- Kylin/yum 路径：检查 `elfutils-devel`；缺失时执行 `yum install -y elfutils-devel`。

对于 `.rpm`，只接受 yum 平台上的 NVIDIA `doca-host` 仓库包。工具还会检查当前内核对应的 `kernel-devel`，安装本地仓库 RPM，再从 `doca` 仓库安装 `doca-ofed`（包含 DKMS 驱动及用户态工具）。外层 RPM 本身不安装驱动；系统依赖仍需由 `software` 阶段准备的麒麟离线源提供。

`network` 阶段会先根据规划表和本机 `/sys/class/net` 自动发现物理网卡，再打开 NIC Binding Review TUI 让用户确认管理网和 RDMA 网卡绑定。确认后，工具按是否立即应用网络配置决定本轮需要临时重命名的接口，再写入管理网/RDMA 网络配置，最后根据同一份确认结果写入持久化 udev 命名规则。

#### 5.4.1 apply 网卡自动发现与绑定逻辑

评审结论：该逻辑可以用于现场交付，但自动发现只能作为确定性推荐，不能替代最终确认。`apply` 本身要求交互式 TTY；只要存在管理网或 RDMA 命名目标，正式执行都会进入 NIC Binding Review TUI，现场必须核对每个逻辑槽位与物理网卡。能够提前采集 MAC 时，应优先在 inventory 中填写 `mgmtN_mac`、`rdmaN_mac`，这是最可靠的绑定方式。

完整流程如下：

1. **确定规划槽位。** 管理口目标名来自 inventory 的 `mgmt_iface1/2` 或 bundle defaults；RDMA 目标名和数量来自 inventory 的 `rdma1..rdmaN` 或 defaults。`rdma_mode=off` 时不生成 RDMA 槽位；`configure_management_network=false` 时不生成管理网配置和管理网命名动作。
2. **优先按 MAC 精确匹配。** inventory 已填写 MAC 时，通过本机 MAC 索引找到当前接口名。MAC 格式非法、重复选择同一物理网卡或确认后仍有槽位未选择都会直接失败。
3. **采集统一网卡事实。** 从 `/sys/class/net`、PCI 和 `ethtool` 读取接口名、MAC、PCI 地址、驱动、PCI `vendor/device` 型号、当前速率、最大支持速率、MTU、`phys_port_name`、`dev_port`、carrier、operstate 和 RDMA 能力。忽略 `lo`、bond/team、容器 veth、Calico/CNI、bridge、隧道、OVS、虚拟 overlay 等不应参与物理绑定的接口。
4. **先分组再判断角色。** apply 和 discover 共用同一个纯判断模块。它先按 PCI 型号、最大支持速率和 RDMA 能力形成硬件组，再用规划数量选择完整组；当前速率、MTU、链路和已有地址只作为附加依据。断链导致当前速率未知时，仍使用最大支持速率，所以一张未接线的 400G 卡不会被排除出其余 400G 同型号卡组成的组。
5. **精确绑定优先。** 已有 MAC、当前接口名或规划 IP 能精确匹配时直接形成确定性绑定；其他分组依据不能覆盖精确绑定。全新安装且没有任何 IP、默认路由或控制连接证据时不会扣分，仍可根据硬件组和规划数量判断。
6. **处理数量和歧义。** 例如规划一个管理口和四个 RDMA 口、机器呈现 `1 x 100G + 4 x 400G` 时，完整的四卡高速组推荐为 RDMA，剩余单卡推荐为管理口。如果五张卡的型号、最大速率和能力完全相同，又没有 MAC/IP 可以区分“一管理 + 四 RDMA”，结果标记为 `ambiguous`，不能任选四张。
7. **稳定排列逻辑槽位。** 候选组确定后，绑定到 `mgmt1..N`、`rdma1..N` 的顺序固定按 PCI 地址、`dev_port`、`phys_port_name`、当前接口名排列。link/carrier 是辅助依据，不改变已选完整硬件组的稳定顺序。
8. **TUI 最终确认。** TUI 展示规划目标、当前接口名、MAC、PCI、驱动、最大/当前速率、MTU、链路状态，以及简短的 `Why [confidence]`。用户选择的绑定拥有最高优先级，可以覆盖自动推荐；同一物理网卡不能重复使用。确认结果会同步到本轮运行内存，并写入 `/var/lib/envinit/selected_interfaces` 和分离的 management/RDMA udev 规则，但不会反向修改 inventory。为兼容现有 RDMA 服务脚本，`/etc/rdma/rdma_conf/selected_interfaces` 会保留为指向新路径的软链接。
9. **当前启动周期与重启。** RDMA 接口需要供后续 stage 使用，因此确认后会通过临时名中转，安全处理接口名称互换，再改成规划名。管理接口只有在 `apply_network_immediately=true` 时才会在本轮临时改名；为 `false` 时不会 down/rename 当前管理口，只写配置和持久化规则，等重启后生效。

临时改名是带回滚的两阶段事务。工具会先确认目标主名称没有被本轮之外的接口占用，再把所有待改接口移到 `ei-tmpN` 临时名，最后统一切换为规划名。对于“第一次改成统一名称，第二次又改回原名称”的场景，Linux 可能仍把原名称保留为同一接口的 `altname`；工具会在最终改名前删除该冲突 `altname`，避免 `RTNETLINK answers: File exists`。任一步失败时会倒序恢复已经移动的接口及其原始 `UP` 状态，并在错误中明确说明自动回滚是否完整，不再把部分网卡遗留在 `ei-tmpN` 名称下。

#### 5.4.2 NIC Binding Review 操作

`Why` 后面的置信度帮助判断自动推荐的依据：`exact` 表示 MAC、已有接口名或规划 IP 精确命中；`strong` 表示硬件分组和规划数量能够形成唯一完整组；`weak` 表示只有不足以独立确认的辅助依据；`ambiguous` 表示存在多个等价选择；`conflict` 表示精确线索彼此冲突。人工改选后显示为 `manual`，其优先级最高。

| 按键 | 作用 |
| --- | --- |
| 上下方向键或 `j/k` | 在逻辑槽位、候选网卡或下拉项之间移动 |
| 空格或 `n` | 打开当前槽位的网卡候选；下拉打开时确认当前候选 |
| `1`～`9` | 把画面中对应编号的候选网卡直接绑定到当前槽位 |
| `t` | 打开目标槽位选择，用于把当前绑定切换到另一个 mgmt/RDMA 逻辑槽位 |
| `p` | 对当前选中物理口执行/停止端口闪灯，便于现场定位插槽 |
| `r` | 恢复本机的自动推荐结果 |
| Enter | 校验所有槽位互不重复且完整后接受 |
| Esc | 关闭当前下拉选择，不退出整个 review |
| `q` / Ctrl-C | 放弃本次 apply |

人工确认可以覆盖自动判断，但不会扩大 inventory 槽位数。TUI 中没有“自动把四卡规划扩成八卡”的操作；需要扩容规划时使用 discover 的 `+` 操作并写回 inventory，或者先人工增加 `rdma5..rdma8` 列。

apply 只消费 inventory 中已经规划的槽位，不扩展 inventory。例如机器有八张高速卡但只规划 `rdma1..rdma4` 时，本轮只能绑定四个已有 IP，其余卡保留为未使用候选；需要八卡规划时先补充 inventory，或者在网卡已有地址后使用 discover 确认并扩容。

现场安全约束：

- 带内 SSH 初始化推荐保持 `configure_management_network=false`；工具不会发现、备份、改名、改写或持久化管理网配置。
- 如果确实需要配置管理网，带内环境应设置 `apply_network_immediately=false`。此时管理口不会在运行中临时改名或 reload，但重启后会按已确认规则和新配置生效。
- `apply_network_immediately=true` 会允许管理口临时改名并 reload 网络，可能中断当前 SSH；只建议在本地控制台或具备带外管理时使用。
- 自动排序表达的是稳定硬件顺序，不代表交换机布线或项目规划顺序。涉及固定 leaf、rail、子网或端口语义时必须填写 MAC，或在 TUI 中逐项核对。

单独运行 `udev` 仍然保留为兼容/修复入口，会在需要时进入 NIC Binding Review TUI 并重新生成持久化规则，但常规流程不再需要把 `udev` 作为 `network` 后面的独立步骤。

生成的规则类似：

```text
SUBSYSTEM=="net", ACTION=="add", ATTR{address}=="aa:bb:cc:dd:ee:11", NAME="ens11np0"
```

`network` 会在写入规则后重新加载 udev 规则；当前启动周期的临时重命名也由 `network` 阶段完成。

关键命令作用：

| 命令 | 作用 |
| --- | --- |
| `mlnxofedinstall --add-kernel-support -k <版本>` | 为当前内核安装或构建匹配的 Mellanox OFED 驱动 |
| `udevadm control --reload-rules` | 重新加载 udev 规则，使新的持久化命名配置进入系统 |
| `ip link set <旧名称> name <新名称>` | 在不重启的情况下临时切换 RDMA 接口名，让后续 stage 立即使用统一名称 |

### 5.5 network：配置管理网和 RDMA 网络

启用管理网配置时，Ubuntu/netplan 路径会写入 `/etc/netplan/00-kunlun-bond.yaml`。如果规划表只填写一个管理口，则直接配置单口：

```yaml
network:
  version: 2
  renderer: networkd
  ethernets:
    enp6s0f0np0:
      addresses:
        - 172.19.37.126/24
      mtu: 1500
      routes:
        - to: default
          via: 172.19.37.1
```

如果填写两个管理口，则会根据 bundle 配置 `active-backup` 或 `802.3ad` bond。

当 `rdma_mode` 为 `full` 时，每个 RDMA 口都会生成一份 netplan，例如 `/etc/netplan/10-kunlun-ens11np0.yaml`：

```yaml
network:
  version: 2
  renderer: networkd
  ethernets:
    ens11np0:
      addresses:
        - 10.247.1.11/24
      ignore-carrier: true
      mtu: 9000
```

同时生成 policy route 脚本，例如 `/etc/networkd-dispatcher/routable.d/config_rt_ens11np0.sh`。工具会先确保 `networkd-dispatcher` 已安装并启用，保证接口进入 routable 状态或机器重启后能够重放这些规则。脚本会为对应网卡维护独立路由表：

```bash
ip route replace default via 10.247.1.1 dev ens11np0 table 101
ip route replace 10.247.0.0/21 dev ens11np0 scope link table 101 src 10.247.1.11 proto static
ip rule add from all oif ens11np0 table 101 priority 32761
ip rule add from 10.247.1.11 table 101 priority 32761
```

最后执行：

```bash
netplan generate
netplan apply
```

关键命令作用：

| 命令 | 作用 |
| --- | --- |
| `ip route replace default via ... table 101` | 为某张 RDMA 网卡建立独立路由表，避免多卡流量走错出口 |
| `ip route replace <CIDR> dev ... scope link table 101 src ...` | 在独立路由表中把 RDMA 网段视为二层直连，命中该网段时直接 ARP 查找邻居，不经网关 |
| `ip rule add from all oif ... table 101` | 按出口网卡选择对应路由表 |
| `ip rule add from <RDMA IP> table 101` | 按源 RDMA IP 选择对应路由表，保持回程路径一致 |
| `netplan generate` | 检查 netplan 配置并生成后端网络配置 |
| `netplan apply` | 立即应用管理网和 RDMA 网络配置 |

如果设置 `"rdma_mode": "names_only"`，工具仍会保留 RDMA 命名、RoCE adaptive routing 和后续调优，但跳过 RDMA IP、netplan 和 policy route。

### 5.6 xre、xdr、firmware 和 container：安装算力卡软件

| Stage | 操作说明 |
| --- | --- |
| `xre` | 使用 `KERNELDIR=/usr/src/linux-headers-<内核版本>` 执行 XRE `.run` 安装包 |
| `xdr` | 解压源码，运行 `build.sh`，刷新模块依赖和 initramfs，再运行 `install.sh` |
| `firmware` | 解压固件包，在物料目录中执行 `bash auto_update.sh` |
| `container` | 按 `artifacts.container_packages` 数组顺序执行 `dpkg -i` |

`P900` 安装完成后不执行额外 XRE 调优。`P800` 会读取 `xpu-smi -q` 判断卡型；对于 VD 卡，工具会写入 `/etc/modprobe.d/kunlun.conf` 并重新加载 `kunlun` 模块。

关键命令作用：

| 命令 | 作用 |
| --- | --- |
| `KERNELDIR=... bash <xre_installer>` | 使用当前内核头文件安装 XRE 驱动 |
| `xpu-smi -q` | 查询 XPU 信息；P800 场景下用于识别 VC 或 VD 卡型 |
| `rmmod` / `modprobe` | 卸载并重新加载内核模块，使 P800 VD 调优配置生效 |
| `depmod` | 刷新内核模块依赖关系 |
| `dracut -f` 或 `update-initramfs -u` | 刷新 initramfs，保证模块在后续启动时可正确加载 |
| `dpkg -i <deb...>` | 安装 XPU 容器运行时相关离线软件包 |

### 5.7 mlxconfig、sysctl 和 kernel：系统调优

`mlxconfig` 会执行 `mst start`，自动扫描 `/dev/mst/*_pciconf*`。如果能通过 RDMA 网卡 PCI 地址关联到 MST 设备，会默认推荐这些设备；关联不上或现场需要调整时，会进入 MST Device Review TUI 让用户确认。确认后仅修改不一致的参数。例如：

```bash
mlxconfig -y -d /dev/mst/mt4129_pciconf0 set LINK_TYPE_P1=2
```

上述示例表示工具会按 `mlxconfig.settings` 中的键值逐项设置。CNP DSCP 不需要写在 `mlxconfig.settings` 中，工具会在 post boot 脚本中固定写入 `48`。

`sysctl` 会将缺少的网络参数追加到 `/etc/sysctl.conf`，再执行 `sysctl -p`。部分示例：

```text
net.core.rmem_max = 212992000
net.core.wmem_max = 212992000
net.ipv4.conf.ens11np0.arp_ignore=2
net.ipv4.conf.ens11np0.rp_filter=2
```

部分 sysctl 参数作用：

| 参数 | 作用 |
| --- | --- |
| `net.core.rmem_*`、`net.core.wmem_*` | 增大 socket 收发缓冲区，避免高速网络场景下缓冲空间过小 |
| `net.ipv4.tcp_rmem`、`net.ipv4.tcp_wmem` | 调整 TCP 自动调优的收发缓冲区范围 |
| `arp_ignore=2`、`arp_announce=1` | 降低多网卡同网段环境中的 ARP 混乱和错误应答 |
| `rp_filter=2` | 使用宽松反向路径检查，适配多张 RDMA 网卡和策略路由 |
| `disable_ipv6=0` | 保持指定 RDMA 接口的 IPv6 能力启用 |

`kernel` 会确保 `/etc/default/grub` 包含以下内核参数：

```text
rw biosdevname=0 iommu=pt mitigations=off nokaslr
```

然后执行 `update-grub`；如果系统没有该命令，则使用 `grub2-mkconfig`。

内核参数作用：

| 参数 | 作用 |
| --- | --- |
| `rw` | 以可读写模式挂载根文件系统 |
| `biosdevname=0` | 关闭基于 BIOS 的网卡命名，减少接口名变化来源 |
| `iommu=pt` | 让 IOMMU 使用 passthrough 模式，降低设备访问开销 |
| `mitigations=off` | 关闭部分 CPU 安全缓解措施以降低性能开销；使用前应确认符合现场安全要求 |
| `nokaslr` | 关闭内核地址空间布局随机化，便于某些驱动或现场调试场景保持内核地址稳定 |

旧的 `--stages iommu` 仍作为兼容别名可用，内部会按 `kernel` stage 执行。

### 5.8 post：开机服务、附加任务和电源动作

当 RDMA 启用时，工具会写入并启用：

```text
/usr/local/sbin/kunlun-post-boot.sh
/etc/systemd/system/kunlun-post-boot.service
```

该服务在开机后遍历 RDMA 网卡，执行 ACSCtl、MaxReadReq、ring buffer、RoCE adaptive routing 和 CNP DSCP 等调优。典型命令包括：

```bash
setpci -s <PCI 地址> ECAP_ACS+06.w=0000
setpci -s <PCI 地址> CAP_EXP+8.w=<目标值>
ethtool -G ens11np0 rx 8192 tx 8192
mlxreg -d <PCI 地址> --reg_name ROCE_ACCL --set adaptive_routing_forced_en=0x1 --yes
echo 48 > /sys/class/net/ens11np0/ecn/roce_np/cnp_dscp
```

关键命令作用：

| 命令 | 作用 |
| --- | --- |
| `ethtool -G ens11np0 rx 8192 tx 8192` | 将网卡接收和发送 ring buffer 深度设置为 `8192`。更深的 ring buffer 可以在突发流量或 CPU 短暂繁忙时容纳更多待处理报文，降低高速 RDMA 场景下因队列不足造成丢包的风险 |
| `ethtool -i ens11np0` | 查询网卡驱动信息和 PCI `bus-info`，供后续 `mlxreg` 精确定位硬件设备 |
| `setpci ... ECAP_ACS+06.w=0000` | 按项目要求关闭 ACSCtl 相关控制位 |
| `setpci ... CAP_EXP+8.w=...` | 设置 PCIe MaxReadReq |
| `mlxreg -d <PCI 地址> --reg_name ROCE_ACCL --set adaptive_routing_forced_en=0x1 --yes` | 修改 Mellanox 网卡的 `ROCE_ACCL` 寄存器，强制启用 RoCE adaptive routing。其目的是允许网络根据路径状态进行自适应路由，降低热点链路对 RDMA 流量的影响 |
| `echo 48 > .../cnp_dscp` | 固定 RoCE CNP DSCP 为项目要求的 `48` |
| `systemctl enable kunlun-post-boot.service` | 将上述调优注册为开机服务，确保服务器重启后自动重新应用 |

`post` 阶段会先按顺序安装 `post_packages`，再写入上述开机服务，然后按顺序执行 `post_tasks`。最后根据 `post_power_action` 决定是否执行类似命令：

```bash
ipmitool power soft
```

默认会先要求人工确认。详细配置示例见 [7.9 post_packages、post_tasks 和 post_power_action](#79-post_packagespost_tasks-和-post_power_action)。

### 5.9 宿主机上的持久化和临时内容

完整 apply 后，宿主机可能留下以下内容。实际写入项由所选 stage、系统 profile、`rdma_mode` 和是否配置管理网决定：

| 位置 | 来源 | 生命周期和用途 |
| --- | --- | --- |
| `/var/lib/envinit/apply-progress.json` | 默认全流程 apply | 失败续跑 checkpoint，配置或目标变化时自动失效；`--restart` 删除后重建。文件 `0600`、目录 `0700` |
| `/var/lib/envinit/tmp-journal` | 所有 apply | 记录本次运行在系统目录旁创建的临时文件/目录；下次 apply 持锁启动时清扫已结束进程留下的残留，存活进程的不动 |
| `/var/lib/envinit/apply.lock` | 所有 apply 模式 | 主机级互斥锁；全流程、单 stage、探测和配置写入不能并发执行 |
| `/var/lib/envinit/operations/*.json` | 厂商安装、固件、自定义命令和电源动作 | 保存材料/目标指纹和 running、failed、success 等状态；成功即跳过、失败或残留 running 即重跑；`--restart` 会清空整个目录，`--rerun-recorded` 强制重跑 |
| `/var/lib/envinit/network-rollback/` | 立即生效模式下的 `network` | 自动回滚定时任务使用的快照和恢复脚本；仅在改网络前创建，成功后清理 |
| `/var/lib/envinit/network-restore-todo.json`、`/var/lib/envinit/network-deferred.json` | `network` | 回滚失败时的持久化待办，以及延迟生效模式下尚未应用的网络改动记录 |
| `/var/lib/envinit/nic-bindings.json` | `network` / `udev` | 保存规划指纹、槽位、MAC 和自动探测/人工确认来源；设备或规划变化时要求重新确认 |
| `/var/lib/envinit/rdma-probe.json` | 临时主动探测 | 只在工具临时拉起原本关闭的物理口时存在；正常、失败或取消时恢复，异常退出后下次 apply 优先恢复 |
| `/var/lib/envinit/network-files.json` | `network` | 保存工具拥有的网络文件摘要和精确策略路由对象；接口减少或后端切换时只回收仍与摘要一致的旧对象 |
| `/var/lib/envinit/kernel-boot-config.json` | `kernel` | 记录已成功生成的启动配置指纹；源配置未变化时不重复重建，失败后可安全重试 |
| `/var/lib/envinit/selected_interfaces` | `network` / `udev` | 人工确认后的管理网和 RDMA 物理口绑定，供后续运行和启动时复用；权限 `0600`（`rdma.service` 以 root 读取） |
| `/etc/rdma/rdma_conf/selected_interfaces` | `network` / `udev` | 指向 `/var/lib/envinit/selected_interfaces` 的兼容软链接，不再单独维护第二份选择数据 |
| `/var/lib/envinit/mst-devices.json` | `mlxconfig` | 已确认的 `/dev/mst/*_pciconf*` 设备列表；后续运行优先复用，设备状态不一致时重新确认；权限 `0600` |
| `/var/lib/envinit/check-reports/check-<时间>.zip` | `check` | 每次 check 自动持久化的报告（含 `report.txt`、`report.json` 和 `logs/`）；目录权限 `0700`；可用 `ENVINIT_CHECK_REPORT_DIR` 改位置 |
| `/var/lib/envinit/check-reports/.staging/` | `check` | 原始日志暂存目录；启动时清扫已结束进程留下的目录 |
| `/var/lib/envinit/tmp/xccl/` | `check`（XCCL） | 临时私钥和运行时暂存目录，权限 `0700`；启动时清扫已结束进程留下的目录 |
| `/var/lib/envinit/backups/<时间>/<原绝对路径>` 或 `defaults.backup_root` 指定位置 | 所有可能覆盖既有文件的 stage | 统一保存自动备份并保留原路径层级；不再在活动配置文件旁生成 `.bak.<时间>` |
| `/opt/kunlun-apt-repo`、`/opt/kunlun-rpm-repo` 或 bundle 的 `copy_to` | `software` | 从交付目录复制到本机的离线软件源 |
| `/etc/apt/sources.list.d/kunlun-offline.list` 或 `/etc/yum.repos.d/kunlun-offline.repo` | `software` | envinit 管理的本地软件源配置；是否禁用其他源由 `platform_options` 控制 |
| `/opt/kunlun` 或 `artifacts.work_dir` | `ofed`、`xre`、`xdr`、`firmware` | 安装包解压和执行工作目录，不是 apply checkpoint |
| `/etc/netplan/` 或 `/etc/sysconfig/network-scripts/` 中 envinit 管理的文件 | `network` | 管理网/RDMA 地址、路由和 policy rule；关闭对应网络配置时不会写该侧文件 |
| `/etc/udev/rules.d/70-kunlun-management-net.rules`、`71-kunlun-rdma-net.rules` | `network` / `udev` | 重启后保持确认过的接口名；管理网和 RDMA 分开维护 |
| NetworkManager dispatcher 或 networkd-dispatcher 脚本 | `network` | 接口重新 up 后重放 RDMA 路由和 rule，具体路径随系统后端变化 |
| `/etc/sysctl.conf`、`/etc/default/grub` | `sysctl` / `kernel` | 持久化内核网络参数和启动参数；工具只追加缺少项或更新所管理的参数 |
| `/usr/local/sbin/kunlun-post-boot.sh`、`/etc/systemd/system/kunlun-post-boot.service` | `post` | 每次开机恢复 ACS、MaxReadReq、ring buffer、adaptive routing 和 CNP DSCP 调优 |
| `post_packages`、`post_tasks` 指定的目标 | `post` | 属于用户在 bundle 中明确要求安装、复制、移动、创建或执行的内容 |

apply 过程中在系统目录旁创建的临时文件（`.envinit-atomic-*`、`.envinit-move-*`、`.envinit-dir-*`、`.envinit-backup-*`、`.envinit-old-*`、`.apply-progress-*.tmp`）必须与目标文件同文件系统，才能保证 rename 原子性，因此不能搬到 `/tmp`。工具改为在创建前把路径写入 `/var/lib/envinit/tmp-journal`，并在下次持锁启动时清扫；`/var/lib/envinit` 下的 netplan 校验目录和 inventory 写回临时文件同样按进程号命名并在启动时清扫。

`check` 不使用 apply checkpoint。bandwidth 和 rdma-ping 只产生测试流量与输出；XCCL 会在 `check.xccl.work_root/<run-id>` 创建本轮运行时，并可能临时创建 `/var/lib/envinit/check-runtime/mpich-5.0.1` 软链接和带本轮标记的 `authorized_keys` 行。正常结束或中途失败都会进入清理，只删除本轮拥有的目录、软链接和授权行；已有系统 MPICH、其他 SSH key 和 SSH 配置不会被删除。

### 5.10 网络自动回滚与延迟生效

改网络是整个流程里唯一可能让机器失联的动作，因此有两条独立的安全机制。

**延迟生效（默认）**：`defaults.apply_network_immediately` 默认 `false`。`network` 只写入配置文件和持久化命名规则，不执行 `netplan apply`、`nmcli up` 或 `ifup`；未应用的网络改动记录在 `/var/lib/envinit/network-deferred.json`，后续 apply 会重新接管并完成应用。此时**不会**启动自动回滚任务，日志会说明原因。

**立即生效 + 自动回滚**：显式设置 `apply_network_immediately: true` 时，工具会在动网络**之前**：

1. 采集当前网络配置快照，写入 `/var/lib/envinit/network-rollback/`；
2. 用 `systemd-run` 启动一个独立于本进程的定时任务 `envinit-network-rollback`，`defaults.network_rollback_seconds`（默认 `300`，范围 `30`–`3600`）秒后自动恢复旧配置；
3. 打印如何取消、如何查看状态、如何立即恢复；
4. 只有上述步骤全部成功才开始改网络。缺少 `systemd-run` 时直接报错退出，网络完全不变——不会静默降级成“没有回滚”。

只有整轮改动完全成功才会取消该定时任务；任何失败、中断或进程被强杀都不会取消，机器会在超时后自动回到旧配置。回滚本身失败时会留下 `/var/lib/envinit/network-restore-todo.json` 并明确报错。

| 字段 | 默认 | 范围 | 说明 |
| --- | --- | --- | --- |
| `defaults.network_rollback_seconds` | `300` | `30`–`3600` | 自动回滚的延迟秒数；超出范围在配置校验阶段就拒绝 |
| `defaults.network_worker_timeout_seconds` | `1800` | `60`–`7200` | 前台等待网络改动子任务的最长秒数 |

如果一次网络改动没走完、机器仍可达但记录仍在，再次 apply 会被“未完成的网络改动”拦住。确认旧配置可以放弃时，用 `sudo ./env_init reset-state network-transaction` 放弃本次改动（恢复被挂起的文件、清除标记），再重新应用。该命令没有任何确认提示，先用 `--dry-run` 看清范围。

现场必须按 [附录 A](#附录-a网络自动回滚实机回归清单) 完成实机回归后再交付。

### 5.11 reset-state：手动清除状态闸门

`env_init reset-state <target>[,<target>...]` 手动清除指定的状态闸门。命令先打印每个 target 将要做什么，然后直接执行；**没有任何确认提示**（没有 y/N、没有名字重输、没有 `--yes`），打印完即生效。唯一的“先看再做”手段是 `--dry-run`。

```bash
sudo ./env_init reset-state network-transaction --dry-run   # 只读，不创建/修改/删除任何字节
sudo ./env_init reset-state network-transaction             # 执行
sudo ./env_init reset-state progress,operations             # 逗号/分号/竖线/空白都可分隔
```

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `<target>[,<target>...]` | 必需 | 至少一个 target；未知 target 直接报错 |
| `--dry-run` | `false` | 纯只读路径：打印计划后返回，不创建、修改、删除任何文件，也不获取 `apply.lock`；非 root 可用 |
| `--no-restore` | `false` | 只影响 `network-transaction`：不写回 `tx.RestoreFiles` |
| `--bundle <path>` | 空 | 可选；只增加只读提示（哪些记录会和当前配置不一致），不影响清除范围 |
| `--inventory` / `--host` / `--sheet` | 空 | 可选；仅为与 plan/apply 对称而接受，不影响清除范围 |

执行模式需要 root，并且先非阻塞获取 `/var/lib/envinit/apply.lock`；拿不到锁时打印持锁者信息并以退出码 `4` 拒绝。

| target | 清除内容 |
| --- | --- |
| `progress` | `/var/lib/envinit/apply-progress.json`（全流程 checkpoint） |
| `operations` | `/var/lib/envinit/operations/` 下的 `*.json` 操作记录（非 JSON 文件不动） |
| `probe` | `/var/lib/envinit/rdma-probe.json` |
| `network-transaction` | 先写回 `tx.RestoreFiles`，再删除 `/run/envinit-network-changing`、`/var/lib/envinit/network-restore-todo.json`、`/var/lib/envinit/network-transaction.json` |
| `network-ownership` | `/var/lib/envinit/network-files.json` |
| `network-deferred` | `/var/lib/envinit/network-deferred.json` |
| `bindings` | `/var/lib/envinit/nic-bindings.json` |
| `kernel-boot` | `/var/lib/envinit/kernel-boot-config.json` |
| `sysctl-transaction` | `/var/lib/envinit/sysctl-transaction.json` |
| `sysctl-ownership` | `/var/lib/envinit/sysctl-ownership.json` |
| `post-boot` | `/var/lib/envinit/post-boot-physical.sha256` |
| `mst` | `/var/lib/envinit/mst-devices.json` |
| `selected-interfaces` | `/var/lib/envinit/selected_interfaces`（`/etc/rdma/rdma_conf/selected_interfaces` 兼容符号链接会因此悬空） |
| `rollback-timer` | 停止 `envinit-network-rollback.timer`（快照本身不动） |
| `rollback-snapshot` | 整个 `/var/lib/envinit/network-rollback/` 目录 |
| `network-worker` | `network-worker.json`、`network-worker-result.json`、`network-worker.log`；unit 仍在运行时本 target 失败，其余 target 照常执行 |
| `tmp-journal` | 只删 `/var/lib/envinit/tmp-journal` 日志本身；它记录的临时产物不由本 target 清扫 |

`network-transaction` 的写回范围只有“被挂起的 route replay 脚本”，来源是 `tx.RestoreFiles`：`/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes`、`/etc/networkd-dispatcher/routable.d/config_rt_*.sh`、`/usr/local/sbin/kunlun-config_rt_*.sh`。写回**不恢复**持久化网络配置（netplan / ifcfg / route / rule）、**不写回** udev 规则、**不动** live 寻址与拓扑/bond、**不碰** sysctl、**不解除**回滚定时器。写回失败时命令不会删除 `network-transaction.json`，并以退出码 `4` 报错。

`/var/lib/envinit/apply.lock` 与 `/run/lock/envinit-routes.lock` 都**不是** target。

退出码：`0` 全部成功或本来就 absent；`2` 配置错误（未知/缺失 target、参数解析失败、非 root 执行）；`4` 任一 target 失败。

## 6. planning.csv 结构

### 6.1 推荐表头

| 类型 | 推荐 CSV 列 |
| --- | --- |
| 机器信息 | `hostname` |
| 管理网 | `mgmt_mode`, `mgmt_target_name`, `mgmt_ip`, `mgmt_prefix`, `mgmt_gateway` |
| 管理口 1 | `mgmt_iface1`, `mgmt_mac1` |
| 管理口 2 | `mgmt_iface2`, `mgmt_mac2` |
| RDMA 口 1 | `rdma1_name`, `rdma1_ip`, `rdma1_prefix`, `rdma1_gateway`, `rdma1_mac` |
| RDMA 口 2 | `rdma2_name`, `rdma2_ip`, `rdma2_prefix`, `rdma2_gateway`, `rdma2_mac` |
| RDMA 口 3 | `rdma3_name`, `rdma3_ip`, `rdma3_prefix`, `rdma3_gateway`, `rdma3_mac` |
| RDMA 口 4 | `rdma4_name`, `rdma4_ip`, `rdma4_prefix`, `rdma4_gateway`, `rdma4_mac` |
| 更多 RDMA 口 | `rdma5_name`, `rdma5_ip` ... |

工具也支持 `.tsv`、`.txt` 和 `.xlsx`。使用 `.xlsx` 时默认读取第一张表，也可以增加 `--sheet Sheet1`。

### 6.2 字段说明

| 字段 | 必填条件 | 说明 |
| --- | --- | --- |
| `hostname` | 必填 | 目标 hostname，也是规范的机器身份；显式传入 `--host` 执行 `apply` 时会自动修正 |
| `mgmt_mode` | 配置管理网时必填 | `single`、`bond` 或 `auto`；规范模板应显式填写 |
| `mgmt_target_name` | 配置管理网时可选 | `single` 模式为目标接口名，`bond` 模式为 bond 名；bond 默认 `bond0` |
| `mgmt_ip` | 配置管理网时必填 | 管理网 IPv4 地址；为空表示该机器不由工具配置管理网；执行 `discover` 时可自动写回 |
| `mgmt_prefix` | 配置管理网时必填 | 管理网前缀，例如 `23`；规范 inventory 不从 bundle 默认值或 `/24` 回退 |
| `mgmt_gateway` | 配置管理网时必填 | 管理网网关；规范 inventory 不从 bundle 默认值或 `.1` 推导 |
| `mgmt_iface1`、`mgmt_iface2` | 配置管理网时可选 | 管理口名；为空时由自动发现/TUI 绑定 |
| `mgmt_mac1`、`mgmt_mac2` | 配置管理网时建议填写 | 管理口 MAC；填写后优先按 MAC 找真实网卡 |
| `rdmaN_name` | 建议填写 | 第 N 个 RDMA 口的目标接口名；执行 `discover` 时可由 `show_gids` 自动写回 |
| `rdmaN_ip` | 按模式填写 | 开启 RDMA IP 路由配置或执行 `rdma-ping` 时必须填写；执行 `discover` 时可由 `show_gids` 自动写回 |
| `rdmaN_mac` | 强烈建议填写 | 第 N 个 RDMA 口 MAC |
| `rdmaN_prefix` | `full` 模式必填 | 第 N 个 RDMA 前缀；不从 bundle 默认值回退 |
| `rdmaN_gateway` | `full` 模式必填 | 第 N 个 RDMA 网关；不按 RDMA IP 推导 |
| `rdmaN_table` | 高级字段，可选 | 第 N 个 RDMA 路由表号；普通模板省略，未填写时按顺序使用 `101、102、103...` |
| `rdmaN_route_cidr` | 可选 | 第 N 个 RDMA 直连网段；通常按 `rdmaN_ip/prefix` 自动推导，仅特殊路由规划时覆盖 |
| `rdmaN_rail_id` | 可选，默认留空 | XCCL 跨主机 rail 的显式物理身份覆盖，例如 `fabric-a`、`leaf-a`；也接受别名 `rdmaN_rail`。正常自动发现时无需填写，仅在程序无法从网段和拓扑判断已知的跨主机对应关系时使用 |

其中 `N` 从 `1` 开始，可按机器实际 RDMA 口数量扩展，例如 8 卡机器可填写到 `rdma8_name` / `rdma8_ip`。

规范配置的接口解析优先级为：

```text
MAC -> inventory 中的接口名 -> 自动发现/TUI 绑定

旧 inventory 才会继续使用 bundle 中的默认接口名作为兼容回退。
```

如果只填写 `mgmt_iface1` 或 `mgmt_mac1`，并把第二个管理口留空，工具会配置单管理口，不创建 bond。

### 6.3 XCCL rail_id 的自动推断与手工覆盖

`rdmaN_rail_id` 不在 `examples/inventory.sample.csv` 的普通表头中。它不是网卡编号、XPU 编号，也不是要求每次交付都维护的字段；仅在高级 inventory 中用于表达“这张物理 RDMA 网卡接入哪一条跨主机通信 rail”的稳定标识。

完整的本机 topo 分配、共享网卡处理、跨主机 rail 对齐、`physical/rail_aligned` 选择和失败边界见 [`docs/xccl-topology-rail-matching.md`](docs/xccl-topology-rail-matching.md)。

程序按以下优先级确定 rail：

1. `rdmaN_rail_id` 非空时，把它作为人工确认的强制对应关系。
2. 未填写时，优先根据 `rdmaN_ip/rdmaN_prefix` 推导网段；不同网段可直接作为不同 rail 的自动身份。
3. 多张物理 HCA 位于同一网段时，将其视为共享 fabric，继续使用 `xpu-smi topo -m` 的 PIX 优先全局分配及 inventory 物理顺序，不要求补填 rail ID；Raw Logs 会给出提示，说明本轮采用了拓扑顺序回退。
4. IP 或 prefix 也缺失时，保留拓扑和 `rdmaN` 槽位顺序并给出提示。

只有在“多个彼此隔离的物理 rail 恰好使用相同网段”或“现场已经明确要求某些端口跨主机一一对应，而自动信息无法表达”时，才需要手工填写。填写规则如下：

- 同一条跨主机物理 rail，在所有参测机器上使用完全相同的 ID；不同 rail 使用不同 ID。
- `rdma1`、`rdma2` 的序号和 Linux 接口名可以因机器而不同，真正参与对齐的是 rail ID。
- 建议使用有现场语义的稳定名称，例如 `fabric-a`、`fabric-b`、`leaf-a`，不要把临时接口名或 XPU 序号当作 rail ID。
- 同一批参测机器应完整填写对应 rail。不要只在一台机器或一部分端口填写；这种不完整映射会在拓扑校验阶段被判为不一致。
- 如果所有网卡本来就在同一个共享 RoCE fabric，保持全部为空即可，不要为了“填满表格”人为制造 rail。

例如，node-a 的本地端口顺序是 fabric-a、fabric-b，而 node-b 恰好相反。下面的显式 ID 会让 XCCL 按物理 fabric 对齐，而不是错误地按 `rdma1` 对 `rdma1`：

```csv
hostname,mgmt_mode,mgmt_target_name,mgmt_ip,mgmt_prefix,mgmt_gateway,rdma1_name,rdma1_ip,rdma1_prefix,rdma1_gateway,rdma1_rail_id,rdma2_name,rdma2_ip,rdma2_prefix,rdma2_gateway,rdma2_rail_id
node-a,bond,bond0,192.168.1.11,24,192.168.1.1,ens11np0,10.61.10.11,24,10.61.10.1,fabric-a,ens13np0,10.61.10.12,24,10.61.10.1,fabric-b
node-b,bond,bond0,192.168.1.12,24,192.168.1.1,ens7f0np0,10.61.10.21,24,10.61.10.1,fabric-b,ens3f0np0,10.61.10.22,24,10.61.10.1,fabric-a
```

如果 node-a 和 node-b 的这些端口都属于同一个可互通的共享 fabric，则上述两个 `rail_id` 列应直接留空。`check.xccl.validate_topology=false` 可以强制绕过跨主机一致性校验，但它只适合已知风险下的诊断试跑，不能替代正确的 rail 规划。

### 6.4 示例：不配置 RDMA IP

当 `bundle.json` 中设置 `"rdma_mode": "names_only"` 时，可以只规划 RDMA 网卡名：

基础与管理网：

| `hostname` | `mgmt_mode` | `mgmt_target_name` | `mgmt_ip` | `mgmt_prefix` | `mgmt_gateway` | `mgmt_iface1` | `mgmt_mac1` | `mgmt_iface2` | `mgmt_mac2` |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `node1` | `bond` | `bond0` | `10.157.5.207` | `23` | `10.157.4.1` | `ens12f0np0` | 留空 | `ens12f1np1` | 留空 |

RDMA 网：

| 端口 | `rdmaN_name` | `rdmaN_ip` | `rdmaN_mac` |
| --- | --- | --- | --- |
| `rdma1` | `ens15np0` | 留空 | 留空 |
| `rdma2` | `ens16np0` | 留空 | 留空 |
| `rdma3` | `ens13np0` | 留空 | 留空 |
| `rdma4` | `ens14np0` | 留空 | 留空 |

这种模式仍会执行 RDMA udev 命名、RoCE adaptive routing、ring buffer 调优和 `mlxconfig`，但不会写 RDMA netplan、路由和 policy rule，也不能做 `rdma-ping`。

### 6.5 示例：配置 RDMA IP 和路由

基础与管理网：

| `hostname` | `mgmt_mode` | `mgmt_target_name` | `mgmt_ip` | `mgmt_prefix` | `mgmt_gateway` | `mgmt_iface1` | `mgmt_mac1` | `mgmt_iface2` | `mgmt_mac2` |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `xpu11` | `bond` | `bond0` | `10.101.9.11` | `26` | `10.101.9.1` | `ens20f0np0` | `aa:bb:cc:dd:ee:01` | `ens20f1np1` | `aa:bb:cc:dd:ee:02` |

RDMA 网：

| 端口 | `rdmaN_name` | `rdmaN_ip` | `rdmaN_mac` |
| --- | --- | --- | --- |
| `rdma1` | `ens11np0` | `11.1.1.11` | `aa:bb:cc:dd:ee:11` |
| `rdma2` | `ens13np0` | `11.1.2.11` | `aa:bb:cc:dd:ee:12` |
| `rdma3` | `ens15np0` | `11.1.3.11` | `aa:bb:cc:dd:ee:13` |
| `rdma4` | `ens17np0` | `11.1.4.11` | `aa:bb:cc:dd:ee:14` |

### 6.6 如何写规划表

建议按以下顺序整理：

1. 为每台机器确定唯一的 `hostname`。
2. 记录管理 IP、前缀和网关。
3. 如果现场已经有明确端口信息，记录管理口和 RDMA 口的 MAC；没有 MAC 时可留空，由工具在 `network` 阶段自动发现并进入 TUI 复核。
4. 固定物理端口到 `rdma1` 至 `rdmaN` 的规划含义。同一列必须表示同一类物理端口。
5. 如果需要 RDMA 三层网络，填写每个 `rdmaN_ip` 并使用 `rdma_mode=full`；如果只需要 RDMA 命名和调优，使用 `rdma_mode=names_only`。
6. `rdmaN_rail_id` 通常保持为空；只有现场存在已知但无法自动推断的隔离 rail 对应关系时，才按 6.3 节在所有参测机器上成组填写。
7. 每台机器先运行一次 `plan --host <hostname>`，确认解析结果再执行 `apply`。

## 7. bundle.json 结构

bundle 使用严格 JSON 字段校验：字段名拼写错误、已经删除的字段或其他未知字段都会直接报错，不会静默采用默认值。修改配置后应先运行 `env_init plan`，确认文件能够加载且网络安全选项符合预期。

### 7.1 顶层结构

```json
{
  "apply_timeouts": {},
  "defaults": {},
  "platform": {},
  "offline_repo": {},
  "packages": [],
  "artifacts": {},
  "xre": {},
  "mlxconfig": {},
  "check": {},
  "post_packages": [],
  "post_tasks": [],
  "post_power_action": {}
}
```

示例中的 `gid_index="auto"`、`min_gbits="auto"` 和 `payload_size="auto"` 表示由目标机按实际设备和 MTU 自动确定。`duration=0`、`base_port=0` 等零值仍可作为程序默认值占位；bundle 加载后会归一化为有效运行参数，但不会写回 bundle。

### 7.1.1 apply_timeouts

`apply_timeouts` 控制 apply 每个 stage 内**单条命令**的最长执行时间，避免包管理器、驱动安装、固件刷写等命令在异常时无限卡住而没有任何提示。

```json
"apply_timeouts": {
  "default_seconds": 360,
  "stages": {
    "hostname": 60,
    "software": 360,
    "ofed": 0,
    "network": 360,
    "xre": 0,
    "xdr": 0,
    "firmware": 0,
    "container": 360,
    "mlxconfig": 360,
    "sysctl": 360,
    "kernel": 360,
    "post": 0,
    "udev": 360
  }
}
```

- 单位为秒，`0` 表示不限时。
- 字符串 `"-"` 表示“使用内置默认值”，用于在继承的模板里显式撤销某个 stage 的覆盖值。
- 上限为 `86400` 秒（24 小时）；负数、非整数和超过上限的值在加载 bundle 时就报错。
- `default_seconds` 用于 `stages` 未列出的 stage，默认 `360`。
- `hostname` 默认 `60`：`hostnamectl set-hostname` 只应耗时几秒。
- `ofed`、`xre`、`xdr`、`firmware` 默认 `0`：编译内核模块、安装驱动和刷写固件本就可能持续很久，硬超时会误杀正常安装。
- `post` 默认 `0`：`post_tasks` 可能包含现场自定义的长任务，不设上限。
- 省略整个 `apply_timeouts` 时使用上表内置默认值；只填 `default_seconds` 时长命令 stage 仍需显式写 `0` 才不限时。
- 超时判定针对单条命令，不是整个 stage 的累计耗时。命令被终止时会连同其派生的子进程一起清理，并在日志中给出 `... exceeded <时长> and was terminated`。
- apply 一开始收集本机网络信息的探测命令（`ip -j ...`、`ethtool`、`mlxconfig query` 等只读查询）使用固定的 30 秒探测超时，不受本表影响，也不可配置。

### 7.2 defaults

`defaults` 存放整批机器共用的网络默认值：

| 字段 | 说明 |
| --- | --- |
| `backup_root` | 所有自动备份的统一根目录，默认 `/var/lib/envinit/backups`；必须使用绝对路径，且不能与网络、软件源、systemd、udev、sysctl、modprobe 或启动脚本的活动配置目录重叠 |
| `rdma_gateway_probe` | 特定拓扑下用 RDMA 规划网关做 ARP/ICMP 辅助探测；默认开启，设置 `enabled: false` 可关闭；默认尝试 3 次、单项超时 3 秒、等待链路 5 秒；无法形成唯一映射时回退到 PCI/硬件顺序并进入 NIC Binding Review |
| `mgmt_nameservers`、`mgmt_mtu` | 管理网共用默认值；DNS 不在普通 inventory 中重复填写 |
| `bond_mode` | 常用值为 `active-backup` 或 `802.3ad` |
| `bond_primary` | `active-backup` 的主口，必须在管理口列表中 |
| `bond_mii_monitor_interval` | `active-backup` 链路探测间隔，默认 `100` |
| `bond_lacp_rate`、`bond_transmit_hash_policy` | `802.3ad` 参数 |
| `configure_management_network` | 是否配置管理网；默认 `true`。关闭后只配置 RDMA 网络 |
| `apply_network_immediately` | 是否立即应用网络配置；**默认 `false`**。关闭后只落文件，不执行 `netplan apply`、`nmcli up` 或 `ifup`，未应用的改动由后续 apply 接管。显式设为 `true` 时会先启动自动回滚定时任务（见 [5.10](#510-网络自动回滚与延迟生效)）；对已经通过带内网络接入的机器，强烈建议保持 `false` |
| `network_rollback_seconds` | 立即生效模式下自动回滚的延迟秒数；默认 `300`，范围 `30`–`3600` |
| `network_worker_timeout_seconds` | 前台等待网络改动子任务的最长秒数；默认 `1800`，范围 `60`–`7200` |
| `rdma_mode` | RDMA 工作模式：`full`、`names_only` 或 `off`，默认 `full` |
| `rdma_mtu`、`route_priority` | RDMA 三层网络共用参数；逐口 IP、prefix、gateway 来自 inventory |

备份、禁用旧源策略的规范入口是 `defaults` 中的 `backup_existing_netplan`、`backup_existing_network`、`disable_existing_apt_sources`、`disable_existing_repos`。旧配置中的 `platform_options` 重复字段仍兼容读取并转换到 `defaults`，新 bundle 不应继续生成它。

如果某台机器不需要工具配置管理网，可以在 inventory 中留空 `mgmt_ip`。此时该机器会自动跳过管理网配置，也不会要求选择管理网卡；RDMA 网络、udev 持久化命名和其他 stage 仍按规划执行。若只是整批关闭管理网，也可以在 bundle 中设置 `"configure_management_network": false`。

RDMA 工作模式：

```json
"rdma_mode": "full"
```

`full` 表示存在 RDMA 网卡，并配置 RDMA IP、路由、policy rule、命名、`mlxconfig` 和 post 调优。`names_only` 表示存在 RDMA 网卡，但只做发现、绑定、命名、`mlxconfig` 和 post 调优，不配置 RDMA IP/路由。`off` 表示没有 RDMA 网卡，跳过所有 RDMA 相关动作。

旧配置中的 `rdma_interfaces` 仅作为兼容回退。新配置由 inventory 的 `rdmaN_name`、`rdmaN_ip` 描述实际网卡；只要某台机器存在 RDMA 条目，它的条目数量就是该机器的 RDMA 数量，bundle 不会再把它扩展成固定四卡。未显式填写路由表号时仍按逻辑顺序自动使用 `101、102、103...`。

RDMA 直连路由默认按每张 RDMA 口的 `rdmaN_ip` 和 `rdmaN_prefix` 自动推导，例如 `172.18.12.10/25` 会生成 `172.18.12.0/25` 的 scope link 路由。旧配置中的 `rdma_route_cidr` 和 `rdmaN_route_cidr` 仍然兼容，但新配置通常不需要填写。

`post` 阶段会写入并启用 `/usr/local/sbin/kunlun-post-boot.sh` 和 `kunlun-post-boot.service`，并在工具运行当次立即重启一次该 service，确保脚本当场执行。该脚本会在开机后重放 RDMA 调优，包括 ACSCtl、MaxReadReq、ring buffer、RoCE adaptive routing，以及固定写入 `CNP_DSCP=48`。

旧配置只保留 RDMA 非 IP 动作时可以使用：

```json
"rdma_mode": "names_only",
"rdma_interfaces": [
  { "name": "ens15np0" },
  { "name": "ens16np0" },
  { "name": "ens13np0" },
  { "name": "ens14np0" }
]
```

完全没有 RDMA 网卡：

```json
"rdma_mode": "off"
```

### 7.3 platform

不配置 `platform`，或将 `platform.os_family`、`package_manager`、`network_backend` 写成 `auto` 时，工具会根据当前系统自动选择 Ubuntu/Debian 或 yum 系路径。当前交付样例建议显式填写 Ubuntu 或 Kylin，减少现场自动探测带来的歧义。

Kylin V10 SP3 建议显式启用 yum 路径：

```json
"platform": {
  "os_family": "kylin",
  "package_manager": "yum",
  "network_backend": "auto"
}
```

说明：

- `package_manager=yum` 时，依赖安装使用 `yum makecache` 和 `yum install -y`。
- `network_backend=auto` 时，运行时优先检测 `network` 服务；若 legacy `network` 正在管理网络，则写入 `NM_CONTROLLED=no` 的 ifcfg 并执行 `ifup`。否则检测 `NetworkManager`，写入 `NM_CONTROLLED=yes` 的 ifcfg，执行 `nmcli connection reload/up`，并写入 `/etc/NetworkManager/dispatcher.d/90-kunlun-rdma-routes` 用于开机或连接 up 后重放 RDMA 路由规则。
- `kernel_headers_package` 与 `kernel_headers_dir` 通常无需配置，工具会按平台生成默认值；只有现场包名或内核源码目录非标准时才需要覆盖。
- `software` 是软件源和依赖安装的标准 stage 名；`apt`、`yum`、`packages`、`repo` 作为兼容别名继续可用。

### 7.4 platform_options（旧配置兼容）

规范 bundle 将平台保护和清理策略统一放在 `defaults`。旧 bundle 中的 `platform_options` 重复字段仍会按当前 `platform` 读取并转换到 `defaults`，新 bundle 不应继续生成这一节。

```json
"platform_options": {
  "ubuntu": {
    "backup_existing_netplan": true,
    "disable_existing_apt_sources": false
  },
  "kylin": {
    "backup_existing_network": true,
    "disable_existing_repos": false
  }
}
```

| 字段 | 说明 |
| --- | --- |
| `ubuntu.backup_existing_netplan` | Ubuntu 路径：是否在重写 envinit 管理的 mgmt/RDMA netplan 目标文件前备份原文件；不会备份或移动其他 netplan YAML |
| `ubuntu.disable_existing_apt_sources` | Ubuntu 路径：是否备份并禁用已有 apt 源 |
| `kylin.backup_existing_network` | Kylin ifcfg 路径：是否在重写 envinit 管理的 mgmt/RDMA ifcfg、route、rule 目标文件前备份原文件；不会备份或移动其他网络脚本 |
| `kylin.disable_existing_repos` | Kylin yum 路径：是否备份并禁用已有 `.repo` 文件 |

旧配置中的 `platform_options.redhat` 仍会作为兼容回退读取；新配置直接使用 `defaults.backup_existing_network` 和 `defaults.disable_existing_repos`。

所有由 envinit 自动产生的备份统一写入 `defaults.backup_root`，默认目录结构如下：

```text
/var/lib/envinit/backups/20260903_164904/etc/netplan/00-kunlun-bond.yaml
/var/lib/envinit/backups/20260903_164904/etc/sysconfig/network-scripts/ifcfg-xgbe8
/var/lib/envinit/backups/20260903_164904/etc/apt/sources.list.d/example.list
/var/lib/envinit/backups/20260903_164904/etc/yum.repos.d/example.repo
```

备份保留原绝对路径层级；同一秒内同一路径重复备份时追加 `.1`、`.2`，不会覆盖旧备份。普通配置文件先复制、同步到集中备份，再以同目录临时文件原子替换活动文件；目录复制先完整生成备份和新目录，再在目标父目录内切换，失败会恢复旧目录。两者都支持把备份根目录放在另一文件系统。升级后运行 `network` stage 时，工具还会把旧版本遗留的、严格匹配 `.bak.YYYYMMDD_HHMMSS` 格式的 netplan、ifcfg、route 和 rule 同目录备份迁入统一目录，避免 legacy `network` 把 `ifcfg-*.bak.*` 误识别为接口配置；其他人工命名的备份不会移动。

缺少 `rdmaN_mac` 时，apply 默认沿用硬件发现逻辑，按 RDMA 能力、型号、速率和 PCI/硬件顺序生成候选；默认同时开启 `defaults.rdma_gateway_probe` 辅助探测，也可以设置 `enabled: false` 关闭。启用时工具会在空闲 RDMA 物理口上逐项探测规划 IP 对应的网关。探测直接发送绑定该网口和规划源 IP 的 ARP、ICMP 以太帧，不安装临时 IP 或路由；原本关闭的空闲口会临时拉起，并在每次探测后恢复。只有 ARP、ICMP 均成功且全部槽位形成唯一的一对一映射时才使用探测映射。网关不可达、多个口均可达、探测证据不完整或无法形成唯一映射时，会显著提示原因并回退到 PCI/硬件顺序候选，随后进入 NIC Binding Review；用户可以直接确认预填的硬件顺序，也可以逐口选择。已有地址会跳过主动探测，并将当前地址归属作为待确认提示。按 `R` 可以重新探测。未配置地址的候选口发生真实 ARP 冲突、探测清理失败或无法确认接口空闲时会直接停止。

该探测只覆盖交换机向物理口交付 untagged 网络的场景，不创建 VLAN 子接口。网关可达只能证明当时链路和 VLAN 连通，不能代替布线表校验。

```json
"rdma_gateway_probe": {
  "enabled": true,
  "attempts": 3,
  "timeout_seconds": 3,
  "link_wait_seconds": 5
}
```

### 7.5 offline_repo 和 packages

```json
"offline_repo": {
  "enabled": true,
  "material_path": "data/apt-repo",
  "copy_to": "/opt/kunlun-apt-repo",
  "target_file": "",
  "entries": []
},
"packages": [
  "ipmitool",
  "bzip2",
  "gcc"
]
```

说明：

- `material_path` 是 U 盘中的离线源目录。推荐写成 `data/...` 相对路径，并从 `env_tool/` 目录执行工具。
- `copy_to` 是复制到目标机后的路径。
- `entries` 为空时，工具会按平台自动生成 apt 或 yum 条目。Ubuntu 使用 `deb [trusted=yes] file:<copy_to> jammy main`，Kylin 使用 yum repo 条目；需要自定义时支持 `{{offline_repo_target}}`，旧 apt 配置的 `{{offline_apt_target}}` 也兼容。
- `packages` 按平台通过 `apt-get install -y` 或 `yum install -y` 安装。
- `packages` 支持占位符 `{{uname_r}}`，运行时替换为当前内核版本。

Kylin yum 路径建议使用 `offline_repo`：

```json
"offline_repo": {
  "enabled": true,
  "material_path": "data/rpm-repo",
  "copy_to": "/opt/kunlun-rpm-repo",
  "target_file": "",
  "entries": []
}
```

`target_file` 和 `entries` 通常无需配置，工具会按 yum 平台生成 `/etc/yum.repos.d/kunlun-offline.repo` 和默认 repo 内容。若现场有特殊 repo 模板，`offline_repo.entries` 仍支持 `{{offline_repo_target}}`，运行时替换为 `copy_to`。

### 7.6 artifacts 和 xre

```json
"artifacts": {
  "work_dir": "/opt/kunlun",
  "ofed_archive": "data/hca/mellanox/MLNX_OFED_LINUX-24.01-0.3.3.1-ubuntu22.04-x86_64.tgz",
  "xre_installer": "data/xpu_driver/xre-Linux-x86_64-5.19.0.0.run",
  "xre_args": ["-q"],
  "xdr_archive": "data/xpu_driver/xdr_copy-x86_64_1.1.0.6.tar.gz",
  "firmware_archive": "data/xpu_firmware/p800/update_fw_p800_2.15_1.48.tar.gz",
  "container_packages": [
    "data/xpu_container_toolkit/libxpu-container-tools_1.0.5-1_amd64.deb",
    "data/xpu_container_toolkit/libxpu-container1_1.0.5-1_amd64.deb",
    "data/xpu_container_toolkit/xpu-container-toolkit_1.0.13-1_amd64.deb"
  ]
},
"xre": {
  "card_model": "P800"
}
```

OFED、XRE、XDR 和固件安装属于不能通用判断完成状态的厂商操作。可以在 bundle 顶层提供与目标版本对应的 `stage_checks`；检查返回 0 表示目标状态已经满足，stage 会跳过安装。检查未配置时该材料只允许执行一次，之后再次执行会停在“需要处理”，直到补充检查或人工核实状态，避免安装中断后盲目重放。检查必须验证实际版本、当前内核/模块或设备固件，不能只检查某个文件是否存在。

```json
"stage_checks": {
  "ofed": "ofed_info -s | grep -Fq '24.01-0.3.3.1'",
  "xre": "grep -Fq '5.19.0.0' /proc/kunlun/version",
  "xdr": "grep -Fq '1.1.0.6' /proc/xdr/version"
}
```

固件输出格式随交付包和卡型变化，应由项目现场填写准确的 `stage_checks.firmware`，工具不根据固件包文件名猜测设备版本。操作记录保存在 `/var/lib/envinit/operations/`；配置或材料变化不会删除处于 running、unknown 或 unverified 的记录。

注意：

- JSON 中必须填写真实完整路径，不能使用通配符。上例是 Ubuntu profile，Kylin 应使用其 bundle 样例中的 `.tar` OFED 和 `.rpm` 容器包路径。
- 这些路径同样按当前工作目录解析。使用 `data/...` 时必须先 `cd /mnt/usb/env_tool`。
- 配置 `xre_installer` 时，必须填写 `xre.card_model`，可选值为 `P800`、`P900`。
- `P800` 安装建议在 `packages` 中增加 `lsof`。
- Ubuntu 路径下 `container_packages` 按数组顺序传给 `dpkg -i`；Kylin/yum 路径下按数组顺序传给 `yum localinstall -y`，因此 Kylin 需要提供 `.rpm` 制品。

### 7.7 mlxconfig

```json
"mlxconfig": {
  "settings": {}
}
```

工具会运行 `mst start`，自动扫描 `/dev/mst/*_pciconf*`，让用户确认要配置的 MST 设备，并把选择持久化到 `/var/lib/envinit/mst-devices.json`。后续运行会优先复用该持久化选择。`device_glob` 仍作为兼容旧配置的强制覆盖项保留，通常不需要填写。

MST Device Review 中使用上下方向键或 `j/k` 移动，空格切换当前设备是否选中，`r` 恢复推荐/默认选择，Enter 接受，`q` 或 Ctrl-C 放弃。至少要选择一个设备。TUI 会展示 MST 路径、PCI 地址、设备类型和当前 NET/PCI 状态；不要把与本项目 RDMA 数据面无关的 Mellanox 设备仅因为路径相似就一起选中。

`CNP_DSCP` 不再需要放在 `mlxconfig.settings` 中；工具会在 post boot 脚本中按项目要求固定写入 `48`，确保当前运行和重启后都生效。

### 7.8 check

`check` 是检查功能的顶层配置，按职责拆成四个子对象：

| 子对象 | 功能 |
| --- | --- |
| `check.ssh` | `discover`、`check`、远端命令和物料分发共用的 SSH 控制通道 |
| `check.bandwidth` | `ib_write_bw` 带宽流、XDR mmap 和吞吐门槛 |
| `check.rdma_ping` | 绑定源 RDMA 网卡的大包 IPv4 ping |
| `check.xccl` | MPICH/Hydra 启动的 XCCL 集合通信测试 |

```json
"check": {
  "bandwidth": {
    "duration": 0,
    "gid_index": "auto",
    "iterations": 100,
    "bandwidth_qps": 0,
    "message_size": 0,
    "report_gbits": true,
    "mmap_device": "",
    "min_gbits": "auto",
    "parallel": false,
    "base_port": 0
  },
  "rdma_ping": {
    "count": 3,
    "payload_size": "auto",
    "timeout": 2
  },
  "ssh": {
    "user": "root",
    "port": 22,
    "options": []
  },
  "xccl": {
    "enabled": true,
    "mpich_archive": "data/misc/mpich-5.0.1-ubuntu22.04-x86_64.tar.gz",
    "xccl_archive": "data/misc/xccl_Linux_x86_64-3.2.2.0.tar.gz",
    "layout": "full_ring",
    "xpu_ordering": "auto",
    "machine_class": "",
    "ranks": 0,
    "evaluation_mode": "auto",
    "validate_topology": true
  }
}
```

`check.ssh` 参数：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `user` | `root` | SSH/SCP 登录用户 |
| `port` | 未设置（22）| 控制通道端口，以 `-o Port=` 形式同时作用于 `ssh` 和 `scp`；`options` 里显式写了 `Port=` 时以 `options` 为准。允许 `0`–`65535`，`0` 表示沿用 ssh 默认端口 |
| `options` | `[]` | 原样追加到 `ssh` 和 `scp` 的公共参数；固定私钥建议写成 `["-o","IdentityFile=/path/key"]`。裸的 `-p`/`-P` 会在加载时被拒绝，因为 ssh 用 `-p` 而 scp 用 `-P`，同一组参数无法同时兼容两者 |

远端目标如果被识别为本机，会直接执行本地 shell 或本地复制，不再套 SSH。远端 SSH/SCP 遇到握手重置、连接超时、`MaxStartups` 等暂态错误时最多尝试三次。

`check.bandwidth` 参数：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `iterations` | `100` | 传给 `ib_write_bw -n` 的迭代次数 |
| `run_by_duration` | `false` | `true` 时使用 `-D duration -N`，不再使用 `-n`；交互向导默认启用。**不再传 `-f 2`**：perftest 的 `-f` 是 `--margin`（统计余量），并要求 `duration > 2 × margin`，固定写死会让所有短时长流直接失败 |
| `bandwidth_qps` | `0` | QP 数；正数传给 `-q`，`0` 使用 perftest 默认值；命令行 `--bandwidth-qps` 优先 |
| `min_gbits` | `"auto"` | `"auto"` 按两端网卡最大支持速率的较小值乘以 70% 逐流判定；`0` 只记录；正数使用固定 Gbps 门槛 |
| `parallel` | `false` | 是否按“不让同一批中的同一客户端/服务端 RDMA 口重复占用”的规则分批并发 |
| `base_port` | `18515` | 第一条 `ib_write_bw` 流端口，后续流依次递增 |
| `message_size` | `0` | 运行时派生字段；当前命令行会先清零，仅 `--emu-kv-transfer` 设置为 8 MiB |
| `mmap_device` | 空 | 运行时派生字段；当前命令行会先清空，仅 `--bandwidth-mmap xdr` 设置为 `/dev/xdrdrv` |
| `report_gbits` | `true` | 输出使用 `--report_gbits`，汇总单位为 `Gbps` |
| `duration` | `1` | `run_by_duration=true` 时传给 `ib_write_bw -D`；交互向导默认调整为 10 秒。duration 模式下小于 `5` 秒会在校验阶段直接报错 |
| `gid_index` | `"auto"` | Verbs 模式按目标设备和端口自动探测；也可填写非负整数覆盖；RDMA-CM 模式由对端 RDMA IP 选路 |
| `rdma_groups` | 省略 | 旧 bundle 兼容字段；新配置从 inventory/defaults 的 `rdmaN_name`、sysfs 和 topo 动态生成 |

`check.rdma_ping` 参数：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `count` | `3` | 每条路径发送的 ping 包数；可由 `--rdma-ping-count` 覆盖 |
| `payload_size` | `"auto"` | 按两端实际测试接口的最低 MTU 计算 `MTU - 28`；也可填写整数覆盖 |
| `timeout` | `2` | 每个 ping 包的等待秒数；可由 `--rdma-ping-timeout` 覆盖 |

#### 7.8.1 check.counter_whitelist：计数器分类白名单

计数器判定采用“白名单 + 三种颜色”。**分类结果本身永远不会让 check 失败**：真正的错误计数显示为 `WARN`（黄），拥塞控制、流控和已纠正 FEC 等正常计数显示为 `PASS`（绿）。注意：计数器**采集**失败（`ethtool -S` 没有数据、RDMA sysfs 读不到）仍然会让 check 失败——“没采到数据”不等于“计数器干净”。bundle 可以通过 `check.counter_whitelist` 扩展或覆盖内置分类：

```json
"counter_whitelist": {
  "pass": ["rp_cnp_ignored"],
  "warn": ["roce_adp_retrans", "roce_adp_retrans_to", "rx_prio#_cong_discard", "bnxt_re res_*"],
  "ignore": []
}
```

| 分组 | 含义 |
| --- | --- |
| `pass` | 增长属于正常现象，显示 `PASS`/绿 |
| `warn` | 属于需要关注但不判定失败的计数，显示 `WARN`/黄 |
| `ignore` | 不参与判定，也不生成结果行 |

匹配规则：

- 名称先归一化：去掉 `counters.`、`hw_counters.`、`port.` 前缀和 Intel 的 `.nic` 后缀，数字段统一成 `#`，数字段前的下划线折叠。因此 `rx_err_lane_0_phy` 与 `rx_err_lane#_phy` 是同一条规则。
- 不带 `*` 的条目按归一化后的名称精确匹配；只有结尾的 `*` 才表示前缀规则。
- 同一个名称出现在多个分组属于配置错误，加载 bundle 时直接报错。
- 没有参与判定的名称（未命中任何规则，或被显式放进 `ignore`）不会被猜测性判定，而是统一列在“未识别计数器”清单里，供现场补充白名单。

内置边界项：`rp_cnp_ignored` 归 `pass`；`roce_adp_retrans`、`roce_adp_retrans_to`、`rx_prio#_cong_discard`、未纠正 FEC 归 `warn`；已纠正 FEC 归 `pass`；`bnxt_re` 的 `res_*` 前缀归 `warn`。

`check.xccl` 的完整参数、拓扑生成、环境变量、单机/多机启动和清理机制见 8.6 节。

新 bundle 应使用上述嵌套结构。旧 bundle 中扁平放在 `check` 下的 bandwidth、RDMA ping、SSH 字段仍可读取；新旧结构同时存在时以嵌套结构为准。旧 SSH 字段为 `ssh_user`、`ssh_options`，旧 ping 字段为 `rdma_ping_count`、`rdma_ping_payload_size`、`rdma_ping_timeout`；它们只用于兼容已有 bundle，新配置不要继续新增这些扁平字段。

### 7.9 post_packages、post_tasks 和 post_power_action

`post_packages` 用于按顺序安装额外本地包。Ubuntu 路径使用 `dpkg -i`，yum 路径使用 `yum localinstall -y`：

```json
"post_packages": [
  "data/single_deb/extra-package.deb"
]
```

`post_tasks` 用于执行安装后的附加动作，支持 `copy`、`cmd`、`mv`、`rm` 和 `mkdir`，下列以安装 `xpu_exporter` 为例：

```json
"post_tasks": [
  {
    "name": "install xpu_exporter",
    "type": "copy",
    "source": "data/xpu_exporter/xpu_exporter",
    "target": "/usr/local/bin/xpu_exporter",
    "mode": "0755"
  },
  {
    "name": "install xpu_exporter service",
    "type": "copy",
    "source": "data/xpu_exporter/xpu_exporter.service",
    "target": "/etc/systemd/system/xpu_exporter.service",
    "mode": "0644"
  },
  {
    "name": "enable and start xpu_exporter",
    "type": "cmd",
    "command": "systemctl daemon-reload && systemctl enable xpu_exporter && systemctl restart xpu_exporter",
    "check_command": "systemctl is-enabled --quiet xpu_exporter && systemctl is-active --quiet xpu_exporter"
  }
]
```

各任务类型使用的字段：

| `type` | 必填字段 | 可选字段 | 行为 |
| --- | --- | --- | --- |
| `copy` | `source`、`target` | `name`、`mode` | 把交付物料复制到目标路径；`mode` 使用 `0644`、`0755` 这类八进制字符串 |
| `cmd` | `command` | `name`、`check_command`、`always_run` | 先执行完成检查；已满足则跳过。没有完成检查时命令成功后会被记录并跳过，重跑需加 `--rerun-recorded`；`always_run: true` 表示每次 apply 都执行 |
| `mv` | `source`、`target` | `name` | 移动宿主机路径 |
| `rm` | `path` | `name` | 删除指定宿主机路径 |
| `mkdir` | `path` | `name`、`mode` | 创建目录，默认权限 `0755` |

`copy.source` 和 bundle 里的其他物料路径一样，`data/...` 相对当前执行目录解析。`mv/rm/mkdir` 操作的是宿主机目标路径，不会自动限制在 `artifacts.work_dir` 内；这些任务应视为 bundle 明确授权的 root 操作。

最终电源动作：

```json
"post_power_action": {
  "action": "soft",
  "confirm": true
}
```

`action` 支持 `soft`、`off`、`cycle`（别名 `power_cycle`、`reboot`）、`reset`、`on`、`status` 和 `none`。不希望自动操作电源时使用：

```json
"post_power_action": {
  "action": "none"
}
```

`confirm=true` 时必须在终端（直接读取 `/dev/tty`）输入完整的 `yes` 才执行。整个 `post_power_action` 省略时默认是 `soft + confirm=true`；**显式配置了某个 action 但省略 `confirm` 时，`confirm` 也默认为 `true`**，不再静默跳过；只有显式写 `"confirm": false` 才不询问。现场没有可用终端又必须确认时，工具以退出码 `4` 报错结束；无人值守请显式加 `--confirm-all`。

`action` 的实际行为以 BMC 读到的真实电源状态为准：

- `soft`、`off`、`on` 有可观察的目标状态：先读 BMC 电源状态，已经处于目标状态就不执行；否则执行并记录。
- `cycle`（含别名 `power_cycle`、`reboot`）是硬 BMC 电源循环，等效于 `ipmitool power cycle`，机箱会被直接断电再上电，不是优雅重启；日志会明确标注。
- `reset` 走 `ipmitool power reset`，`status` 只查询。
- `cycle`、`reset`、`status` 没有可验证的目标状态：成功后**永不自动重复**；失败或被中断后必须人工确认（退出码 `4`），确认安全后加 `--rerun-recorded` 重跑。

`post_tasks` 的记录标识优先使用任务 `name`；没有 `name` 时使用输入内容的 12 位 sha256 前缀。同一 bundle 中出现重复的任务标识属于配置错误，加载时直接报错。

## 8. discover 和 check：网络发现与验收

### 8.1 discover：发现并写回检查网络

#### 8.1.1 功能和边界

`env_init discover` 解决的是“现场没有完整 inventory，后续 check 不知道通过哪个管理地址登录、也不知道哪些 RDMA 网卡和地址应参测”的问题。它通过本地执行或 SSH 运行只读命令，发现候选网络信息，然后按 inventory 的逻辑槽位进行确认和写回。

它只写 inventory 文件，不修改 bundle，也不会修改目标机的网卡名、IP、路由、SSH 配置或其他系统状态。真正修改目标机网络的是 `apply --stages network`，两者不要混淆。

最基本的调用：

```bash
sudo ./env_init discover \
  --inventory planning/inventory.csv \
  --bundle planning/bundle.json \
  --hosts node-a=192.168.32.11,node-b=192.168.32.12
```

discover 把“写 inventory 的目标身份”和“本次 SSH 控制地址”分开处理。`--hosts` 支持三种形式：

| 输入 | 解析方式 | 适用场景 |
| --- | --- | --- |
| `192.168.32.11` | 先用该地址 SSH，读取远端 `hostname`，再匹配 inventory 的 `hostname`；没有匹配行时以远端 hostname 新增一行 | 装机后只知道临时接入 IP |
| `node-a` | 先匹配 inventory 的 `hostname`/`mgmt_ip`，有 `mgmt_ip` 就用它 SSH，没有则尝试直接连接 `node-a` | inventory 已基本完整或现场 DNS 可解析 |
| `node-a=192.168.32.11` | 强制把 SSH 控制地址绑定到指定 inventory `hostname`；左侧也可以声明准备新增的 hostname | 最可靠的现场用法，尤其适合未配置正式管理网的机器 |

通过 IP 直连时，如果远端 hostname 没有匹配 inventory，discover 会用该 hostname 新增一行，再写入发现并确认的 `mgmt_ip`、`rdmaN_name`、`rdmaN_ip` 等字段。如果 hostname 同时匹配多行，工具会停止并提示改用 `hostname=SSH地址`，避免误写。显式映射具有最高优先级；远端 hostname 与已有行不一致时会输出警告，但仍只更新明确指定的行。

SSH 控制地址在本次 discover 全程保持不变。即使发现阶段选出了新的 `mgmt_ip`，后续采集仍走最初可达的控制地址，避免尚未配置的新地址导致连接中断；最终只把确认后的管理地址写回 inventory。

#### 8.1.2 发现流程和选择原理

每台目标机依次经过以下流程：

1. **建立控制连接**：解析普通目标或 `inventory身份=SSH地址`。对未直接命中 inventory 的地址，先通过 `hostnamectl --static`（失败时回退 `hostname`）取得远端身份；本机直接运行命令，远端使用 `check.ssh`。
2. **锁定写回身份**：远端 hostname 唯一匹配已有行时更新该行，没有匹配时以 hostname 新增一行，匹配多行时拒绝继续；显式映射只认左侧 inventory 身份。控制地址与待写回 `mgmt_ip` 分离，整个发现过程不会中途切换 SSH 地址。
3. **采集地址和 RDMA 能力**：读取默认路由及所有 global IPv4，并执行 `show_gids`。候选入口统一过滤 `169.254.0.0/16` link-local、loopback、unspecified、multicast 和广播地址，即使这些地址被标成 `scope global` 也不会进入 TUI。一个接口出现多条 GID 时优先 RoCE v1 记录。`show_gids` 只说明接口具备 RDMA 能力，不直接决定它属于数据面；因此像 `eth0/mlx5_0` 这样有正常业务地址且有 GID 的管理口仍会保留在管理候选中。
4. **采集硬件事实**：读取每张接口的 MAC、PCI、驱动、PCI 型号、最大/当前速率、MTU、链路和物理端口信息。discover 与 apply 把这些信息转换成同一事实模型，区别只在于 discover 通过本地命令或 SSH 远端采集。
5. **统一分组判断**：先应用 inventory 中已有 MAC、接口名和 IP 的精确匹配，再按“型号 + 最大速率 + RDMA 能力”分组，结合规划数量选择完整的管理/RDMA 硬件组。默认路由、当前地址、MTU 和链路只增强判断，不会让一个弱信号覆盖完整硬件组。
6. **review 或自动接受**：默认打开 Network Discovery Review，展示每个槽位和候选的最大/当前速率、MTU、链路、inventory 原有网关及简短 `Why [confidence]`。数字键选择是人工硬覆盖；同一网卡不能同时绑定管理网和 RDMA。`weak`、`ambiguous`、`conflict` 结果不能被 `--yes` 静默接受，必须交互确认。
7. **按最终结果写回**：更新 `mgmt_ip` 和每个已确认 RDMA 槽位的 name、IP、prefix、MAC，bundle 保持不变。扩容依据是自动强推荐或 TUI 最终确认的数量，不是原始 `show_gids` 条目数。写回前逐口提示 `rdmaN` 的网卡、IP 和 inventory 原有网关；discover 不验证或推断网关，槽位重新绑定后也不会自动修改旧 `rdmaN_gateway`，执行 apply 前必须核对每个网关是否仍与该槽位匹配。
8. **动态扩展表头**：模板只有四个槽位而最终确认六卡或八卡时，追加到 `rdma6`/`rdma8`。新增槽位复用模板已有字段布局，例如 `name、ip、prefix、gateway、mac、table、route_cidr`；没有可靠采集值的 gateway/table/route CIDR 保持空白。多机器以最大确认数量作为公共表头，卡数较少的行留空。
9. **安全写回和缩容**：写入使用同目录临时文件和原子替换，并保留原文件权限。数量减少时清空该机器多余尾部槽位，但不删除公共表头。日志和 dry-run 会显示例如 `inventory RDMA slots: 4 -> 8`。

这里的 `rdma1`、`rdma2` 是项目逻辑顺序，不是 `mlx5_1`、`mlx5_2`。discover 会展示 `show_gids` 返回的 IB device 供人判断，但不会把固定 `mlx5_N` 写入 bundle。check 会在每台机器上根据最终确认的 `rdmaN_name` 从 sysfs 重新解析实际 IB device。inventory 已有 RDMA 条目时，apply 和 check 都以该机器的实际条目数量为准；旧配置完全没有 RDMA 条目时才回退到 bundle 的 `defaults.rdma_interfaces`。

#### 8.1.3 review 操作

Review 左侧是当前机器的 `mgmt`、`rdma1..rdmaN` 槽位，右侧是管理网或 RDMA 候选。`Inventory gateway` 列展示该逻辑槽位原有的网关，`-` 表示未设置；它不是本次探测到的网关：

| 按键 | 作用 |
| --- | --- |
| `Tab` / `Shift+Tab`、左右方向键 | 切换目标机器 |
| 上下方向键、`j` / `k` | 切换当前逻辑槽位 |
| 数字键 | 把右侧对应候选绑定到当前槽位 |
| `+` / `-` | 增加一个空 RDMA 槽位，或删除最后一个 RDMA 槽位 |
| 空格、Backspace、Delete | 清空当前槽位 |
| `r` | 恢复当前机器的自动选择 |
| Enter | 校验全部机器并确认 |
| `q` / Ctrl-C | 放弃本次发现 |

确认前必须为每台机器选择管理网，并为所有 RDMA 槽位选择互不重复的候选。这样可以在没有 MAC 的场景下由现场人员明确决定逻辑端口顺序。

#### 8.1.4 discover 参数

| 参数 | 必需 | 说明 |
| --- | --- | --- |
| `--inventory <path>` | 是 | 输入 inventory；支持读取 CSV/TSV/TXT/XLSX |
| `--bundle <path>` | 是 | 主要读取 `check.ssh` 作为控制通道配置 |
| `--hosts <list>` | 是 | 逗号、空格、分号或竖线分隔；每项可写 inventory 身份、SSH 地址或 `inventory身份=SSH地址` |
| `--sheet <name>` | 否 | XLSX 工作表名；缺省读取第一张表 |
| `--yes` | 否 | 不打开 review；只接受 `exact/strong` 自动结论，歧义或冲突仍会失败 |
| `--dry-run` | 否 | 完成发现和可选 review，但不写 inventory |

常见模式：

```bash
# 只有装机后的临时 IP：SSH 后按远端 hostname 唯一匹配 inventory
./env_init discover --inventory planning/inventory.csv --bundle planning/bundle.json --hosts 192.168.32.11

# 显式指定 inventory 身份和 SSH 地址；推荐用于批量现场交付
./env_init discover --inventory planning/inventory.csv --bundle planning/bundle.json --hosts node-a=192.168.32.11,node-b=192.168.32.12 --yes

# 非交互环境只预览；--yes 用于跳过必须依赖 TTY 的 review
./env_init discover --inventory planning/inventory.csv --bundle planning/bundle.json --hosts node-a=192.168.32.11,node-b=192.168.32.12 --yes --dry-run
```

写回仅支持 `.csv`、`.tsv`、`.txt`。工具会保留原分隔符和文件权限，缺少 `mgmt_ip` 或 RDMA 槽位列时自动追加；裸 SSH 地址取得的远端 hostname 没有匹配行时自动新增一行，显式 `hostname=SSH地址` 也可以指定新行的 `hostname`；同一 hostname 或目标匹配多行时拒绝写入。XLSX 当前只支持读取，不支持 discover 写回。

如果某台机器没有任何 IPv4 `show_gids` 候选，discover 直接失败。如果没有合法管理网候选，默认 review 无法确认该机器；工具不会退回使用 RDMA IP 冒充管理 IP。

### 8.2 check：统一检查入口

#### 8.2.1 功能、子检查和执行顺序

`env_init check` 是验收入口。它负责选择目标、生成真实测试拓扑、执行一个或多个子检查，并把吞吐、连通性、拓扑退化和硬件错误计数统一汇总为进程退出状态。

| 子检查 | 验证内容 | 主机数量 |
| --- | --- | --- |
| `bandwidth` | `ib_write_bw` 点对点 RDMA 写带宽；可选 XDR mmap/KV cache 模式 | 至少 2 台 |
| `rdma-ping` | 所有参测 RDMA 口之间的 IPv4 大包、无分片连通性 | 至少 2 台 |
| `xccl` | 单机或多机 XPU 集合通信、XCCL/MPICH 运行时和 RoCE 数据路径 | 允许 1 台 |

交互终端中省略 `--hosts` 会先进入 `Hosts -> Checks -> Parameters -> Environment -> Review` 配置向导：从 inventory 勾选机器，选择 Ping/Bandwidth/XCCL，并对本轮参数做临时覆盖；Environment 展示 XCCL 公共变量和需要在拓扑发现后逐机解析的变量，Review 会显示双向交叉矩阵数量及环境变量数量，确认后才开始远端发现和测试。向导不会写回 bundle。Bandwidth 默认同时生成独立的 `BW Verbs` 和 `BW RDMA-CM` stage：Verbs 使用管理地址交换控制信息、通过两端 `IB device/GID index` 建立数据路径且不传 `-R`；RDMA-CM 使用对端规划 RDMA IP 并传 `-R`。两种模式分别展示结果、热力图、RDMA Counter Delta 和 Raw Logs。

显式 CLI 模式保持兼容：默认 `--check-stage all` 执行 bandwidth 和 rdma-ping；只有 `check.xccl.enabled=true` 时才把 XCCL 加入默认流程。未通过向导指定 bandwidth mode 的旧命令仍只运行原有 RDMA-CM 模式。显式使用 `--check-stage xccl` 时会直接执行 XCCL，用于单机 smoke test 或临时覆盖默认开关。

一次非 dry-run 的总体顺序是：

1. 从配置向导或 `--hosts` 解析目标并识别本地目标。通常使用 inventory 的 `mgmt_ip`；也可以用 `inventory身份=SSH地址` 只覆盖本次控制地址。
2. 对目标机实际 hostname 与 inventory 不一致的情况打印警告，但仍按选定的管理 IP 继续。
3. bandwidth/XCCL 按每个 `rdmaN_name` 从 `/sys/class/net/<iface>/device/infiniband/` 解析本机真实 `mlx5_N`；XDR bandwidth 在起流前读取 `xpu-smi topo -m`，XCCL 在自身 stage 内读取 topo。
4. 采集所有参测 RDMA 网卡的 NIC 计数器 before 快照。
5. 执行 rdma-ping；交互终端的 check TUI 会先显示完整双向交叉矩阵，初始状态为 `WAIT`，起测后改为 `RUNNING`，每条路径完成后在对应条目填入 `PASS/FAIL`。若启用 bandwidth/XCCL，再采集 IB device 计数器 before 快照。
6. 执行 bandwidth，再执行 XCCL。bandwidth 同样预先生成完整流矩阵；命令失败时，选中对应条目并按 `Space` 可分别查看客户端和服务端的完整错误与原始输出。XCCL 会预先按消息 size 和 out-of-place/in-place 模式生成条目，收到性能行后填入 time、algbw 和 busbw。
7. 采集 IB device 和 NIC after 快照，计算 delta。
8. 每个参测检查在 TUI 中固定复用 `Results / Counter Delta / Raw Logs` 三个选项卡。Results 保留原汇总表的全部列，`Up/Down` 选择行，`PgUp/PgDown` 翻阅主列表；`Space` 打开或关闭右侧/下侧完整详情，`Ctrl+U/Ctrl+D` 单独翻阅详情；`Left/Right` 可横向查看超宽表。Counter Delta 和 Raw Logs 同样使用 `PgUp/PgDown` 翻阅主内容；所有 stage 的 Raw Logs 还可按 `Shift+G` 跳到最后一页、连续按 `gg` 回到第一页。Bandwidth Results 页按 `p` 可切换列表/热力图，热力图中按 `m` 切换测试方向并用方向键选择单元格；XCCL Results 页按 `p` 切换表格/折线图、按 `m` 切换 out-of-place/in-place。Counter Delta 直接展示原有 NIC/RDMA compare 逻辑生成的完整 summary，不另做统计；Raw Logs 保存该检查的逐项结果及命令原始输出。使用 `Tab/Shift+Tab` 切换三个页面，使用 `[`/`]` 切换 Ping/Bandwidth/XCCL stage，底部会明确显示 `[/]: switch stage`。测试运行中，Results 页按 `q` 只中止光标选中的 Ping/Bandwidth 项，已完成项不会响应；由于 XCCL 的全部 size/mode 共用同一个 mpirun 进程，XCCL 页按 `q` 会中止当前整个 XCCL stage，并给出明确提示。按一次 `Esc` 中止当前 stage；1.5 秒内连续按两次 `Esc` 中止整条 check。若本次只选择了一个 stage，一次 `Esc` 中止该 stage 后，check 会在清理完成后自然结束。`Ctrl-C` 仍用于立即中止整条 check 并退出 TUI。所有中止都会终止对应本地/SSH 进程并进入已有的 bandwidth/XCCL 清理流程，最终返回非零。整轮 check 完成后，可在 Ping 或 Bandwidth 的 Results 列表/热力图中选中一条链路并按 `Enter` 单独重测；该行会回到 `RUNNING` 并在完成后原位更新，最新详情和带 `RETEST` 前缀的记录写入 Raw Logs。为避免重测流量污染首次检查的并发性能与 counter 快照，运行过程中不会立即重测；人工重测是诊断复核，不覆盖首次检查的总退出结论和 Counter Delta，按 `q` 退出并中止仍在执行的重测。TUI 只改变展示方式，不改变门槛判断和退出状态；重定向到文件或非交互环境时仍输出普通汇总表和完整错误。任一命令失败、吞吐低于门槛、ping 丢包或异常计数器增长，最终 check 返回非零。

#### 8.2.2 check 公共参数

| 参数 | 必需/默认 | 说明 |
| --- | --- | --- |
| `--inventory <path>` | 必需 | 读取目标管理 IP、RDMA 逻辑顺序、接口名和地址 |
| `--bundle <path>` | 必需 | 读取 `check.ssh/bandwidth/rdma_ping/xccl` |
| `--hosts <list>` | 交互可省略 | 交互终端省略时进入配置向导；非交互、`--dry-run` 或 `--no-tui` 时必需。值支持 `hostname`、`mgmt_ip` 或 `hostname=SSH地址`；旧表兼容 `host_id` |
| `--sheet <name>` | 第一张表 | XLSX inventory 工作表 |
| `--check-stage <list>` | `all` | `bandwidth`、`rdma-ping`、`xccl` 或组合；分隔符统一为逗号、分号、竖线或空白，留空报错；`--checks` 是弃用别名 |
| `--dry-run` | `false` | 不启动测试流量；不同子检查的只读发现边界见下文 |
| `--no-tui` | `false` | 即使 stdout 是交互终端也禁用 check TUI，改用普通文本结果；适合脚本和伪终端 |
| `--yes` | `false` | 接受原本需要人工确认的提示；当前只用于 P900 参测机器交换机位宽不一致时继续执行（见 8.6.7） |
| `--bandwidth-qps <n>` | bundle 值 | 覆盖 `check.bandwidth.bandwidth_qps`，必须非负 |
| `--emu-kv-transfer` | `false` | 把 bandwidth message size 设置为 8 MiB |
| `--bandwidth-mmap xdr` | 关闭 | 启用 `/dev/xdrdrv` mmap，并按真实 XPU/NIC 拓扑生成 offset |
| `--rdma-ping-count <n>` | bundle 值 | 覆盖 `check.rdma_ping.count` |
| `--rdma-ping-mtu <n>` | 未指定 | 按 `MTU-28` 覆盖 IPv4 payload；必须大于 28 |
| `--rdma-ping-timeout <s>` | bundle 值 | 覆盖每个 ping 包超时 |

完整检查示例：

```bash
sudo ./env_init check \
  --inventory planning/inventory.csv \
  --bundle planning/bundle.json
```

上述命令进入配置向导。自动化和非交互环境继续显式提供 `--hosts node-a,node-b`。

`--dry-run` 的含义不是所有模式都完全不访问远端：

- 普通 bandwidth dry-run 不解析远端 IB device，用 `<resolve-ib-device:接口名>` 打印命令。
- XDR bandwidth dry-run 必须通过 SSH 只读查询 sysfs 和 `xpu-smi topo -m`，否则无法生成真实 mmap offset。
- XCCL dry-run 同样执行 sysfs、管理接口和 topo 的只读发现，但不分发文件、不生成临时密钥、不修改 `authorized_keys`、不启动流量。
- dry-run 不采集 before/after 计数器，也不产生真实吞吐结果。

check 的显式映射只覆盖控制通道，不会像 discover 一样按远端 hostname 新增或补齐 inventory。例如 `--hosts node-a=192.168.32.11` 要求左侧 `node-a` 已能唯一匹配 inventory，这样工具才能取得该机器的 `rdmaN_name`、`rdmaN_ip` 和逻辑顺序。不要只给一个未匹配 inventory 的裸 IP 直接执行 check；应先 discover 写回，或使用已有 inventory 身份进行显式映射。

#### 8.2.3 SSH 控制通道

`check.ssh.user` 和 `check.ssh.options` 同时服务于 discover、远端命令、SCP 分发和 XCCL 的外层控制连接。例如：

```json
"ssh": {
  "user": "root",
  "options": [
    "-o", "Port=22",
    "-o", "BatchMode=yes",
    "-o", "ConnectTimeout=10",
    "-o", "IdentityFile=/root/.ssh/id_ed25519"
  ]
}
```

这里应使用 ssh/scp 都支持的 `-o Key=Value` 形式。目标被识别为执行机本机时不会经过 SSH。连接重置、握手 banner、连接超时等暂态错误最多重试三次；认证失败等确定性错误不会盲目重试。

#### 8.2.4 前置条件

| 功能 | 执行机需要 | 目标机需要 | inventory 需要 |
| --- | --- | --- | --- |
| `discover` | `ssh`；本机目标无需 SSH | `hostnamectl` 或 `hostname`、`ip`、`show_gids` | 可按远端 hostname 匹配或新增；匹配多行时使用 `inventory身份=SSH地址`；允许暂时没有 `mgmt_ip` |
| `bandwidth` | 能控制所有目标 | `ib_write_bw`、`ethtool`、可读取 RDMA sysfs | 必须有 `rdmaN_name`；正式 RDMA 验收应同时有 `rdmaN_ip` |

非 dry-run 的 check 在起流之前会先做预检：目标机缺少 `ethtool` 属于硬错误，直接终止本次运行，而不是在没有计数器数据的情况下给出“干净”的结论。
| `rdma-ping` | 能控制所有目标 | IPv4 `ping`、`ethtool` | 每个参测槽位必须同时有 `rdmaN_name`、`rdmaN_ip` |
| XDR bandwidth | 同 bandwidth | 支持 mmap 的 `ib_write_bw`、`xpu-smi`、`/dev/xdrdrv` | `rdmaN_name`，topo 的直接 `mlx5_N` 列或 NIC legend 必须包含对应 IB device |
| `xccl` | 多机模式需要 `ssh-keygen`；物料路径从当前工作目录读取 | `xpu-smi`、XRE/XPU 动态库、tar；可运行临时 MPICH/XCCL | 必须列出全部参测 `rdmaN_name`；不同机器的 Linux 接口名、RDMA device 编号和本地槽位顺序可以不同，程序按 topo 与 rail 语义对齐；只有自动信息无法表达隔离 rail 时才填写 `rdmaN_rail_id` |

`check` 默认使用 inventory 中的管理 IP 建立控制连接；管理 IP 不可达或尚未写入时，可以用 `inventory身份=SSH地址` 临时覆盖，但 inventory 仍必须存在该机器的 RDMA 规划。Bandwidth Verbs 始终使用控制地址完成 perftest 控制信息交换，实际数据路径由两端 IB device 与 GID index 决定；RDMA-CM 优先使用对应 `rdmaN_ip` 作为 peer address。RDMA-CM 在某个目标缺少 `rdmaN_ip` 时会回退到该目标的控制地址，这只是一项旧配置兼容行为，通常不能代表规划的 RDMA 数据面；正式验收应先通过 discover 或人工方式补齐 RDMA IP。bundle 中使用 `data/...` 的 MPICH/XCCL 路径时，仍必须从 `env_tool/` 目录启动命令。

### 8.3 bandwidth：标准 RDMA 带宽检查

#### 8.3.1 功能和测试矩阵

标准 bandwidth 使用 OFED/perftest 自带的 `ib_write_bw`。每条流都在服务端后台启动一个 server，并通过两端各自的真实 IB device 绑定端口；`-F` 用于忽略 CPU frequency 警告。交互向导默认把同一矩阵拆成两种独立 stage：

- `BW Verbs`：客户端连接服务端控制地址，不传 `-R`，两端显式使用各自的 `IB device`、port `1` 和配置的 GID index `-x`，验证 Verbs 数据路径。
- `BW RDMA-CM`：客户端连接对应服务端 RDMA IP 并传 `-R`，验证 RDMA-CM、RoCE IP 和策略路由路径。

显式 CLI 未选择 bandwidth mode 时继续只执行历史 RDMA-CM 模式，保持自动化兼容。两种模式使用相同的双向全交叉矩阵、吞吐门槛和 counter 统计，但结果、热力图和错误详情分别展示。

对于每一对机器，工具执行两个方向。若客户端有 N 个逻辑 RDMA 口、服务端有 M 个逻辑 RDMA 口，则每个方向生成 `N × M` 条流，不仅测试同编号端口。因此两台 4 卡机器共有 `2 × 4 × 4 = 32` 条标准带宽流。

`parallel=false` 时逐流执行。`parallel=true` 时自动分批：同一批内一个客户端 RDMA group 和一个服务端 RDMA group 都只出现一次，避免多条流同时争抢同一张 400G 卡；不同批次仍覆盖完整交叉矩阵。

#### 8.3.2 参数和判定

主要 bundle 参数是：

| 参数 | 对测试的影响 |
| --- | --- |
| `check.bandwidth.run_by_duration` | `true` 时使用 `-D <duration> -N`（不传 `-f`）；`false` 时使用迭代次数 |
| `check.bandwidth.duration` | duration 模式的持续秒数；向导默认临时调整为 10 秒；必须 `>= 5` |
| `check.bandwidth.iterations` | iteration 模式的 `ib_write_bw -n` |
| `check.bandwidth.message_size` | 正数时添加 `-s`；向导默认临时调整为 1 MiB |
| `check.bandwidth.bandwidth_qps` | 正数时添加 `-q` |
| `check.bandwidth.gid_index` | Verbs 模式的 `-x`；RDMA-CM 模式不使用该字段选路 |
| `check.bandwidth.base_port` | 第一条 server 监听端口，后续流递增 |
| `check.bandwidth.parallel` | 启用无端口冲突的分批并发 |
| `check.bandwidth.mmap_device` | 非空时使用 XDR mmap memory backend；向导可在 host memory 与 XDR mmap 间切换 |
| `check.bandwidth.report_gbits` | 启用 `--report_gbits`；加载配置时固定为 true |
| `check.bandwidth.min_gbits` | `"auto"` 时探测两端最大支持速率并按木桶效应逐流计算 70% 下限；`0` 不限制；正数使用固定 `BW average[Gb/sec]` 门槛 |

临时使用 4 个 QP：

```bash
sudo ./env_init check \
  --inventory planning/inventory.csv \
  --bundle planning/bundle.json \
  --hosts node-a,node-b \
  --check-stage bandwidth \
  --bandwidth-qps 4
```

#### 8.3.3 示例环境与动态 IB device

下面用两台测试机举例。每台机器有四张 400G RDMA 网卡，单卡正常带宽约为 `390 Gbps`：

| 主机 | 管理 IP | `rdma1_ip` | `rdma2_ip` | `rdma3_ip` | `rdma4_ip` |
| --- | --- | --- | --- | --- | --- |
| `node-a` | `192.168.50.11` | `10.80.1.11` | `10.80.2.11` | `10.80.3.11` | `10.80.4.11` |
| `node-b` | `192.168.50.12` | `10.80.1.12` | `10.80.2.12` | `10.80.3.12` | `10.80.4.12` |

RDMA 网卡与 IB 设备的对应关系：

| 规划表字段 | RDMA 网卡 | 运行时解析示例 | 预期单流带宽 |
| --- | --- | --- | --- |
| `rdma1_ip` | `ens11np0` | `mlx5_1` | 约 `390 Gbps` |
| `rdma2_ip` | `ens13np0` | `mlx5_2` | 约 `390 Gbps` |
| `rdma3_ip` | `ens15np0` | `mlx5_3` | 约 `390 Gbps` |
| `rdma4_ip` | `ens17np0` | `mlx5_4` | 约 `390 Gbps` |

实际执行带宽测试时，工具不会假设所有机器的 `mlx5_N` 编号完全一致。它会按第 N 个 RDMA 网卡名解析本机 IB device，例如某台机器可能是 `rdma1_name=ens11np0 -> mlx5_1`，另一台机器也可能是 `rdma1_name=ens11np0 -> mlx5_2`；带宽命令会分别使用各自解析出的实际设备。这样可以避免 PCI 探测顺序不同导致 `mlx5_N` 整体偏移时测错卡。

对应的规划表示例：

| `hostname` | `mgmt_ip` | `rdma1_name` | `rdma1_ip` | `rdma2_name` | `rdma2_ip` | `rdma3_name` | `rdma3_ip` | `rdma4_name` | `rdma4_ip` |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `node-a` | `192.168.50.11` | `ens11np0` | `10.80.1.11` | `ens13np0` | `10.80.2.11` | `ens15np0` | `10.80.3.11` | `ens17np0` | `10.80.4.11` |
| `node-b` | `192.168.50.12` | `ens11np0` | `10.80.1.12` | `ens13np0` | `10.80.2.12` | `ens15np0` | `10.80.3.12` | `ens17np0` | `10.80.4.12` |

如果希望低于 `380 Gbps` 时直接判定失败，可以在 `bundle.json` 中设置：

```json
"check": {
  "bandwidth": {
    "iterations": 100,
    "bandwidth_qps": 0,
    "min_gbits": "auto",
    "parallel": true
  },
  "rdma_ping": {
    "count": 3,
    "payload_size": "auto",
    "timeout": 2
  },
  "ssh": {
    "user": "root",
    "options": []
  }
}
```

`min_gbits` 默认使用 `"auto"`。Bandwidth stage 开始时会在每台目标机一次性读取所有参测 RDMA 网卡的当前速率和 `ethtool` Supported link modes 最大速率；每条流取客户端与服务端最大速率的较小值作为 baseline，并以 baseline 的 70% 为通过门槛。例如 400G ↔ 200G 的 baseline 是 200 Gbps、门槛是 140 Gbps。若任一端无法取得最大速率，该流仍会执行并保留实测值，但判定为 `FAIL auto threshold unavailable`，详情会给出两端探测值。显式设置 `0` 可只记录、不按吞吐失败；设置正数（例如 `380`）则保持固定门槛模式。

#### 8.3.4 执行命令与结果

```bash
sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node-a,node-b \
  --check-stage bandwidth
```

正式执行时，输出中的 `CLIENT_NIC` / `SERVER_NIC` 是规划表或 discover 得到的实际网卡名，`CLIENT_IP` / `SERVER_IP` 是该流两端的 RDMA IP，`CLIENT_DEV` / `SERVER_DEV` 是每台机器按网卡名解析后的实际 `mlx5_N`。

正常输出示意：

```text
Bandwidth result summary:
STATUS  CLIENT  SERVER  CLIENT_NIC  SERVER_NIC  CLIENT_IP     SERVER_IP     CLIENT_DEV  SERVER_DEV  PORT   CLIENT_XPU  SERVER_XPU  CLIENT_TOPO  SERVER_TOPO  BANDWIDTH
PASS    node-a  node-b  ens11np0    ens11np0    10.247.1.11  10.247.1.12  mlx5_1      mlx5_2      18515  -           -           -            -            391.42 Gbps
PASS    node-a  node-b  ens13np0    ens13np0    10.247.2.11  10.247.2.12  mlx5_2      mlx5_3      18520  -           -           -            -            389.87 Gbps
PASS    node-a  node-b  ens15np0    ens15np0    10.247.3.11  10.247.3.12  mlx5_3      mlx5_4      18525  -           -           -            -            390.16 Gbps
PASS    node-a  node-b  ens17np0    ens17np0    10.247.4.11  10.247.4.12  mlx5_4      mlx5_5      18530  -           -           -            -            388.94 Gbps
```

实际输出会包含完整交叉矩阵。只要某一行低于该行解析出的 auto/固定门槛，或 auto 模式无法取得两端最大速率，该行会标记为 `FAIL`，整个 `check` 返回失败。交互终端在 Results 页按 `p` 可在列表和 Bandwidth 热力图之间切换；热力图按客户端 NIC/XPU 为行、服务端 NIC/XPU 为列，按 `m` 切换方向，方向键移动单元格，`Space` 查看两端速率、baseline、门槛、利用率和原始输出。auto 模式下 ≥90% baseline 显示绿色、70%～90% 显示黄色、低于 70% 显示红色；`min_gbits=0` 使用中性色。

### 8.4 rdma-ping：RDMA 大包连通性检查

#### 8.4.1 功能和矩阵

rdma-ping 不测试 RDMA verbs 吞吐，而是验证承载 RoCE 的 IPv4 网络是否满足大 MTU、源接口选择和双向可达。实际命令为：

```text
ping -c <count> -W <timeout> -M do -s <payload_size> -I <source-rdma-nic> <destination-rdma-ip>
```

`-M do` 禁止 IPv4 分片，因此 payload 8972 能验证端到端 MTU 9000；`-I` 强制从指定 RDMA 接口发包，可以暴露策略路由、源地址选择、VLAN/交换网络或跨子网配置问题。

和 bandwidth 一样，每对机器执行两个方向，并执行源端 N 张网卡到目标端 M 个 RDMA IP 的完整 `N × M` 交叉矩阵。两台 4 卡机器共 32 条 ping 路径。成功条件是命令输出明确包含 `0% packet loss`，并非只看进程是否返回 0。

#### 8.4.2 参数、并发和结果

| 参数 | 作用 |
| --- | --- |
| `check.rdma_ping.count` | `ping -c`，默认 3 |
| `check.rdma_ping.payload_size` | `ping -s`，默认按两端实际 RDMA 测试接口的最低 MTU 自动计算；也可填写整数 |
| `check.rdma_ping.timeout` | `ping -W`，默认 2 秒 |
| `--rdma-ping-mtu 9000` | 自动计算 payload 为 `9000-28=8972`，覆盖 bundle |

一个机器对、一个方向内并发执行；源目标为本机时最多 8 条，远端通过 SSH 时最多 4 条，降低 sshd `MaxStartups` 压力。远端握手暂态错误还会按公共 SSH 规则重试。

```bash
sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node-a,node-b \
  --check-stage rdma-ping \
  --rdma-ping-count 10 \
  --rdma-ping-mtu 9000 \
  --rdma-ping-timeout 3
```

rdma-ping 要求所有参测逻辑槽位同时具备 `rdmaN_name` 和 `rdmaN_ip`。任何字段缺失都会在起测前列出具体机器和字段，而不会缩小矩阵后继续。

正常输出示意：

```text
RDMA ping result summary:
STATUS  SOURCE  DEST    SOURCE_NIC  DEST_NIC  SOURCE_IP     DEST_IP      PAYLOAD  RESULT
PASS    node-a  node-b  ens11np0    ens11np0  10.247.1.11  10.247.1.12  8972     ok
PASS    node-a  node-b  ens13np0    ens13np0  10.247.2.11  10.247.2.12  8972     ok
PASS    node-b  node-a  ens11np0    ens11np0  10.247.1.12  10.247.1.11  8972     ok
PASS    node-b  node-a  ens13np0    ens13np0  10.247.2.12  10.247.2.11  8972     ok
```

### 8.5 XDR mmap：按 XPU/NIC 拓扑模拟 KV cache 传输

#### 8.5.1 功能和命令参数

模拟 8 MiB KV cache 传输并启用 XDR mmap：

```bash
sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node-a,node-b \
  --check-stage bandwidth \
  --emu-kv-transfer \
  --bandwidth-mmap xdr
```

使用 `--bandwidth-mmap xdr` 时，不再需要手工维护网卡与 `xpu_offsets` 的对应关系；真实运行和 `--bandwidth-mmap xdr --dry-run` 都会通过 SSH 执行只读发现：从 sysfs 解析实际 IB 设备，并在每台机器执行一次 `xpu-smi topo -m`，因此 dry-run 能生成包含真实 `mlx5_N` 和 mmap offset 的完整 `ib_write_bw` 命令。dry-run 仍不会启动带宽流、采集前后计数器或修改目标机。普通非 mmap dry-run 不执行远端发现，会用 `<resolve-ib-device:网卡名>` 标记运行时才会解析的 IB 设备。

`--emu-kv-transfer` 把 `ib_write_bw -s` 设置为 8 MiB；`--bandwidth-mmap xdr` 增加 `--mmap=/dev/xdrdrv` 和每个 XPU 对应的 `--mmap-offset`。两个参数可独立使用，但 PD 分离/KV cache 场景通常同时指定。

#### 8.5.2 topo 映射和流生成

每台机器独立完成以下映射：

1. 只在 inventory 参测的 `rdmaN_name` 中选择网卡，并从 sysfs 解析其真实 `mlx5_N`。
2. 解析 `xpu-smi topo -m` 的 XPU/NIC 矩阵；同时兼容 `NIC0... + NIC Legend` 和直接以 `mlx5_0...` 作为矩阵列名的输出。
3. 对每个 XPU 按 `PIX -> PXB -> PHB -> NODE -> SYS` 选择最近等级；同一等级存在多个等距网卡时，bandwidth 会保留所有等距映射，用于覆盖全部合理路径。
4. 根据 XPU 编号生成 offset：`(xpu_index << 60) + 0x90001000`。
5. 只对“本机 XPU + 本机最近网卡”的合法组合生成流，再对客户端合法组合与服务端合法组合做交叉测试。不会生成某个 XPU 强行使用本机远端 NIC 的无意义路径。

机器间 `mlx5_N` 可以不同，因为两端分别解析；机器有 4 卡或 8 卡也不需要修改 bundle。参测 IB device 不在 topo 的直接网卡列或 NIC legend 中、或某张参测网卡没有任何最近 XPU 时直接失败，防止静默使用错误 offset。

#### 8.5.3 退化提示

正常映射在 `CLIENT_TOPO`、`SERVER_TOPO` 显示为 `PIX`。如果某个 XPU 没有 PIX，只能使用 `PXB`、`PHB`、`NODE` 或 `SYS`，解析阶段打印 `WARN xdr topology degraded`，结果行状态为 `WARN`，拓扑列显示例如 `NODE(DEGRADED)`。

退化本身不等于测试失败，因为链路仍可能可用；但结果可能受 PCIe bridge 或 NUMA 限制，不能和正常 PIX 流直接比较。若该流同时低于 `min_gbits`，状态仍为 `FAIL`。

例如服务端 XPU 的最近可用网卡关系退化为 `NODE` 时，会看到：

```text
WARN xdr topology degraded: node-b rdma2 ib_device=mlx5_2 offset=0x1000000090001000 link=NODE; PIX is unavailable, bandwidth may be limited by the PCIe/NUMA path

Bandwidth result summary:
STATUS  CLIENT  SERVER  CLIENT_NIC  SERVER_NIC  CLIENT_IP     SERVER_IP     CLIENT_DEV  SERVER_DEV  PORT   CLIENT_XPU          SERVER_XPU          CLIENT_TOPO  SERVER_TOPO    BANDWIDTH
WARN    node-a  node-b  ens11np0    ens13np0    10.247.1.11  10.247.2.12  mlx5_1      mlx5_2      18515  0x0000000090001000  0x1000000090001000  PIX          NODE(DEGRADED)  82.50 Gbps
WARN bandwidth topology: 1 completed stream(s) used non-PIX XPU/NIC mappings; bandwidth may be limited by the PCIe/NUMA path
```

### 8.6 XCCL：单机/多机集合通信检查

#### 8.6.1 功能、模式和边界

XCCL 检查使用交付物中的预编译 MPICH runtime 和原版 XCCL perf，不使用容器，也不会在现场编译 MPI：

```bash
sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node-a,node-b \
  --check-stage xccl
```

也支持先用一台场内机器做单机 XCCL smoke test：

```bash
sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node-a \
  --check-stage xccl \
  --dry-run

sudo ./env_init check \
  --inventory /mnt/usb/env_tool/planning/inventory.csv \
  --bundle /mnt/usb/env_tool/planning/bundle.json \
  --hosts node-a \
  --check-stage xccl
```

单机模式仍会完成真实 XPU/RDMA 拓扑发现、运行时分发、动态库检查、逐 rank 环境注入、XCCL perf 结果解析和清理；MPI rank 数等于该机发现到的 XPU 数量，例如 8 卡启动 8 个 rank。Hydra 使用本地 `fork` launcher，不生成临时 SSH 密钥、不创建 hostfile，也不会读取或修改目标机的 `authorized_keys`。执行机远程控制该节点时，最外层物料分发和命令执行仍使用 `check.ssh.user`/`check.ssh.options`。

单机模式只允许 `--check-stage xccl`。`bandwidth`、`rdma-ping` 以及包含它们的默认 `--check-stage all` 仍要求至少两台机器。单机结果可以验证 MPICH、XCCL、XRE/XPU 动态库、rank 启动和机内集合通信，但不能替代跨机 RoCE、交换网络、PFC/CNP 和实际 PD 分离链路验证。

#### 8.6.2 参数和交付运行时

bundle 配置示例：

```json
"xccl": {
  "enabled": true,
  "mpich_archive": "data/misc/mpich-5.0.1-ubuntu22.04-x86_64.tar.gz",
  "xccl_archive": "data/misc/xccl_Linux_x86_64-3.2.2.0.tar.gz",
  "work_root": "/tmp/envinit-xccl-check",
  "xpu_home": "/usr/local/xpu",
  "test": "all_reduce",
  "min_bytes": "1m",
  "max_bytes": "2g",
  "step_factor": 2,
  "warmup_iterations": 0,
  "iterations": 20,
  "data_type": "fp16",
  "timeout": 120,
  "layout": "full_ring",
  "xpu_ordering": "auto",
  "machine_class": "",
  "ranks": 0,
  "split_step": 8,
  "split_operation": 0,
  "evaluation_mode": "auto",
  "validate_topology": true,
  "p800_pcie_switch": false,
  "socket_interface": "",
  "mpi_interface": "",
  "min_bus_bandwidth_gbs": 0,
  "environment": {}
}
```

参数说明：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `enabled` | `false` | 是否加入默认 `check --check-stage all`；显式指定 `--check-stage xccl` 时仍会执行 |
| `mpich_archive` | 无 | 当前 profile 的预编译 MPICH 5.0.1 runtime，执行 XCCL 时必需 |
| `xccl_archive` | 无 | 包含 `systest/xccl_perf` 和 `so/` 的 XCCL 原始包，执行 XCCL 时必需 |
| `work_root` | `/tmp/envinit-xccl-check` | 每轮远端临时目录的父目录；必须是 `/tmp` 或 `/var/tmp` 下的专用绝对路径 |
| `xpu_home` | `/usr/local/xpu` | XRE/XPU 用户态安装根目录，必须是绝对路径 |
| `test` | `all_reduce` | 支持 `all_reduce`、`all_gather`、`all_to_all`、`broadcast`、`reduce`、`reduce_scatter`、`sendrecv` |
| `min_bytes` / `max_bytes` | `1m` / `2g` | 传给 `systest/xccl_perf` 的 `-b/-e` 多机消息范围 |
| `step_factor` | `2` | 消息大小步进因子 `-f` |
| `warmup_iterations` | `0` | 预热次数；0 不传 `-w`，正数才追加 `-w` |
| `iterations` | `20` | 正式迭代次数 `-n`，必须为正数 |
| `data_type` | `fp16` | XCCL perf 数据类型 `-d` |
| `timeout` | `120` | `BKCL_TIMEOUT` 秒数；`environment` 里写了 `BKCL_TIMEOUT` 时以 `environment` 为准 |
| `layout` | `full_ring` | `full_ring` 为多机大环全卡；`same_index` 为多机 8 路同号卡并追加 split 参数 |
| `xpu_ordering` | `auto` | `auto` 在 `full_ring` 先检查各主机的物理 XPU rail 顺序：已经一致时保持 `physical`，不一致时才执行 `rail_aligned`；在 `same_index` 固定为 `physical`。也可显式固定其中一种。`rail_aligned` 按首台机器的 RDMA rail 顺序重排逻辑 XPU/rank，`physical` 固定物理 XPU 0..N-1 顺序 |
| `machine_class` | `auto` | 大环全卡自动判定时逐台执行 `xpu-smi -q`，复用 Apply/XRE 的 P800 VC/VD Part Number 规则；混合机型按木桶原则选择 VC 基准。也可显式指定 `vc` 或 `vd` |
| `ranks` | `0` | MPI `-np`；0 按每台机器实际发现的 XPU 数量求和。正数为人工覆盖，会尽量均匀分配到所有参测主机；少于主机数会拒绝，`same_index` 还要求可被主机数整除 |
| `split_step` / `split_operation` | `8` / `0` | `same_index` 模式的 `--split_step` / `--split_op` |
| `evaluation_mode` | `auto` | `auto` 使用当前已定义的 `all_reduce` 交付标准；其他 collective 必须选 `manual` 或 `disabled`，避免误套阈值。单机固定显示并执行为 `disabled` |
| `validate_topology` | `true` | 是否校验跨主机 XPU 数量、XPU/NIC 共享结构、链路等级和 RDMA 网段顺序；关闭后仍保留本机拓扑解析、物料和参数等基础校验 |
| `p800_pcie_switch` | `false` | 仅 P800：XPU 挂在 C2C switch 后面的机型（PCIe 16 卡 Full Port）。为 `true` 时额外导出 `BKCL_SWITCH_TOPO=1`，单机再加 `BKCL_TREE_THRESHOLD=0`。普通 8 卡 P800 保持 `false`；P900 不读这个字段 |
| `socket_interface` | 自动 | `BKCL_SOCKET_IFNAME`；为空时根据 inventory `mgmt_ip` 在每台机器上找到对应的管理网接口（bond 或单口）。非空时指定本机接口名 |
| `mpi_interface` | 自动 | MPICH `ch3:sock` 发布的地址所用接口；为空时使用每台机器的 `mgmt_ip`，非空时按接口名解析本机 IPv4 地址 |
| `min_bus_bandwidth_gbs` | `0` | 仅 `evaluation_mode=manual` 使用的倒数第二档 in-place `busbw` 绝对下限 |
| `environment` | profile 默认表 | 调整当前 XCCL 测试的 BKCL/BCCL 可调环境变量；profile 模板显式列出多机脚本默认值。PATH、XPU 可见卡、RDMA NIC 顺序、socket interface 等按节点动态生成的变量不能覆盖 |

上表是 **P800 预置**（`xre.card_model=P800`）。`xre.card_model=P900` 时改用 8.6.7 的 P900 预置：`test`、`ranks`、`layout`、`split_step`、`split_operation`、`machine_class`、`evaluation_mode`、`p800_pcie_switch` 不再生效，改用 `operators`、`ranks_list`、`use_switch`；`xre.card_model` 缺失或取值不支持时 XCCL 子检查直接报错，不猜机型。

Ubuntu 和 Kylin 必须使用各自 profile 中的 MPICH 包，不能混用。XCCL 原包可以共用。工具使用统一入口 `systest/xccl_perf`，固定传入 `-x 1`，即每个 MPI rank 使用一张 XPU。`ranks=0` 时 `-np` 等于所有参测机器实际发现的 XPU 数量之和；人工指定时会显示 `source=manual`，并均匀裁剪每台机器的可见 XPU/hostfile slot。`full_ring` 执行大环全卡命令；`same_index` 额外追加 `--split_mode --split_step 8 --split_op 0`。`all_reduce` 自动判定统一取倒数第二个消息档位的 in-place `busbw`：VC 大环按 `busbw/100 > 60%`，VD 大环按 `busbw/150 > 60%`，同号卡按 `busbw/200 > 90%`；其他 collective 没有交付基准时必须人工给阈值或关闭判定。大环自动判定会逐台记录 VC/VD 识别结果，任意一台为 VC 时整组降级使用 VC 基准。默认的跨主机校验比较语义拓扑，不要求各主机使用相同的 Linux 网卡名或 `BKCL_SOCKET_IFNAME`；如需强制试跑，可关闭 `validate_topology`，但本机映射、运行物料及参数校验仍保留。

以两台 8 卡机器、自动 rank、默认大环参数为例，最终核心命令等价于：

```bash
mpirun -np 16 -f hosts systest/xccl_perf \
  -O allReduce -x 1 -b 1m -e 2g -f 2 \
  -n 20 -c 0 -d fp16
```

envinit 实际使用随包交付的 `mpiexec.hydra`。setup TUI 只选择一台机器时，Checks 页只保留 XCCL，参数页明确显示 `execution scope=single_host` 和 `evaluation mode=disabled`；运行使用本地 `fork` launcher，不创建 hostfile、临时 SSH mesh，也不注入多机脚本专用环境。选择多台时参数页显示 `execution scope=multi_host`，并增加 layout、ordering、machine class、split 和跨主机校验选项。独立的 Environment 页列出本轮公共变量以及待拓扑发现后逐机解析的变量，Review 页给出环境变量数量，运行后的 Raw Logs 则逐台打印最终实际值。mpiexec 会显式使用 `-wdir <本轮临时目录>`，该目录已在所有目标机创建，避免 Hydra 把协调机当前目录传播到其他机器后因路径不存在而在创建远端 rank 前失败。XCCL 自带文档定义 `-c 0` 为性能模式、`-c 1` 为精度模式，因此 bandwidth 判定固定使用 `-c 0`，避免把精度校验开销计入通信耗时。精度检查后续应作为独立测试执行，不能用其带宽结果评价性能。

当前交付物料为 MPICH `5.0.1` 和 XCCL `3.2.2.0`。MPICH 使用 `ch3:sock + Hydra`、共享库模式构建，安装前缀固定为 `/var/lib/envinit/check-runtime/mpich-5.0.1`，并随包提供 XCCL 原版 perf 所需的 `libmpi.so.0` 兼容链接。两个 profile 的构建入口分别是：

```bash
./build/mpich-5.0.1/build-ubuntu.sh
./build/mpich-5.0.1/build-kylin.sh
```

构建脚本会校验 MPICH 源码包 SHA256，在对应用户态中编译，并执行本机 2-rank smoke test。产物、版本输出、构建 manifest 和 SHA256 文件写入 `dist/mpich-runtimes/<profile>/`；交付使用的压缩包复制到对应 `data/profiles/<profile>/misc/`。Kylin 构建依赖已经准备好的 `dist/kylin-v10-sp3-2403-x86_64-rpm-repo` 离线 RPM 仓库。

#### 8.6.3 拓扑、进程数量和一致性校验

工具会在每台机器执行只读的 `xpu-smi topo -m`，并从 inventory 的 `rdmaN_name` 解析该机真实 RDMA device。拓扑解析同时支持 `NIC0... + NIC Legend`、直接 `mlx5_0...` 列名，以及 `hns_0`、`bnxt_re1`、`irdma2` 等带数字的通用 RDMA device 名。XPU/NIC 选择使用全局最优分配，优先级为 `PIX -> PXB -> PHB -> NODE -> SYS`，先保证整机链路等级最优，再平衡同等级候选的负载；因此不会因为先处理一个选择较多的 XPU，而迫使后续受限 XPU 从 PIX 退化到 SYS。8 张 XPU 配 8 张等价 PIX RoCE 网卡时会形成一对一映射。由此自动生成：

本节给出运行时行为摘要；算法的输入、匈牙利全局分配、共享 NIC、rail 身份、跨主机置换和完整失败边界见 [`docs/xccl-topology-rail-matching.md`](docs/xccl-topology-rail-matching.md)。

- 每台机器的 XPU 数量，也就是该机 MPI slot 数；`ranks=0` 时两台 8 卡机器自动使用 16 个 rank，正数可人工覆盖 `-np`。
- `BKCL_FORCE_RDMA_NICS_ORDER`：严格按 XPU0、XPU1……排列，四张网卡对应八张 XPU 时网卡名会按拓扑重复。
- `BKCL_RDMA_NICS`：同样按 XPU0、XPU1……生成完整映射，作为兼容旧版 XCCL 的回退值；新版优先使用 `BKCL_FORCE_RDMA_NICS_ORDER`。

多机大环且 ordering 为 `auto` 或 `rail_aligned` 时，以第一台机器的 rail 顺序为基准，对其余机器的物理 XPU 顺序求等价置换。若求出的置换仍是 `0,1,...`，实际执行保持 `physical`；只有置换非恒等时，结果详情才显示 `rail_aligned`。例如第二台机器的物理 rail 顺序为 `13,14,11,12,17,18,15,16` 时，会同时生成 `XPU_VISIBLE_DEVICES=2,3,0,1,6,7,4,5` 和 `CUDA_VISIBLE_DEVICES=2,3,0,1,6,7,4,5`，使逻辑 rank rail 顺序对齐为 `11,12,13,14,15,16,17,18`。昆仑芯运行时优先读取 `XPU_VISIBLE_DEVICES`，CUDA 兼容变量保持相同值；每张物理 XPU 仍使用自己对应的 PIX 网卡。`same_index + auto` 固定物理编号；如确需让同号模式也按 rail 重排，可显式选择 `rail_aligned`。

Setup 和 Review 页只描述尚未执行拓扑发现的策略：`auto (physical first; rail fallback)`。运行完成后，结果详情分别显示 `Requested ordering`、`Resolved ordering` 和 `Ordering reason`；因此 rail 本来一致的机器会明确显示 `Resolved ordering: physical`，不会再把一次恒等对齐误报为发生了重排。

Raw Logs 中的拓扑摘要会分别显示 `unique_rdma_nics(N)`（实际使用且去重后的物理参测网卡）以及 `rdma_nics(N)`、`force_order(N)`（按每张 XPU 展开的实际环境变量顺序），并显示每台机器最终的 `xpu_order`，避免混淆物理网卡数量、XPU映射项数和逻辑 rank 顺序。

每台机器都有独立的 rank wrapper，因此 Linux 接口名、RDMA device 编号和 `BKCL_SOCKET_IFNAME` 可以不同。默认跨主机校验比较 XPU 数量、XPU/NIC 共享结构、链路等级和 RDMA rail 顺序，不再比较本地命名。rail 身份优先使用 inventory 中非空的 `rdmaN_rail_id`，否则按网段自动推导；同机多张物理 HCA 位于同一网段时视为共享 fabric，保留 PIX 优先的拓扑分配和 inventory 物理顺序，并在 Raw Logs 中提示，不再要求为日常交付补填 rail ID。只有已知隔离 rail 无法由网段区分时，才按 6.3 节在所有参测机器上填写一致的显式 ID。可通过 `validate_topology=false` 强制试跑。某个 XPU 没有 PIX 路径、只能选择更远网卡时会打印 `WARN xccl topology degraded`，避免把受 PCIe/NUMA 限制的结果误判为正常 RoCE 性能。

#### 8.6.4 mpirun 前设置的环境变量

环境变量不是只在发起 `mpirun` 的机器设置。工具会为每台机器生成同一路径、但内容按本机拓扑定制的 `run-rank.sh`，Hydra 启动每个远端 rank 后先执行该脚本，再 `exec` 原版 XCCL perf：

| 变量 | 设置方式 |
| --- | --- |
| `XPU_HOME` | 默认 `/usr/local/xpu`，可由 `xpu_home` 修改 |
| `PATH` | 自动加入 MPICH `bin` 和 `${XPU_HOME}/bin` |
| `LD_LIBRARY_PATH` | 自动加入 XCCL `so`、MPICH `lib`、`${XPU_HOME}/so`、`lib`、`lib64` 以及 Ubuntu/Kylin 系统库目录 |
| `BKCL_TIMEOUT` | 来自 `timeout`，默认 120 秒；`environment` 写了以 `environment` 为准 |
| `BKCL_SOCKET_IFNAME` | `socket_interface` 非空时使用指定值；为空时使用本机 `mgmt_ip` 所在接口 |
| `MPICH_INTERFACE_HOSTNAME`、`MPIR_CVAR_CH3_INTERFACE_HOSTNAME` | 都设为 `mpi_interface` 对应的本机 IPv4 地址；为空时使用 inventory 的 `mgmt_ip`。打包的 MPICH `ch3:sock` 直接读取前者，控制 `businesscard` 发布的地址 |
| `BKCL_RDMA_NICS` | 根据 inventory 和真实拓扑按 XPU 顺序自动生成，作为兼容回退 |
| `BKCL_FORCE_RDMA_NICS_ORDER` | 根据每个 XPU 的最近网卡自动生成，一项对应一个 XPU |
| `BKCL_RDMA_VERBS`、`BKCL_ENABLE_XDR`、`BKCL_USE_XDR_COPY` | **多机**默认 `1`（跨机走 RDMA verbs、数据从 XPU 显存直发网卡），**单机不导出**；`environment` 写了以 `environment` 为准 |
| 多机大环环境 | 多机时自动设置 `BKCL_USE_AR=1`、ring/flat-ring、XLink、buffer、BCCL hang trace 等交付脚本变量；`BKCL_TREE_THRESHOLD=1`。bundle 没写才注入，写了以 bundle 为准 |
| `XPU_VISIBLE_DEVICES`、`CUDA_VISIBLE_DEVICES` | 两者始终设置为相同值；`physical` 使用 `0,1,...`，`rail_aligned` 按每台机器相对基准节点的 rail 对齐结果生成物理 XPU 置换。昆仑芯运行时优先使用前者，后者用于兼容现有脚本和运行时 |
| `BKCL_SWITCH_TOPO` | 仅 `p800_pcie_switch=true` 时设置为 `1`（P900 由模板 `environment` 显式写 `1`） |
| `BKCL_SWITCH_10BIT`、`FI_SOCKETS_IFACE` | 仅 P900 预置：位宽逐机按 BMC FRU 判定，`FI_SOCKETS_IFACE` 与 `BKCL_SOCKET_IFNAME` 同值；P900 下其余常量（含 `BKCL_SWITCH_TOPO`、`BKCL_RDMA_VERBS`、`BKCL_USE_SWITCH`、`BKCL_TIMEOUT`、`BKCL_ENABLE_XDR`）必须写在 `environment` 里（见 8.6.7） |
| `BCCL_UNIX_SOCKET_PATH`、`BCCL_ERROR_FILE` | 固定写入本轮 `work_root/<run-id>/bccl-sockets` 和 `logs/bccl-err.%h.%p.log`；bundle 中的旧路径会被忽略，避免日志落到 `/var/bccl` 后无法收集 |
| `environment` | 追加或覆盖可调的 BKCL/BCCL 项目变量，**包括 `BKCL_TIMEOUT`、`BKCL_ENABLE_XDR`、`BKCL_SWITCH_TOPO`、`BKCL_RDMA_VERBS`**；运行路径、XPU 可见卡、XPU/RDMA 映射、socket interface 等按机器判定的变量不能覆盖 |

只有程序按机器或按本轮运行**自动判定**的变量受保护（PATH、XPU 可见卡、RDMA NIC 顺序、socket interface、MPI 接口地址、BCCL 运行路径，以及 P900 的 `BKCL_SWITCH_10BIT` / `FI_SOCKETS_IFACE`），需通过专用字段或 inventory 调整。其余 BKCL/BCCL 参数（含 `BKCL_TIMEOUT`、`BKCL_ENABLE_XDR`、`BKCL_SWITCH_TOPO`、`BKCL_RDMA_VERBS`）都可以直接在 `environment` 中写，写了就以 bundle 为准；wrapper 会先清除远端登录环境中可能残留的可选变量，再按测试布局、bundle override 和该节点 rail 结果重建。setup 的 Environment 页显示预览，Raw Logs 以 `ENV xccl <host> KEY=value` 记录每台机器最终值。XCCL perf 仍采用一个 MPI rank 对应一张 XPU。

#### 8.6.5 临时 SSH、运行时分发与清理

执行机仍需先能按 `check.ssh.user` 和 `check.ssh.options` 登录所有目标机器，这是 envinit 分发物料的控制通道。之后工具自动完成：

1. 在执行机生成仅供本轮使用的 Ed25519 密钥。
2. 只向每台目标机的 `authorized_keys` 追加一行带唯一 `envinit-xccl-<run-id>` 标记的公钥。
3. 将私钥只发到第一台参测机，由它作为 mpirun coordinator，通过专用 SSH wrapper 启动所有 rank；wrapper 强制使用临时密钥、不写 known_hosts。
4. 将 MPICH/XCCL 解包到 `/tmp/envinit-xccl-check/<run-id>`。因为 MPICH 按固定前缀编译，会临时建立 `/var/lib/envinit/check-runtime/mpich-5.0.1` 软链接；如果该位置已经有可用的真实安装则只复用、不删除。
5. 测试成功或中途失败都会进入清理：只移除带本轮标记的公钥行、本轮拥有的 MPICH 软链接和本轮 `/tmp` 目录。已有 SSH key、`sshd_config`、防火墙和系统 MPICH 不会被修改。mpirun 失败或被中止时，会先从各目标机收集 `logs/` 中的 Hydra/rank/BCCL 日志再清理。

运行前会用 `ldd` 检查 `libbkcl.so`、`libxpurt.so.2`、`libmpi.so.0` 等动态依赖，并先验证 coordinator 到所有目标机的临时 SSH。任一步失败都不会继续启动 XCCL 流量。

`--check-stage xccl --dry-run` 仍会执行 sysfs、管理接口和 `xpu-smi topo -m` 的只读发现，以便打印真实 rank 数、网卡顺序、逐机环境脚本和最终 mpirun 命令；不会生成密钥、分发文件、修改 `authorized_keys` 或启动流量。

#### 8.6.6 结果和失败条件

正常结果示意：

```text
XCCL result summary:
STATUS  TEST        HOSTS          RANKS  TOPOLOGY  MODE      SIZE(B)    TIME(us)  ALGBW(GB/s)  BUSBW(GB/s)
PASS    all_reduce  node-a,node-b  16     PIX       in-place  134217728  2081.00   64.47         112.82
XCCL size result details (* = SOP evaluation row):
EVAL  SIZE(B)    COUNT     TYPE   OP   MODE          TIME(us)  ALGBW(GB/s)  BUSBW(GB/s)
----  ---------  --------  -----  ---  ------------  --------  -----------  -----------
      1024       256       float  sum  out-of-place  47.00     0.02         0.04
      1024       256       float  sum  in-place      46.00     0.02         0.04
      134217728  33554432  float  sum  out-of-place  2073.00   64.73        113.29
*     134217728  33554432  float  sum  in-place      2081.00   64.47        112.82
      268435456  67108864  float  sum  out-of-place  4186.00   64.11        112.20
      268435456  67108864  float  sum  in-place      4205.00   63.83        111.70
```

`systest/xccl_perf` 同时输出 out-of-place 和 in-place 两组数据；交互终端的 Results 页使用 `STATUS/EVAL/LAYOUT/MODE/SIZE/TYPE/OP/TIME/ALGBW/BUSBW`，并按 `OUT-OF-PLACE`、`IN-PLACE` 分组展示。收到性能行后在原位置填入 time、algbw 和 busbw；按 `Space` 可查看 layout、ranks 的 auto/manual 来源、topology、基准、利用率和门槛，按 `p` 可在表格与折线图间切换，按 `m` 切换 out-of-place/in-place，按 `Left/Right` 查看数据点。最终采用倒数第二个消息档位的 in-place 行并更新为 `PASS/FAIL/WARN`，用 `EVAL=*` 标出；只有一个消息档位时使用该唯一档位。默认 `1m -> 2g`、步进 2 时判定档位是 `1g`。VC/VD 大环及同号卡分别执行前述自动利用率标准，`manual` 执行绝对 busbw 下限，`disabled` 只记录。如果任一 XPU 只能使用非 PIX 网卡，带宽达标时最终显示 `WARN`；带宽未达标仍显示 `FAIL`。性能阶段会明确输出 `accuracy check: disabled (-c 0 performance mode)`，原始表格中的 `#wrong`/`Out of bounds` 不作为精度通过依据。

#### 8.6.7 P900 预置（`xre.card_model=P900`）

XCCL 子检查按 bundle 的 `xre.card_model` 选择预置：P800 使用 8.6.2 的参数，P900 使用本节参数。两套参数（用例、环境变量、判定）互相独立，P900 不继承 P800 的多机大环默认值。`xre.card_model` 缺失或不是 `P800`/`P900` 时直接报错。

P900 专用字段：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `operators` | `all_to_all` | `all` 表示 7 个算子全跑；也可以写逗号分隔列表，可选 `all_gather`、`all_reduce`、`all_to_all`、`broadcast`、`reduce`、`reduce_scatter`、`sendrecv` |
| `ranks_list` | 空 | 空表示按实际发现的卡数；可填卡数列表（如 `4,8,16`），超过实际卡数的档位跳过并打印 WARN |
| `use_switch` | `0,1,2,3` | 仅当 `environment` 没有写 `BKCL_USE_SWITCH` 时生效；写了以 `environment` 为准 |

P900 行为：

- **用例矩阵**：`operators` × `ranks_list` × `data_type` 展开成多个用例，**每个用例一条独立 mpirun**，每条命令上限 10 分钟。
- **失败不中断**：单条用例失败后继续跑完剩余用例；全部跑完输出用例汇总表（状态 / 算子 / 卡数 / 数据类型 / 大小 / 带宽 / 原因），任一用例失败则 XCCL 子检查 FAIL。
- **每条用例独立日志**：mpirun 原始输出按用例写入报告压缩包内的 `logs/xccl-cases/case-<序号>-<算子>-np<卡数>.log`，远端 rank/BCCL 日志仍在 `work_root/<run-id>/logs/`。
- **不做带宽判定**：强制 `evaluation_mode=disabled`，只记录结果，不套 P800 的 VC/VD 基准，也不做机器分类探测。
- **被忽略的 P800 字段**：`layout`、`split_step`、`split_operation`、`machine_class`、`ranks`、`test`、`p800_pcie_switch` 在 P900 下忽略并打印 INFO。
- **`data_type` 留空表示不传 `-d`**（与现场脚本一致）；填了才传，例如 `bf16`。
- `validate_topology`、`xpu_ordering`、`socket_interface`、`mpi_interface` 沿用现有逻辑。
- P900 不注入 P800 的多机大环默认变量（`BKCL_USE_AR`、`BKCL_FLAT_RING`、`BKCL_XLINK_*`、`XPU_ZEBU_MODE` 等）。

**环境变量归属（P900）**：只有程序按机器或按本轮运行**自动判定**的值才由程序生成、bundle 不能写；所有固定取值都必须写在 `check.xccl.environment` 里，运维人员看这一个块就知道本次导出了什么。

| 类别 | 变量 | 说明 |
| --- | --- | --- |
| 程序自动判定（bundle 写了会报错） | `BKCL_SWITCH_10BIT` | 逐机 `ipmitool fru print 0` 的 `Product Name` 判定 |
| 程序自动判定（bundle 写了会报错） | `FI_SOCKETS_IFACE` | 与 `BKCL_SOCKET_IFNAME` 同值 |
| 程序自动判定（bundle 写了会报错） | `BKCL_SOCKET_IFNAME`、`BKCL_RDMA_NICS`、`BKCL_FORCE_RDMA_NICS_ORDER`、`MPIR_CVAR_CH3_INTERFACE_HOSTNAME`、`MPICH_INTERFACE_HOSTNAME` | 来自 `socket_interface` / `mpi_interface` 字段与拓扑发现 |
| 程序自动判定（bundle 写了会报错） | `XPU_VISIBLE_DEVICES`、`CUDA_VISIBLE_DEVICES`、`PATH`、`LD_LIBRARY_PATH`、`XPU_HOME`、`BCCL_UNIX_SOCKET_PATH`、`BCCL_ERROR_FILE` | 运行时路径与可见卡 |
| 必须写在 `environment`（缺失直接报错） | `BKCL_SWITCH_TOPO`、`BKCL_TREE_THRESHOLD`、`BKCL_MNXLINK`、`BKCL_SWITCH_ONLY` | 现场脚本固定的交换机织物调优；P900 不由程序注入 |
| 建议写在 `environment`（未写时回落到字段） | `BKCL_USE_SWITCH`（`use_switch`）、`BKCL_TIMEOUT`（`timeout`） | 写了以 `environment` 为准，字段只是回落值 |
| 程序按执行范围给默认值（`environment` 可覆盖） | `BKCL_RDMA_VERBS`、`BKCL_ENABLE_XDR`、`BKCL_USE_XDR_COPY` | 多机 `1`，单机不导出；与现场脚本一致，模板不写 |

P900 模板示例（`examples/bundle.ubuntu22.p900.json`、`examples/bundle.kylin10sp3.p900.json`）：

```json
"xccl": {
  "enabled": true,
  "mpich_archive": "data/misc/mpich-5.0.1-ubuntu22.04-x86_64.tar.gz",
  "xccl_archive": "data/misc/xccl_Linux_x86_64_3.2.11.1.tar.gz",
  "work_root": "/tmp/envinit-xccl-check",
  "xpu_home": "/usr/local/xpu",
  "operators": "all_to_all",
  "ranks_list": "",
  "min_bytes": "1m",
  "max_bytes": "512m",
  "step_factor": 2,
  "warmup_iterations": 0,
  "iterations": 20,
  "data_type": "",
  "timeout": 600,
  "xpu_ordering": "auto",
  "ranks": 0,
  "evaluation_mode": "disabled",
  "validate_topology": true,
  "socket_interface": "",
  "mpi_interface": "",
  "min_bus_bandwidth_gbs": 0,
  "environment": {
    "BKCL_SWITCH_TOPO": "1",
    "BKCL_TREE_THRESHOLD": "0",
    "BKCL_MNXLINK": "1",
    "BKCL_SWITCH_ONLY": "1",
    "BKCL_USE_SWITCH": "0,1,2,3",
    "BKCL_TIMEOUT": "600"
  }
}
```

逐机交换机位宽识别（`BKCL_SWITCH_10BIT`）：

- 在**每台参测机器**执行一次 `ipmitool fru print 0`，取 `Product Name`：
  - `TC20H3C*`、`TCMAGINFR*`、`TCINSPUR*`、`TCZTE*` → `BKCL_SWITCH_10BIT=0`（XL32）
  - 其余 → `BKCL_SWITCH_10BIT=1`（XL256）
- `ipmitool` 不可用、执行失败或取不到 `Product Name` 时**直接失败**，并原样打印 stderr，不按 XL256 兜底。
- 各机器位宽不一致时逐台打印 WARN，需要人工确认：交互终端会提示 `Continue with mixed switch widths? [y/N]`；非交互环境必须显式加 `--yes`，否则失败退出。

发布侧结构：P800 profile 继续使用 `examples/bundle.ubuntu22.sample.json` 与 `examples/bundle.kylin10sp3.sample.json`；P900 profile **每个都使用一个完整自包含的模板**——`examples/bundle.ubuntu22.p900.json`、`examples/bundle.kylin10sp3.p900.json`、`examples/bundle.kylin11.p900.json`（Kylin V11 只把 `artifacts.ofed_archive` 换成 DOCA 离线包，其余与 Kylin V10 P900 模板一致）。不再使用 overrides 叠加文件：叠加文件在仓库里看不出该平台真实内容，改 Kylin V10 模板还会连带影响 V11。P900 模板必须写全 `xre`、机型相关 `artifacts` 和整个 `check.xccl`（含 `environment`），不要再与 P800 sample 合并，避免递归合并残留 P800 参数；代价是平台参数在各模板中各存一份，改平台参数需要逐个模板改。

setup 向导在 P900 下隐藏 P800 专用行（layout / split step / split operation / machine class / ranks / evaluation / collective / PCIe switch），改为 `operators`、`ranks_list`；`use_switch` / `timeout` 在 `environment` 已写时显示为只读并直接显示 bundle 里的值。

### 8.7 汇总结果、计数器和退出状态

**报告自动持久化。** 每次 `check`（包括 `--dry-run`、预检失败、测试失败和被取消的运行）都会自动写一份 ZIP 报告，不再依赖人工按 `e` 导出：

```text
/var/lib/envinit/check-reports/check-<时间>.zip
```

目录权限 `0700`；可用环境变量 `ENVINIT_CHECK_REPORT_DIR` 改位置（不可写时回退到 `~/.envinit/check-reports`）。交互式 Check 结束后仍可按 `e` 另存一份到任意路径：界面会显示默认路径，可直接编辑，`Ctrl+U` 清空路径，Enter 保存，Esc 取消；已有同名文件不会被覆盖。

压缩包包含 `report.txt`、`report.json`，以及 `logs/` 下的预检、各测试阶段、计数器和单项重测日志（只创建实际产生内容的日志文件）。报告保留本轮原始结论；单项重测单独列出，不把原始失败改写为整轮通过。`report.json` 中的集合字段（`hosts`、`stages`、表头、行、计数器、告警、重测）始终输出数组，不会出现 `null`。

**不做任何脱敏。** 报告是内部验收材料，`report.json`、`report.txt` 和 `logs/` 里的主机名、地址、GID、PCI 地址、命令输出和原始日志全部保持原样，便于直接对照现场机器和原始输出排查。报告里可能包含现场网络信息和命令输出，对外发送前请自行判断。

#### 8.7.1 汇总表

检查结束后重点查看以下汇总表：

| 汇总表 | 说明 |
| --- | --- |
| `Bandwidth result summary` | 每条 RDMA 带宽流的结果。示例环境中单流应接近 `390 Gbps` |
| `RDMA ping result summary` | 所有参测 RDMA 网络路径的大包 ping 是否成功 |
| `XCCL result summary` | 全部参测 XPU 的集合通信带宽；单位为 `GB/s` |
| `NIC counter delta summary` | 网卡计数器在检查前后的变化 |
| `RDMA device counter delta summary` | IB 设备 sysfs 计数器在带宽检查前后的变化 |

#### 8.7.2 计数器原理

NIC 计数器来自各 `rdmaN_name` 的 `ethtool -S`，会在整个 check 前后各采集一次，因此即使只跑 rdma-ping 也会检查 NIC delta。bandwidth 或 XCCL 还会按动态解析出的 `mlx5_N` 读取 `/sys/class/infiniband/<device>/ports/*/{counters,hw_counters}`，在 RDMA 流量前后计算 device/port delta。

计数器按白名单分类，完整规则见 [7.8.1 check.counter_whitelist](#781-checkcounter_whitelist计数器分类白名单)。状态含义：

| 状态 | 含义 |
| --- | --- |
| `SAME` | before/after 没有变化 |
| `PASS` | 白名单中的正常计数增长（拥塞控制、流控、已纠正 FEC 等），绿色 |
| `WARN` | 需要关注的真实错误计数增长（CRC、symbol error、未纠正 FEC、drop、discard、timeout、retrans 等）或计数器回退/重置，黄色 |
| 未识别计数器 | 没有命中任何规则的名称，只列出、不判定 |

mlx5 的 `rx_err_lane_N_phy` 名称虽然包含 `err`，Linux 驱动实际将它映射为每条物理 lane 的 FEC corrected bits；PAM4 链路上该值增长并不等价于未纠正包错误，因此归入 `PASS`。**分类结果不会让 check 失败**，但采集失败会：

- `ethtool -S` 或 RDMA sysfs 没有数据 → 本次 check 失败（“没采到数据”不等于“干净”）；
- 目标机缺少 `ethtool` → 起流前的预检直接报错；
- Intel 网卡通过 `ethtool --include-statistics --show-fec <iface>` 采集 FEC，采不到时只打印**警告**（不是失败），日志会说明是哪张网卡、哪个驱动。

即使带宽达到门槛，也必须同时确认 NIC 和 RDMA device 汇总中没有 `WARN` 级别的异常增长。

#### 8.7.3 最终退出状态

以下任一条件都会使 `env_init check` 返回非零：

- 目标解析、SSH、sysfs/topo 发现或测试命令失败；
- rdma-ping 任一路径不是 `0% packet loss`；
- bandwidth 任一完成流低于逐流 auto/固定门槛、auto 模式无法探测两端最大速率，或无法解析需要判定的吞吐；
- XCCL 没有解析到性能行，或 SOP 判定档位的 in-place busbw 低于 `check.xccl.min_bus_bandwidth_gbs`；
- NIC/RDMA device 计数器**采集**失败（分类结果本身不会导致失败）；
- XCCL 运行时分发、依赖检查、临时 SSH 或清理失败。

单纯的非 PIX 拓扑退化显示 `WARN`，不会单独令 check 失败；但它明确表示结果可能受 PCIe/NUMA 路径限制。进入测试执行阶段后的失败会在各自汇总表后合并到最终 `check failed: ...` 错误中；目标解析、配置校验或 topo 生成这类前置错误会立即返回，避免在错误拓扑上继续起流。

## 9. 常见问题

### 9.1 `inventory row missing rdmaN_ip`

原因：`rdma_mode=full`，但规划表没有填写对应 RDMA IP。

处理：补齐 `rdmaN_ip`，或者在不需要 RDMA 三层网络时将 `rdma_mode` 设置为 `names_only`。

### 9.2 `expected interfaces are not present yet`

原因：目标接口名尚未出现，通常是当前系统网卡名还没有按规划名绑定，或 OFED 后 RDMA 网卡尚未暴露。

处理：先执行 `software ofed network`。`network` 阶段会先自动发现物理网卡并打开 NIC Binding Review TUI；确认后临时重命名本轮后续 stage 必须使用的 RDMA 网卡，并在允许立即应用时处理管理网卡，再写入网络配置和持久化命名规则，重启后保持规划名。

### 9.3 MAC 找不到

原因：规划表中的 MAC 与本机实际网卡不一致。

处理：重新采集接口 MAC，检查是否填错机器或填错物理端口。

### 9.4 `rdma-ping` 不能运行

原因：规划表没有 RDMA IP，或者 RDMA IP 网络未配置。

处理：补齐 `rdmaN_ip` 并配置 RDMA 网络；只做带宽检查时可使用 `--check-stage bandwidth`。

### 9.5 `kex_exchange_identification: read: connection reset by peer`

原因：这是 SSH 握手阶段被对端断开，不是 RDMA ping 包超时。常见原因是同一时间连接数过多，触发了目标机 `sshd` 的 `MaxStartups` 或现场安全策略。

处理：工具会限制 `rdma-ping` 远端 SSH 并发并自动重试这类暂态错误。如果仍频繁出现，检查目标机 `/etc/ssh/sshd_config` 中的 `MaxStartups`、`MaxSessions`，以及安全组、防火墙或堡垒机连接限制。

### 9.6 如何降低首次执行风险

建议每台机器按以下顺序操作：

```bash
./env_init plan ... --host node1
sudo ./env_init apply ... --host node1 --stages software ofed
sudo ./env_init apply ... --host node1 --stages network
sudo ./env_init apply ... --host node1 --stages xre xdr firmware container mlxconfig sysctl kernel post
```

每一步完成后检查输出，再进入下一步。

### 9.7 downloader 中断后是否需要重新开始

不需要。保持相同的 `--profile` 和 `--output-dir`，重新执行原命令即可。已完成且远端信息未变化的文件会根据 SHA256 或完成标记跳过，未完成的 `.part` 文件会尝试断点续传。

如果上一次选择的是另一个 profile，不要直接在原目录上继续。downloader 不会主动删除旧 profile 独有的文件，应改用新的输出目录，或先人工备份并清空旧目录，避免 Ubuntu/Kylin 物料混合。

### 9.8 apply 重跑后全部 stage 都被跳过

这是默认全流程 checkpoint 在生效，表示相同 host 和相同解析配置此前已经完成。需要从头重跑完整流程时使用 `--restart`：

```bash
sudo ./env_init apply --inventory planning/inventory.csv --bundle planning/bundle.json --host node1 --restart
```

只想强制重做某几个 stage 时显式使用 `--stages network sysctl`；部分 stage 模式不会读取或改写全流程 checkpoint。不要为了重跑单个 stage 手工编辑 `/var/lib/envinit/apply-progress.json`。

### 9.9 XCCL 多机启动在 Hydra 阶段失败

先保留以下完整输出，不要只截取其中一条 SSH 公钥或 warning：

- `INFO xccl topology`：确认每台机器的 XPU 数、RDMA 网卡顺序和拓扑；
- `INFO xccl mpirun`：确认 rank 数、launcher 和 `-wdir`；
- Raw Logs 中的 `XCCL stderr:` 行，以及 rank 启动时的 `INFO xccl rank start`；
- 失败后的 `XCCL collected runtime logs`：各目标机 `logs/rank-*.out`、`logs/rank-*.err` 和 `logs/bccl-err.*`。

当前工具会先在所有目标机创建同一个本轮工作目录，并向 `mpiexec.hydra` 显式传入 `-wdir`。默认不启用 Hydra 的 `-verbose`，避免代理调试信息穿插在带宽表里。Hydra 不再把 rank stderr 重定向到独立文件，BKCL 的 `net_socket` / `init_rank` 报错会实时出现在 Raw Logs 的 `XCCL stderr:` 行中。失败后仍会收集本轮 `logs/` 中的 rank 启动记录和 `bccl-err.*`。如果仍出现 `launch_procs`、`pmip_cb.c` 或远端进程未创建，检查 `work_root` 是否位于允许的 `/tmp`/`/var/tmp`、所有目标是否可写、目标机是否使用了同一套 MPICH/XCCL 物料，以及 coordinator 能否使用日志中显示的临时 SSH wrapper 登录所有目标。清理失败会合并到最终错误中。

### 9.10 downloader 列出了物料但 COS 下载返回 404

对 COS manifest，核对索引的 `material_root`、相对路径和 ETag。恢复对应版本的对象后用原目录重跑；如果物料确实要替换，请重新发版生成索引。仅旧 AList 模式会警告并跳过无摘要、返回 404 的零字节缓存条目。

### 9.11 二次 Apply 改回网卡名时出现 `File exists`

典型场景是第一次 Apply 已把网卡改成统一名称，之后修改 inventory 又希望改回原名称。Linux 可能把旧的 predictable name 保留为同一接口的 `altname`，旧版在第二阶段执行 `ip link set <temp> name <target>` 时会返回：

```text
RTNETLINK answers: File exists
```

新版会在改名前检查目标主名称占用，并删除同一接口上与目标名冲突的 `altname`。如果两阶段改名中途失败，会自动恢复已移动接口的原名称和原始 `UP` 状态。错误末尾出现 `original interface names were restored` 表示回滚完整；出现 `automatic rename rollback was incomplete` 时不要继续盲目重跑 Apply，应立即按 MAC 检查当前主名称、IP、udev 规则和持久化网络配置，先恢复一致状态。

排查时至少保留：

```bash
ip -br link
ip -d link show
for p in /sys/class/net/*; do
  [ -r "$p/address" ] || continue
  printf '%s %s\n' "$(basename "$p")" "$(cat "$p/address")"
done
```

不要仅凭 `show_gids` 中的顺序判断改名是否正确；应以 MAC、当前主名称、规划 IP、udev 规则和 netplan/NetworkManager 配置共同确认。

### 9.12 厂商 stage 提示“already succeeded in an earlier run”

这是操作记录在生效：`ofed`/`xre`/`xdr`/`firmware` 上一次安装命令返回成功，本次按记录跳过，并打印手工安装提示、`--rerun-recorded` 提示和记录文件完整路径。工具**不做版本升级检测**，需要重装时：

```bash
sudo ./env_init apply ... --rerun-recorded
```

上一次失败或被中断（记录仍是 `running`）时不需要任何额外参数，会自动重跑。

### 9.13 提示“未完成的网络改动”或自动回滚定时任务还在

- 立即生效模式下，如果本轮没有全部成功，`envinit-network-rollback.timer` 仍处于生效状态，会在 `network_rollback_seconds` 秒后恢复旧配置。查看与手动操作：

```bash
systemctl status envinit-network-rollback.timer
journalctl -u envinit-network-rollback
systemctl start envinit-network-rollback.service   # 立即恢复
systemctl stop envinit-network-rollback.timer      # 取消自动恢复
```

- 旧的网络改动记录还在、但确认可以放弃时：`sudo ./env_init reset-state network-transaction`（先加 `--dry-run` 看清范围）。
- 只想避免动网络：保持 `defaults.apply_network_immediately: false`（默认值），网络改动延迟到后续 apply 或重启后生效。

### 9.14 找不到 check 报告

报告固定写到 `/var/lib/envinit/check-reports/check-<时间>.zip`（可用 `ENVINIT_CHECK_REPORT_DIR` 改位置），每次运行都会自动生成，不需要手动导出；交互界面里按 `e` 可以另存一份到任意路径。报告内容不做脱敏，主机名、地址和原始命令输出都保持原样。

## 10. 编译可执行文件

完整操作见 [env_init 与 downloader 编译、发版操作手册](docs/build-and-release.md)，包含本地编译检查、正式 downloader 元数据注入、tag/Actions 发版、人工补发、COS 历史清理风险及交付验收。

项目使用 Go 编写，TUI 使用 Bubble Tea/Lip Gloss，依赖版本由 `go.mod`、`go.sum` 固定。可以在安装了 `go.mod` 所要求 Go 版本并已准备模块缓存的开发机上交叉编译 Linux 可执行文件；离线构建时需要提前准备 Go module cache。

### 10.1 编译 x86_64 版本

适用于常见的 x86_64 / AMD64 Linux 服务器。输出到 `dist/`，避免覆盖根目录已有二进制：

```bash
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -o dist/env_init ./cmd/envinit
```

### 10.2 编译 ARM64 版本

适用于 ARM64 / aarch64 Linux 服务器。生成文件名为 `env_init_arch`：

```bash
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -o dist/env_init_arch ./cmd/envinit
```

### 10.3 检查生成结果

```bash
file dist/env_init dist/env_init_arch
```

预期结果：

```text
dist/env_init:      ELF 64-bit LSB executable, x86-64, statically linked
dist/env_init_arch: ELF 64-bit LSB executable, ARM aarch64, statically linked
```

交付到 U 盘时，可以将对应架构的文件复制到 `/mnt/usb/env_tool/`，并在该交付目录中确保文件可执行。以下示例假定两份文件均已复制：

```bash
cd /mnt/usb/env_tool
chmod +x env_init env_init_arch
```

## 附录 A：网络自动回滚实机回归清单

自动回滚只在 `defaults.apply_network_immediately: true` 时启用。交付前必须在真机上逐项验证，并记录“网络是否仍可达”和“后台任务是否按预期取消/触发”。**当前状态：代码已实现并通过单元测试与构建检查，尚未实机验证。**

| # | 场景 | 预期结果 | 实机结论 |
| --- | --- | --- | --- |
| 1 | 立即生效模式，正常全部成功 | 后台任务被取消；提示“已取消自动回滚”；网络为新配置；无残留后台任务 | 待验证 |
| 2 | 立即生效模式，改网络中途报错 | 后台任务未被取消；提示“将在 N 秒后自动恢复”；N 秒后恢复旧配置；SSH 可达 | 待验证 |
| 3 | 立即生效模式，改网络中途 Ctrl-C | 同上；且有序收尾被执行（子进程被杀、标记清除、进度写“被中断”） | 待验证 |
| 4 | 立即生效模式，改网络中途进程被强杀 | 后台任务仍然存活；N 秒后恢复旧配置；SSH 可达 | 待验证 |
| 5 | 立即生效模式，改网络中途断电 | 重启后旧配置生效；无残留标记；再次 apply 能正常开始 | 待验证 |
| 6 | 后台任务自己启动失败（例如系统不支持 `systemd-run`） | 在动网络之前就报错退出，网络完全不变；不能静默降级为没有回滚 | 待验证 |
| 7 | 后台任务触发回滚但回滚失败 | 留下持久化待办文件 `/var/lib/envinit/network-restore-todo.json` 并明确报错；不能静默 | 待验证 |
| 8 | 延迟生效模式（只写文件） | 不启动后台任务；日志里说明原因 | 待验证 |
| 9 | 回滚后再次 apply | 能正常开始，不被“未完成的网络改动记录”拦住 | 待验证 |
| 10 | 超时值设为极小 / 极大 / 非法 | 配置校验阶段就拒绝，不等到执行 | 待验证 |
| 11 | 提示信息完整性 | 启动后立即能看到：后台任务存在、超时时间、怎么手动取消、怎么查看状态 | 待验证 |
| 12 | 多次连续 apply | 不会残留多个后台任务；旧的会被清理或复用 | 待验证 |

另有两项结论需要在现场确认：

- `perftest` 的 `-f` 是 `--margin`，并要求 `duration > 2 × margin`。当前实现不再传 `-f`，并要求 duration 模式至少 5 秒；需要在现场 perftest 版本上确认。
- `sudo` 是否会剥离 `SSH_CONNECTION` 环境变量，会影响“远端会话检测”的判断，需要在现场确认。
