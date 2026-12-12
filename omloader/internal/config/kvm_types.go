package config

import (
	"fmt"
	"strconv"

	"gopkg.in/yaml.v3"
)

// kvm-vm configuration types (L1 of the kvm-vm MVP; see docs/kvm-vm-dev.md).
//
//	image.yaml `kvm:`  -> Image.KVM  (*KVMImage; nil when the block is absent)
//	boot.yaml  `kvm:`  -> Config.KVM  (KVMHost; defaults in configs/defaults.yaml)
//
// Empty string / zero values in KVMImage mean "use the profile preset / host default"; see KVMImage.Resolved.

// Image types / enums.
const (
	TypeKVMVM = "kvm-vm"

	KVMProfileLinux   = "linux"
	KVMProfileWindows = "windows"
	KVMProfileBSD     = "bsd"
	KVMProfileLegacy  = "legacy"
	KVMProfileCustom  = "custom"
)

// KVMProfiles / KVMBuses / KVMNICModels / KVMVGAs list the accepted enum values.
var (
	KVMProfiles  = []string{KVMProfileLinux, KVMProfileWindows, KVMProfileBSD, KVMProfileLegacy, KVMProfileCustom}
	KVMBuses     = []string{"virtio", "virtio-scsi", "nvme", "sata", "ide"}
	KVMNICModels = []string{"virtio-net", "e1000e", "e1000", "e1000-82545em", "rtl8139"}
	KVMVGAs      = []string{"virtio", "std", "qxl"}
)

// AutoInt is an integer that may be written "auto" (or left out): the zero value means auto.
type AutoInt int

// UnmarshalYAML accepts an integer, "auto" or "".
func (a *AutoInt) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: want an integer or \"auto\"", n.Line)
	}
	if n.Value == "auto" || n.Value == "" {
		*a = 0
		return nil
	}
	v, err := strconv.Atoi(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %q is not an integer or \"auto\"", n.Line, n.Value)
	}
	*a = AutoInt(v)
	return nil
}

// MarshalYAML writes 0 as "auto" (so the merged-map round trip in config.Load is lossless).
func (a AutoInt) MarshalYAML() (any, error) {
	if a == 0 {
		return "auto", nil
	}
	return int(a), nil
}

// KVMImage is the image.yaml `kvm:` block.
type KVMImage struct {
	Profile    string `yaml:"profile" json:"profile"`         // linux|windows|bsd|legacy|custom (default linux)
	Firmware   string `yaml:"firmware" json:"firmware"`       // uefi|bios (default: profile preset)
	SecureBoot bool   `yaml:"secure_boot" json:"secure_boot"` // uefi only
	TPM        string `yaml:"tpm" json:"tpm"`                 // none|tpm2|tpm1.2 — MVP: only none/"" accepted
	Machine    string `yaml:"machine" json:"machine"`         // q35|pc (default: profile preset)
	CPU        KVMCPU `yaml:"cpu" json:"cpu"`
	// Memory: "auto" (empty) or a size such as "8G". Hugepages is not implemented in the MVP (validation rejects true).
	Memory     string         `yaml:"memory" json:"memory"`
	Hugepages  bool           `yaml:"hugepages" json:"hugepages"`
	Resources  KVMResources   `yaml:"resources" json:"resources"`
	Disk       KVMDisk        `yaml:"disk" json:"disk"`
	ExtraDisks []KVMExtraDisk `yaml:"extra_disks" json:"extra_disks"`
	BootOrder  []string       `yaml:"boot_order" json:"boot_order"` // empty = auto; entries disk|cdrom|net
	Net        KVMNet         `yaml:"net" json:"net"`
	Display    KVMDisplay     `yaml:"display" json:"display"`
	Devices    KVMDevices     `yaml:"devices" json:"devices"`
	Shares     KVMShares      `yaml:"shares" json:"shares"`
	Exit       KVMExit        `yaml:"exit" json:"exit"`
	Debug      KVMDebug       `yaml:"debug" json:"debug"`
	// QemuArgs is the escape hatch: appended verbatim to the QEMU command line.
	QemuArgs []string `yaml:"qemu_args" json:"qemu_args"`
}

type KVMCPU struct {
	Model   string   `yaml:"model" json:"model"`     // host|qemu64|... (default: profile preset)
	Sockets AutoInt  `yaml:"sockets" json:"sockets"` // 0/auto
	Cores   AutoInt  `yaml:"cores" json:"cores"`
	Threads AutoInt  `yaml:"threads" json:"threads"`
	Flags   []string `yaml:"flags" json:"flags"`
	HyperV  string   `yaml:"hyperv" json:"hyperv"` // auto|on|off (auto: windows profile on)
}

