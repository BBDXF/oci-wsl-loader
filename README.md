# oci-wsl-loader

在 WSL2 里把 LXD 容器 / OCI 镜像 / WSL 官方发行版 rootfs **当作一个独立系统直接启动**：共享 WSL 内核 + 隔离 namespace，只读 base + COW 快照，带在线拉取、多实例并行、Shell 直达和 TUI 管理。

> 不依赖 Docker，不搞端口映射——它是把容器 rootfs 挂成一个可 boot 的独立系统，跑在 WSL 内核上。引擎基于 [oci-metal-loader](https://github.com/BBDXF/oci-metal-loader)，源码在 `omloader/`（WSL 适配层）。

## 快速开始

```bash
# 1. 构建产物（或直接下 CI release）
sudo bash scripts/build-minimal-rootfs.sh

# 2. 在 Windows PowerShell 里导入
wsl --import oci-wsl-loader <安装目录> dist/minimal-rootfs.tar
wsl -d oci-wsl-loader     # 登录直达 TUI
```

> **Guest 启动前置（一次性，Windows 侧）**：WSL ≥ 2.9 默认按发行版隔离 cgroup
> （`isolateDistroCgroup`），导致发行版内 guest boot 读不到 cgroup 控制器列表
> （`Failed to determine supported controllers: Protocol driver not attached`）。
> 在 `%USERPROFILE%\.wslconfig` 加入后 `wsl --shutdown` 重启：
>
> ```ini
> [wsl2]
> isolateDistroCgroup = false
> ```
>
> 只影响发行版的 cgroup 视图，官方选项、可逆。

## 目标与解决的问题

给 WSL2 用户一个"**装进去就是 TUI 的发行版**"：

- `wsl --import` 导入一个自足的发行版，登录后直接出现管理 TUI——在线拉镜像、建快照、启动、多实例并行，全在一个界面。
- **不依赖 Docker daemon，不做端口映射**：把容器/rootfs 挂载成只读 base + COW 快照，用 nspawn 在共享 WSL 内核上启动 guest 自己的 init。guest 是一个完整可 boot 的系统。
- 与 `wsl -d` 生态对齐：`omloader shell <镜像>`（别名 `s`）一条命令直达 guest shell。

## 核心能力

- **独立系统启动**：容器/rootfs 挂成只读 base + overlayfs COW，nspawn 在共享 WSL 内核上启动 guest 自己的 init。
- **快照与回滚**：COW 快照，回滚 = 删 COW 层，几秒还原。
- **在线拉取**：simplestreams（linuxcontainers / Ubuntu）和 **WSL 官方发行版源**（微软 `wsl --list --online` 同一份目录：Ubuntu、Debian、Kali、Arch、Fedora、openSUSE、AlmaLinux 等）拉真实发行版，sha256 校验；也能导入本地 `wsl --export` 的 rootfs。
- **虚拟机镜像（嵌套 KVM）**：LXD VM 镜像（含带桌面的 Ubuntu 等）在 WSL 里用 QEMU/KVM 运行，同样有只读 base + 快照树（qcow2 backing 链）、多实例；桌面默认通过 QEMU 的 **SPICE** 输出，用 Windows 上的 `virt-viewer` 连 `spice://<WSL内部IP>:5930`（启动时 banner / TUI 打印实际地址，无内部 IP 时回退 `localhost`；原生窗口标题/拖动/最大化/关闭、鼠标同步、剪贴板共享，guest 装 `spice-vdagent` + 桌面）。也可用内置 noVNC 网页 `http://localhost:6080/` 或 VNC 客户端 `localhost:5900`。需要 `.wslconfig` 里 `nestedVirtualization=true`。
- **多实例并行**：同一镜像按 `--index N` 开多个独立实例，各有挂载点与持久快照树。
- **Shell 直达**：`omloader shell <镜像>`（别名 `s`）一条命令进入 guest shell，像 `wsl -d`。
- **管理 TUI**：列表 / 快照树 / 拉取 / 多实例附加，都在一个界面完成。

## 存储与配置位置

本系统以 **root** 身份运行（登录直达 TUI），全部数据统一放在 **`/omloader`** 下——Windows 资源管理器里可直接访问 `\\wsl$\oci-wsl-loader\omloader` 并**整体备份**这个文件夹。

| 数据 | 默认位置 | 命令行覆盖 |
|------|--------|-----------|
| **镜像 rootfs** | `/omloader/images` | `--images-root DIR` |
| **快照树**（含每实例 `<镜像>-N`） | `/omloader/snapshots` | `--snap-root DIR` |
| **数据卷** | `/omloader/data` | `--data-root DIR` |
| **拉取缓存** | `/omloader/cache` | `cache.path` |

- 快照树按 `image[:"-"+index]` 组织：实例 N 的快照在 `<snap-root>/<镜像>-N/`，与镜像本体（index 0）分开。
- **配置文件**：全局配置在 `omloader.yaml`，用 `-c <file>` 显式传入；未提供时用编译进引擎的内置默认（`configs/defaults.yaml`）合并 sources.yaml。
- 每个 CLI 命令都接受 `--images-root`/`--snap-root`/`--data-root`/`-c` 覆盖默认值。

## 文档

- **`USER_GUIDE.md`** — 完整使用指引与最佳实践：安装、TUI 全键位、CLI 命令、并行实例、网络、快照、诊断排障。**新用户从这里开始。**
- `DESIGN.md` — 设计 / 决策 / MVP 范围
- `FEASIBILITY.md` — 端到端可行性测试与已知缺口

## 来源

基于 [oci-metal-loader](https://github.com/BBDXF/oci-metal-loader) 引擎**复用 + WSL 适配**而来：

- 引擎源码在 `omloader/`（保留原始名以与上游引用一致），负责"镜像加载 + 快照"模型。
- 本项目只增加一层 **WSL 适配**：把裸机用的模型接到 WSL2——共享内核 + nspawn 启动、多实例并行、Shell 直达、网络模式。

## 限制

- **只支持系统镜像**：LXD / 完整系统 rootfs（有自己的 init）。Docker Hub 应用容器镜像（单进程、靠 entrypoint、需端口映射）不在范围内，默认隐藏；引擎里的 `pull docker:` 代码仍保留，在自己的 `sources.yaml` 里把 `dockerhub` 设为 `enabled: true` 可恢复（需自备 `crane`，实验性）。
- **容器 guest 共享 WSL 内核**；需要自己的内核 / 内核隔离 / 图形桌面请用 VM 镜像（QEMU/KVM，无 GPU 加速，软件渲染）。
- **启动需 root**：管理（拉取/快照/TUI）免 root；启动 guest（挂载 + nspawn）需 root。
- **无 GPU / 桌面加速**：跑 WSLg 桌面需在 guest 内自行复刻 Mesa D3D12 图形栈。
- **架构绑定**：最小 rootfs 捆绑的 nspawn 来自构建宿主（Arch），产物跨架构需在对应宿主重跑构建脚本。
- **快照不热管理**：快照在 boot 前/后管理，不是 guest 运行中打。

## License

GPL-3.0（引擎继承自 [oci-metal-loader](https://github.com/BBDXF/oci-metal-loader)）。

- **cloud-images source**: official cloud qcow2 images (Ubuntu, Debian, Fedora, Arch, AlmaLinux, Rocky, CentOS Stream, Alpine, FreeBSD) listed from the distributors' own catalogs and imported as VMs, with verified CN mirrors (see USER_GUIDE).
