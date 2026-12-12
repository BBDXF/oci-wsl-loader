# WSL Turnkey Distro Manager — 设计文档

> 在 WSL2 内构建一个"即装即用"的最小发行版，启动直达 omloader 风格 TUI，
> 统一管理 LXD 容器 / LXD VM / OCI 镜像，带快照与在线拉取，对 Windows 零打扰。
> 非裸机 metal 体验（明确排除）。

---

## MVP 总结（本项目的核心与最突出的优点）

**本项目最核心、最突出的优点是：把 LXD container / OCI 镜像附加到 WSL kernel 上直接启动。**

- 共享 WSL 内核 + 独立 rootfs（namespace），性能高、轻量、启动秒级；
- 只读 base + COW 快照，回滚 = 删层即恢复；
- 在线拉取镜像 + TUI 管理，对 Windows 零打扰；
- 开箱直达 TUI，无需额外安装系统。

**其余候选卖点已收敛排除**：QEMU/KVM 嵌套 VM（二次虚拟化开销 + 无 GPU）、
硬件直通（嵌套场景基本死路）、内核定制（性价比极低，stock 已够）、
鼠标键盘/桌面体验（非优势）。

> 因此 MVP 范围为：**最小 rootfs + systemd-nspawn/namespace 容器引导 +
> overlayfs COW 快照 + simplestreams 在线拉取 + TUI**。
> VM 仅作可选二期（非 Linux / 自定义内核场景）。

> **✅ 状态（2026-12）：MVP 已端到端验证并在真实 WSL2 内核上跑通**。
> - `sudo ./test/feasibility.sh`（import → boot-wsl → snapshot create/revert → 快照链，无遗留挂载）。
> - `scripts/build-minimal-rootfs.sh` 打出自足最小发行版 `dist/minimal-rootfs.tar`（约 13M）：
>   busybox + 静态引擎 + 捆绑宿主 `systemd-nspawn` 及其动态依赖（`ldd` 自动检测），
>   登录即直达 TUI（`/root/.profile`），该 rootfs 内部也能经 `boot-wsl` 启动 guest。
>   容器内 `boot-wsl --dry-run` 生成的 overlay 计划与宿主逐字一致。
> - **WSL 官方发行版复用已实测**：新增 `import wsl`，对 `wsl --export` 的 Ubuntu-26.04 rootfs
>   清洗（移除 7 个 `wslXXXXXX/` 保留目录 + `/etc/wsl.conf`）后打包 base.squashfs + image.yaml，
>   经 `boot-wsl` 在 WSL 内核上**真实启动完整 Ubuntu 26.04.1 LTS systemd guest**；
>   guest 优雅退出后无残留挂载（逆序卸载逻辑正确）。

### 镜像来源：复用 WSL 官方发行版（一个实际优势）

把 `wsl --list` 里的官方发行版（Ubuntu/Debian 等 rootfs）当作现成容器 rootfs 直接启动，
享受快照 + TUI 管理。要点：

- **天然同构**：WSL 发行版本质就是可导入的 rootfs 镜像，与"rootfs 即容器"模型直接契合；
- **无需"转 OCI"**：本模型是"rootfs 当系统启动"，不是 Docker 分层语义，过一道 OCI 转换反而多余；
- **清洗步骤（必要适配）**：WSL rootfs 带 WSL 特化痕迹，启动前需处理：
  - 移除/忽略 `/etc/wsl.conf`（WSL 专用配置，可能干扰 init）；
  - 清理 `.bashrc`/profile 中检测 `WSL_DISTRO_NAME` 等 WSL 痕迹；
  - 清除 interop / automount 挂载约定（`/mnt/c` 等）；
  - systemd 状态交由 namespace 引导接管。
- **区别于 omloader 的现成镜像库**：用户不必依赖 simplestreams 拉取，可直接用 WSL 官方维护的
  成熟 rootfs，官方软件源 + 用户态工具齐全。

