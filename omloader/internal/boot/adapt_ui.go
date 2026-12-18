package boot

import (
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"

	"omloader/internal/config"
)

// Loader partitions are bind-mounted by the loader at these places inside the guest
// (see autoboot.sh); /.omloader/devs lists "<name> <device> <fstype>".
const (
	GuestSnapMount   = guestHelperDir + "/snap"
	GuestImagesMount = guestHelperDir + "/images"
	syncScriptPath   = guestHelperDir + "/sync.sh"
)

// syncScript runs at the very end of the guest's shutdown: flush and remount the
// loader partitions read-only, which marks the ext4 journal clean (and clears the exfat dirty flag).
// systemd-shutdown may already have detached the bind mounts; the superblock lives on (the overlay
// holds it), so the script mounts the device again (same superblock) and remounts that read-only.
// Store-file mode: the "snap" entry is the loop device of the store file (listed before "images"), so the store ext4
// is remounted read-only first and the host partition afterwards; the store entry is then unmounted and its loop detached,
// so the host remount-ro succeeds (the kernel clears the exFAT dirty flag itself); writing the flag directly is only the last resort after that failed.
const syncScript = `#!%s
# omloader: flush + mark clean the loader partitions (OMLOADER ext4 / VTOYDATA) at shutdown.
B=/.omloader/busybox; [ -s $B ] || B=   # the bind mount may already be gone (empty placeholder): then use the image's tools
export PATH=/sbin:/bin:/usr/sbin:/usr/bin
[ -r /.omloader/devs ] || exit 0
$B sync
while read -r name dev fs; do
  d=/.omloader/$name
  if ! $B grep -q " $d " /proc/mounts 2>/dev/null; then
    d=/run/omloader-sync-$name
    $B mkdir -p $d 2>/dev/null
    # blkid says ntfs; the host is mounted by the in-kernel driver: "ntfs3" (kernel <= 7.0) or "ntfs" (7.1+); same superblock is reused
    if [ "$fs" = ntfs ]; then $B grep -qw ntfs3 /proc/filesystems && fs=ntfs3; fi
    if ! $B mount -t "$fs" "$dev" $d 2>/dev/null; then
      # e.g. blkid says "ntfs" but the host is mounted by the in-kernel ntfs3 / FUSE: use the mount that still exists
      d=$($B grep "^$dev " /proc/mounts | $B head -n 1 | $B cut -d' ' -f2); [ -n "$d" ] || { echo "omloader: $name ($dev $fs) not mounted any more, nothing to flush" > /dev/console 2>/dev/null; continue; }
    fi
  fi
  $B sync
  LO() { $B losetup "$@" 2>/dev/null || losetup "$@" 2>/dev/null; }
  case "$dev" in
  /dev/loop*)
    # store-file entry: remount its ext4 read-only, then release the loop (umount, then detach) so that the host fs
    # no longer has the store file open for writing and can be remounted read-only below.
    if $B mount -o remount,ro $d 2>/dev/null; then echo "omloader: $name flushed and remounted read-only" > /dev/console 2>/dev/null; fi
    $B umount $d 2>/dev/null; LO -d "$dev"
    continue;;
  esac
  if $B mount -o remount,ro $d 2>/dev/null; then echo "omloader: $name flushed and remounted read-only" > /dev/console 2>/dev/null
  else
    # still busy: detach the loop devices backed by store files on this fs (never the ISO loop: it is not backed by $d/omloader/*.img)
    for f in $d/omloader/*.img; do [ -f "$f" ] && for l in $(LO -j "$f" -O NAME --noheadings); do LO -d "$l"; done; done
    $B sync
    if $B mount -o remount,ro $d 2>/dev/null; then echo "omloader: $name flushed and remounted read-only (store loop detached)" > /dev/console 2>/dev/null
    else
    for f in $d/omloader/*.img; do [ -f "$f" ] && { $B fsync "$f" 2>/dev/null || $B sync -d "$f" 2>/dev/null || sync "$f" 2>/dev/null; }; done
    $B sync
    # LAST RESORT, only after remount-ro failed again: kernels >= 6.14 clear the exFAT dirty flag only on remount-ro/umount.
    # Clear VolumeFlags.VolumeDirty (boot sector byte 106 bit 1; excluded from the boot checksum) via the block device.
    D=
    if [ "$fs" = exfat ]; then
      echo "omloader: $name: remount read-only still refused, LAST RESORT: clearing the exFAT dirty flag directly" > /dev/console 2>/dev/null
      set -- $($B dd if=$dev bs=1 skip=106 count=2 2>/dev/null | $B od -An -tu1)
      if [ -n "$2" ] && [ $(($1 & 2)) -ne 0 ]; then
        printf "\\$(printf %%03o $(($1 & 253)))\\$(printf %%03o $2)" | $B dd of=$dev bs=1 seek=106 conv=notrunc 2>/dev/null && $B sync && D=" + exfat dirty flag cleared"
      fi
    fi
    echo "omloader: $name flushed$D (remount read-only refused: busy)" > /dev/console 2>/dev/null
    fi
  fi
done < /.omloader/devs
$B sync
# NTFS host via ntfs-3g (FUSE daemon, argv[0] "@ntfs-3g" so it survives the root switch): everything is flushed and the
# store ext4 is read-only now, so let the daemon unmount cleanly (SIGTERM) to clear the NTFS dirty flag.
P=
for d in /proc/[0-9]*; do
  case "$($B cat $d/comm 2>/dev/null)" in ntfs-3g|@ntfs-3g) $B kill -TERM "${d#/proc/}" 2>/dev/null; P="$P ${d#/proc/}";; esac
done
# wait (max ~10 s) until the daemon has written everything back and exited: the power-off must not cut it short
i=0; while [ -n "$P" ] && [ $i -lt 100 ]; do
  A=; for p in $P; do [ -d /proc/$p ] && A="$A $p"; done; P=$A; [ -n "$P" ] && $B sleep 0.1; i=$((i+1))
done
$B sync
exit 0
`

