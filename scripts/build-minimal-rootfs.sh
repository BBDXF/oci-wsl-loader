#!/usr/bin/env bash
# build-minimal-rootfs.sh — 打一个"开机直达 omloader TUI"的最小 WSL rootfs。
#
# 产出：dist/minimal-rootfs.tar（可直接 `wsl --import` 进 WSL2）
# 用：bash scripts/build-minimal-rootfs.sh
#   引擎不存在/源码较新时自动构建静态二进制；有 sudo 用 sudo tar（root 属主），
#   无 sudo 时退回 --owner=0 --group=0 打包并打印提示；sanity chroot 走 userns（无需 root）。
#   QEMU_PREFIX=<dir> 可选：QEMU 栈（二进制/libs/固件，见 2b2 节）从这样一个
#   文件系统根布局的目录取（usr/bin/qemu-system-x86_64、usr/lib、usr/share/...），
#   优先于宿主 PATH；ldd 用 LD_LIBRARY_PATH=$QEMU_PREFIX/usr/lib 解析。
#
# 说明：本项目核心卖点是"LXD/OCI 镜像附加到 WSL kernel 直接启动 + 快照 + TUI"。
# 这个 rootfs 就是用户的"发行版"：busybox 基础 + 静态 omloader 引擎，
# 登录后（wsl -d <distro>）直接进入 omloader TUI，无需装任何东西。
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
STAGE="$ROOT/build/wsl-rootfs"
DIST="$ROOT/dist"
OMBIN="$ROOT/omloader/omloader-static"
ENGINE_SRC="$ROOT/omloader"
# optional: filesystem-root-style dir the QEMU stack is sourced from (section 2b2)
QEMU_PREFIX="${QEMU_PREFIX:-}"
QEMU_PREFIX="${QEMU_PREFIX%/}"

# helper: staging runs as the current user; only the final tar (root-owned files in
# the archive) and the chroot sanity check want privileges. With sudo available use it;
# without it (rootless WSL) a userns chroot still runs the sanity check and tar records
# the current user's ids (wsl --import maps them to root anyway).
if [ "$(id -u)" -eq 0 ]; then SUDO=""
elif sudo -n true 2>/dev/null; then SUDO="sudo"
else SUDO=""; fi
in_chroot() { # run a command inside the staged rootfs (userns when not root; /dev/null + /dev/urandom are needed by the engine)
  local dev="$STAGE/dev"
  mkdir -p "$dev" 2>/dev/null || true
  if [ -n "$SUDO" ]; then
    $SUDO chroot "$STAGE" "$@"
  elif command -v unshare >/dev/null 2>&1 && unshare --user --map-root-user true 2>/dev/null; then
    # inside the userns we are root: device nodes can be created in the stage
    if [ ! -e "$dev/null" ]; then mknod -m 666 "$dev/null" c 1 3 2>/dev/null || : > "$dev/null"; fi
    if [ ! -e "$dev/urandom" ]; then mknod -m 666 "$dev/urandom" c 1 9 2>/dev/null || : > "$dev/urandom"; fi
    unshare --user --map-root-user chroot "$STAGE" "$@"
  else
    echo "WARNING: no sudo and no user namespaces; skipping chroot sanity check" >&2
    return 0
  fi
}

# helper: bundle one shared library — and its full recursive ldd closure — into
# the staged rootfs at the same path it has on the build host. Dedupes by
# canonical path, so core libs already staged (libc/ld.so/libm/libpthread class)
# are not re-copied. Libraries found under $QEMU_PREFIX are staged at their
# in-rootfs path (usr/lib/...) instead of the absolute build-host path.
declare -A LIB_SEEN
bundle_dep() {
  local lib="$1" rel canon dep
  [ -e "$lib" ] || return 0
  if [ -n "$QEMU_PREFIX" ] && [ "${lib#$QEMU_PREFIX/}" != "$lib" ]; then
    rel="${lib#$QEMU_PREFIX/}"
  else
    rel="${lib#/}"
  fi
  canon="$(readlink -f "$lib")"
  if [ -n "${LIB_SEEN[$canon]:-}" ]; then return 0; fi
  LIB_SEEN[$canon]=1
  install -Dm755 "$lib" "$STAGE/$rel"
  # ldd lines look like "<tab>libz.so.1 => /usr/lib/libz.so.1 (0x...)": take the resolved path
  for dep in $(ldd "$lib" 2>/dev/null | awk '$2=="=>" && $3 ~ /^\// {print $3}'); do
    bundle_dep "$dep"
  done
}