// KVMResources are per-image overrides of the host resource plan (kvm.resources in boot.yaml); zero = host default.
type KVMResources struct {
	VCPUs          AutoInt `yaml:"vcpus" json:"vcpus"`                     // total vCPUs; 0/auto = host threads - reserve
	ReserveThreads AutoInt `yaml:"reserve_threads" json:"reserve_threads"` // host threads kept for the loader; 0/auto = host default
	Governor       string  `yaml:"governor" json:"governor"`               // "" = host default; performance|schedutil|ondemand|powersave|keep
}

type KVMDisk struct {
	Bus       string `yaml:"bus" json:"bus"`
	Cache     string `yaml:"cache" json:"cache"`     // none|writeback|writethrough|directsync|unsafe (default none)
	AIO       string `yaml:"aio" json:"aio"`         // native|io_uring|threads (default native)
	Discard   string `yaml:"discard" json:"discard"` // unmap|ignore (default unmap)
	Serial    string `yaml:"serial" json:"serial"`   // default omloader-root
	BootIndex int    `yaml:"boot_index" json:"boot_index"`
}

type KVMExtraDisk struct {
	File      string `yaml:"file" json:"file"` // relative to the image dir
	Media     string `yaml:"media" json:"media"`
	Bus       string `yaml:"bus" json:"bus"`
	Readonly  bool   `yaml:"readonly" json:"readonly"`
	Writable  bool   `yaml:"writable" json:"writable"`
	Snapshot  bool   `yaml:"snapshot" json:"snapshot"`
	BootIndex *int   `yaml:"boot_index" json:"boot_index"`
}

type KVMNet struct {
	Mode    string   `yaml:"mode" json:"mode"`   // user|none (MVP); nat|bridge|passthrough-nic rejected
	Model   string   `yaml:"model" json:"model"` // default: profile preset
	MAC     string   `yaml:"mac" json:"mac"`     // auto|"" or xx:xx:xx:xx:xx:xx
	Hostfwd []string `yaml:"hostfwd" json:"hostfwd"`
	Bridge  string   `yaml:"bridge" json:"bridge"`
}

type KVMDisplay struct {
	Mode     string         `yaml:"mode" json:"mode"` // local|vfio ("" = host default; vfio rejected in the MVP)
	Local    KVMDisplayLoc  `yaml:"local" json:"local"`
	DebugVNC KVMDebugVNCCfg `yaml:"debug_vnc" json:"debug_vnc"`
}

type KVMDisplayLoc struct {
	Toolkit    string `yaml:"toolkit" json:"toolkit"`       // sdl (only; software rendering, no OpenGL/Mesa)
	VGA        string `yaml:"vga" json:"vga"`               // default: profile preset
	Resolution string `yaml:"resolution" json:"resolution"` // native|WxH
	Monitors   int    `yaml:"monitors" json:"monitors"`     // MVP: 1
}

// KVMDebugVNCCfg is the debug VNC server (test/diagnostics). Enabled is a pointer: nil = inherit the host setting.
type KVMDebugVNCCfg struct {
	Enabled  *bool  `yaml:"enabled" json:"enabled"`
	Bind     string `yaml:"bind" json:"bind"` // loopback|all
	Password string `yaml:"password" json:"password"`
}

type KVMDevices struct {
	USB   KVMUSB   `yaml:"usb" json:"usb"`
	Input KVMInput `yaml:"input" json:"input"`
}

type KVMUSB struct {
	XHCI  KVMXHCI  `yaml:"xhci" json:"xhci"`
	Ports KVMPorts `yaml:"ports" json:"ports"`
}

// KVMXHCI is the guest xHCI port count; 0 = default (15/15).
type KVMXHCI struct {
	P2 int `yaml:"p2" json:"p2"`
	P3 int `yaml:"p3" json:"p3"`
}

// KVMPorts is the USB port policy: Policy "" = inherit (host, default all); a non-empty Table implies table.
type KVMPorts struct {
	Policy string         `yaml:"policy" json:"policy"` // all|table
	Table  []KVMPortEntry `yaml:"table" json:"table"`
}

// KVMPortEntry maps physical host ports (sysfs paths such as "1-6.1"; USB2+USB3 pair) to one guest slot.
type KVMPortEntry struct {
	Name      string   `yaml:"name" json:"name"`
	HostPorts []string `yaml:"hostports" json:"hostports"`
	GuestSlot int      `yaml:"guest_slot" json:"guest_slot"`
	OptOut    bool     `yaml:"optout" json:"optout"`
}