const syncUnit = `[Unit]
Description=omloader: flush the loader partitions and mark them clean at shutdown
DefaultDependencies=no
After=local-fs.target
Before=sysinit.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/true
ExecStop=/.omloader/sync.sh
TimeoutStopSec=20

[Install]
WantedBy=sysinit.target
`

const sysvSyncScript = `#!/bin/sh
### BEGIN INIT INFO
# Provides: omloader-sync
# Default-Stop: 0 6
### END INIT INFO
case "$1" in stop) /.omloader/sync.sh ;; esac
exit 0
`

const debugShellUnit = `[Unit]
Description=omloader debug shell (busybox) on the console
After=systemd-user-sessions.service plymouth-quit-wait.service
ConditionPathExists=/.omloader/busybox

[Service]
ExecStart=/.omloader/dbgshell
StandardInput=tty-force
StandardOutput=inherit
StandardError=inherit
TTYPath=/dev/console
TTYReset=yes
Restart=always
RestartSec=1

[Install]
WantedBy=multi-user.target
`

// debugLauncher starts the console shell: the image's own (shell = e.g. /bin/sh) or the injected busybox ("/.omloader/busybox sh").
func debugLauncher(shell string) string {
	return "#!/.omloader/busybox sh\nENV=/.omloader/shrc\nexport ENV\nexec " + shell + "\n"
}

// debugShrc: the console shell sees the whole guest (all processes, no namespaces). /.omloader/bin (busybox applet symlinks on a
// tmpfs) is only a PATH fallback behind the image's own directories.
func debugShrc(kind string) string {
	return `# omloader console shell (` + kind + `)
echo "OMLOADER_DEBUG_SHELL tty=$(/.omloader/busybox tty 2>/dev/null) user=$(/.omloader/busybox id -un 2>/dev/null) (` + kind + `; runtime.shell, omloader.shell=, boot --shell)"
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/.omloader/bin
export PS1='omloader# '
`
}

// imageShell is the image's own interactive shell, "" when it has none.
func imageShell(root string) string {
	return firstExisting(root, "/bin/bash", "/usr/bin/bash", "/bin/sh", "/usr/bin/sh", "/bin/ash")
}