echo "==================== 1. prerequisites ===================="
# Build the static engine when it is missing (or older than the Go sources), so the
# README quick-start "just run this script" works on a fresh checkout. The binary is
# .gitignored; CI builds it itself and passes an up-to-date one, so this is a no-op there.
if [ ! -x "$OMBIN" ] || [ -n "$(find "$ENGINE_SRC" -name '*.go' -newer "$OMBIN" -print -quit 2>/dev/null)" ]; then
  if command -v go >/dev/null 2>&1; then
    echo "building static engine -> $OMBIN"
    VERSION_V="$(tr -d '[:space:]' < "$ENGINE_SRC/VERSION" 2>/dev/null || true)"
    [ -n "$VERSION_V" ] || VERSION_V="$(cd "$ENGINE_SRC" && git describe --tags --always 2>/dev/null || echo dev)"
    ( cd "$ENGINE_SRC" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION_V" -o "$OMBIN" ./cmd/omloader )
  else
    echo "build the static engine first: cd omloader && CGO_ENABLED=0 go build -o omloader-static ./cmd/omloader"; exit 1
  fi
fi
[ -x "$OMBIN" ] || { echo "static engine missing: $OMBIN"; exit 1; }
# a static busybox (download once, cache it)
BUSDIR="$ROOT/build/busybox-static"
BUSBOX="$BUSDIR/busybox"
if [ ! -x "$BUSBOX" ]; then
  mkdir -p "$BUSDIR"
  echo "downloading static busybox 1.35.0 ..."
  # primary + mirrors, with retries (busybox.net is sometimes slow/unreachable in CI)
  dl_ok=0
  for url in \
    https://busybox.net/downloads/binaries/1.35.0-x86_64-linux-musl/busybox; do
    : > "$BUSBOX"
    for try in 1 2 3; do
      echo "  try $try: $url"
      if curl -fsSL --connect-timeout 15 --max-time 60 -o "$BUSBOX" "$url"; then
        dl_ok=1; break 2
      fi
      sleep 3
    done
  done
  [ "$dl_ok" = 1 ] || { echo "download failed"; exit 1; }
  chmod +x "$BUSBOX"
fi
file "$BUSBOX" | grep -q "statically linked" || { echo "busybox is not static"; exit 1; }

echo "==================== 2. assemble rootfs ===================="
rm -rf "$STAGE"
mkdir -p "$STAGE"/{bin,sbin,etc,usr/local/bin,usr/local/lib/omloader,root,proc,sys,dev,tmp,run,mnt,opt,home,var/run,usr/sbin,usr/lib/systemd}

# busybox applets
cp "$BUSBOX" "$STAGE/bin/busybox"
# applets the omloader engine + systemd-nspawn need at runtime
# (second line: blkid/df/xz/gzip/... used by boot+import adapters and shell helpers)
for a in sh init mount umount mkdir ls cat echo env hostname ip sleep poweroff reboot login getty mdev setfont clear uname grep sed vi \
         nsenter unshare mknod mktemp readlink ln rm touch head tail od find du cmp stat id chmod chown tar timeout rmdir cp mv sort awk install xargs \
         blkid df gzip gunzip xz xzcat dirname basename mountpoint printf test cut tr sync \
         pidof kill ps free dmesg logger passwd adduser addgroup chpasswd su which; do
  ln -sf busybox "$STAGE/bin/$a"
done
# /sbin duplicates: WSL init hardcodes /sbin/mount for its per-session
# "mount -a" (/etc/fstab processing) — without it every boot prints
# "Processing /etc/fstab with mount -a failed." Relative targets must escape
# the dir: busybox lives in /bin only (no /usr/bin in this rootfs).
ln -sf ../bin/busybox "$STAGE/sbin/init"
ln -sf ../bin/busybox "$STAGE/sbin/poweroff"
ln -sf ../bin/busybox "$STAGE/sbin/mount"
ln -sf ../bin/busybox "$STAGE/sbin/umount"
ln -sf ../../bin/busybox "$STAGE/usr/sbin/mount"
ln -sf ../../bin/busybox "$STAGE/usr/sbin/umount"

# static omloader engine
cp "$OMBIN" "$STAGE/usr/local/lib/omloader/omloader"
ln -sf ../lib/omloader/omloader "$STAGE/usr/local/bin/omloader"

echo "==================== 2b. bundle systemd-nspawn + deps ===================="
# The WSL adapter boots guest images via systemd-nspawn on the host PATH. On a
# real WSL host this lives in the distro; inside this self-contained oci-wsl-loader
# distro we must carry our own. Copy the running host's nspawn and its dynamic
# deps (detected via ldd so versions always match). Omitting this makes the
# TUI render but guest boots fail with "systemd-nspawn: not found".
NSPAWN="$(command -v systemd-nspawn || true)"
if [ -n "$NSPAWN" ]; then
  install -Dm755 "$NSPAWN" "$STAGE/usr/sbin/systemd-nspawn"
  # copy every dynamic dependency nspawn resolves (skip vdso)
  for lib in $(ldd "$NSPAWN" | grep -oE '/[^ (]+' | grep -v vdso | sort -u); do
    rel="${lib#/}"
    install -Dm755 "$lib" "$STAGE/$rel"
  done
  echo "bundled: $NSPAWN + $(ldd "$NSPAWN" | grep -c '/') dynamic deps"

  # nspawn also dlopen's libmount/libblkid/libsystemd/libgcc_s at runtime — ldd
  # can't see these. Bundle their full recursive closure, else guest boots fail
  # with "mangle mount options: Operation not supported" (libmount) or
  # "Failed to determine supported controllers" (libsystemd/cgroup).
  for soname in libmount.so.1 libblkid.so.1 libsystemd.so.0 libgcc_s.so.1; do
    # awk reads the whole cache (no early `exit`): an early exit would SIGPIPE
    # ldconfig -> pipefail -> set -e aborts the script (rc=141).
    p="$(ldconfig -p | awk -v n="$soname" '$1==n && !f {print $NF; f=1}')"
    if [ -n "$p" ]; then bundle_dep "$p"; else echo "  WARN: $soname not in ldconfig cache"; fi
  done
  # libcrypto: nspawn dlopen's OpenSSL (libcrypto.so.4, else .3) for image
  # verification; without it every start prints "Neither libcrypto.so.4 nor
  # libcrypto.so.3 could be loaded". Optional: carry whichever the host has.
  for soname in libcrypto.so.4 libcrypto.so.3; do
    p="$(ldconfig -p | awk -v n="$soname" '$1==n && !f {print $NF; f=1}')"
    [ -n "$p" ] && bundle_dep "$p"
  done
  echo "bundled: nspawn dlopen closure (libmount/libblkid/libsystemd/libgcc_s/libcrypto + deps)"

  # util-linux unshare (the busybox unshare applet lacks --cgroup/--map-auto-root;
  # the WSL adapter's network/mount helpers and ops use the real one). install
  # unlinks the busybox applet symlink first — never `cp` over it, which would
  # write through the symlink and corrupt bin/busybox itself.
  UNSHARE="$(command -v unshare || true)"
  if [ -n "$UNSHARE" ]; then
    # if util-linux unshare is dynamic, carry its libs too (it usually only needs libc,
    # which the bundled nspawn closure already brings)
    for lib in $(ldd "$UNSHARE" 2>/dev/null | grep -oE '/[^ (]+' | grep -v vdso | sort -u); do
      [ -e "$STAGE/${lib#/}" ] || install -Dm755 "$lib" "$STAGE/${lib#/}"
    done
    rm -f "$STAGE/bin/unshare"
    install -m755 "$UNSHARE" "$STAGE/bin/unshare"
    echo "bundled: util-linux unshare ($UNSHARE) -> /bin/unshare"
  fi

  # mksquashfs (squashfs-tools): importing a WSL distro rootfs (pull from the wsl-distros
  # source, or `omloader import wsl`) packages the extracted tree as the read-only
  # base.squashfs. Carry it with its shared-library closure.
  MKSQ="$(command -v mksquashfs || true)"
  if [ -n "$MKSQ" ]; then
    install -Dm755 "$MKSQ" "$STAGE/usr/sbin/mksquashfs"
    for lib in $(ldd "$MKSQ" 2>/dev/null | awk '$2=="=>" && $3 ~ /^\// {print $3}'); do
      bundle_dep "$lib"
    done
    echo "bundled: mksquashfs ($MKSQ) -> /usr/sbin/mksquashfs"
  else
    echo "WARNING: mksquashfs not found on the build host (apt install squashfs-tools / pacman -S squashfs-tools): importing WSL rootfs images will fail in the distro"
  fi
else
  echo "WARNING: systemd-nspawn not found on host; guest boots in this distro will fail"
fi

echo "==================== 2b2. bundle QEMU/KVM stack (VM image boots) ===================="
# The omloader engine boots VM images inside WSL2 with QEMU + KVM (nested KVM
# works on WSL2). The tarball IS the distro, so the stack must live in it:
#   /usr/bin/qemu-system-x86_64, /usr/bin/qemu-img (+ /usr/bin/qemu-io when
#     present — cheap) and the full shared-library closure of each, staged at
#     the same host paths (bundle_dep dedupes by canonical path, so libc/ld.so
#     core libs already staged by the nspawn bundle above are not re-copied)
#   /usr/share/omloader/qemu — firmware/data dir: bios-256k.bin, all
#     vgabios-*.bin, kvmvapic.bin, linuxboot_dma.bin, efi-*.rom, keymaps/,
#     plus OVMF as OVMF_CODE.fd / OVMF_VARS.fd (4M non-secure-boot variants
#     preferred: Arch edk2 OVMF_CODE.4m.fd under /usr/share/edk2/x64, Ubuntu
#     ovmf OVMF_CODE_4M.fd under /usr/share/OVMF; non-4M names as fallback;
#     CODE is front-padded to 4 MiB — QEMU's -bios loader needs a 64 KiB
#     multiple with the reset vector at the file end, and the 4 MiB target
#     also keeps the pflash NVRAM PCD inside the CODE chip, not in VARS data)
#   the QEMU module dir (<libdir>/qemu/*.so) — only the display/audio modules
#     QEMU dlopen's for -display/-vga/spice; missing ones are skipped, not fatal
# Source selection: $QEMU_PREFIX (a dir laid out like a filesystem root, with
# usr/bin/qemu-system-x86_64, usr/lib, usr/share/...) takes precedence over the
# host PATH; when set, ldd runs with LD_LIBRARY_PATH=$QEMU_PREFIX/usr/lib and
# prefix libs are staged at their /usr/lib path; host libs bundle as usual.
# Candidate dirs differ per distro (Arch: /usr/share/qemu, /usr/lib/qemu;
# Ubuntu: /usr/share/qemu + /usr/share/seabios + /usr/share/vgabios,
# /usr/lib/x86_64-linux-gnu/qemu, /usr/share/OVMF) — first existing wins.
# No qemu anywhere: WARNING (not an error), like mksquashfs.
qm_find_bin() { # $1=basename → $QEMU_PREFIX/usr/bin first, then the host PATH
  if [ -n "$QEMU_PREFIX" ] && [ -x "$QEMU_PREFIX/usr/bin/$1" ]; then
    echo "$QEMU_PREFIX/usr/bin/$1"
  else
    command -v "$1" 2>/dev/null || true
  fi
}
QEMU_SYS="$(qm_find_bin qemu-system-x86_64)"
QEMU_IMGB="$(qm_find_bin qemu-img)"
QEMU_IODB="$(qm_find_bin qemu-io)"
if [ -z "$QEMU_SYS" ]; then
  echo "WARNING: qemu-system-x86_64 not found on the build host (set QEMU_PREFIX, or apt install qemu-system-x86 qemu-utils ovmf seabios / pacman -S qemu-base qemu-arch-extra...): VM image boots inside the distro will fail"
else
  if [ -n "$QEMU_PREFIX" ] && [ ! -x "$QEMU_PREFIX/usr/bin/qemu-system-x86_64" ]; then
    echo "  note: QEMU_PREFIX=$QEMU_PREFIX has no usr/bin/qemu-system-x86_64; using the host PATH"
  fi
  QEMU_KB0="$(du -sk "$STAGE" | awk '{print $1}')"
  # ldd must resolve the prefix build's own libs: LD_LIBRARY_PATH points at the
  # prefix lib dirs for the whole section (every ldd inside bundle_dep sees it).
  QEMU_LD_SAVED="${LD_LIBRARY_PATH:-}"
  if [ -n "$QEMU_PREFIX" ] && [ -d "$QEMU_PREFIX/usr/lib" ]; then
    export LD_LIBRARY_PATH="$QEMU_PREFIX/usr/lib"
    [ -d "$QEMU_PREFIX/usr/lib/x86_64-linux-gnu" ] && export LD_LIBRARY_PATH="$LD_LIBRARY_PATH:$QEMU_PREFIX/usr/lib/x86_64-linux-gnu"
  fi

  # ---- binaries + shared-library closure ----
  for qbin in "$QEMU_SYS" "$QEMU_IMGB" "$QEMU_IODB"; do
    { [ -n "$qbin" ] && [ -x "$qbin" ]; } || continue
    install -Dm755 "$qbin" "$STAGE/usr/bin/$(basename "$qbin")"
    # the program interpreter is ldd's one line without "=>"; the kernel needs
    # it at the recorded path (the nspawn bundle usually staged it already —
    # bundle_dep dedupes, so this is then a no-op)
    for interp in $(ldd "$qbin" 2>/dev/null | awk '$1 ~ /^\// && $2 != "=>" {print $1}'); do
      bundle_dep "$interp"
    done
    # full NEEDED closure, recursively (same ldd parse as mksquashfs above)
    for lib in $(ldd "$qbin" 2>/dev/null | awk '$2=="=>" && $3 ~ /^\// {print $3}'); do
      bundle_dep "$lib"
    done
    echo "  bundled: $(basename "$qbin") ($qbin) + library closure"
  done

  # ---- firmware/data dir: /usr/share/omloader/qemu ----
  FWDIR="$STAGE/usr/share/omloader/qemu"
  mkdir -p "$FWDIR"
  # candidate dirs per kind, in order — first existing wins per file:
  #   firmware: prefix, host Arch (/usr/share/qemu), Ubuntu/Debian
  #             (/usr/share/seabios, /usr/share/vgabios)
  #   OVMF:     prefix, Arch edk2 (/usr/share/edk2/x64), Ubuntu (/usr/share/OVMF)
  qm_fw_dirs=()
  qm_ovmf_dirs=()
  if [ -n "$QEMU_PREFIX" ]; then
    qm_fw_dirs+=("$QEMU_PREFIX/usr/share/qemu")
    qm_ovmf_dirs+=("$QEMU_PREFIX/usr/share/edk2/x64" "$QEMU_PREFIX/usr/share/OVMF")
  fi
  qm_fw_dirs+=(/usr/share/qemu /usr/share/seabios /usr/share/vgabios)
  qm_ovmf_dirs+=(/usr/share/edk2/x64 /usr/share/OVMF /usr/share/ovmf)

  qm_fw_n=0
  for f in bios-256k.bin kvmvapic.bin linuxboot_dma.bin; do
    for d in "${qm_fw_dirs[@]}"; do
      if [ -f "$d/$f" ]; then install -m644 "$d/$f" "$FWDIR/$f"; qm_fw_n=$((qm_fw_n+1)); break; fi
    done
  done
  # all vgabios-*.bin and efi-*.rom: union across candidate dirs (first copy of
  # a name wins; e.g. efi-virtio.rom + efi-e1000e.rom for the virtio/e1000e NICs)
  for d in "${qm_fw_dirs[@]}"; do
    for v in "$d"/vgabios-*.bin "$d"/efi-*.rom; do
      [ -f "$v" ] || continue
      if [ ! -e "$FWDIR/$(basename "$v")" ]; then install -m644 "$v" "$FWDIR/$(basename "$v")"; qm_fw_n=$((qm_fw_n+1)); fi
    done
  done
  # keymaps dir (scancode maps; qemu -L looks for <datadir>/keymaps)
  for d in "${qm_fw_dirs[@]}"; do
    if [ -d "$d/keymaps" ]; then cp -a "$d/keymaps" "$FWDIR/"; break; fi
  done
  # OVMF UEFI firmware: prefer the 4M non-secure-boot variants
  #   Arch: OVMF_CODE.4m.fd / OVMF_VARS.4m.fd (edk2-x86_64)
  #   Ubuntu: OVMF_CODE_4M.fd / OVMF_VARS_4M.fd (ovmf)
  #   fallback: OVMF_CODE.fd / OVMF_VARS.fd
  # staged under the generic names the engine passes via -bios/pflash.
  # Both Arch's OVMF_CODE.4m.fd and Ubuntu's OVMF_CODE_4M.fd are 3653632 bytes,
  # which trips two separate firmware-loading rules, so CODE is front-padded
  # with zeros to a 4 MiB target:
  #   1. QEMU's -bios loader (hw/i386/x86-bios.c get_bios_size) rejects images
  #      whose size isn't a multiple of 64 KiB ("could not load PC BIOS"), and
  #      the x86 reset vector is the last 16 bytes of the image (the image is
  #      mapped at the top of the 4 GiB address space) — so the pad must go in
  #      front of the FV, never behind it (back-padding buries the reset vector
  #      under zeros → silent hang).
  #   2. The OVMF 4m build's PCDs expect the CODE FV at 4G-4M+0x84000 and the
  #      NVRAM FV at 4G-4M; pflash chips are file-sized and mapped top-aligned,
  #      so a CODE file ≥ 4 MiB puts the NVRAM PCD inside the CODE chip's zero
  #      pad (empty NVRAM — boots fine) instead of into VARS data at some
  #      offset (variable-driver garbage hang — a 16 KiB pad lands exactly
  #      there and never boots).
  # VARS is pflash-only (chip file-sized, FV at file offset 0) and needs no pad.
  qm_ovmf_pad_code() { # $1=file — front-pad with zeros to a 4 MiB target
    local sz target
    sz="$(stat -c %s "$1")"
    target=4194304
    if [ "$sz" -ge "$target" ]; then target=$(( (sz + 65535) / 65536 * 65536 )); fi
    [ "$sz" -lt "$target" ] || return 0
    { head -c "$((target - sz))" /dev/zero; cat "$1"; } > "$1.tmp"
    mv "$1.tmp" "$1"
  }
  qm_ovmf_install() { # $1=CODE|VARS
    local kind="$1" d n
    for d in "${qm_ovmf_dirs[@]}"; do
      for n in "OVMF_${kind}.4m.fd" "OVMF_${kind}_4M.fd" "OVMF_${kind}.fd"; do
        if [ -f "$d/$n" ]; then
          install -m644 "$d/$n" "$FWDIR/OVMF_${kind}.fd"
          if [ "$kind" = CODE ]; then qm_ovmf_pad_code "$FWDIR/OVMF_${kind}.fd"; fi
          echo "  OVMF: $d/$n -> /usr/share/omloader/qemu/OVMF_${kind}.fd"
          return 0
        fi
      done
    done
    echo "  WARN: no OVMF_${kind}*.fd in any candidate dir; UEFI (-bios) boots will fail"
    return 1
  }
  qm_ovmf_install CODE || true
  qm_ovmf_install VARS || true

  # ---- QEMU module dir (display/audio modules QEMU dlopen's from <libdir>/qemu) ----
  # only the ones the engine can ask for (-display spice, -vga qxl/virtio);
  # the rest of the dir (block/char backends) is not needed. Arch splits these
  # into separate packages, so a missing module is normal, not an error.
  qm_mod_dirs=()
  if [ -n "$QEMU_PREFIX" ]; then
    qm_mod_dirs+=("$QEMU_PREFIX/usr/lib/qemu" "$QEMU_PREFIX/usr/lib/x86_64-linux-gnu/qemu")
  fi
  qm_mod_dirs+=(/usr/lib/qemu /usr/lib/x86_64-linux-gnu/qemu /usr/lib64/qemu)
  qm_mods_n=0
  for m in ui-spice-core.so chardev-spice.so audio-spice.so hw-display-qxl.so \
           hw-display-virtio-vga.so hw-display-virtio-gpu.so hw-display-virtio-gpu-pci.so ui-opengl.so ui-sdl.so; do
    for d in "${qm_mod_dirs[@]}"; do
      if [ -f "$d/$m" ]; then
        bundle_dep "$d/$m" # installs at the same host path + its library closure
        qm_mods_n=$((qm_mods_n+1))
        break
      fi
    done
  done
  # ui-sdl.so (the local window shown through WSLg) links SDL2_image only for its window icon: when the build host has no such
  # library (Arch splits it out and it pulls in six image decoders), stage a tiny stand-in instead
  for d in "${qm_mod_dirs[@]}"; do
    if [ -f "$d/ui-sdl.so" ] && ldd "$d/ui-sdl.so" 2>/dev/null | grep -q 'libSDL2_image.* not found'; then
      if command -v gcc >/dev/null 2>&1 || command -v cc >/dev/null 2>&1; then
        mkdir -p "$STAGE/usr/lib"
        "${CC:-cc}" -shared -fPIC -O2 -Wl,-soname,libSDL2_image-2.0.so.0 -o "$STAGE/usr/lib/libSDL2_image-2.0.so.0" "$ROOT/scripts/stubs/sdl2_image_stub.c" \
          && echo "  staged the SDL2_image stand-in (window icon only)"
      else
        echo "WARNING: no C compiler for the SDL2_image stand-in: the SDL window display will not load in the distro"
      fi
      break
    fi
  done
  # SDL dlopen()s its video backend: sdl2-compat (Arch) loads libSDL3, and SDL talks to WSLg's X server through libX11 + the
  # Xext/Xcursor/Xfixes/Xi/Xrandr helpers; libepoxy (via ui-opengl) aborts at start-up when libEGL.so.1 cannot be opened, so libglvnd's
  # libEGL goes in as well (it has no GPU driver here and simply reports no display). None is in ldd's closure, so stage them by name (missing ones are skipped).
  if [ -f "$STAGE/usr/lib/qemu/ui-sdl.so" ] || find "$STAGE" -name ui-sdl.so -print -quit 2>/dev/null | grep -q .; then
    qm_sdl_n=0
    for l in libSDL3.so.0 libX11.so.6 libXext.so.6 libXcursor.so.1 libXfixes.so.3 libXi.so.6 libXrandr.so.2 libXrender.so.1 libEGL.so.1 libGLdispatch.so.0; do
      for d in "${qm_mod_dirs[@]%/qemu}" /usr/lib /usr/lib/x86_64-linux-gnu /lib/x86_64-linux-gnu /usr/lib64; do
        if [ -e "$d/$l" ]; then bundle_dep "$d/$l"; qm_sdl_n=$((qm_sdl_n+1)); break; fi
      done
    done
    echo "  staged $qm_sdl_n SDL backend libraries (SDL3 / X11 helpers)"
  fi
  [ "$qm_mods_n" -gt 0 ] || echo "  note: no display/audio QEMU modules found (fine for -display none / std-vga boots)"

  # restore the ambient LD_LIBRARY_PATH
  if [ -n "$QEMU_LD_SAVED" ]; then export LD_LIBRARY_PATH="$QEMU_LD_SAVED"; else unset LD_LIBRARY_PATH; fi
  QEMU_KB1="$(du -sk "$STAGE" | awk '{print $1}')"
  echo "qemu stack: $qm_fw_n firmware files + $qm_mods_n modules; stage grew by $(( (QEMU_KB1 - QEMU_KB0) / 1024 )) MiB"
fi

echo "==================== 2c. nspawn runtime fixtures ===================="
# nspawn refuses to set up a guest without these:
#   /usr/lib/os-release — bind-mounted into every guest (+ /etc/os-release symlink)
#   /etc/machine-id     — host machine id, required to spawn a container
mkdir -p "$STAGE/usr/lib" "$STAGE/etc"
if [ -f /usr/lib/os-release ]; then
  install -m644 /usr/lib/os-release "$STAGE/usr/lib/os-release"
  ln -sf ../usr/lib/os-release "$STAGE/etc/os-release"
fi
if [ ! -s "$STAGE/etc/machine-id" ]; then
  tr -d '-' < /proc/sys/kernel/random/uuid > "$STAGE/etc/machine-id"
fi
# WSL init runs /sbin/mount -a at every session start; busybox mount exits 1
# on a missing file ("can't read /etc/fstab") → boot warning. Ship an empty one.
install -m644 /dev/null "$STAGE/etc/fstab"
echo "fixtures: /usr/lib/os-release + /etc/machine-id + empty /etc/fstab present"

echo "==================== 2c2. resolv.conf (DNS for pull + guest) ===================="
# WSL writes /etc/resolv.conf from the Windows side at VM start; the distro ships
# a working default for the first boot and for offline guests. Prefer the host's
# current resolv.conf (WSL2 NAT DNS); fall back to a public resolver.
RESOLV_SRC=""
for r in /etc/resolv.conf /run/systemd/resolve/resolv.conf; do
  [ -s "$r" ] && grep -q '^nameserver' "$r" && { RESOLV_SRC="$r"; break; }
done
if [ -n "$RESOLV_SRC" ]; then
  install -m644 "$RESOLV_SRC" "$STAGE/etc/resolv.conf"
  echo "resolv.conf: $RESOLV_SRC ($(grep -c '^nameserver' "$RESOLV_SRC") nameservers)"
else
  printf 'nameserver 1.1.1.1\nnameserver 8.8.8.8\n' > "$STAGE/etc/resolv.conf"
  echo "resolv.conf: fallback 1.1.1.1 / 8.8.8.8"
fi

echo "==================== 2d. CA bundle (TLS for pull) ===================="
# The static engine verifies mirror TLS with Go's x509.SystemCertPool, which
# reads a fixed list of paths — first /etc/ssl/certs/ca-certificates.crt.
# Without it every pull dies with "x509: certificate signed by unknown
# authority". Prefer the build host's bundle (Arch ships ca-certificates.crt
# as a symlink to the real bundle; wc -c dereferences); fall back to a cached
# copy of the Mozilla bundle (curl.se).
CACERT_CACHE="$ROOT/build/cacert.pem"
CA_SRC=""
for c in /etc/ssl/certs/ca-certificates.crt \
         /etc/ca-certificates/extracted/tls-ca-bundle.pem \
         /etc/pki/tls/certs/ca-bundle.crt \
         /etc/ssl/certs/ca-bundle.crt; do
  [ -s "$c" ] || continue
  if [ "$(wc -c < "$c")" -gt 100000 ]; then CA_SRC="$c"; break; fi
done
if [ -z "$CA_SRC" ]; then
  cache_ok=0
  if [ -s "$CACERT_CACHE" ] && [ "$(wc -c < "$CACERT_CACHE")" -ge 100000 ]; then cache_ok=1; fi
  if [ "$cache_ok" = 0 ]; then
    echo "no usable host CA bundle; downloading Mozilla bundle (cache: $CACERT_CACHE) ..."
    curl -fsSL --connect-timeout 15 --max-time 120 -o "$CACERT_CACHE" https://curl.se/ca/cacert.pem || rm -f "$CACERT_CACHE"
  fi
  if [ -s "$CACERT_CACHE" ]; then CA_SRC="$CACERT_CACHE"; fi
fi
if [ -n "$CA_SRC" ]; then
  install -Dm644 "$CA_SRC" "$STAGE/etc/ssl/certs/ca-certificates.crt"
  echo "CA bundle: $CA_SRC ($(wc -c < "$CA_SRC") bytes) -> /etc/ssl/certs/ca-certificates.crt"
else
  echo "WARNING: no CA bundle found (host or cache); TLS pulls will fail in this distro"
fi

echo "==================== 3. config: storage + boot-to-TUI ===================="
# persistent storage inside the (persistent) WSL rootfs, under the unified /omloader root
mkdir -p "$STAGE/omloader"/{images,snapshots,data,cache}
# no global omloader.yaml here: the engine does not auto-load a fixed path, so the
# launchers pass --images-root/--snap-root/--data-root explicitly (the same values as
# configs/defaults.yaml). A config file would only duplicate them.

# WSL: no systemd (we own the console). Windows drives are auto-mounted at /mnt/c (default WSL behaviour): the loader can then
# import a rootfs tar straight from C:\, and start Windows programs through interop. Guests run in their own mount namespace
# and do NOT see /mnt/c unless a Windows folder is bound into them explicitly.
# The TUI is launched from /root/.profile on login (below), not from [boot] command
# (that would run detached at VM boot with no TTY).
cat > "$STAGE/etc/wsl.conf" <<EOF
[boot]
systemd=false

[automount]
enabled=true

[interop]
enabled=true
appendWindowsPath=false
EOF

# minimal passwd/group (root)
cat > "$STAGE/etc/passwd" <<'EOF'
root:x:0:0:root:/root:/bin/sh
EOF
cat > "$STAGE/etc/group" <<'EOF'
root:x:0:
EOF
cat > "$STAGE/etc/hosts" <<'EOF'
127.0.0.1 localhost
EOF
printf 'oci-wsl-loader\n' > "$STAGE/etc/hostname"

# boot-to-TUI launcher: on login into the distro, run the omloader TUI; if it
# quits, drop to a shell.
cat > "$STAGE/root/.profile" <<'EOF'
# oci-wsl-loader: boot straight into the omloader TUI. A clean quit (rc 0, the
# 'q' exit) ends the WSL session; the TUI's shell entry (rc 10) and a crash
# drop to an interactive shell instead, so there is always a way back in.
# Add /usr/sbin + busybox dirs so the bundled systemd-nspawn and coreutils
# are found by the WSL boot adapter and the console shell.
export PATH="/usr/sbin:/sbin:/bin:/usr/local/sbin:/usr/local/bin:/usr/bin:$PATH"
if [ -t 0 ] && [ -x /usr/local/bin/omloader ]; then
    /usr/local/bin/omloader tui --images-root /omloader/images \
        --snap-root /omloader/snapshots --data-root /omloader/data
    rc=$?
    echo
    if [ "$rc" = 0 ]; then
        exit 0
    elif [ "$rc" = 10 ]; then
        echo "(omloader shell. Run 'omloader tui' again anytime; 'exit' leaves the session.)"
    else
        echo "(omloader TUI exited rc=$rc; dropping to a shell. Run 'omloader tui' again anytime.)"
    fi
fi
EOF
chmod 700 "$STAGE/root"
chmod 600 "$STAGE/root/.profile"

# WSL enters the distro with a LOGIN shell (argv0 = -sh), which reads /etc/profile
# (and .profile only if the profile sources it). Put the boot-to-TUI launcher in
# /etc/profile so it always runs on login, guarded by a tty check so non-interactive
# `wsl -d distro -e cmd` invocations do not launch the TUI.
cat > "$STAGE/etc/profile" <<'EOF'
# oci-wsl-loader: boot straight into the omloader TUI. A clean quit (rc 0, the
# 'q' exit) ends the WSL session; the TUI's shell entry (rc 10) and a crash
# drop to an interactive shell instead, so there is always a way back in.
export PATH="/usr/sbin:/sbin:/bin:/usr/local/sbin:/usr/local/bin:/usr/bin:$PATH"
if [ -t 0 ] && [ -x /usr/local/bin/omloader ]; then
    /usr/local/bin/omloader tui --images-root /omloader/images \
        --snap-root /omloader/snapshots --data-root /omloader/data
    rc=$?
    echo
    if [ "$rc" = 0 ]; then
        exit 0
    elif [ "$rc" = 10 ]; then
        echo "(omloader shell. Run 'omloader tui' again anytime; 'exit' leaves the session.)"
    else
        echo "(omloader TUI exited rc=$rc; dropping to a shell. Run 'omloader tui' again anytime.)"
    fi
fi
EOF
chmod 644 "$STAGE/etc/profile"

echo "==================== 4. package for wsl --import ===================="
rm -rf "$DIST"; mkdir -p "$DIST"
# The archive wants root-owned entries (uid/gid 0): `wsl --import` unpacks as root, but a
# root-owned tar is what every other WSL rootfs has. With sudo we tar as root; without it
# (rootless WSL) we force --owner=0 --group=0 and note it.
# /dev/null + /dev/urandom may exist in the stage (created by the userns sanity chroot
# above) — real device nodes must not land in the archive (wsl --import recreates /dev).
DEV_SKIP=(--exclude=./dev/null --exclude=./dev/urandom)
if [ -n "$SUDO" ] || [ "$(id -u)" -eq 0 ]; then
  $SUDO tar --numeric-owner --xattrs "${DEV_SKIP[@]}" -C "$STAGE" -czf "$DIST/minimal-rootfs.tar" .
  $SUDO chown "$(id -u)":"$(id -g)" "$DIST/minimal-rootfs.tar" || true
else
  echo "WARNING: no sudo — tar entries keep the current user's uid/gid (wsl --import still maps them to root)."
  tar --xattrs --owner=0 --group=0 "${DEV_SKIP[@]}" -C "$STAGE" -czf "$DIST/minimal-rootfs.tar" .
fi
echo "built: $DIST/minimal-rootfs.tar ($(du -h "$DIST/minimal-rootfs.tar" | cut -f1))"
echo
echo "import into WSL (from Windows PowerShell):"
echo "  wsl --import oci-wsl-loader <install-dir> $DIST/minimal-rootfs.tar"
echo "  wsl -d oci-wsl-loader"
echo "  # → boots straight into the omloader TUI"
echo
echo "PREREQ (one-time, Windows side): guest boots need clean per-distro cgroup"
echo "controllers. Add to %USERPROFILE%\\.wslconfig, then 'wsl --shutdown':"
echo "  [wsl2]"
echo "  isolateDistroCgroup = false"
echo
echo "sanity: engine runs static in the staged rootfs:"
in_chroot /usr/local/bin/omloader version