> 注：此为现成素材复用，不是 WSLg GPU 投影能力 —— WSL 发行版 rootfs 在容器里同样不自动继承
> 宿主用户态的 Mesa D3D12 图形栈（CPU 性能与 Ubuntu 相当，GPU 加速需自行在容器内复刻 Mesa 配置）。

---

## 最终价值主张

**同时支持 LXD 与 WSL 两类镜像的引导启动 + 统一分层文件管理（只读 base + COW 快照），
给用户一套统一的 TUI 镜像管理体验。后期可选基础 KVM 支持作为扩展方向。**

三层递进：
1. **双镜像源引导**：LXD container / OCI 镜像 + WSL 官方发行版 rootfs，统一启动成独立系统；
2. **分层文件管理**：同一套只读 base + COW 快照模型覆盖两类镜像，回滚 = 删层即恢复；
3. **后期基础 KVM（可选）**：非主线，作为"非 Linux / 自定义内核 / 内核隔离"场景的扩展方向。

> MVP 聚焦第 1、2 层（LXD + WSL 镜像引导 + 分层管理），KVM 作为后期扩展，不进 MVP。

### 镜像源选型策略（按用途分工）

| 场景 | 优先 base | 理由 |
|---|---|---|
| 无头 / CLI / 服务（不用 WSLg） | **LXD container** | 轻、快、快照简单，GPU 无关 |
| 桌面 / GUI（需图形） | **WSL image** | rootfs 与 WSL 环境同源，用户态接近宿主，接入 WSLg 更顺 |

- 桌面优先用 WSL image，是顺着它"同源、配置接近宿主图形栈"的天然优势，而非权宜；
- 保留预期：即便 base 是 WSL image，作为独立 rootfs + namespace 启动，仍需要做一次
  与 WSLg 图形栈的对接（不是自动零配置继承）；
- 价值：把复杂度最高的图形场景放到最省事的 base 上，产品使用心智更清晰。

---

## 1. 已锁定的核心决策

| 决策 | 结论 |
|---|---|
| 内核 | **复用 stock WSL 内核**；仅特定驱动需求时才自编译 |
| 平台 | **自建最小 rootfs**（busybox + 静态 Go 引擎），**无 Debian** |
| 引擎 | **自建轻引擎**，借鉴 omloader 模型（只读 base + COW 快照 + 在线拉取 + TUI） |
| 容器/OCI | **独立系统启动**：共享 WSL 内核 + namespace（systemd-nspawn），**无 docker daemon / 端口映射** |
| VM | **QEMU/KVM 嵌套虚拟化**（`kvm-vm` 型），**不用 kexec**（WSL 内不可行） |
| 镜像生态 | simplestreams 客户端（images.linuxcontainers.org 风格）+ 镜像源/代理 + sha256 校验 + 离线模式 |
| 快照模型 | 只读 base + COW，回滚 = 删 COW/upper 层 |

---

## 2. 顶层架构

```
┌─ Windows 侧（一次性配置）─────────────────────────┐
│  .wslconfig  [wsl2]                              │
│    nestedVirtualization=true   # 仅跑 VM 才需要    │
└─────────────────────────────────────────────────┘
┌─ WSL2 内核（复用 stock，基本不动）─────────────────┐
│  dm-snapshot / overlayfs / squashfs /            │
│  virtio / vsock / KVM(=m, x86)                   │
└─────────────────────────────────────────────────┘
┌─ 你的自定义最小 rootfs（真正的工程主体）───────────┐
│  busybox = /init + debug shell                   │
│  静态 Go 引擎 = TUI + 快照 + 拉取 + 引导            │
│    ├ 容器/OCI → systemd-nspawn（共享内核 + ns）    │
│    └ VM       → QEMU/KVM（仅此型需嵌套）           │
└─────────────────────────────────────────────────┘
```

---

## 3. 镜像存储层（借鉴 omloader 精髓）

```
images/<name>/
  base.squashfs   容器/OCI，只读 + sha256 校验
  base.raw        VM，只读 + sha256 校验
snapshots/<name>/
  tree.json       快照链
  <id>.cow        VM 快照（dm-snapshot）
  <id>/{upper,work}  容器快照（overlayfs）
data/<name>/<vol> 持久数据卷（独立于系统层）
cache/            拉取缓存
```