func firstExisting(root string, c ...string) string {
	for _, p := range c {
		if guestExists(root, p) {
			return p
		}
	}
	return ""
}

// consoleUsable reports whether the guest ships a getty and a login program
// (guest busybox counts for both).
func consoleUsable(root string) bool {
	bb := firstExisting(root, "/bin/busybox", "/usr/bin/busybox", "/sbin/busybox") != ""
	getty := bb || firstExisting(root, "/sbin/agetty", "/usr/sbin/agetty", "/sbin/getty", "/usr/sbin/getty") != ""
	login := bb || firstExisting(root, "/bin/login", "/usr/bin/login", "/sbin/login") != ""
	return getty && login
}

func initFlavour(root string, sysd bool) string {
	if sysd {
		return "systemd"
	}
	if !guestExists(root, "/sbin/init") {
		return "none"
	}
	if hp, err := ResolveInRoot(root, "/sbin/init"); err == nil && strings.HasSuffix(hp, "busybox") {
		return "busybox"
	}
	if s, ok := readGuest(root, "/etc/inittab"); ok {
		for _, l := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "::") {
				return "busybox"
			}
		}
	}
	return "sysv"
}

func appendInittab(root, line string, create bool) error {
	s, ok := readGuest(root, "/etc/inittab")
	if !ok && !create {
		return nil
	}
	for _, l := range strings.Split(s, "\n") {
		if l == line {
			return nil
		}
	}
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return guestWriteKeep(root, "/etc/inittab", s+line+"\n", 0o644, -1)
}

func dropInittab(root, line string) {
	s, ok := readGuest(root, "/etc/inittab")
	if !ok || !strings.Contains(s, line) {
		return
	}
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l != line {
			out = append(out, l)
		}
	}
	guestWriteKeep(root, "/etc/inittab", strings.Join(out, "\n"), 0o644, -1)
}

const (
	inittabDebugBB   = "::respawn:-/.omloader/dbgshell"
	inittabDebugSysv = "oml0:2345:respawn:/.omloader/dbgshell </dev/console >/dev/console 2>&1"
	inittabSyncBB    = "::shutdown:/.omloader/sync.sh"
	inittabHostBB    = "::sysinit:/.omloader/busybox hostname -F /etc/hostname"
)

