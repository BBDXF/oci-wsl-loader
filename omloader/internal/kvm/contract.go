// Package kvm is the kvm-vm runtime (QEMU launcher, resource plan, devd, add-on).
//
// contract.go is the FROZEN shared contract of the kvm-vm MVP (see docs/kvm-vm-dev.md). It holds only
// constants, path builders and small value types that more than one lane codes against. After L0 it is
// read-only: need a change? ask L0 (one owner, so lanes never diverge).
//
// Lane index (who owns which files; lanes never write outside their own range):
//
//	L0  contract.go, devdcfg/, boot.go (stub RunBoot), cmd/omloader/{kvm,devd}.go skeletons (bodies replaced by L2/L3/L5)
//	L1  internal/config/{kvm_types.go,validate.go,load.go}, configs/defaults.yaml, schema/*.json,
//	    internal/imgimport/{import.go,kvm.go}, cmd/omloader/import_kvm.go   (image.yaml `kvm:` types + `import kvm-vm`)
//	L2  internal/kvm/{preflight,plan,cmdline,qmp,launch,restore,share}.go, internal/boot (kvm-vm only),
//	    internal/snapmgr/{store.go,state.go}, kvm run/doctor in cmd/omloader/kvm.go   (launcher; implements RunBoot, MakePlan)
//	L3  internal/kvm/devd/*, cmd/omloader/devd.go   (devd daemon, `devd status|learn`; reads devdcfg.Config)
//	L4  internal/tui/*, cmd/omloader/{tui.go,tui_oneshot.go}   (TUI integration; calls subcommands, never devd internals)
//	L5  internal/kvm/addon.go, build/*, Makefile kvm-addon   (add-on kvm.sqfs; `kvm addon attach|detach|status`)
//	L6  test/*kvm*   (e2e)
//	L7  docs/*, README*.md
package kvm

import (
	"fmt"
	"path/filepath"
	"strings"

	"omloader/internal/config"
)

// ---- add-on (single read-only squashfs, owned by L5) ----

const (
	// AddonRel is the add-on path relative to the data partition root (mounted at /mnt/images).
	AddonRel = "omloader/addons/kvm.sqfs"
	// AddonMount is where the add-on squashfs is loop-mounted; its usr/ is overlaid onto /usr.
	AddonMount = "/run/omloader/kvm-addon"
	// AddonReleaseRel is the build-info file inside the add-on (DEBIAN_VERSION, libc6 version at build time).
	AddonReleaseRel = "usr/lib/omloader/kvm-addon.release"
)

// ---- runtime paths ----

// RunRoot is the per-boot runtime directory root; one subdirectory per image.
const RunRoot = "/run/omloader/kvm"

// RunDir is /run/omloader/kvm/<name>.
func RunDir(name string) string { return filepath.Join(RunRoot, name) }

// QMPSock is the QMP unix socket of the VM (created by QEMU, used by launcher and devd).
func QMPSock(name string) string { return filepath.Join(RunDir(name), "qmp.sock") }

// DevdConfigPath is devd.json (written by the launcher (L2), read by devd (L3)).
func DevdConfigPath(name string) string { return filepath.Join(RunDir(name), "devd.json") }

// RestorePath records host tunings (governor, ...) to undo on exit.
func RestorePath(name string) string { return filepath.Join(RunDir(name), "restore.json") }

// ResultPath is the one-line machine-readable outcome of a VM run, written by the launcher (L2) on every
// exit path (after cleanup) and read by the TUI (L4) to build the post-VM result line. The run dir may be
// cleaned before the TUI reads it, so this is the durable record when qemu.log is gone.
// Content: "ok\n" on success, or "fail rc=<n>: <last qemu.log line>\n" on failure (the reason is omitted when empty).
func ResultPath(name string) string { return filepath.Join(RunDir(name), "result") }

// ---- state sidecar (per snapshot node, see plan §3) ----

const (
	CowExt    = ".cow"
	StateExt  = ".state"
	NVRAMFile = "OVMF_VARS.fd"
	TPMDir    = "tpm"
)

// StateDir maps a node file name ("<id>.cow", as in tree.json Node.File; a bare id is accepted too) to its
// state sidecar dir <snaproot>/<image>/<node>.state.
func StateDir(snapRoot, image, nodeFile string) string {
	return filepath.Join(snapRoot, image, strings.TrimSuffix(nodeFile, CowExt)+StateExt)
}

// NVRAMPath is <node>.state/OVMF_VARS.fd; TPMPath is <node>.state/tpm.
func NVRAMPath(stateDir string) string { return filepath.Join(stateDir, NVRAMFile) }
func TPMPath(stateDir string) string   { return filepath.Join(stateDir, TPMDir) }

// BaseVerifiedRel is the already-verified stamp (size+mtime+sha) next to the image's snapshots.
const BaseVerifiedRel = "base.verified"

// ---- enums (string values as they appear in YAML/JSON) ----

type DisplayMode string

const (
	DisplayLocal DisplayMode = "local" // cage + SDL/GTK window on the host console
	DisplayVFIO  DisplayMode = "vfio"  // GPU passthrough (OUT of MVP: validation rejects)
)

