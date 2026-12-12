package kvm

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"omloader/internal/config"
)

// QemuSpec is the pure input of BuildQemu: everything host-dependent is already resolved by the launcher
// (paths, plan, accel, aio, headless), so the builder never touches the filesystem or the environment.
type QemuSpec struct {
	Name     string
	Img      config.KVMImage // MUST be Resolved()
	Host     config.KVMHost
	Plan     Plan
	Device   string // dm device (or read-only linear dm when ReadOnly)
	ReadOnly bool   // base booted read-only: the disk is attached read-only
	ImageDir string // extra_disks / debug kernel paths are relative to it
	RunDir   string
	Binary   string // default qemu-system-x86_64

	Accel    string // kvm | tcg
	AIO      string // native | io_uring | threads, already degraded by the launcher's runtime probe
	Headless bool   // no local display (no DRM / test): -display none
	// Firmware (uefi): OVMF code (read-only) and this node's VARS; ignored for bios.
	OVMFCode, NVRAM string
	// ShareSock: virtiofsd socket ("" = no shared folder).
	ShareSock string
	// VNCSecretFile: file with the debug VNC password (secret object); used when debug_vnc is on.
	VNCSecretFile string
	VNCEnabled    bool
	// Cage wraps the command for display local (ignored when Headless).
	Cage bool
	// ExtraEnv is appended to the child environment (tests).
}

// Cmdline is the built command: Argv[0] is the executable (cage or qemu), Env the extra environment, Warn notes for the user.
type Cmdline struct {
	Argv []string
	Env  []string
	Warn []string
}

// String is the shell-ish one-line form for dry-run (not for execution).
func (c Cmdline) String() string {
	var b strings.Builder
	for _, e := range c.Env {
		b.WriteString(e + " ")
	}
	for i, a := range c.Argv {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(shq(a))
	}
	return b.String()
}