// adaptUI applies console autologin, accounts, the debug-shell fallback and the shutdown hooks.
func adaptUI(in AdaptInput, warn io.Writer, sysd, hasBB bool) error {
	root, rt := in.Root, in.Runtime
	W := func(rel, data string, mode os.FileMode) error { return guestWrite(root, rel, []byte(data), mode) }
	flavour := initFlavour(root, sysd)

	// accounts
	if err := ApplyAccounts(root, rt, warn); err != nil {
		return err
	}

	// hostname (all re-applications: a changed guest_defaults.hostname / runtime.hostname takes effect on the next boot)
	if !in.KeepHostname {
		name := rt.Hostname
		if name == "" {
			name = config.SanitizeHostname(in.Image)
		}
		if err := SetGuestHostname(root, name); err != nil {
			return err
		}
	}
	// busybox-init guests (Alpine) may not run an openrc hostname service: set the kernel hostname from /etc/hostname at sysinit
	dropInittab(root, inittabHostBB)
	if flavour == "busybox" && hasBB && !in.KeepHostname {
		if err := appendInittab(root, inittabHostBB, false); err != nil {
			return err
		}
	}

	// autologin (systemd guests): getty@tty1 + serial-getty@ttyS0 + console-getty
	user := rt.AutologinUser
	if user == "" {
		user = "root"
	}
	if flavour != "busybox" { // busybox-init guests (Alpine) are handled below
		if err := applySystemdAutologin(root, rt, user, sysd, warn); err != nil {
			return err
		}
	}

	// autologin for busybox-init guests (Alpine): the inittab getty lines for tty1/ttyS0/console get `-n -l /.omloader/autologin`
	if flavour == "busybox" {
		if err := adaptBusyboxAutologin(root, rt, user, in.Container, warn); err != nil {
			return err
		}
	}

	// console shell (runtime.shell: auto | image | busybox; omloader.shell= / boot --shell override for one boot):
	//   busybox  always the injected static busybox      image  only the image's own shell, never busybox
	//   auto     the image's own shell when it has one, else busybox
	// It is started when it is forced, when the guest has no usable getty/login, or when there is no init at all (entrypoint-only images).
	usable := consoleUsable(root)
	mode := rt.ShellMode()
	shellCmd, kind := "", ""
	switch ib := imageShell(root); {
	case mode == "busybox" && hasBB:
		shellCmd, kind = "/.omloader/busybox sh", "busybox"
	case mode != "busybox" && ib != "":
		shellCmd, kind = ib, "image shell "+ib
	case mode == "auto" && hasBB:
		shellCmd, kind = "/.omloader/busybox sh", "busybox"
	}
	wanted := mode == "busybox" || !usable || flavour == "none"
	if wanted && shellCmd == "" {
		fmt.Fprintf(warn, "warning: runtime.shell=%s: no console shell available (the image has no shell and busybox is not allowed or missing)\n", mode)
	}
	debug := wanted && shellCmd != ""
	const unit = "/etc/systemd/system/omloader-debug-shell.service"
	const want = "/etc/systemd/system/multi-user.target.wants/omloader-debug-shell.service"
	guestRemove(root, unit)
	guestRemove(root, want)
	guestRemove(root, guestHelperDir+"/shrc")
	guestRemove(root, guestHelperDir+"/dbgshell")
	dropInittab(root, inittabDebugBB)
	dropInittab(root, inittabDebugSysv)
	if debug {
		if !usable {
			fmt.Fprintf(warn, "warning: guest has no usable getty/login: starting a console shell (%s)\n", kind)
		}
		if err := W(guestHelperDir+"/shrc", debugShrc(kind), 0o644); err != nil {
			return err
		}
		if err := W(guestHelperDir+"/dbgshell", debugLauncher(shellCmd), 0o755); err != nil {
			return err
		}
		switch flavour {
		case "systemd":
			if err := W(unit, debugShellUnit, 0o644); err != nil {
				return err
			}
			if err := guestSymlink(root, want, unit); err != nil {
				return err
			}
		case "busybox":
			if err := appendInittab(root, inittabDebugBB, true); err != nil {
				return err
			}
		case "sysv":
			if err := appendInittab(root, inittabDebugSysv, false); err != nil {
				return err
			}
		default: // no init: the entrypoint wrapper starts it (debug_shell: always), see WriteWrapperEnv
		}
	}

	// shutdown sync hooks
	shebang := "/bin/sh"
	if hasBB && firstExisting(root, "/bin/sh", "/usr/bin/sh") == "" {
		shebang = guestHelperDir + "/busybox sh"
	}
	syncUnitPath, syncWants := "/etc/systemd/system/omloader-sync.service", "/etc/systemd/system/sysinit.target.wants/omloader-sync.service"
	hooks := []string{"/usr/lib/systemd/system-shutdown/omloader-sync.sh", "/lib/systemd/system-shutdown/omloader-sync.sh"}
	rm := func() {
		guestRemove(root, syncScriptPath)
		guestRemove(root, syncUnitPath)
		guestRemove(root, syncWants)
		for _, h := range hooks {
			guestRemove(root, h)
		}
		for _, l := range []string{"/etc/init.d/omloader-sync", "/etc/rc0.d/K99omloader-sync", "/etc/rc6.d/K99omloader-sync"} {
			guestRemove(root, l)
		}
		dropInittab(root, inittabSyncBB)
	}
	rm()
	if rt.SyncOnShutdown() {
		if err := W(syncScriptPath, fmt.Sprintf(syncScript, shebang), 0o755); err != nil {
			return err
		}
		switch flavour {
		case "systemd":
			for _, h := range hooks {
				if err := W(h, fmt.Sprintf("#!/bin/sh\nexec %s\n", syncScriptPath), 0o755); err != nil {
					return err
				}
			}
			if err := W(syncUnitPath, syncUnit, 0o644); err != nil {
				return err
			}
			if err := guestSymlink(root, syncWants, syncUnitPath); err != nil {
				return err
			}
		case "busybox":
			if err := appendInittab(root, inittabSyncBB, false); err != nil {
				return err
			}
		case "sysv":
			if err := W("/etc/init.d/omloader-sync", sysvSyncScript, 0o755); err != nil {
				return err
			}
			for _, d := range []string{"/etc/rc0.d", "/etc/rc6.d"} {
				if guestDirExists(root, d) {
					guestSymlink(root, path.Join(d, "K99omloader-sync"), "../init.d/omloader-sync")
				}
			}
		}
	}
	return nil
}