type KVMInput struct {
	HID        string   `yaml:"hid" json:"hid"` // auto|window|evdev|usb-host (default auto)
	Evdev      []string `yaml:"evdev" json:"evdev"`
	GrabToggle string   `yaml:"grab_toggle" json:"grab_toggle"`
}

// KVMShares: host folder sharing. MVP: one virtiofs folder <data>/omloader/share/, off by default.
type KVMShares struct {
	Folder KVMShareFolder `yaml:"folder" json:"folder"`
}

type KVMShareFolder struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	Tag      string `yaml:"tag" json:"tag"` // default "hostshare"
	Readonly bool   `yaml:"readonly" json:"readonly"`
}

type KVMExit struct {
	Action         string `yaml:"action" json:"action"`                     // inherit|poweroff|reboot|tui
	StopTimeoutSec int    `yaml:"stop_timeout_sec" json:"stop_timeout_sec"` // ACPI powerdown wait before quit (0 = 30)
}

// KVMDebug: test hooks (direct kernel boot bypasses the firmware; accel forces kvm|tcg).
type KVMDebug struct {
	Kernel string `yaml:"kernel" json:"kernel"`
	Initrd string `yaml:"initrd" json:"initrd"`
	Append string `yaml:"append" json:"append"`
	Accel  string `yaml:"accel" json:"accel"` // auto|kvm|tcg
}

// ---- host level (boot.yaml `kvm:`) ----

// KVMHost is the host-wide kvm section; image.yaml values override it field by field.
type KVMHost struct {
	Enabled   bool          `yaml:"enabled" json:"enabled"`
	Display   KVMHostDisp   `yaml:"display" json:"display"`
	Exit      KVMHostExit   `yaml:"exit" json:"exit"`
	Ports     KVMHostPorts  `yaml:"ports" json:"ports"`
	Resources KVMHostRes    `yaml:"resources" json:"resources"`
	DebugVNC  KVMHostVNC    `yaml:"debug_vnc" json:"debug_vnc"`
	Hotkeys   KVMHostHotkey `yaml:"hotkeys" json:"hotkeys"`
}

type KVMHostDisp struct {
	Mode    string `yaml:"mode" json:"mode"`       // local|vfio (vfio rejected in the MVP)
	Toolkit string `yaml:"toolkit" json:"toolkit"` // sdl (only)
}

type KVMHostExit struct {
	Action  string `yaml:"action" json:"action"`     // poweroff|reboot|tui
	OnCrash string `yaml:"on_crash" json:"on_crash"` // tui|poweroff|reboot (QEMU died unexpectedly)
}

// KVMHostPorts: policy default and per-machine port tables keyed by machine id (DMI product_uuid, else
// board_serial/product_name — the id scheme is owned by devd). A table present for the current machine wins over Policy.
// Under policy "all" the Excludes list (machine-id -> host port paths) opts ports out of forwarding.
type KVMHostPorts struct {
	Policy   string                    `yaml:"policy" json:"policy"` // all|table
	Tables   map[string][]KVMPortEntry `yaml:"tables" json:"tables"`
	Excludes map[string][]string       `yaml:"excludes" json:"excludes"` // policy "all": host port paths to never forward
}

type KVMHostRes struct {
	VCPUs          AutoInt `yaml:"vcpus" json:"vcpus"`
	ReserveThreads AutoInt `yaml:"reserve_threads" json:"reserve_threads"` // 0/auto = 1
	Memory         string  `yaml:"memory" json:"memory"`                   // auto|size
	Governor       string  `yaml:"governor" json:"governor"`               // performance|keep|...
	Hugepages      bool    `yaml:"hugepages" json:"hugepages"`             // not implemented in the MVP
}

type KVMHostVNC struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	Bind     string `yaml:"bind" json:"bind"`
	Password string `yaml:"password" json:"password"`
}

type KVMHostHotkey struct {
	ForceStop         string `yaml:"force_stop" json:"force_stop"`
	ReleaseInput      string `yaml:"release_input" json:"release_input"`
	PowerButtonAction string `yaml:"power_button_action" json:"power_button_action"` // acpi|stop|ignore
}

// ---- profile presets ----

// KVMPreset are the machine/cpu/disk/nic/vga defaults of a profile (pure data, golden-tested).
type KVMPreset struct {
	Firmware string `json:"firmware"`
	Machine  string `json:"machine"`
	CPUModel string `json:"cpu_model"`
	HyperV   string `json:"hyperv"` // on|off
	DiskBus  string `json:"disk_bus"`
	NICModel string `json:"nic_model"`
	VGA      string `json:"vga"`
}