func shq(a string) string {
	if a == "" || strings.ContainsAny(a, " \t'\"\\$;&|<>*?{}()") {
		return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return a
}

// Hyper-V enlightenments of the windows profile (⚠ the exact set depends on the QEMU version: golden-pinned).
const hypervFlags = "hv-relaxed,hv-vapic,hv-spinlocks=0x1fff,hv-vpindex,hv-runtime,hv-synic,hv-stimer,hv-time,hv-tlbflush,hv-ipi"

// CageEnv is the environment cage+SDL need on a bare console without Mesa/OpenGL (⚠ L6 verifies on a real run).
// runtimeDir is a private 0700 XDG_RUNTIME_DIR.
func CageEnv(runtimeDir string) []string {
	return []string{
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"LIBSEAT_BACKEND=builtin", // no seatd/logind on the loader: wlroots opens the VT and DRM itself (root)
		"WLR_BACKENDS=drm,libinput",
		"WLR_RENDERER=pixman",       // software renderer: no EGL/GBM/Mesa
		"WLR_NO_HARDWARE_CURSORS=1", // DRM dumb buffers: draw the cursor in software
		"WLR_LIBINPUT_NO_DEVICES=1", // start even if no input device exists yet (hot-plug later)
		// QEMU's SDL runs on cage's rootless Xwayland: SDL's Wayland backend hangs (libdecor without a plugin) and then segfaults
		// (GL window recreate, Wayland_DestroyWindow) without Mesa/EGL (found by e2e-kvm)
		"SDL_VIDEODRIVER=x11",
		"SDL_RENDER_DRIVER=software", // SDL2 software renderer (no GL/GLES)
	}
}

// BuildQemu builds the full QEMU (optionally cage-wrapped) command line. Pure.
func BuildQemu(s QemuSpec) (Cmdline, error) {
	var c Cmdline
	k := s.Img
	if k.Profile == "" {
		return c, fmt.Errorf("kvm: image config is not resolved")
	}
	bin := s.Binary
	if bin == "" {
		bin = "qemu-system-x86_64"
	}
	if s.Device == "" {
		return c, fmt.Errorf("kvm: no disk device")
	}
	tcg := s.Accel == "tcg"
	a := []string{bin}
	add := func(x ...string) { a = append(a, x...) }
	warn := func(f string, v ...any) { c.Warn = append(c.Warn, fmt.Sprintf(f, v...)) }

	add("-name", fmt.Sprintf("omloader-%s,process=omloader-%s", s.Name, s.Name))
	add("-nodefaults", "-no-user-config", "-monitor", "none")
	add("-pidfile", filepath.Join(s.RunDir, "qemu.pid"))

	// machine / cpu / memory
	uefi := k.Firmware == "uefi"
	mach := k.Machine + ",accel=" + s.Accel + ",usb=off"
	if k.Machine == "q35" {
		mach += ",smm=" + onoff(uefi && k.SecureBoot)
	}
	share := s.ShareSock != ""
	if share {
		mach += ",memory-backend=mem"
	}
	add("-machine", mach)
	if tcg {
		add("-accel", "tcg,thread=multi")
	}
	add("-cpu", cpuArg(k, tcg))
	p := s.Plan
	if p.VCPUs < 1 || p.MemMiB < 1 {
		return c, fmt.Errorf("kvm: empty resource plan")
	}
	add("-smp", fmt.Sprintf("%d,sockets=%d,cores=%d,threads=%d", p.VCPUs, p.Sockets, p.Cores, p.Threads))
	add("-m", fmt.Sprintf("%dM", p.MemMiB))
	if share { // virtiofs needs guest RAM shared with the vhost-user daemon
		add("-object", fmt.Sprintf("memory-backend-memfd,id=mem,size=%dM,share=on", p.MemMiB))
	}
	if k.Profile == config.KVMProfileWindows {
		add("-rtc", "base=localtime")
	} else {
		add("-rtc", "base=utc")
	}
	add("-object", "rng-random,id=rng0,filename=/dev/urandom", "-device", "virtio-rng-pci,rng=rng0")

	// firmware
	if uefi {
		if s.OVMFCode == "" || s.NVRAM == "" {
			return c, fmt.Errorf("kvm: firmware uefi needs OVMF code and a VARS file")
		}
		if k.SecureBoot {
			add("-global", "driver=cfi.pflash01,property=secure,value=on")
		}
		add("-drive", "if=pflash,format=raw,unit=0,readonly=on,file="+s.OVMFCode)
		add("-drive", "if=pflash,format=raw,unit=1,file="+s.NVRAM)
	}

	// USB: the controller devd attaches host devices to (see contract.XHCI)
	x := XHCI{ID: XHCIID, P2: k.Devices.USB.XHCI.P2, P3: k.Devices.USB.XHCI.P3}
	if err := x.Validate(); err != nil {
		return c, err
	}
	xp := x.P2 // static input devices sit on the top USB2 ports (devd.ReservedTop keeps placeholders off them)
	add("-device", fmt.Sprintf("qemu-xhci,id=%s,p2=%d,p3=%d", x.ID, x.P2, x.P3))
	switch ResolveHID(HIDMode(k.Devices.Input.HID), DisplayLocal) {
	case HIDWindow:
		add("-device", "usb-kbd,bus="+x.ID+".0,port="+strconv.Itoa(xp), "-device", "usb-tablet,bus="+x.ID+".0,port="+strconv.Itoa(xp-1))
	case HIDEvdev:
		add("-device", "usb-kbd,bus="+x.ID+".0,port="+strconv.Itoa(xp), "-device", "usb-mouse,bus="+x.ID+".0,port="+strconv.Itoa(xp-1)) // fed by devd's input-linux objects
	}

	// boot order -> bootindex
	bi := bootIndexes(k)

	// disks
	blk := &diskBuilder{k: k, add: add, warn: warn, q35: k.Machine == "q35", aio: s.AIO, vcpus: p.VCPUs}
	blk.root(s.Device, s.ReadOnly, bi)
	for i, d := range k.ExtraDisks {
		blk.extra(i, s.ImageDir, d, bi)
	}

	// network
	if k.Net.Mode != "none" {
		nd := "user,id=net0"
		for _, f := range k.Net.Hostfwd {
			nd += ",hostfwd=" + f
		}
		add("-netdev", nd)
		dev := nicDevice(k.Net.Model) + ",netdev=net0"
		if m := k.Net.MAC; m != "" && m != "auto" {
			dev += ",mac=" + m
		}
		if i, ok := bi["net"]; ok {
			dev += fmt.Sprintf(",bootindex=%d", i)
		}
		add("-device", dev)
	}

	// display
	switch {
	case s.Headless:
		add("-display", "none")
		add("-device", vgaDevice(k))
	default:
		sdl := "sdl,gl=off"
		if !s.Cage { // not under cage (tests/outer window): keep windowed
			add("-display", sdl)
		} else {
			add("-display", sdl+",full-screen=on")
		}
		add("-device", vgaDevice(k))
	}
	if s.VNCEnabled {
		if s.VNCSecretFile == "" {
			return c, fmt.Errorf("kvm: debug_vnc needs a secret file")
		}
		host := "127.0.0.1"
		if s.Img.Display.DebugVNC.Bind == "all" {
			host = "0.0.0.0"
			warn("debug_vnc listens on all interfaces")
		}
		add("-object", "secret,id=vncsec,file="+s.VNCSecretFile)
		add("-vnc", host+":0,password-secret=vncsec")
	}

	// shared folder
	if share {
		add("-chardev", "socket,id=vfs0,path="+s.ShareSock)
		add("-device", "vhost-user-fs-pci,chardev=vfs0,tag="+k.Shares.Folder.Tag)
	}

	// control / logging
	// two control channels: qmp.sock (devd, short sessions) and qmp-ctl.sock (the launcher's long-lived event session);
	// a QMP chardev serves one client at a time, so they must not share a socket.
	add("-qmp", "unix:"+filepath.Join(s.RunDir, "qmp.sock")+",server,nowait")
	add("-chardev", "socket,id=qmpctl,path="+filepath.Join(s.RunDir, "qmp-ctl.sock")+",server=on,wait=off", "-mon", "chardev=qmpctl,mode=control")
	if k.Debug.Kernel != "" {
		add("-kernel", filepath.Join(s.ImageDir, k.Debug.Kernel))
		if k.Debug.Initrd != "" {
			add("-initrd", filepath.Join(s.ImageDir, k.Debug.Initrd))
		}
		if k.Debug.Append != "" {
			add("-append", k.Debug.Append)
		}
		add("-serial", "stdio") // ⚠ test hook: guest console on the launcher's stdout (outer serial in e2e)
	} else {
		add("-serial", "file:"+filepath.Join(s.RunDir, "serial.log"))
	}

	if len(k.QemuArgs) > 0 {
		warn("qemu_args escape hatch in use: %d argument(s) appended verbatim (unsupported)", len(k.QemuArgs))
		add(k.QemuArgs...)
	}

	if s.Cage && !s.Headless {
		c.Env = CageEnv(filepath.Join(s.RunDir, "xdg"))
		c.Argv = append([]string{"cage", "-s", "--"}, a...)
	} else {
		c.Argv = a
	}
	return c, nil
}

func onoff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func cpuArg(k config.KVMImage, tcg bool) string {
	m := k.CPU.Model
	if tcg {
		return "max"
	}
	if m == "host" {
		m = "host,migratable=off"
	}
	if k.CPU.HyperV == "on" {
		m += "," + hypervFlags
	}
	for _, f := range k.CPU.Flags {
		if !strings.HasPrefix(f, "+") && !strings.HasPrefix(f, "-") && !strings.Contains(f, "=") {
			f = "+" + f
		}
		m += "," + f
	}
	return m
}

func nicDevice(model string) string {
	if model == "virtio-net" {
		return "virtio-net-pci"
	}
	return model
}

// vgaDevice: std (default), virtio-vga (no GL) or qxl-vga; optional fixed resolution.
func vgaDevice(k config.KVMImage) string {
	d := map[string]string{"std": "VGA", "virtio": "virtio-vga", "qxl": "qxl-vga"}[k.Display.Local.VGA]
	if d == "" {
		d = "VGA"
	}
	if r := k.Display.Local.Resolution; r != "" && r != "native" && d != "qxl-vga" {
		if w, h, ok := strings.Cut(r, "x"); ok {
			d += fmt.Sprintf(",xres=%s,yres=%s", w, h)
		}
	}
	return d
}

// bootIndexes maps "disk"/"cdrom"/"net" to bootindex when boot_order is set (1-based order); empty = nil (per-device settings apply).
func bootIndexes(k config.KVMImage) map[string]int {
	if len(k.BootOrder) == 0 {
		return nil
	}
	m := map[string]int{}
	for i, b := range k.BootOrder {
		m[b] = i
	}
	return m
}

type diskBuilder struct {
	k     config.KVMImage
	add   func(...string)
	warn  func(string, ...any)
	q35   bool
	aio   string
	vcpus int
	ide   int // next ide slot
	scsi  bool
}

func (b *diskBuilder) cacheOpts() (direct, noFlush bool, writeCache string) {
	switch b.k.Disk.Cache {
	case "writeback":
		return false, false, "on"
	case "writethrough":
		return false, false, "off"
	case "directsync":
		return true, false, "off"
	case "unsafe":
		return false, true, "on"
	}
	return true, false, "on" // none
}

func (b *diskBuilder) root(dev string, ro bool, bi map[string]int) {
	direct, noFlush, wc := b.cacheOpts()
	aio := b.aio
	if aio == "" {
		aio = "native"
	}
	if aio != "threads" && !direct {
		aio = "threads" // native/io_uring need O_DIRECT
	}
	f := fmt.Sprintf("driver=host_device,node-name=osdisk-file,filename=%s,cache.direct=%s,cache.no-flush=%s,aio=%s,discard=%s", dev, onoff(direct), onoff(noFlush), aio, b.k.Disk.Discard)
	r := "driver=raw,node-name=osdisk,file=osdisk-file"
	if ro {
		f += ",read-only=on"
		r += ",read-only=on"
	}
	b.add("-blockdev", f, "-blockdev", r)
	idx := b.k.Disk.BootIndex
	if i, ok := bi["disk"]; ok {
		idx = i
	}
	if idx == 0 && b.k.Debug.Kernel != "" {
		idx = 1 // QEMU >= 9 reserves bootindex 0 for the -kernel linuxboot option ROM ("The bootindex 0 has already been used", found by e2e-kvm)
	}
	nq := b.vcpus
	if nq > 8 {
		nq = 8
	}
	common := fmt.Sprintf("drive=osdisk,serial=%s,bootindex=%d", b.k.Disk.Serial, idx)
	b.add("-object", "iothread,id=io1")
	switch b.k.Disk.Bus {
	case "virtio":
		b.add("-device", fmt.Sprintf("virtio-blk-pci,%s,iothread=io1,num-queues=%d,write-cache=%s", common, nq, wc))
	case "virtio-scsi":
		b.add("-device", fmt.Sprintf("virtio-scsi-pci,id=scsi0,iothread=io1,num_queues=%d", nq))
		b.add("-device", fmt.Sprintf("scsi-hd,bus=scsi0.0,%s,write-cache=%s", common, wc))
		b.scsi = true
	case "nvme":
		b.add("-device", fmt.Sprintf("nvme,%s", common)) // nvme has no write-cache/iothread knob in older QEMU
	default: // sata | ide
		b.add("-device", fmt.Sprintf("ide-hd,%s,%s,write-cache=%s", common, b.ideBus(), wc))
	}
}

// ideBus allocates the next ide slot: q35's ich9-ahci exposes ide.0..ide.5, i440fx piix has ide.0/1 with unit 0/1.
func (b *diskBuilder) ideBus() string {
	n := b.ide
	b.ide++
	if b.q35 {
		return fmt.Sprintf("bus=ide.%d", n)
	}
	return fmt.Sprintf("bus=ide.%d,unit=%d", n/2, n%2)
}

func (b *diskBuilder) extra(i int, imageDir string, d config.KVMExtraDisk, bi map[string]int) {
	id := fmt.Sprintf("xd%d", i)
	cd := d.Media == "cdrom"
	file := filepath.Join(imageDir, d.File)
	drv := fmt.Sprintf("file=%s,if=none,id=%s,format=raw,cache=none", file, id)
	if cd || !d.Writable {
		drv += ",readonly=on"
	}
	if d.Snapshot {
		drv += ",snapshot=on"
	}
	b.add("-drive", drv)
	bus := d.Bus
	if bus == "" {
		bus = b.k.Disk.Bus
	}
	var bootidx string
	switch {
	case d.BootIndex != nil:
		bootidx = fmt.Sprintf(",bootindex=%d", *d.BootIndex)
	case cd:
		if n, ok := bi["cdrom"]; ok {
			bootidx = fmt.Sprintf(",bootindex=%d", n)
		}
	}
	switch {
	case cd && bus == "virtio-scsi" && b.scsi:
		b.add("-device", fmt.Sprintf("scsi-cd,bus=scsi0.0,drive=%s%s", id, bootidx))
	case cd:
		if bus != "sata" && bus != "ide" && bus != "virtio-scsi" {
			b.warn("extra disk %s: cdrom on bus %s is not possible; attached as ide-cd", d.File, bus)
		}
		b.add("-device", fmt.Sprintf("ide-cd,drive=%s,%s%s", id, b.ideBus(), bootidx))
	case bus == "virtio-scsi" && b.scsi:
		b.add("-device", fmt.Sprintf("scsi-hd,bus=scsi0.0,drive=%s%s", id, bootidx))
	case bus == "virtio-scsi":
		b.add("-device", "virtio-scsi-pci,id=scsi0")
		b.scsi = true
		b.add("-device", fmt.Sprintf("scsi-hd,bus=scsi0.0,drive=%s%s", id, bootidx))
	case bus == "nvme":
		b.add("-device", fmt.Sprintf("nvme,drive=%s,serial=xd%d%s", id, i, bootidx))
	case bus == "sata" || bus == "ide":
		b.add("-device", fmt.Sprintf("ide-hd,drive=%s,%s%s", id, b.ideBus(), bootidx))
	default:
		b.add("-device", fmt.Sprintf("virtio-blk-pci,drive=%s%s", id, bootidx))
	}
}