const inittabBackup = "/etc/inittab.omloader-orig"

var gettyRe = regexp.MustCompile(`(getty)(\s)`)

// vtGettyRe matches an active inittab line that starts a getty on a virtual terminal (tty1..tty63).
var vtGettyRe = regexp.MustCompile(`^[^#:]*:[^:]*:[a-z]+:.*getty\b.*\btty[0-9]+\b`)

// adaptBusyboxAutologin rewrites the getty lines of a busybox /etc/inittab (original kept in inittabBackup, restored first so
// the result only depends on the current config).
func adaptBusyboxAutologin(root string, rt config.Runtime, user string, container bool, warn io.Writer) error {
	if orig, ok := readGuest(root, inittabBackup); ok {
		if err := guestWriteKeep(root, "/etc/inittab", orig, 0o644, -1); err != nil {
			return err
		}
	}
	s, ok := readGuest(root, "/etc/inittab")
	if !ok || (!rt.AutologinOn() && !container) {
		return nil
	}
	if rt.AutologinOn() && findLine(LoadAccounts(root).Passwd, user) < 0 {
		fmt.Fprintf(warn, "warning: runtime.autologin_user %q does not exist in the guest\n", user)
	}
	var out []string
	changed, autologin := false, false
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case container && vtGettyRe.MatchString(t):
			// a container has no virtual terminals: its console is /dev/console (the "console" getty line)
			l = "# omloader (container, no /dev/ttyN): " + l
			changed = true
		case rt.AutologinOn() && !strings.HasPrefix(t, "#") && strings.Contains(t, "getty") && (strings.Contains(t, "tty1") || strings.Contains(t, "ttyS0") || strings.HasSuffix(t, " console")) && !strings.Contains(t, ".omloader/autologin"):
			l = gettyRe.ReplaceAllString(l, "${1} -n -l /.omloader/autologin${2}")
			changed, autologin = true, true
		}
		out = append(out, l)
	}
	if rt.AutologinOn() && !autologin {
		fmt.Fprintln(warn, "warning: runtime.autologin: no tty1/ttyS0/console getty line found in /etc/inittab; autologin skipped")
	}
	if !changed {
		return nil
	}
	if !guestExists(root, inittabBackup) {
		if err := guestWrite(root, inittabBackup, []byte(s), 0o644); err != nil {
			return err
		}
	}
	if autologin {
		if err := guestWrite(root, guestHelperDir+"/autologin", []byte("#!/bin/sh\nexec /bin/login -f "+user+"\n"), 0o755); err != nil {
			return err
		}
	}
	return guestWriteKeep(root, "/etc/inittab", strings.Join(out, "\n"), 0o644, -1)
}