**不变式**：base 只读且永不被修改；快照永不因启动而改变；回滚 = 丢弃 COW/upper 层。

---

## 4. 各运行模型

### 4.1 容器 / OCI（独立系统启动）
- 共享宿主（WSL）内核，运行在独立 namespace 中。
- 引导：`systemd-nspawn` 或手写 namespace + pivot_root。
- init fallback 三档：带 systemd → busybox-init → 无 init（注入 debug shell）。
- 无 docker daemon、无端口映射、无多容器网络。

### 4.2 VM（QEMU/KVM 嵌套）
- 用自己的内核（Windows/BSD/自定义内核 Linux），跑在 WSL 内的 QEMU VM。
- 需要 `nestedVirtualization=true`；仅 x86 可用（ARM64 硬件只到 EL1，无嵌套 KVM）。
- 控制台为 cage + SDL 软件渲染（无 vfio/GPU 加速）。

---

## 5. 价值主张（可写进 README / 产品介绍）

> 在一个 TUI 里，容器和 VM 统一管理，共享一套只读 base + COW 快照模型，
> 在线拉镜像、删层即回滚。所有东西跑在 WSL VM 内部，对 Windows 零打扰。
> VM 用于容器给不了的场景（非 Linux / 自定义内核 / 内核级隔离）。

**独特卖点**：
1. 对 Windows 零打扰（统一在 WSL 环境内，不碰 Hyper-V 控制台/网络/桌面 GPU）
2. 统一管理：一套快照模型覆盖容器 + VM（胜过 incus 的复杂存储模型）
3. 镜像即系统、随拉随用、回滚即恢复
4. 资源省：不额外占 Windows 桌面会话资源（但**非**性能优势，避免宣传成性能更强）

**明确不做的卖点**（避免烧钱在死路上）：
- ❌ GPU 直通（嵌套 KVM 的 vfio 直通，VM 平台层基本不支持）
- ❌ USB 直通（WSL 答案应为 `usbipd-win`，非嵌套 VM 直通）
- ❌ 鼠标键盘作为亮点（cage + SDL 软件渲染，只是"能用"非"好用"）
- ❌ 性能比裸 Hyper-V 快（嵌套有开销）

---

## 6. MVP 路径

第一阶段砍掉 VM 引导，聚焦差异化核心（**全部已实现并验证**）：

1. **最小 rootfs**：busybox + 静态 Go TUI，`wsl --import` 导入即直达 TUI ✅
   （`build-minimal-rootfs.sh`，自足：捆绑 nspawn+deps，`var/lib/omloader` 持久化）
2. **镜像存储层**：只读 base + overlayfs COW + 快照树 + 回滚 ✅
3. **OCI 引导**：systemd-nspawn + init fallback（最大创新点 & 最大坑）✅
4. **在线拉取**：simplestreams 客户端 + sha256 + 离线 ✅
5. **TUI**：列表 + 快照树 + 确认对话框，WSL 内 boot 自动路由到 boot-wsl ✅

第二阶段（验证核心后再加）：QEMU/KVM VM 引导 + 嵌套虚拟化配置。

---

## 7. 关键风险与限制

- **omloader 为参考**：仅测试于 QEMU/OVMF，未上真机；我们借模型自建，不依赖其实现
- **嵌套虚拟化**：x86 才可用；ARM64 无嵌套 KVM（硬件限制）
- **VM 内 VM**：QEMU/KVM 有二次虚拟化开销，VM 性能受限
- **OCI 无 init 镜像**：需注入入口点，是最不确定的部分
- **"零配置"边界**：Linux 侧可做到，但 WSL 侧仍需一次性 `.wslconfig` + 嵌套虚拟化开关
- **"不维护 WSL"部分成立**：镜像/快照层自管理，但 WSL 本体仍偶发 `wsl --update`
