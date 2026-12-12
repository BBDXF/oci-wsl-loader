# MVP 可行性验证报告（feasibility）

日期：2026-12-11
环境：WSL2（Arch Linux, kernel `6.18.54.1-microsoft-standard-WSL2`, x86_64）
工具：go 1.27, busybox 1.36, mksquashfs 4.7, systemd-nspawn 262, overlayfs 支持。

## 结论：核心价值主张在真实 WSL2 上可行 ✅

要验证的差异化核心（DESIGN.md MVP 总结）：
> 把 LXD container / OCI 镜像附加到 WSL kernel 上直接启动，
> 带只读 base + COW 快照 + 回滚 = 删层即恢复。

已在真实 WSL2 内核上端到端跑通（`test/feasibility.sh`）。

## 验证内容（逐项结果）

### 1. overlayfs COW 在 WSL kernel 上可用 ✅
```
mount -t overlay -o lowerdir=.../lower,upperdir=.../upper,workdir=.../work overlay /mnt
```
读 base + 写 upper 均正常。

### 2. LXD rootfs 导入成只读 base + COW ✅
`omloader import lxd` 产出：
```
images/busybox-test/base.squashfs   只读 base
images/busybox-test/image.yaml      snapshots.mode: overlayfs
```

### 3. boot-wsl：共享内核 + namespace 启动 guest ✅
```
OMLOADER: overlay root ready at /newroot (layers=1), init=/sbin/init
░ Spawning container newroot on /newroot.
GUEST_BOOT_OK version=BASE-V0 hostname=newroot
Container newroot has been shut down.
```
- 复用 `BuildPlan` + `ExecuteOverlay` 挂载 base.squashfs + overlay COW；
- `systemd-nspawn` 在共享 WSL 内核、独立 namespace 启动 guest，无 docker/端口映射；
- 引擎 `SelectInit` 三档 fallback（entrypoint → /sbin/init → /bin/sh）生效；
- guest 退出后逆序卸载，遗留挂载 = 0。

### 4. 快照 create / revert（回滚 = 删 COW 层）✅
```
snapshot create v1: ok
snapshot revert v1: ok (old live state discarded)
tree: base → ● v1(id=n1) → current
```
`tree.json` 持久化快照链（`base_sha256`, `nodes: n1 → v1`），V2 改动被丢弃、
下次启动从 v1 重新开始。改动 + 完整性守卫（"nothing to snapshot"）均正确。

### 5. 在线拉取（simplestreams）+ 真实镜像启动 ✅
```
pull lxc:alpine/3.22 --name alpine-test    →  pull: alpine:3.22:amd64 ... (3.3 MiB)
                                              pull: sha256 verified: 2970d5cb...
                                              imported: ../images/alpine-test
boot-wsl --image alpine-test              →  systemd-nspawn ... -- /sbin/init
                                              （Alpine busybox init 启动 getty，guest 存活）
```
- 从 images.linuxcontainers.org 在线拉取真实发行版镜像，sha256 校验通过；
- 真实 Alpine 镜像经 `boot-wsl` 在共享 WSL 内核上启动成功；
- Alpine 上 `snapshot create/revert base` 同样工作。

### 6. TUI → boot-wsl 路由 ✅（已接线）
- `runTUI` 的 boot 动作在 WSL 内自动把容器镜像路由到 `boot-wsl`（nspawn），
  而非 bare-metal 的 `runBoot`（switch_root）；
- 容器 guest 运行返回后 TUI `continue` 回到 TUI（而非 `return 0` 当 kexec 交接完成）；
- 通过 `inWSL()`（检测 `/proc/version` 的 microsoft-standard-WSL2）判定运行平台。

## 新增代码（相对引擎）

| 文件 | 说明 |
|---|---|
| `omloader/cmd/omloader/boot_wsl.go` | WSL 适配层：BuildPlan+ExecuteOverlay → systemd-nspawn，退出后清理挂载 + 释放 in-use 锁；`inWSL()` 平台检测 |
| `omloader/cmd/omloader/main.go` | 注册 `boot-wsl` 命令 + usage |
| `omloader/cmd/omloader/tui.go` | TUI 的 boot 动作在 WSL 内路由到 `boot-wsl`（容器），返回后回 TUI |
| `omloader/internal/snapmgr/lock.go` | 新增 `Store.ClearInUse()`（WSL 内 boot 结束归还快照管理权） |
| `test/feasibility.sh` | 可复现端到端测试 |

## 已知缺口 / 后续待办

> 本清单随进度更新。此前列的"cache 需 root"、"最小发行版打包"已完成：
> - cache 已配到用户可写路径（`storage.cache`，见 `configs/sources.yaml`），`pull` 无需 root ✅
> - 最小发行版打包已完成：`scripts/build-minimal-rootfs.sh` → `dist/minimal-rootfs.tar`
>   （busybox + 静态引擎 + 捆绑 nspawn+deps + 直达 TUI）✅

1. **TUI 交互实测未做**：代码已接线（boot 路由到 boot-wsl），但没在真实 TTY 里
   手动点过 boot/快照/拉取（无 TTY 环境，无法交互验证）。
2. ~~**WSL 官方发行版 rootfs 清洗未实测**~~ ✅ 已完成：新增 `import wsl` 子命令，
   对 `wsl --export` 的 Ubuntu-26.04 rootfs 实测——移除 7 个 `wslXXXXXX/` 保留目录 +
   `/etc/wsl.conf`，打包 base.squashfs + image.yaml，经 `boot-wsl` 真实启动完整
   Ubuntu 26.04.1 LTS systemd guest；guest 优雅退出后无残留挂载。
3. **最小 rootfs 容器内真实 nspawn boot 未测**：嵌套 WSL2 容器无 loop 设备（`--bind=/dev`
   引发 pty 冲突）；真实 WSL 里直接跑在 kernel 上有 `/dev/loop*`，应可在导入的 wsl-oci
   发行版里实测。
4. **桌面 + WSLg**：容器跑桌面需在 guest 内复刻 Mesa D3D12 用户态（DESIGN.md 已标注，
   非本项目主线）。
5. **KVM VM 引导**：二期扩展（非 Linux / 自定义内核 / 内核隔离场景），不进 MVP。

## 复现方式

```bash
sudo ./test/feasibility.sh   # 期望末尾输出 FEASIBILITY: PASS

# 在线拉取 + 真实镜像启动
sudo omloader/omloader.bin pull lxc:alpine/3.22 --name alpine-test --out images
sudo omloader/omloader.bin boot-wsl --image alpine-test --images-root images \
    --snap-root snapshots --accept-defaults
```
