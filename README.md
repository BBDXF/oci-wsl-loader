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

## 并行运行多个系统

WSL 是共享内核，所以**多个系统可以同时跑**，各自有独立的挂载点与命名空间。`boot-wsl` 用「镜像名 + 实例编号」区分每一个运行中的系统。

### 跑两个不同的系统（不同镜像）

```bash
sudo omloader.bin boot-wsl --image alpine --images-root ./images --snap-root ./snapshots --accept-defaults &
sudo omloader.bin boot-wsl --image ubuntu-wsl --images-root ./images --snap-root ./snapshots --accept-defaults &
```

两个不同镜像自动用不同的挂载点（`/newroot/alpine`、`/newroot/ubuntu-wsl`），互不干扰。

### 跑同一个系统的多个实例（同一镜像，如两个 Ubuntu）

```bash
# 实例 1
sudo omloader.bin boot-wsl --image ubuntu-wsl --index 1 --ephemeral \
    --images-root ./images --snap-root ./snapshots --accept-defaults
# 实例 2（另开一个终端）
sudo omloader.bin boot-wsl --image ubuntu-wsl --index 2 --ephemeral \
    --images-root ./images --snap-root ./snapshots --accept-defaults
```

- **`--index N`**：给实例唯一编号，挂载点变成 `/newroot/ubuntu-wsl-1`、`/newroot/ubuntu-wsl-2` 等，互不冲突。
- **`--ephemeral`**：同一镜像的多个实例**必须**加 `--ephemeral`，否则它们共用同一个快照写层（COW upper），两个写者会损坏数据。`--ephemeral` 让每个实例跑在独立的临时写层上，退出即丢弃。
- **TUI 里也能多开 + 附加**：Images 列表选中镜像按 **Enter**，如果实例已在跑就**直接附加**进 shell；多个在跑会弹选择器让你选；选 **new instance** 会自动开下一个空闲编号的实例（`--index N --ephemeral`）。日常多开不用记命令行。

**TUI 里也能开多实例 + 附加**：Images 列表选中镜像按 **Enter**，会像 `boot-wsl shell` 一样——实例在跑就**附加**进去（nsenter shell），多个实例在跑就弹选择器让你选，选 **new instance** 会自动开下一个空闲编号的实例（`--index N --ephemeral`）。所以日常多开可以直接在 TUI 里完成，不用记命令。

### 网络

```bash
--network=host    # 默认：共享 WSL 的 eth0（与宿主、其他系统同网段，直接互通）
--network=veth    # 每实例独立 veth 网卡（需要容器内 networkd 配 IP）
--network=none    # 完全隔离，无网络（只有 lo）
```

> host 模式最贴近 WSL"共享内核一起用"的定位：多个系统与宿主同网段、互相可直接访问（例如实例间走 IP 直连）。注意 host 模式共享网络栈，两个实例监听同一端口会冲突——需要的话用不同端口。

### Shell 直达 guest（像 `wsl -d` 一样）

想直接进某个系统的 shell，用 `omloader shell <镜像>`（别名 `s`）——**如果实例已在跑就附加进去，没跑就启动并保持交互**，不用重新 boot：

```bash
# 附加到已在运行的实例（或启动它并停在里面）——和 `wsl -d` 一样一条命令直达
sudo omloader.bin shell ubuntu-wsl
# 同镜像多实例：指定 index
sudo omloader.bin s ubuntu-wsl --index 1
# 完整写法（= boot-wsl shell）
sudo omloader.bin boot-wsl shell --image ubuntu-wsl
```

- `omloader shell <image>` 是 `boot-wsl shell` 的简短入口，行为一致：`shell ubuntu` 或 `shell --image ubuntu` 都行（位置参数直接当镜像名，贴 WSL 生态）。
- 通过 `systemd-machined` 找机器 Leader PID，再 `nsenter --mount --uts --ipc --pid` 进入 guest 的命名空间——busybox 和 systemd guest 都适用（`machinectl shell` 只对 systemd guest 有效）。
- 与"并发限制"不同，shell 附加**不占用新 loop 设备**，也不影响快照锁（实例已锁，退出后自然释放）。

### TUI 里导入本地 rootfs

TUI 的 Pull 界面除了在线拉镜像，还能导入本地 `wsl --export` 的 rootfs tar：在来源列表按 **`i`**，填 tar 路径 + 镜像名即可（走 `import wsl` 的同一套清洗 + squashfs 流程）。

### 并发限制

- **loop 设备**：WSL 宿主一般 8 个（`/dev/loop0-7`），每个运行的系统占 1 个挂只读 base。超出会报 `no loop devices`，需逐个退出释放。
- **快照**：快照管理（pull/snapshot/revert）在系统**全部退出后**才能做；有实例在跑时会被引用计数锁拒绝。

### 诊断与排障

启动或附加出问题时，先跑两个自检：

```bash
sudo omloader.bin doctor          # 一次检查宿主必备工具/ machined / loop 设备 / 镜像目录
sudo omloader.bin boot-wsl list   # 列出当前在跑的 guest 及其实例号，方便 attach
```

- **`omloader doctor`**：报 `binary: systemd-nspawn` 等 OK/FAIL，loop 设备数量、systemd-machined 是否活跃、images root 是否可达——缺哪个会给出安装提示（如 `sudo pacman -S systemd-container`）。
- **`boot-wsl shell`** 会在启动前预检宿主工具和镜像完整性，镜像缺失 `base.squashfs` 或二进制缺失时给出**明确的中文错误**，而不是深处的 mount 报错。
- **同镜像多实例**：`boot-wsl --index N` 若忘了加 `--ephemeral`，会警告共享 COW 写层会被并发写坏。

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
