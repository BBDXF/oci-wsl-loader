// Package wslvm builds the QEMU/KVM command line used to run a VM image inside WSL2
// (nested KVM, headless): UEFI firmware, a virtio disk backed by the instance's qcow2
// layer chain, QEMU user-mode networking with a few port forwards, and the desktop
// exposed through QEMU's own VNC server (with a websocket, so a browser can show it) or
// SPICE (the default, native window and clipboard on Windows via virt-viewer).
// The serial console stays on the terminal that started the VM unless SPICE is used.
package wslvm

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// FwDir is where the rootfs ships the QEMU firmware and data files.
const FwDir = "/usr/share/omloader/qemu"

// Display modes.
const (
	DisplayVNC    = "vnc"
	DisplayWindow = "window" // legacy: QEMU SDL through WSLg (title/drag/mouse/clipboard limitations)
	DisplaySpice  = "spice"  // default: native Windows window and clipboard via virt-viewer
	DisplayNone   = "none"
)

// Ports are the host (WSL localhost) ports of one instance. WSL forwards listeners on
// localhost to Windows, so everything below is reachable as localhost:<port> from Windows.
type Ports struct {
	VNC   int // raw VNC (QEMU -vnc display N => 5900+N)
	WS    int // VNC over websocket (QEMU: 5700+N)
	Web   int // the embedded noVNC web page
	Spice int // SPICE
	SSH   int // -> guest :22
	RDP   int // -> guest :3389
}

// PortsFor derives the ports of instance index (0 = the first instance).
func PortsFor(index int) Ports {
	return Ports{VNC: 5900 + index, WS: 5700 + index, Web: 6080 + index, Spice: 5930 + index, SSH: 2222 + index, RDP: 13389 + index}
}

// Config describes one VM run.
type Config struct {
	Name  string // instance key (<image> or <image>-<suffix>)
	Index int    // numeric port index (PortsFor); named instances hash above 999
	// Suffix is the instance suffix the Index was derived from ("" default,
	// "N" numbered, or a custom name); the banner shows it for named instances.
	Suffix   string
	Disk     string // the live qcow2 layer
	Vars     string // writable copy of the UEFI variable store
	MemMiB   int
	CPUs     int
	Display  string
	FwDir    string // "" = FwDir
	QMP      string // unix socket path of the QMP monitor ("" = none)
	Binary   string // "" = qemu-system-x86_64
	NoKVM    bool   // tests: run without KVM acceleration
	Hostname string
	// SeedDir (the cloud-init NoCloud files, see Seed.WriteDir) is presented to the guest as a FAT disk labelled CIDATA ("" = none).
	SeedDir string
	// VNCPasswordFile holds the VNC/SPICE password (QEMU secret object, file mode 0600); "" = no password.
	VNCPasswordFile string
	// VNCPassword is only shown in the banner (the secret itself is read from VNCPasswordFile).
	VNCPassword string
	// SpiceAddr is the address printed for SPICE clients (the WSL eth0 IP when available,
	// otherwise localhost). The server itself binds 0.0.0.0 so both work.
	SpiceAddr string
}

// Defaults for unset values.
const (
	DefaultMemMiB = 2048
	MaxAutoCPUs   = 4
)

func (c Config) fw() string {
	if c.FwDir != "" {
		return c.FwDir
	}
	return FwDir
}

