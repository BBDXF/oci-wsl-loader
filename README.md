# oci-wsl-loader

在 WSL2 里把 LXD 容器 / OCI 镜像，以及 WSL 官方发行版 rootfs，**当作一个独立系统直接启动**（共享 WSL 内核 + 隔离 namespace），带只读 base + COW 快照、在线拉取和 TUI 管理。

> 这个名字常被误读为"又一个 Docker 镜像加载器"——其实不是。它**不依赖 Docker daemon**，不搞端口映射，而是把容器 rootfs 挂成一个独立的启动系统，跑在 WSL 内核上。见下方"核心卖点"。

本仓库是基于 [oci-metal-loader](https://github.com/BBDXF/oci-metal-loader) 引擎复用过来的，只增加了一个 **WSL 适配层**：把裸机用的"镜像加载 + 快照"模型接到 WSL2 上。引擎源码在 `omloader/`（原始名，保留以保持与上游引用一致）。

---

## 目标

给 WSL2 用户一个"**装进去就是 TUI 的发行版**"：

1. 下载一个自足的 WSL 发行版（`oci-wsl-loader-minimal-rootfs.tar`）；
2. `wsl --import` 导入，`wsl -d` 进入；
3. 登录后直接出现管理 TUI——在线拉镜像、建快照、启动，都在这个界面里完成。

你不需要在 Linux 里手动安装任何东西，也不需要 Docker。

---

## 核心卖点

- **独立系统启动，不是容器编排**：LXD 容器 / OCI 镜像被挂载成只读 base + overlayfs COW 快照，再用 systemd-nspawn 在共享 WSL 内核上启动 guest 的系统 init。和 Docker 完全不同的思路——guest 是一个完整可 boot 的系统，有自己的 init/systemd。
- **快照与回滚**：只读 base 之上做 COW 快照；回滚 = 删掉 COW 层，几秒内还原。
- **在线拉取**：simplestreams 拉取真实发行版镜像，sha256 校验，无需 root。
- **WSL 官方发行版也能用**：把 `wsl --export` 出来的 Ubuntu / Debian rootfs 清洗后导入成同一个快照模型。
- **管理 TUI**：列表、快照树、确认对话框，WSL 里 boot 自动走 nspawn，guest 退出后回到 TUI。
- **多镜像并行**：overlay/squashfs 挂载点按镜像隔离，多个不同镜像可同时 boot（`boot-wsl --network=host|veth|none` 选网络模式）。

---

## 快速开始

```bash
# 构建产物（或直接下 CI 的 release 产物）
sudo bash scripts/build-minimal-rootfs.sh

# 导入到 WSL2（在 Windows PowerShell 里）
wsl --import oci-wsl-loader <安装目录> dist/minimal-rootfs.tar
wsl -d oci-wsl-loader
# → 登录直达 TUI
```

---

## 优势

- **零安装零依赖**：最小发行版自足，内置静态引擎 + systemd-nspawn，开箱即用。
- **复用现成镜像**：LXD / OCI / WSL 官方 rootfs，不用专门造镜像格式。
- **轻量**：只读 base + COW，磁盘和内存开销小。
- **对 Windows 零打扰**：不装 Docker，不设端口映射，跑在 WSL 内核的隔离 namespace 里。
- **秒级启动**：容器/rootfs 直接挂载启动，比嵌套虚拟化快得多。

---

## 限制

- **共享 WSL 内核**：guest 用 WSL 的内核，不是自己的内核；需要自定义内核 / 内核隔离的场景不支持（那些是 KVM 的二期方向，不在本项目的 MVP）。
- **需要 root 才能启动**：管理（拉取 / 快照 / TUI）无需 root；但启动 guest（挂载 + nspawn）需要 root。
- **无 GPU / 桌面加速**：跑桌面（WSLg）需在 guest 内自行复刻 Mesa D3D12 图形栈。
- **架构绑定**：最小 rootfs 里捆绑的 systemd-nspawn 来自构建宿主（Arch），产物是"构建宿主架构"自足的——跨架构 / 跨发行版打包需在对应宿主上重跑构建脚本。
- **快照不热管理**：快照在 boot 前 / 后管理，不是 guest 运行中打（与引擎模型一致）。

---

## 完整技术报告

- `DESIGN.md` — 设计 / 决策 / MVP 范围
- `FEASIBILITY.md` — 端到端可行性测试与已知缺口

## License

GPL-3.0（引擎继承自 [oci-metal-loader](https://github.com/BBDXF/oci-metal-loader)）。