// applySystemdAutologin installs (or removes) the console autologin drop-ins of a systemd guest:
// getty@tty1, serial-getty@ttyS0 and console-getty. console-getty is the one a container actually uses:
// under systemd-nspawn the guest's /dev/console is a pty, so systemd's getty generator starts
// console-getty.service (TPath /dev/console), not getty@tty1 — without its drop-in the console shows a
// plain login prompt on every boot.
func applySystemdAutologin(root string, rt config.Runtime, user string, sysd bool, warn io.Writer) error {
	W := func(rel, data string, mode os.FileMode) error { return guestWrite(root, rel, []byte(data), mode) }
	dropins := []string{"/etc/systemd/system/getty@tty1.service.d/omloader-autologin.conf", "/etc/systemd/system/serial-getty@ttyS0.service.d/omloader-autologin.conf"}
	const consoleDropin = "/etc/systemd/system/console-getty.service.d/omloader-autologin.conf"
	if rt.AutologinOn() {
		if !sysd {
			fmt.Fprintln(warn, "warning: runtime.autologin is only implemented for systemd guests (use runtime.debug_shell for others)")
		} else if agetty := firstExisting(root, "/sbin/agetty", "/usr/sbin/agetty"); agetty == "" {
			fmt.Fprintln(warn, "warning: runtime.autologin: guest has no agetty; autologin skipped")
		} else {
			if findLine(LoadAccounts(root).Passwd, user) < 0 {
				fmt.Fprintf(warn, "warning: runtime.autologin_user %q does not exist in the guest\n", user)
			}
			if u := firstExisting(root, "/lib/systemd/system/getty@.service", "/usr/lib/systemd/system/getty@.service"); u != "" {
				// make sure tty1 has a getty even when the guest does not enable getty@tty1 itself
				if err := guestSymlink(root, "/etc/systemd/system/getty.target.wants/getty@tty1.service", u); err != nil {
					return err
				}
				// ... and that getty.target itself is started: minimal systemd images (jrei/systemd-debian) ship an empty
				// multi-user.target.wants, so nothing pulled getty.target in and the console stayed silent (no login prompt at all)
				if gt := firstExisting(root, "/lib/systemd/system/getty.target", "/usr/lib/systemd/system/getty.target"); gt != "" {
					if err := guestSymlink(root, "/etc/systemd/system/multi-user.target.wants/getty.target", gt); err != nil {
						return err
					}
				}
			}
			for _, d := range dropins {
				if err := W(d, "[Service]\nExecStart=\nExecStart=-"+agetty+" --autologin "+user+" --noclear %I $TERM\n", 0o644); err != nil {
					return err
				}
			}
			// console-getty is not a template unit (%I is empty): pass the console device "-" explicitly, mirroring
			// its stock ExecStart (agetty ... - ${TERM}); /dev/console is a pty under nspawn and may be tty1 on bare metal.
			if err := W(consoleDropin, "[Service]\nExecStart=\nExecStart=-"+agetty+" --autologin "+user+" --noclear --noreset --keep-baud 115200,57600,38400,9600 - $TERM\n", 0o644); err != nil {
				return err
			}
			// Images without udev (jrei/systemd-debian): serial-getty@ttyS0 BindsTo=dev-ttyS0.device, which never appears, so the
			// serial console would wait 90 s and then get no login. Replace it with a unit that has no device dependency.
			if firstExisting(root, "/lib/systemd/systemd-udevd", "/usr/lib/systemd/systemd-udevd") == "" {
				unit := "[Unit]\nDescription=omloader serial console login (image has no udev)\nAfter=systemd-user-sessions.service getty-pre.target\nBefore=getty.target\nConditionPathExists=/dev/ttyS0\n\n" +
					"[Service]\nExecStart=-" + agetty + " --autologin " + user + " --noclear --keep-baud 115200,57600,38400,9600 ttyS0 $TERM\n" +
					"Type=idle\nRestart=always\nRestartSec=1\nUtmpIdentifier=ttyS0\nTTYPath=/dev/ttyS0\nTTYReset=yes\nTTYVHangup=yes\nStandardInput=tty\nStandardOutput=tty\nIgnoreSIGPIPE=no\nSendSIGHUP=yes\n\n[Install]\nWantedBy=getty.target\n"
				const up = "/etc/systemd/system/omloader-serial-getty.service"
				if err := W(up, unit, 0o644); err != nil {
					return err
				}
				if err := guestSymlink(root, "/etc/systemd/system/getty.target.wants/omloader-serial-getty.service", up); err != nil {
					return err
				}
				if err := guestSymlink(root, "/etc/systemd/system/serial-getty@ttyS0.service", "/dev/null"); err != nil {
					return err
				}
			} else {
				guestRemove(root, "/etc/systemd/system/omloader-serial-getty.service")
				guestRemove(root, "/etc/systemd/system/getty.target.wants/omloader-serial-getty.service")
			}
		}
	} else {
		for _, d := range dropins {
			guestRemove(root, d)
		}
		guestRemove(root, consoleDropin)
	}
	return nil
}