// Args is the qemu-system-x86_64 argument list (without the binary).
func (c Config) Args() ([]string, error) {
	if c.Name == "" || c.Disk == "" || c.Vars == "" {
		return nil, fmt.Errorf("vm: name, disk and vars are required")
	}
	mem, cpus := c.MemMiB, c.CPUs
	if mem <= 0 {
		mem = DefaultMemMiB
	}
	if cpus <= 0 {
		cpus = 1
	}
	fw := c.fw()
	p := PortsFor(c.Index)
	accel := "kvm"
	if c.NoKVM {
		accel = "tcg"
	}
	a := []string{
		"-name", c.Name,
		"-L", fw,
		"-machine", "q35,accel=" + accel,
		"-cpu", map[bool]string{true: "max", false: "host"}[c.NoKVM],
		"-smp", strconv.Itoa(cpus),
		"-m", strconv.Itoa(mem),
		"-drive", "if=pflash,format=raw,unit=0,readonly=on,file=" + filepath.Join(fw, "OVMF_CODE.fd"),
		"-drive", "if=pflash,format=raw,unit=1,file=" + c.Vars,
		// virtio-scsi like LXD: the guest sees /dev/sda (its first-boot root growing expects that name)
		"-drive", "file=" + c.Disk + ",format=qcow2,if=none,id=disk0,discard=unmap",
		"-device", "virtio-scsi-pci,id=scsi0",
		"-device", "scsi-hd,bus=scsi0.0,drive=disk0,bootindex=0",
		// LXD/Incus guest images look for this virtio port (their agent is not run here, but the directory must exist)
		"-device", "virtio-serial-pci,id=vserial0",
		"-chardev", "null,id=incus-agent",
		"-device", "virtserialport,bus=vserial0.0,chardev=incus-agent,name=org.linuxcontainers.incus",
		"-netdev", fmt.Sprintf("user,id=net0,hostfwd=tcp:127.0.0.1:%d-:22,hostfwd=tcp:127.0.0.1:%d-:3389", p.SSH, p.RDP),
		"-device", "virtio-net-pci,netdev=net0",
		"-object", "rng-random,id=rng0,filename=/dev/urandom",
		"-device", "virtio-rng-pci,rng=rng0",
		"-device", "qemu-xhci", "-device", "usb-tablet", "-device", "usb-kbd",
		"-nodefaults", "-no-user-config",
		"-serial", "mon:stdio",
	}
	if c.Display == DisplaySpice {
		// SPICE has no terminal console: the desktop (and the clipboard) are on the
		// client, so nothing owns stdio here. Keeping mon:stdio would tie the VM to the
		// launching terminal (and break running it in the background); drop it so the
		// VM survives independently.
		a[len(a)-2], a[len(a)-1] = "-serial", "none"
	}
	if c.SeedDir != "" {
		a = append(a, "-blockdev", "driver=vvfat,node-name=cidata,dir="+strings.ReplaceAll(c.SeedDir, ",", ",,")+",label=CIDATA,fat-type=16,read-only=on",
			"-device", "scsi-hd,bus=scsi0.0,drive=cidata")
	}
	pw := ""
	if c.VNCPasswordFile != "" {
		a = append(a, "-object", "secret,id=vncpw,file="+c.VNCPasswordFile)
		pw = ",password-secret=vncpw"
	}
	switch c.Display {
	case "", DisplayVNC:
		a = append(a, "-display", "none", "-device", "VGA,vgamem_mb=32",
			"-vnc", fmt.Sprintf("127.0.0.1:%d,websocket=on%s", p.VNC-5900, pw))
	case DisplayWindow:
		a = append(a, "-display", "sdl,gl=off,window-close=on", "-device", "VGA,vgamem_mb=32",
			"-vnc", fmt.Sprintf("127.0.0.1:%d,websocket=on%s", p.VNC-5900, pw))
	case DisplaySpice:
		a = append(a, "-display", "none", "-device", "qxl-vga,vgamem_mb=32",
			"-spice", spiceArg("0.0.0.0", p.Spice, pw != ""),
			"-chardev", "spicevmc,id=vdagent,name=vdagent",
			"-device", "virtserialport,bus=vserial0.0,chardev=vdagent,name=com.redhat.spice.0")
	case DisplayNone:
		a = append(a, "-display", "none")
	default:
		return nil, fmt.Errorf("vm: unknown display %q", c.Display)
	}
	if c.QMP != "" {
		a = append(a, "-qmp", "unix:"+c.QMP+",server=on,wait=off")
	}
	return a, nil
}