// IsValid reports whether m is a known display mode (the empty string is not; defaulting is L1's job).
func (m DisplayMode) IsValid() bool { return m == DisplayLocal || m == DisplayVFIO }

// ExitAction is what omloader does after the VM exits (kvm.exit.action / boot.yaml kvm.exit_action).
type ExitAction string

const (
	ExitPoweroff ExitAction = "poweroff"
	ExitReboot   ExitAction = "reboot"
	ExitTUI      ExitAction = "tui"
)

func (a ExitAction) IsValid() bool { return a == ExitPoweroff || a == ExitReboot || a == ExitTUI }

// PortsPolicy: how USB ports are chosen. "all" = no port table: forward every device except boot disk,
// hubs and host-mounted storage; "table" = only the configured port table. A port table for the current
// machine in boot.yaml implies "table"; otherwise the configured policy (default "all") applies.
type PortsPolicy string

const (
	PortsAll   PortsPolicy = "all"
	PortsTable PortsPolicy = "table"
)

func (p PortsPolicy) IsValid() bool { return p == PortsAll || p == PortsTable }

// HIDMode: how pure-HID devices reach the guest.
type HIDMode string

const (
	HIDWindow  HIDMode = "window"   // host reads them (cage/libinput) and feeds the QEMU window (default for local)
	HIDEvdev   HIDMode = "evdev"    // input-linux grab (default for vfio/headless)
	HIDUSBHost HIDMode = "usb-host" // forward the real device (host loses it)
	HIDAuto    HIDMode = "auto"     // image.yaml only: resolves to window (local) / evdev (otherwise)
)

func (h HIDMode) IsValid() bool {
	return h == HIDWindow || h == HIDEvdev || h == HIDUSBHost || h == HIDAuto
}

// ResolveHID turns "auto"/"" into the concrete mode for the display.
func ResolveHID(h HIDMode, d DisplayMode) HIDMode {
	if h != "" && h != HIDAuto {
		return h
	}
	if d == DisplayLocal || d == "" {
		return HIDWindow
	}
	return HIDEvdev
}

// ---- xHCI defaults (QEMU XHCI_MAXPORTS_2/3 = 15, XHCI_MAXSLOTS = 64) ----

const (
	XHCIID                 = "omxhci"
	XHCIMaxPorts           = 15
	XHCIDefaultP2          = 15
	XHCIDefaultP3          = 15
	DefaultForceStopHotkey = "ctrl+alt+shift+f12"
)

// XHCI describes the guest xHCI controller (`-device qemu-xhci,id=ID,p2=,p3=`).
type XHCI struct {
	ID string `json:"id"`
	P2 int    `json:"p2"`
	P3 int    `json:"p3"`
}

// DefaultXHCI returns the default controller (15/15).
func DefaultXHCI() XHCI { return XHCI{ID: XHCIID, P2: XHCIDefaultP2, P3: XHCIDefaultP3} }

// Validate checks 1 <= P2,P3 <= XHCIMaxPorts and a non-empty ID.
func (x XHCI) Validate() error {
	if x.ID == "" {
		return fmt.Errorf("xhci: empty id")
	}
	if x.P2 < 1 || x.P2 > XHCIMaxPorts || x.P3 < 1 || x.P3 > XHCIMaxPorts {
		return fmt.Errorf("xhci: p2/p3 must be 1..%d (got %d/%d)", XHCIMaxPorts, x.P2, x.P3)
	}
	return nil
}

// ---- launcher input/output (owned by L2, signatures frozen here) ----

// Spec is the launcher input. L2 may append fields; L1 supplies the parsed kvm block via config.
type Spec struct {
	Image    *config.Image // parsed image.yaml (L1 adds the `kvm` block to config.Image)
	Name     string        // image name
	Base     string        // base file (raw or raw-squashfs-mounted raw)
	Device   string        // final dm device given to QEMU (/dev/mapper/...)
	StateDir string        // StateDir() of the booted node
	Run      string        // RunDir(Name)
}

// Detected is the probed host (parsed from /proc/cpuinfo, /sys, /proc/meminfo; pure input of MakePlan).
type Detected struct {
	Threads, Cores, Sockets  int
	PCoreThreads             int // Intel hybrid: P-core threads (0 = not hybrid)
	MemTotalMiB, MemAvailMiB int
}

// ResourceCfg is the resolved resource request (0 / "auto" already mapped by L1 to the zero value).
type ResourceCfg struct {
	VCPUs          int // 0 = auto
	ReserveThreads int // -1 = auto
	MemMiB         int // 0 = auto
	Governor       string
}

// Plan is the resolved resource allocation, printed by `boot --dry-run`/doctor.
type Plan struct {
	VCPUs, Sockets, Cores, Threads int
	MemMiB                         int
	Governor                       string
	Notes                          []string
}

// BootArgs carries the `omloader boot` flags relevant to kvm-vm (RunBoot input).
type BootArgs struct {
	Image, Snapshot       string
	Ephemeral, DryRun, RO bool
	ConfigPath            string // -c
	ImagesRoot, SnapRoot  string
	ImageCfg              *config.Image // parsed image.yaml (res.Image)
}