// KVMPresetFor returns the preset of a profile ("" = linux); ok is false for an unknown profile.
func KVMPresetFor(profile string) (KVMPreset, bool) {
	base := KVMPreset{Firmware: "uefi", Machine: "q35", CPUModel: "host", HyperV: "off", DiskBus: "virtio", NICModel: "virtio-net", VGA: "std"}
	switch profile {
	case "", KVMProfileLinux, KVMProfileCustom:
		return base, true
	case KVMProfileWindows:
		base.HyperV, base.VGA = "on", "std"
		return base, true
	case KVMProfileBSD:
		base.VGA = "std"
		return base, true
	case KVMProfileLegacy:
		return KVMPreset{Firmware: "bios", Machine: "pc", CPUModel: "qemu64", HyperV: "off", DiskBus: "ide", NICModel: "e1000", VGA: "std"}, true
	}
	return KVMPreset{}, false
}

// Resolved returns a copy with every empty machine/cpu/disk/net/display field filled from the profile preset and the
// documented defaults. Host-dependent values (auto cores, memory, ports policy, exit action) stay zero: they are
// resolved by the launcher with KVMHost (see ResolveExit / ResolvePortsPolicy).
func (k KVMImage) Resolved() KVMImage {
	p, ok := KVMPresetFor(k.Profile)
	if !ok {
		p, _ = KVMPresetFor("")
	}
	if k.Profile == "" {
		k.Profile = KVMProfileLinux
	}
	def := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
	}
	def(&k.Firmware, p.Firmware)
	def(&k.Machine, p.Machine)
	def(&k.TPM, "none")
	def(&k.CPU.Model, p.CPUModel)
	def(&k.CPU.HyperV, "auto")
	if k.CPU.HyperV == "auto" {
		k.CPU.HyperV = p.HyperV
	}
	def(&k.Disk.Bus, p.DiskBus)
	def(&k.Disk.Cache, "none")
	def(&k.Disk.AIO, "native")
	def(&k.Disk.Discard, "unmap")
	def(&k.Disk.Serial, "omloader-root")
	def(&k.Net.Mode, "user")
	def(&k.Net.Model, p.NICModel)
	def(&k.Display.Local.VGA, p.VGA)
	def(&k.Display.Local.Resolution, "native")
	if k.Display.Local.Monitors == 0 {
		k.Display.Local.Monitors = 1
	}
	if k.Devices.USB.XHCI.P2 == 0 {
		k.Devices.USB.XHCI.P2 = 15
	}
	if k.Devices.USB.XHCI.P3 == 0 {
		k.Devices.USB.XHCI.P3 = 15
	}
	def(&k.Devices.Input.HID, "auto")
	def(&k.Devices.Input.GrabToggle, "lctrl+rctrl")
	def(&k.Shares.Folder.Tag, "hostshare")
	def(&k.Debug.Accel, "auto")
	if k.Exit.StopTimeoutSec == 0 {
		k.Exit.StopTimeoutSec = 30
	}
	return k
}

// KVMOrDefault returns the image's kvm block (a zero block when image.yaml has none).
func (i *Image) KVMOrDefault() KVMImage {
	if i == nil || i.KVM == nil {
		return KVMImage{}
	}
	return *i.KVM
}

// ResolveExit returns the effective exit action: image `exit.action` unless "" or "inherit", else the host's.
func ResolveExit(img KVMImage, host KVMHost) string {
	if a := img.Exit.Action; a != "" && a != "inherit" {
		return a
	}
	if host.Exit.Action != "" {
		return host.Exit.Action
	}
	return "poweroff"
}

// ResolvePortsPolicy applies the plan §4.0 rule: a port table (image, else host table for machineID) means "table";
// otherwise the image policy, else the host policy, else "all". It returns the policy that applies, the table (only
// when policy is "table") and the per-machine opt-out exclude list (host.Ports.Excludes[machineID], honoured under "all").
func ResolvePortsPolicy(img KVMImage, host KVMHost, machineID string) (string, []KVMPortEntry, []string) {
	if t := img.Devices.USB.Ports.Table; len(t) > 0 {
		return "table", t, nil
	}
	if t := host.Ports.Tables[machineID]; machineID != "" && len(t) > 0 {
		return "table", t, nil
	}
	for _, p := range []string{img.Devices.USB.Ports.Policy, host.Ports.Policy} {
		if p != "" {
			var ex []string
			if p == "all" && machineID != "" {
				ex = host.Ports.Excludes[machineID]
			}
			return p, nil, ex
		}
	}
	return "all", nil, host.Ports.Excludes[machineID]
}