// Banner tells the user how to reach the VM (printed before the serial console takes the terminal).
func (c Config) Banner() string {
	p := PortsFor(c.Index)
	var b strings.Builder
	tag := "#" + strconv.Itoa(c.Index)
	if c.Suffix != "" {
		tag = c.Suffix // named instances have no port number to show
	}
	fmt.Fprintf(&b, "omloader: VM %s (instance %s) starting under QEMU/KVM — %d MiB, %d CPU(s)\n", c.Name, tag, orInt(c.MemMiB, DefaultMemMiB), orInt(c.CPUs, 1))
	switch c.Display {
	case DisplayWindow:
		fmt.Fprintf(&b, "  desktop window          : opens on your Windows desktop (WSLg); Ctrl+Alt+G releases the mouse\n")
		fmt.Fprintf(&b, "  note: under WSLg the SDL window has no native titlebar/drag/close, no mouse sync or clipboard; use display: spice for those\n")
		fmt.Fprintf(&b, "  or in your browser      : http://localhost:%d/   (VNC client: localhost:%d)\n", p.Web, p.VNC)
	case "", DisplayVNC:
		fmt.Fprintf(&b, "  desktop in your browser : http://localhost:%d/\n", p.Web)
		fmt.Fprintf(&b, "  VNC client              : localhost:%d\n", p.VNC)
	case DisplaySpice:
		addr := c.SpiceAddr
		if addr == "" {
			addr = "localhost"
		}
		fmt.Fprintf(&b, "  SPICE client (virt-viewer): spice://%s:%d\n", addr, p.Spice)
	}
	if c.VNCPassword != "" && c.Display != DisplayNone {
		fmt.Fprintf(&b, "  desktop password        : %s   (the default account password; change it in the first-boot form)\n", c.VNCPassword)
	}
	fmt.Fprintf(&b, "  forwarded to the guest  : localhost:%d -> :22 (ssh)   localhost:%d -> :3389 (rdp, if the guest runs xrdp)\n", p.SSH, p.RDP)
	if c.Display != DisplaySpice {
		fmt.Fprintf(&b, "  serial console          : this terminal (Ctrl-A X powers the VM off; Ctrl-A C switches to the QEMU monitor)\n")
	}
	return b.String()
}

func orInt(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

func spiceArg(addr string, port int, password bool) string {
	if password {
		return fmt.Sprintf("addr=%s,port=%d,password-secret=vncpw", addr, port)
	}
	return fmt.Sprintf("addr=%s,port=%d,disable-ticketing=on", addr, port)
}

// InternalIP returns the WSL2 eth0 IPv4 address (reachable from Windows on the
// vEthernet(WSL) network), or "" when none is available (callers fall back to localhost).
func InternalIP() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifs {
		if ifc.Name != "eth0" {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			return ""
		}
		for _, a := range addrs {
			if v, ok := a.(*net.IPNet); ok && v.IP.To4() != nil && !v.IP.IsLoopback() {
				return v.IP.String()
			}
		}
		return ""
	}
	return ""
}

// WindowEnv is the environment that lets QEMU's SDL window reach the Windows desktop through WSLg.
func WindowEnv() []string {
	// SDL is pinned to X11 (WSLg serves it too) with the software renderer: no Wayland client libraries and no GPU are shipped.
	// WSLg's Xwayland does not deliver XI_RawMotion; force SDL's X11 warp-based relative mouse
	// so guest pointer motion has a chance of staying in sync.
	return []string{"DISPLAY=:0", "SDL_VIDEODRIVER=x11", "SDL_RENDER_DRIVER=software",
		"SDL_VIDEO_X11_XINPUT=0", "SDL_MOUSE_RELATIVE_MODE_WARP=1", "SDL_VIDEO_X11_WMCLASS=omloader",
		"XDG_RUNTIME_DIR=/mnt/wslg/runtime-dir", "PULSE_SERVER=unix:/mnt/wslg/PulseServer"}
}

// WindowSupport reports why the SDL window cannot be used ("" nil error = it can): WSLg must be present and this QEMU must have
// the SDL display module. qemu is the qemu-system-x86_64 path.
func WindowSupport(qemu string) error {
	if _, err := os.Stat("/mnt/wslg/runtime-dir"); err != nil {
		return fmt.Errorf("WSLg is not available in this distro (no /mnt/wslg); update WSL (wsl --update) or enable WSLg")
	}
	_, x := os.Stat("/tmp/.X11-unix/X0")
	_, w := os.Stat("/mnt/wslg/runtime-dir/wayland-0")
	if x != nil && w != nil {
		return fmt.Errorf("WSLg has no display socket (/tmp/.X11-unix/X0, /mnt/wslg/runtime-dir/wayland-0)")
	}
	out, err := exec.Command(qemu, "-display", "help").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "sdl") {
		return fmt.Errorf("this QEMU build has no SDL display module")
	}
	return nil
}
