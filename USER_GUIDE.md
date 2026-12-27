# oci-wsl-loader 使用指引（User Guide）

本指南覆盖日常使用的全部流程与最佳实践。**新用户建议按顺序读一遍**，再按需查阅具体章节。

目录：
1. [安装与导入](#安装与导入)
2. [管理 TUI：日常主入口](#管理-tui日常主入口)
3. [命令行：快捷操作](#命令行快捷操作)
4. [并行运行多个实例](#并行运行多个实例)
5. [网络模式选择](#网络模式选择)
6. [Shell 直达 guest](#shell-直达-guest)
7. [快照与回滚](#快照与回滚)
8. [导入本地 rootfs](#导入本地-rootfs)
9. [存储与配置位置](#存储与配置位置)
10. [诊断与排障](#诊断与排障)
11. [最佳实践速查](#最佳实践速查)

---

## 安装与导入

```bash
# 构建产物（或直接下 CI 的 release 产物）
sudo bash scripts/build-minimal-rootfs.sh

# 在 Windows PowerShell 里导入 WSL 发行版
wsl --import oci-wsl-loader <安装目录> dist/minimal-rootfs.tar
wsl -d oci-wsl-loader    # 登录后直达 TUI
```

**注意：**
- 只有管理（拉取 / 快照 / TUI 浏览）免 root；**启动 guest**（挂载 + nspawn）需要 root。
- 最小 rootfs 里捆绑的 systemd-nspawn 来自构建宿主（Arch），跨架构需在对应宿主上重跑构建脚本。
- **Guest 启动前置（一次性，Windows 侧）**：WSL ≥ 2.9 默认按发行版隔离 cgroup，发行版内 guest boot 会读不到 cgroup 控制器（`Failed to determine supported controllers: Protocol driver not attached`）。在 `%USERPROFILE%\.wslconfig` 加入后 `wsl --shutdown` 重启：
  ```ini
  [wsl2]
  isolateDistroCgroup = false
  ```

---

## 管理 TUI：日常主入口

登录后直接进 TUI。它是**日常管理主界面**，列表、快照树、拉取、多实例都在这里完成。

### Images 列表（主界面）

| 按键 | 动作 |
|------|------|
| **Enter** | 智能动作：实例在跑 → **附加**进 shell；多个在跑 → 弹选择器让你选；没在跑 → 正常启动 |
| `e` | 启动临时（ephemeral）实例（退出丢弃改动） |
| `n` | 新建实例（问实例名：留空 = 下一个空闲编号，或自定义名） |
| `a` | 附加到运行中的实例（nsenter shell 进 guest） |
| `o` / `→` | 打开该镜像的**快照视图**；有实例在跑时先弹选择器选哪个实例 |
| `s` | 快照菜单（create / revert / delete / prune 等） |
| `Space` / `m` | 镜像菜单 |
| `r` | 刷新镜像列表 |
| `q` | 退出（有实例在跑会确认） |

### 快照视图 / 详情

进入某镜像（或某实例）的快照树后，方向键选行，**Enter** 落在默认快照（最近 boot 的，否则 current），可对选中项执行快照操作。

### Pull 界面（拉取/导入）

在线拉取发行版镜像：来源列表里选一个源（`m` 切换镜像、`t` 测速），**Enter** 载入目录，`/` 搜索，Enter 拉取。

内置来源：

| 来源 | 内容 |
|------|------|
| `lxc-images` | linuxcontainers.org 社区镜像（默认） |
| `ubuntu-releases` / `ubuntu-daily` | Ubuntu 官方云镜像 |
| `lxd-images` | LXD 官方镜像 |
| **`wsl-distros`** | **WSL 官方发行版 rootfs**：微软 `wsl --list --online` 的同一份目录（Ubuntu 20.04–26.04、Debian、Kali、Arch、Fedora、openSUSE、SUSE、AlmaLinux、RLC+ 等），拉取后得到名为 `wsl-<名字>` 的镜像 |
| `cloud-images` | 各发行版官方云镜像（qcow2 VM） |

内置镜像（2026-12 实测：索引 + 目录 + 整包 sha256；`source list` 查看全部，`source test 名字` 测速）：`lxc-images`：`tuna` / `nju` / `cernet`（国内，保留；某次在受 TLS 拦截代理的网络上实测其元数据全为 NUL 字节，别的网络未必如此，目录解析失败会自动改用官方）；`nyist` / `sdu` / `hernet`（国内镜像，整包 sha256 实测，中位 3.7–6.4 MB/s，官方约 0.24 MB/s）；`fra1` / `sgp1` / `nyc3` / `sfo3` / `syd1` / `blr1`（官方区域缓存镜像，2026-06 迁至 DigitalOcean；元数据 302 回官方、镜像文件走缓存——官方地址本身已按 GeoIP 自动重定向到最近的一个）；`ca` / `za`（官方区域服务器；BFSU/ISCAS 的 lxc 元数据在那次实测中也是 NUL 字节，未列入）；`ubuntu-releases`：`nju` / `sjtu` / `iscas`（sjtu 与 CERNET/SJTUG 别名同一 S3 后端）；`ubuntu-daily`：`tuna` / `ustc` / `nju` / `bfsu` / `huaweicloud` / `iscas` / `cernet`（CERNET 的 daily/ 在实测网络上重定向到没有 daily/ 的 ftp.sjtu.edu.cn，保留，不可用时自动回退官方）；`lxd-images`：暂无公开镜像（官方主机不做区域重定向；mirrorz 36 站与国内镜像均无此树；公共中转实测不可用或已死）。WSL 镜像见下。

`wsl-distros` 的目录来自 `microsoft/WSL` 仓库的 `DistributionInfo.json`。**加速镜像**（TUI 里按 `m` 切换，命令行 `--mirror`）：`jsdelivr`（只加速目录）；Ubuntu+Arch+Fedora 全加速（20 个）：`tuna` / `ustc` / `nju` / `aliyun` / `bfsu` / `cernet` / `hit` / `huaweicloud` / `hust` / `iscas` / `rackspace` / `sustech` / `xjtu` / `xtom` / `hernet` / `jlu` / `kernel` / `leaseweb` / `lzu` / `nyist`；部分加速：`netease` / `pku` / `sjtu` / `sjtug` / `fau` / `init7` / `rwth` / `sdu`（Ubuntu+Arch）、`tencent`（Arch+Fedora）、`volces`（Ubuntu）、`nwafu`（Arch）——均已实测校验（首批整包 sha256；2026-12 第二批校验和文档逐字节一致 + 真实压缩包 Range 206 且首字节与官方相同），镜像没有的发行版按压缩包自动回退官方地址。Debian、Kali、openSUSE、SUSE、AlmaLinux 等没有可靠的国内镜像，仍从官方地址下载；公共 GitHub 代理实测会返回错误内容（sha256 不符），所以没有内置，可在自己的 `sources.yaml` 里用 `rewrite` 自行添加。镜像失败或内容校验不过会自动回退官方地址。rootfs 压缩包（`.wsl`，gzip/xz tar）始终从各发行版官方地址下载并做 sha256 校验，再清洗 WSL 专有文件、打成只读 base。命令行：`omloader images list --source wsl-distros`、`omloader pull wsl-distros:ubuntu/Ubuntu-24.04/wsl`。

`cloud-images` 是各发行版**自家的官方云镜像**（qcow2 VM）：Ubuntu、Debian、Fedora、Arch、AlmaLinux、Rocky、CentOS Stream、Alpine、FreeBSD，目录从各家的 catalog/checksum 文档（simplestreams、releases.json、CHECKSUM、SHA512SUMS、目录索引）运行时发现，镜像文件无论从哪里下载都做官方目录校验（sha256，Alpine/Debian 为 sha512）。**加速镜像**（TUI 里 `m` 切换、命令行 `--mirror`；目录文档始终走官方主机，只加速镜像文件；首批整包下载 + 校验实测，2026-12 第二批校验和文档逐字节一致 + 真实镜像文件 Range 200/206，拉取时照样做官方 sha256 校验）：Arch 最全，29 个服务器——`tuna` / `ustc` / `nju` / `aliyun` / `bfsu` / `cernet` / `hit` / `huaweicloud` / `hust` / `iscas` / `netease` / `pku` / `rackspace` / `sjtu` / `sustech` / `tencent` / `xjtu` / `xtom` / `fau` / `hernet` / `init7` / `jlu` / `kernel` / `leaseweb` / `lzu` / `nwafu` / `nyist` / `rwth` / `sdu`；Alpine 20 个——`tuna` / `ustc` / `nju` / `aliyun` / `bfsu` / `cernet` / `hit` / `huaweicloud` / `hust` / `sjtu` / `tencent` / `volces` / `hernet` / `kernel` / `leaseweb` / `lzu` / `nwafu` / `nyist` / `rwth` / `sdu`；Rocky 10 个——`cernet` / `ustc` / `nju` / `huaweicloud`（华为的路径是 `rockylinux/`）/ `hernet` / `jlu` / `lzu` / `nyist` / `sdu` / `sjtu`；Debian 3 个——`nju` / `cernet` / `sjtu`（树在 `<root>/debian-cdimage/cloud/`；USTC/Volces 也有但快照不同步、SDU 是软 200 页面、kernel.org 404，未列）；Ubuntu 5 个——`nju` / `sjtu` / `iscas`（SJTUG S3 后端）/ `hernet` / `nyist`（streams 目录 19,021,013 B 与官方逐字节一致）；Fedora 9 个——`tuna` / `ustc` / `aliyun` / `hernet` / `jlu` / `kernel` / `leaseweb` / `lzu` / `nyist`；AlmaLinux 11 个——`aliyun` / `nju` / `fau` / `hernet` / `init7` / `kernel` / `leaseweb` / `lzu` / `nyist` / `rwth` / `sjtug`；FreeBSD 5 个——`tencent` / `nju` / `fau` / `leaseweb` / `rwth`；CentOS Stream 只有 ISCAS 镜像但滞后约两个月，未内置，始终走官方地址。服务器没有的发行版按 URL 自动回退官方地址。命令行：`omloader images list --source cloud-images`、`omloader pull cloud-images:alpine/3.22/cloud --mirror tuna`。

在来源列表按 **`i`** 可导入本地 `wsl --export` 的 rootfs tar（见“导入本地 rootfs”）。

> **实例与快照**：Images 列表里每个 base image 下面缩进列出它的实例（`#0`、`#1`……）。选中实例行按 `o` 打开**那个实例**自己的快照树；base image 行只是模板，按 Enter 新建实例。

---

## 命令行：快捷操作

TUI 之外的命令行快捷入口，适合脚本化 / 一条命令直达：

```bash
# Shell 直达（最有用的入口）
sudo omloader.bin shell ubuntu-wsl          # 别名 s
sudo omloader.bin s ubuntu-wsl --instance dev  # 指定实例（编号或自定义名）

# 启动 / 附加
sudo omloader.bin boot-wsl --image alpine --accept-defaults &
sudo omloader.bin boot-wsl shell --image ubuntu-wsl

# 诊断
sudo omloader.bin doctor
sudo omloader.bin boot-wsl list
```

`boot-wsl shell` / `shell` 的行为：**实例在跑就附加，没跑就启动并保持交互**——和 `wsl -d` 一条命令直达体验一致。

---

## Instances（并行实例）

WSL 是共享内核，多个系统可同时跑，各有独立挂载点与命名空间。用「镜像名 + 实例后缀」区分每个运行中的系统：后缀可以是**空**（默认实例，就是镜像本身）、**数字**（自动分配的最小空闲号）或**自定义名**（字母数字，不含 `-`/`_`/`@`，≤24 字符）。每个实例有自己的快照树（`<snap-root>/<镜像>-<后缀>/`）、数据卷和主机名。

### 两个不同镜像

```bash
sudo omloader.bin boot-wsl --image alpine \
    --images-root ./images --snap-root ./snapshots --accept-defaults &
sudo omloader.bin boot-wsl --image ubuntu-wsl \
    --images-root ./images --snap-root ./snapshots --accept-defaults &
```

自动用不同挂载点（`/newroot/alpine`、`/newroot/ubuntu-wsl`），互不干扰。

### 同一镜像多实例

```bash
sudo omloader.bin boot-wsl --image ubuntu-wsl --instance 1 --accept-defaults &
sudo omloader.bin boot-wsl --image ubuntu-wsl --instance dev --accept-defaults &
sudo omloader.bin shell ubuntu-wsl --instance dev     # 附加到具名实例
```

- **`--instance SFX`**：实例后缀。空 = 默认实例（就是镜像本身），数字 = 编号，或自定义名（字母数字，不含 `-`/`_`/`@`，≤24 字符）。挂载点 `…-<后缀>`、机器名 `<image>-<后缀>`、**快照树 `<snapRoot>/<image>-<后缀>`** 都独立。`-index N` 是旧的数字别名；`boot` / `boot-wsl` / `shell` / `snapshot` 都认 `--instance`。
- **`--ephemeral`（可选）**：加它则实例退出时丢弃改动；**不加则持久**（改动保留）。各实例快照写层独立，互不损坏。
- 每个实例都有自己独立的持久快照树，可各自管理、回滚、打快照。

也可以先建好实例再启动（TUI 的 **`n`** 与此等价，会先问实例名，留空 = 下一个空闲编号）：

```bash
sudo omloader.bin instance create ubuntu-wsl          # 下一个空闲编号
sudo omloader.bin instance create ubuntu-wsl dev      # 自定义名
sudo omloader.bin instance list [--image ubuntu-wsl]  # 别名 ls
sudo omloader.bin instance rm ubuntu-wsl dev [--with-data]   # 删快照树（--with-data 连数据卷）
```

默认实例就是镜像本身：删除用 `images rm`，`instance rm` 只删带后缀的实例。VM 实例的桌面端口：数字后缀即端口偏移（`localhost:6080+N`），具名实例按名字哈希到 1000+ 的偏移，避免撞号。

> **最佳实践**：
> - 日常多开直接用 TUI —— Images 列表 **Enter** → 实例在跑自动附加；**`n`** 新建实例（可起名）。
> - 想确认跑着哪些实例：`omloader boot-wsl list`（列出机器名 + Leader PID）。
> - 同一实例想开**多个 shell**：开 N 个终端各跑一次 `omloader shell <镜像>`，全部进同一个 guest，互不干扰。

### 并发限制（重要）

- **loop 设备**：WSL 宿主一般 8 个（`/dev/loop0-7`），每个运行系统占 1 个挂只读 base。超出报 `no loop devices`，需逐个退出释放。
- **快照**：快照管理（pull/snapshot/revert）在系统**全部退出后**才能做；有实例在跑会被引用计数锁拒绝（这是保护，不是 bug）。

---

## 网络模式选择

```bash
--network=host    # 默认：共享 WSL 的 eth0，与宿主、其他系统同网段直接互通
--network=veth    # 每实例独立 veth 网卡（需容器内 networkd 配 IP）
--network=none    # 完全隔离，无网络（只有 lo）
```

> **最佳实践**：
> - **默认用 `host`**：最贴 WSL"共享内核一起用"的定位，无需配网络，实例间走 IP 直连互通。
> - host 模式共享网络栈：两个实例监听同一端口会冲突——需要则用不同端口，或改用 `veth`/`none`。
> - 需要强隔离（多用户 / 多环境互不可见）时用 `none`；`veth` 适合要独立网卡但又能互通的场景（多一步配 IP）。

---

## Shell 直达 guest

想直接进某个系统的 shell，不重新 boot：

```bash
sudo omloader.bin shell ubuntu-wsl          # 实例在跑就附加，没跑就启动并停在里面
sudo omloader.bin s ubuntu-wsl --instance 1    # 指定实例（编号或自定义名）
sudo omloader.bin boot-wsl shell --image ubuntu-wsl   # 完整写法
```

- `shell <image>` 或 `shell --image ubuntu` 都行（位置参数直接当镜像名，贴 WSL 生态）。
- 通过 systemd-machined 找 Leader PID，再 `nsenter --mount --uts --ipc --pid` 进 guest 命名空间——busybox 和 systemd guest 都适用。
- **shell 附加不占新 loop 设备**，也不影响快照锁（实例已锁，退出后自然释放）。

---

## 快照与回滚

快照模型：**base = 原始镜像（只读）→ current = 你的实时状态 → 快照 = 中间冻结点**。每个实例（后缀 N 或自定义名）有独立快照树，管理方式与镜像本体相同。

```bash
# 快照操作（在 loader 里、boot 前/后做，不是 guest 运行中打）
sudo omloader.bin snapshot list ubuntu-wsl                 # 看快照树
sudo omloader.bin snapshot list ubuntu-wsl-2               # 看实例 2 的快照树
sudo omloader.bin snapshot create ubuntu-wsl-2 my-checkpoint --root <snaproot>
sudo omloader.bin snapshot revert ubuntu-wsl-2 my-checkpoint
```

- **实例的快照树 key 就是 `<镜像>-<后缀>`**：`snapshot list ubuntu-wsl-2` 直接管实例 2 的快照；也可用 `snapshot list ubuntu-wsl-2 --instance 2` 或 `snapshot --instance <后缀> <op> <镜像>` 的写法。
- 回滚 = 删 COW 层，几秒还原。
- 快照操作要求该实例**已退出**（引用计数锁会拒绝运行中的实例）。

> **最佳实践**：
> - 改动前先打快照：给实例打 `my-checkpoint`，出问题 `revert` 秒回。
> - 快照在 TUI 里更直观：`o` 进实例快照树，方向键选中后打 / 回滚 / 删除。

---

## 虚拟机（VM）镜像与桌面

Pull 界面的目录里 `kind=vm` 的条目是 LXD 虚拟机镜像（有的带完整桌面）。拉取后得到 `lxd-vm` 类型镜像，用 QEMU/KVM 在 WSL 里跑（嵌套虚拟化，需 `%USERPROFILE%\.wslconfig` 里 `[wsl2] nestedVirtualization=true`，改完 `wsl --shutdown`）。

- **启动**：Images 列表里选 VM 镜像的实例（或 base 行 Enter 新建实例），和容器一样。默认 SPICE 模式下 VM 独立运行，用 Windows 的 `virt-viewer` 连接；选 `window` / `vnc` 时串口控制台留在当前终端，`Ctrl-A X` 关机。
- **首次启动向导**：VM 镜像第一次启动前和容器一样弹出向导（主机名、时区、语言、键盘、用户名、密码，以及 VM 专有的 **memory**（默认 2G）、**cpus**（auto = min(4, 主机核数) 或数字）、**display**（**spice** 默认 / window / vnc / none；spice = Windows `virt-viewer` 连 `spice://localhost:5930`，原生窗口标题、拖动/最大化/关闭、鼠标同步和剪贴板共享，guest 需装 `spice-vdagent` 和桌面；window = 通过 WSLg 显示 QEMU SDL 窗口，标题/拖动/鼠标/剪贴板受 WSLg 限制，仅作兼容保留；vnc = 浏览器 noVNC + VNC；none = 无显示）、**disk**（虚拟根磁盘大小，默认 20G，`keep` = 镜像自带大小），都有默认值，直接回车即可；image.yaml 的 `vm:` 块会作为这几项的预填值）。这些设置通过 cloud-init 的 NoCloud 数据源交给 guest：配置写成一块标签为 `CIDATA` 的小 FAT 盘（QEMU 用目录直接生成），连同 DHCP 网络配置一起挂给 guest，cloud-init 在网络起来之前就能读到；这样没有自带网络配置的镜像（如 LXD 的 Ubuntu 镜像）也能应用主机名和账户。**只对带 cloud-init 的镜像有效**（Ubuntu/Debian/Fedora 等的 cloud 变体）；不带 cloud-init 的镜像（如 Alpine default）会忽略这些设置。并行实例的主机名自动加 `-<实例后缀>`（数字或自定义名）；根密码和 `guest_defaults.users` 里其他账户也一并创建。
- **桌面密码**：VNC / noVNC / SPICE 统一使用向导里的账户密码（默认 `Oci123`，来自 `guest_defaults`），未设置密码则无密码。noVNC 页面自动带上密码，直接打开即可；VNC 客户端需要输入。该密码是公开默认值，不要用于敏感环境，请在向导里改掉。
- **桌面**：启动时打印地址。默认用 Windows 的 `virt-viewer`（`C:\Program Files\VirtViewer v11.0-256\bin\remote-viewer.exe`）连 `spice://localhost:5930`（并行实例依次 +1；命名实例端口见 banner），密码为向导密码（默认 `Oci123`）。guest 内需装桌面（如 `xfce4`）和 `spice-vdagent`/`spice-vdagentd` 才能使用剪贴板与桌面鼠标。备用：**浏览器打开 `http://localhost:6080/`**（内置 noVNC）或任意 VNC 客户端连 `localhost:5900`；guest 里装 xrdp 后用 `mstsc` 连 `localhost:13389`；ssh 在 `localhost:2222`。选中运行中的 VM 实例行，底部会显示这些地址。
- **快照**：和其他镜像一样的快照树（`o` 打开）；VM 的快照是 qcow2 backing 链，创建/回滚/删除叶子都支持。带子节点的快照暂不支持合并删除。
- **磁盘**：qcow2 是稀疏文件，只占实际用到的空间；第一层比基础盘大时，guest 首次启动会自己把根分区和文件系统扩到该大小（LXD 镜像自带 growpart，已实测 4G→20G）。大小只在实例第一次建盘（或回滚到 base）时生效，之后不能在向导里再改。
- **配置**：image.yaml 的 `vm:` 块可设 `memory`（默认 2G）、`cpus`（默认 min(4, 主机核数)）、`display`（`spice` 默认 / `window` / `vnc` / `none`）；`--accept-defaults` 会尊重这里的显式设置。
- **关于 `window` 模式**：仅保留兼容，只做了最小环境微调（`SDL_VIDEO_X11_XINPUT=0` + `SDL_MOUSE_RELATIVE_MODE_WARP=1` + `SDL_VIDEO_X11_WMCLASS=omloader`，让 SDL 尝试 warp 相对鼠标并给 WSLg 一个 WM_CLASS 用于应用分组）。WSLg 的 `rdprail-shell`/XWayland 仍无法给 QEMU SDL 窗口提供原生标题栏、拖动/最大化/关闭、指针同步与剪贴板：QEMU 11.2 的 SDL UI 本身不实现剪贴板，XWayland 也不发 `XI_RawMotion`，属上游限制，QEMU 参数无法根治。需要原生窗口手感请用默认的 `spice`。
- **限制**：无 GPU 加速（软件渲染）；LXD 镜像自带的 incus-agent 在这里不运行，启动日志里会有一两行 agent 报错，无影响。Alpine 的 cloud 变体应用向导时键盘模块会报错、主机名要重启后才生效（Alpine 的 hostname 服务早于 cloud-init），账户和时区正常。

## 导入本地 rootfs

把本地的 rootfs（如 `wsl --export` 出的 tar）导入成快照模型。**官方发行版直接在线拉取即可（Pull 界面的 `wsl-distros` 源）**，本地导入用于自己定制过的发行版：

- **TUI**：Pull 界面来源列表按 **`i`**，填 tar 路径 + 镜像名。发行版默认挂载了 Windows 磁盘（`/mnt/c` 等），所以先在 PowerShell 里 `wsl --export <发行版> C:\tmp\x.tar`，表单里直接填 `/mnt/c/tmp/x.tar` 即可。（guest 在自己的挂载命名空间里，**看不到** `/mnt/c`，除非显式绑定。）若你关掉了 automount（`/etc/wsl.conf` 里 `[automount] enabled=false`），则把 tar 复制到 `\\wsl$\oci-wsl-loader\omloader\`，填 `/omloader/x.tar`。
- **CLI**：`omloader import wsl ROOTFS.tar --name <镜像名> --out <images-root>`（走同一套清洗 + squashfs 流程）。

这样 WSL 官方 Ubuntu / Debian 也能享受只读 base + COW 快照 + 并行实例。

---

## 存储与配置位置

本系统以 **root** 身份运行（登录直达 TUI），全部数据统一放在 **`/omloader`** 下——Windows 资源管理器里可直接访问 `\\wsl$\oci-wsl-loader\omloader` 并**整体备份**这个文件夹。

| 数据 | 默认位置 | 命令行覆盖 |
|------|--------|-----------|
| 镜像 rootfs | `/omloader/images` | `--images-root DIR` |
| 快照树（含每实例 `<镜像>-N`） | `/omloader/snapshots` | `--snap-root DIR` |
| 数据卷 | `/omloader/data` | `--data-root DIR` |
| 拉取缓存 | `/omloader/cache` | `cache.path` |

- 快照树按 `image[: "-"+实例后缀]` 组织：实例的快照在 `<snap-root>/<镜像>-<后缀>/`，与默认实例（镜像本身，`<snap-root>/<镜像>/`）分开。
- 全局配置在 `omloader.yaml`，用 `-c <file>` 显式传入；未提供时用编译进引擎的内置默认（`configs/defaults.yaml`）。

---

## 诊断与排障

启动或附加出问题时，先跑两个自检：

```bash
sudo omloader.bin doctor           # 宿主工具 / machined / loop / 镜像目录一次查完
sudo omloader.bin boot-wsl list    # 列出在跑的 guest 及实例号，方便 attach
```

- **`doctor`**：报 `binary: systemd-nspawn` 等 OK/FAIL，loop 设备数、machined 是否活跃、images root 是否可达；缺工具会给安装提示（如 `sudo pacman -S systemd-container`）。
- **`boot-wsl shell`** 启动前预检宿主工具和镜像完整性，缺 `base.squashfs` 或二进制时给**明确中文错误**，而不是深处的 mount 报错。
- **loop 不够**：报 `no loop devices`，逐个 `machinectl terminate` 退出实例释放。

**常见问题：**
| 现象 | 处理 |
|------|------|
| 报 `no loop devices` | 并行实例太多，退出一些释放 loop 设备 |
| 快照操作被拒 | 该实例还在跑，先 `machinectl terminate <机器名>` 再管快照 |
| shell 说 "not booted" 却重新 boot | entrypoint 的 `sleep N` 太短已自行退出；测 attach 用长 sleep（如 `sleep 600`）并保持 boot 进程存活 |
| 清理残留 | `pkill -x <二进制名>`（不要用 `-f` 匹配自己），确认 `mount` 无 `/newroot`/`omloader` 残留 |

---

## 最佳实践速查

1. **日常多开用 TUI**：Enter 附加 / `n` 新建实例（可起名）；不用记命令行。
2. **进 guest 用 `shell`**：`omloader s <镜像>` 一条命令，附加优先、无则启动。
3. **网络默认 `host`**：最省事、互通；需要隔离再换 `veth`/`none`。
4. **改动前打快照**：给实例打 `my-checkpoint`，出问题 `revert` 秒回。
5. **多实例各管各的快照**：`o` 弹选择器选实例，`snapshot list <镜像>-N` 管实例 N。
6. **多 shell 进同一实例**：跑 N 次 `omloader shell <镜像>`，全部并行进同一个 guest。
7. **loop 设备是上限**：8 个 loop，最多约 8 个并行系统，超了逐个退出。
8. **快照前先退出实例**：快照管理在实例停掉后才能做。
