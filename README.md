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

## 核心能力

- **独立系统启动**：容器/rootfs 挂成只读 base + overlayfs COW，nspawn 在共享 WSL 内核上启动 guest 自己的 init。
- **快照与回滚**：COW 快照，回滚 = 删 COW 层，几秒还原。
- **在线拉取**：simplestreams 拉真实发行版，sha256 校验；也能导入本地 `wsl --export` 的 rootfs。
- **多实例并行**：同一镜像按 `--index N` 开多个独立实例，各有挂载点与持久快照树。
- **Shell 直达**：`omloader shell <镜像>`（别名 `s`）一条命令进入 guest shell，像 `wsl -d`。
- **管理 TUI**：列表 / 快照树 / 拉取 / 多实例附加，都在一个界面完成。

## 文档

- **`USER_GUIDE.md`** — 完整使用指引与最佳实践：安装、TUI 全键位、CLI 命令、并行实例、网络、快照、诊断排障。**新用户从这里开始。**
- `DESIGN.md` — 设计 / 决策 / MVP 范围
- `FEASIBILITY.md` — 端到端可行性测试与已知缺口

## 限制

- **共享 WSL 内核**：guest 用 WSL 内核，需要自定义内核 / 内核隔离的场景不支持（那是 KVM 二期方向）。
- **启动需 root**：管理（拉取/快照/TUI）免 root；启动 guest（挂载 + nspawn）需 root。
- **无 GPU / 桌面加速**：跑 WSLg 桌面需在 guest 内自行复刻 Mesa D3D12 图形栈。
- **架构绑定**：最小 rootfs 捆绑的 nspawn 来自构建宿主（Arch），产物跨架构需在对应宿主重跑构建脚本。
- **快照不热管理**：快照在 boot 前/后管理，不是 guest 运行中打。

## License

GPL-3.0（引擎继承自 [oci-metal-loader](https://github.com/BBDXF/oci-metal-loader)）。
