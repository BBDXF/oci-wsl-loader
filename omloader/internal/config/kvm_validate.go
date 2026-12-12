package config

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	kvmHostPortRe = regexp.MustCompile(`^\d+-\d+(\.\d+)*$`)
	kvmMACRe      = regexp.MustCompile(`^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`)
	kvmResRe      = regexp.MustCompile(`^(native|\d{3,5}x\d{3,5})$`)
	kvmFwdRe      = regexp.MustCompile(`^(tcp|udp):[^:]*:\d+-[^:]*:\d+$`)
	kvmHotkeyRe   = regexp.MustCompile(`^[a-z0-9]+([+-][a-z0-9]+)*$`)
	kvmTagRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,36}$`)
)

type addFn = func(path, format string, a ...any)
type enumFn = func(path, v string, set ...string)

func notImpl(add addFn, path, what string) {
	add(path, "%s is not implemented in this release (kvm-vm MVP)", what)
}

func validSizeOrAuto(v string) error {
	if v == "" || v == "auto" {
		return nil
	}
	n, err := ParseSize(v)
	if err != nil {
		return err
	}
	if n < 256<<20 {
		return fmt.Errorf("%q is below 256M", v)
	}
	return nil
}

// validateKVMHost checks the boot.yaml `kvm:` section.
func validateKVMHost(k KVMHost, add addFn, enum enumFn) {
	enum("kvm.display.mode", k.Display.Mode, "local", "vfio")
	if k.Display.Mode == "vfio" {
		notImpl(add, "kvm.display.mode", "display mode \"vfio\" (GPU passthrough)")
	}
	enum("kvm.display.toolkit", k.Display.Toolkit, "sdl")
	enum("kvm.exit.action", k.Exit.Action, "poweroff", "reboot", "tui")
	enum("kvm.exit.on_crash", k.Exit.OnCrash, "poweroff", "reboot", "tui")
	enum("kvm.ports.policy", k.Ports.Policy, "all", "table")
	for m, t := range k.Ports.Tables {
		validatePortTable("kvm.ports.tables."+m, t, add)
	}
	for m, ex := range k.Ports.Excludes {
		for i, h := range ex {
			if !kvmHostPortRe.MatchString(h) {
				add("kvm.ports.excludes."+m, "entry %d: invalid host port %q (want a sysfs USB path such as 1-6 or 2-8.1)", i, h)
			}
		}
	}
	if k.Resources.VCPUs < 0 {
		add("kvm.resources.vcpus", "must be >= 0 (0 = auto)")
	}
	if k.Resources.ReserveThreads < 0 {
		add("kvm.resources.reserve_threads", "must be >= 0 (0 = auto)")
	}
	if err := validSizeOrAuto(k.Resources.Memory); err != nil {
		add("kvm.resources.memory", "invalid: %v (want auto or a size such as 8G)", err)
	}
	if k.Resources.Governor != "" {
		enum("kvm.resources.governor", k.Resources.Governor, "performance", "schedutil", "ondemand", "powersave", "keep")
	}
	if k.Resources.Hugepages {
		notImpl(add, "kvm.resources.hugepages", "hugepages")
	}
	enum("kvm.debug_vnc.bind", k.DebugVNC.Bind, "loopback", "all")
	for _, hk := range []struct{ p, v string }{{"force_stop", k.Hotkeys.ForceStop}, {"release_input", k.Hotkeys.ReleaseInput}} {
		if hk.v != "" && !kvmHotkeyRe.MatchString(strings.ToLower(hk.v)) {
			add("kvm.hotkeys."+hk.p, "invalid hotkey %q (want e.g. ctrl+alt+shift+f12)", hk.v)
		}
	}
	enum("kvm.hotkeys.power_button_action", k.Hotkeys.PowerButtonAction, "acpi", "stop", "ignore")
}

func validatePortTable(path string, t []KVMPortEntry, add addFn) {
	names, slots := map[string]bool{}, map[int]string{}
	for i, e := range t {
		if e.Name == "" {
			add(path, "entry %d: name required", i)
		} else if names[e.Name] {
			add(path, "entry %d: duplicate name %q", i, e.Name)
		}
		names[e.Name] = true
		if len(e.HostPorts) == 0 {
			add(path, "entry %d (%s): hostports must not be empty", i, e.Name)
		}
		for _, h := range e.HostPorts {
			if !kvmHostPortRe.MatchString(h) {
				add(path, "entry %d (%s): invalid host port %q (want a sysfs USB path such as 1-6 or 2-8.1)", i, e.Name, h)
			}
		}
		if e.OptOut {
			continue
		}
		if e.GuestSlot < 1 || e.GuestSlot > XHCIMaxPortsCfg {
			add(path, "entry %d (%s): guest_slot must be 1..%d", i, e.Name, XHCIMaxPortsCfg)
		} else if o, dup := slots[e.GuestSlot]; dup {
			add(path, "entry %d (%s): guest_slot %d already used by %q", i, e.Name, e.GuestSlot, o)
		}
		slots[e.GuestSlot] = e.Name
	}
}

// XHCIMaxPortsCfg mirrors kvm.XHCIMaxPorts (QEMU XHCI_MAXPORTS_2/3); internal/kvm imports config, so it is repeated here.
const XHCIMaxPortsCfg = 15

// validateKVMImage checks the image.yaml `kvm:` block (type kvm-vm).
func validateKVMImage(k KVMImage, add addFn, enum enumFn) {
	const p = "image.kvm"
	profile := k.Profile
	if profile == "" {
		profile = KVMProfileLinux
	}
	enum(p+".profile", profile, KVMProfiles...)
	enum(p+".firmware", k.Firmware, "", "uefi", "bios")
	r := k.Resolved()
	enum(p+".machine", r.Machine, "q35", "pc")
	if k.SecureBoot && r.Firmware != "uefi" {
		add(p+".secure_boot", "requires firmware uefi")
	}
	enum(p+".tpm", k.TPM, "", "none", "tpm2", "tpm1.2")
	if k.TPM != "" && k.TPM != "none" {
		notImpl(add, p+".tpm", "TPM (swtpm); set tpm: none — Windows 11 is not supported yet")
	}
	if hasDotDot(k.Debug.Kernel) || hasDotDot(k.Debug.Initrd) {
		add(p+".debug", "paths must not contain '..'")
	}
	if r.CPU.Model == "" || strings.ContainsAny(r.CPU.Model, " ,\n") {
		add(p+".cpu.model", "invalid cpu model %q", r.CPU.Model)
	}
	for _, f := range k.CPU.Flags {
		if f == "" || strings.ContainsAny(f, " ,\n") {
			add(p+".cpu.flags", "invalid flag %q", f)
		}
	}
	enum(p+".cpu.hyperv", k.CPU.HyperV, "", "auto", "on", "off")
	for _, c := range []struct {
		n string
		v AutoInt
	}{{"sockets", k.CPU.Sockets}, {"cores", k.CPU.Cores}, {"threads", k.CPU.Threads}, {"resources.vcpus", k.Resources.VCPUs}, {"resources.reserve_threads", k.Resources.ReserveThreads}} {
		if c.v < 0 {
			add(p+"."+c.n, "must be >= 0 (0/auto = automatic)")
		}
	}
	if err := validSizeOrAuto(k.Memory); err != nil {
		add(p+".memory", "invalid: %v (want auto or a size such as 8G)", err)
	}
	if k.Hugepages {
		notImpl(add, p+".hugepages", "hugepages")
	}
	if k.Resources.Governor != "" {
		enum(p+".resources.governor", k.Resources.Governor, "performance", "schedutil", "ondemand", "powersave", "keep")
	}
	enum(p+".disk.bus", r.Disk.Bus, KVMBuses...)
	enum(p+".disk.cache", r.Disk.Cache, "none", "writeback", "writethrough", "directsync", "unsafe")
	enum(p+".disk.aio", r.Disk.AIO, "native", "io_uring", "threads")
	enum(p+".disk.discard", r.Disk.Discard, "unmap", "ignore")
	if k.Disk.BootIndex < 0 {
		add(p+".disk.boot_index", "must be >= 0")
	}
	for i, d := range k.ExtraDisks {
		ep := fmt.Sprintf("%s.extra_disks", p)
		if d.File == "" {
			add(ep, "entry %d: file required", i)
		}
		if hasDotDot(d.File) || strings.HasPrefix(d.File, "/") {
			add(ep, "entry %d: file %q must be relative to the image dir without '..'", i, d.File)
		}
		enum(ep+".media", d.Media, "", "disk", "cdrom")
		if d.Bus != "" {
			enum(ep+".bus", d.Bus, KVMBuses...)
		}
		if d.Readonly && d.Writable {
			add(ep, "entry %d (%s): readonly and writable are mutually exclusive", i, d.File)
		}
		if d.Snapshot && !d.Writable {
			add(ep, "entry %d (%s): snapshot: true needs writable: true", i, d.File)
		}
	}
	for _, b := range k.BootOrder {
		enum(p+".boot_order", b, "disk", "cdrom", "net")
	}
	enum(p+".net.mode", r.Net.Mode, "user", "none", "nat", "bridge", "passthrough-nic")
	if in(r.Net.Mode, "nat", "bridge", "passthrough-nic") {
		add(p+".net.mode", "net mode %s is not implemented in this release (use user or none)", r.Net.Mode)
	}
	enum(p+".net.model", r.Net.Model, KVMNICModels...)
	if m := k.Net.MAC; m != "" && m != "auto" && !kvmMACRe.MatchString(m) {
		add(p+".net.mac", "invalid MAC %q (want auto or xx:xx:xx:xx:xx:xx)", m)
	}
	for _, f := range k.Net.Hostfwd {
		if !kvmFwdRe.MatchString(f) {
			add(p+".net.hostfwd", "invalid rule %q (want proto:hostaddr:hostport-guestaddr:guestport, e.g. tcp::2222-:22)", f)
		}
	}
	enum(p+".display.mode", k.Display.Mode, "", "local", "vfio")
	if k.Display.Mode == "vfio" {
		notImpl(add, p+".display.mode", "display mode \"vfio\" (GPU passthrough)")
	}
	enum(p+".display.local.toolkit", k.Display.Local.Toolkit, "", "sdl")
	enum(p+".display.local.vga", r.Display.Local.VGA, KVMVGAs...)
	if !kvmResRe.MatchString(r.Display.Local.Resolution) {
		add(p+".display.local.resolution", "invalid %q (want native or WxH)", r.Display.Local.Resolution)
	}
	if k.Display.Local.Monitors < 0 || k.Display.Local.Monitors > 1 {
		add(p+".display.local.monitors", "only 1 monitor is supported in this release")
	}
	if b := k.Display.DebugVNC.Bind; b != "" {
		enum(p+".display.debug_vnc.bind", b, "loopback", "all")
	}
	for _, x := range []struct {
		n string
		v int
	}{{"p2", k.Devices.USB.XHCI.P2}, {"p3", k.Devices.USB.XHCI.P3}} {
		if x.v < 0 || x.v > XHCIMaxPortsCfg {
			add(p+".devices.usb.xhci."+x.n, "must be 1..%d (0 = default 15)", XHCIMaxPortsCfg)
		}
	}
	if k.Devices.USB.Ports.Policy != "" {
		enum(p+".devices.usb.ports.policy", k.Devices.USB.Ports.Policy, "all", "table")
	}
	validatePortTable(p+".devices.usb.ports.table", k.Devices.USB.Ports.Table, add)
	if k.Devices.USB.Ports.Policy == "table" && len(k.Devices.USB.Ports.Table) == 0 {
		add(p+".devices.usb.ports.policy", "policy table needs a non-empty table (or leave policy unset to use the host's)")
	}
	enum(p+".devices.input.hid", r.Devices.Input.HID, "auto", "window", "evdev", "usb-host")
	if t := k.Shares.Folder.Tag; t != "" && !kvmTagRe.MatchString(t) {
		add(p+".shares.folder.tag", "invalid tag %q", t)
	}
	enum(p+".exit.action", k.Exit.Action, "", "inherit", "poweroff", "reboot", "tui")
	if k.Exit.StopTimeoutSec < 0 {
		add(p+".exit.stop_timeout_sec", "must be >= 0")
	}
	enum(p+".debug.accel", r.Debug.Accel, "auto", "kvm", "tcg")
}
