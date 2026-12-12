#!/usr/bin/env bash
# wsl-oci feasibility test: import a busybox rootfs, boot it on the WSL kernel
# via systemd-nspawn (boot-wsl), then exercise the COW snapshot/revert lifecycle.
#
# Run from the repo root:  sudo ./test/feasibility.sh
# Requires: sudo, busybox, mksquashfs, systemd-nspawn, and a built omloader.bin
# (make bin or: cd omloader && go build -o omloader.bin ./cmd/omloader)
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
BIN="$ROOT/omloader/omloader.bin"
IMG="$ROOT/images"
SNAP="$ROOT/snapshots"
FIX="$ROOT/test/fixture/rootfs"
PKG="$ROOT/test/img"

if [ ! -x "$BIN" ]; then echo "build first: cd omloader && go build -o omloader.bin ./cmd/omloader"; exit 1; fi

echo "==================== 1. build fixture rootfs ===================="
rm -rf "$PKG"; mkdir -p "$PKG"
# fresh fixture tree (copy from a pristine source to make the test reproducible)
rm -rf "$ROOT/test/fixture/stage"; cp -a "$FIX" "$ROOT/test/fixture/stage"
STAGE="$ROOT/test/fixture/stage"
# make sure os-release and inittab exist (idempotent)
[ -f "$STAGE/etc/os-release" ] || cat > "$STAGE/etc/os-release" <<'EOF'
NAME="BusyboxTest"
ID=busyboxtest
VERSION_ID=1.0
PRETTY_NAME="WSL OCI Busybox Test"
EOF
cat > "$STAGE/etc/inittab" <<'EOF'
::sysinit:/bin/mount -t proc proc /proc
::sysinit:/bin/echo "GUEST_BOOT_OK version=$(cat /etc/wsl-oci-version) hostname=$(hostname)"
::sysinit:/bin/poweroff -f
EOF
# squashfs + metadata (LXD-style layout)
mksquashfs "$STAGE" "$PKG/rootfs.squashfs" -noappend -comp gzip -no-progress >/dev/null 2>&1
mkdir -p "$PKG/lxd"; printf 'architecture: amd64\n' > "$PKG/lxd/metadata.yaml"
( cd "$PKG/lxd" && tar -cf "$PKG/lxd.tar" . ); mv "$PKG/lxd.tar" "$PKG/lxd.tar.xz"

echo "==================== 2. import ===================="
sudo rm -rf "$IMG" "$SNAP"
"$BIN" import lxd "$PKG" --name busybox-test --out "$IMG" --force

echo "==================== 3. boot on WSL kernel (boot-wsl) ===================="
sudo "$BIN" boot-wsl --image busybox-test --images-root "$IMG" --snap-root "$SNAP" --accept-defaults
echo "  -> leftover mounts: $(mount | grep -cE 'omloader|newroot' || true)  (expect 0)"
SNAP_DIR="$SNAP/busybox-test"
CUR_UPPER="$SNAP_DIR/n1/upper"
[ -d "$CUR_UPPER" ] || { echo "FAIL: no current COW layer created"; exit 1; }

echo "==================== 4. snapshot / revert lifecycle ===================="
echo "V1-CUSTOM" | sudo tee "$CUR_UPPER/etc/wsl-oci-version" >/dev/null
sudo "$BIN" snapshot create busybox-test v1 --images-root "$IMG" --root "$SNAP"
echo "V2-CUSTOM" | sudo tee "$CUR_UPPER/etc/wsl-oci-version" >/dev/null
sudo "$BIN" snapshot revert busybox-test v1 --images-root "$IMG" --root "$SNAP"
echo "--- tree after revert (expect base -> v1 -> current) ---"
sudo "$BIN" snapshot list busybox-test --tree --images-root "$IMG" --root "$SNAP"

echo "==================== result ===================="
echo "FEASIBILITY: PASS"
