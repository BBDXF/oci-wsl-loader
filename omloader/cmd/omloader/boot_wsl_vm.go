package main

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"omloader/internal/boot"
	"omloader/internal/config"
	"omloader/internal/snapmgr"
	"omloader/internal/wslvm"
)

// VM images on WSL run under QEMU/KVM (nested virtualization) instead of systemd-nspawn.
// They use the same snapshot tree as every other image, stored as qcow2 backing chains
// (snapshots.mode qcow2-chain: the stock WSL2 kernel has no device-mapper snapshot target).
// The desktop is QEMU's SPICE server (Windows virt-viewer); VNC, the embedded noVNC page
// and a serial console are available as fallbacks/alternatives.

// wslVMSupported reports whether this distro can run VM images (QEMU and qemu-img installed).
func wslVMSupported() bool {
	for _, b := range []string{"qemu-system-x86_64", "qemu-img"} {
		if _, err := exec.LookPath(b); err != nil {
			return false
		}
	}
	return true
}

// isVMImage reports whether the image is a VM (lxd-vm / kvm-vm).
func isVMImage(res *config.Resolved) bool {
	return res.Image != nil && (res.Image.Type == "lxd-vm" || res.Image.Type == config.TypeKVMVM)
}

// vmRunDir is /run/omloader/<key>: the QMP socket and the connection info of a running VM.
func vmRunDir(key string) string { return filepath.Join("/run/omloader", key) }

// vmInfo is vm.json in the run dir: what the TUI shows for a running VM.
type vmInfo struct {
	Key     string `json:"key"`
	Display string `json:"display"`
	Web     string `json:"web,omitempty"`
	VNC     string `json:"vnc,omitempty"`
	Spice   string `json:"spice,omitempty"`
	Pass    string `json:"password,omitempty"`
	SSH     string `json:"ssh"`
	RDP     string `json:"rdp"`
	PID     int    `json:"pid"`
}

func readVMInfo(key string) (vmInfo, bool) {
	b, err := os.ReadFile(filepath.Join(vmRunDir(key), "vm.json"))
	if err != nil {
		return vmInfo{}, false
	}
	var v vmInfo
	return v, json.Unmarshal(b, &v) == nil
}

// vmPortIndex derives the numeric port index of an instance (wslvm.PortsFor):
// the default instance is 0, a numbered suffix is the number itself, a named
// one hashes into 1000..1999 so its ports never collide with the numbered
// slots' (0..999).
func vmPortIndex(suffix string) int {
	if suffix == "" {
		return 0
	}
	if n, err := strconv.Atoi(suffix); err == nil && strconv.Itoa(n) == suffix && n >= 0 && n < 1000 {
		return n
	}
	h := fnv.New32a()
	h.Write([]byte(suffix))
	return 1000 + int(h.Sum32()%1000)
}

// vmDiskBytes is the virtual root disk size to give the first layer: the wizard's choice, else the configured default
// (0 = keep the image's own size).
func vmDiskBytes(res *config.Resolved, ini *boot.InitState) int64 {
	v, _ := vmRootSizeDefault(res)
	if ini != nil && ini.VMDisk != "" {
		v = ini.VMDisk
	}
	n, err := config.ParseVMRootSize(v)
	if err != nil {
		return 0
	}
	return n
}

// vmKeep reports whether the first-boot wizard kept an image-provided value
// (the row was shown but the user left it on the image's own setting). The
// image's explicit vm: block then wins over an --accept-defaults value.
func vmKeep(ini *boot.InitState, k string) bool {
	if ini == nil {
		return false
	}
	for _, x := range ini.Keep {
		if x == k {
			return true
		}
	}
	return false
}

// vmSpecWith overlays the machine rows the first-boot wizard confirmed (memory, cpus, display) on the image's vm: block.
func vmSpecWith(spec *config.VMSpec, ini *boot.InitState) *config.VMSpec {
	if ini == nil || (ini.VMMemory == "" && ini.VMCPUs == "" && ini.VMDisplay == "") {
		return spec
	}
	out := config.VMSpec{}
	if spec != nil {
		out = *spec
	}
	if ini.VMMemory != "" {
		out.Memory = ini.VMMemory
	}
	if ini.VMCPUs == "auto" {
		out.CPUs = 0
	} else if n, err := strconv.Atoi(ini.VMCPUs); err == nil && n > 0 {
		out.CPUs = n
	}
	if ini.VMDisplay != "" && !vmKeep(ini, boot.FVMDisplay) {
		out.Display = ini.VMDisplay
	}
	return &out
}

// vmMemMiB / vmCPUs resolve image.yaml's vm: block against the host.
func vmMemMiB(v *config.VMSpec) int {
	if v != nil && v.Memory != "" {
		if b, err := config.ParseSize(v.Memory); err == nil && b > 0 {
			return int(b >> 20)
		}
	}
	return wslvm.DefaultMemMiB
}

func vmCPUs(v *config.VMSpec) int {
	if v != nil && v.CPUs > 0 {
		return v.CPUs
	}
	n := runtime.NumCPU()
	if n > wslvm.MaxAutoCPUs {
		n = wslvm.MaxAutoCPUs
	}
	return n
}

// planVMLayer picks (and creates) the qcow2 layer the VM runs on, like boot.BuildPlan does for the
// other image types: current continues the live node, an ephemeral/base/snapshot boot gets a throwaway child.
func planVMLayer(st *snapmgr.Store, snap string, eph, create bool) (id string, err error) {
	if create {
		if _, err := st.GCEphemeral(false); err != nil {
			return "", err
		}
	}
	t := st.Tree
	switch snap {
	case "", "current":
		if eph {
			parent := t.Current
			if parent == "" {
				parent = t.LiveParent
			}
			id = t.AddNode(parent, true)
		} else {
			id, _ = t.EnsureLive()
		}
	case "base":
		id = t.AddNode("", true)
	default:
		pid, err := t.ResolveSnapshot(snap, false)
		if err != nil {
			return "", err
		}
		id = t.AddNode(pid, true)
	}
	if create {
		if !st.LayerExists(id) {
			if err := st.CreateLayer(id); err != nil {
				return "", err
			}
		}
		if err := st.Save(); err != nil {
			return "", err
		}
	}
	return id, nil
}

// copyFile copies src to dst (mode 0644).
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// startWebUI starts the embedded noVNC page (set by boot_wsl_vm_web.go); nil = not built in.
var startWebUI func(port, wsPort int, password string) (io.Closer, error)

type vmBoot struct {
	res      *config.Resolved
	imageDir string
	image    string
	suffix   string // instance suffix ("" default instance, "N" numbered, or a name)
	snap     string
	eph, dry bool
	accept   bool // apply the first-boot defaults without asking
	snapRoot string
}

func runBootWSLVM(b vmBoot, out, errw io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(errw, "error:", err); return 1 }
	if b.res.Image.Snapshots.Mode != snapmgr.ModeQcow2 {
		return fail(fmt.Errorf("image %s keeps its disk for the dm-snapshot mode, which the WSL2 kernel does not provide: pull it again (VM images are imported as qcow2 snapshot chains on WSL)", b.image))
	}
	qemu, err := exec.LookPath("qemu-system-x86_64")
	if err != nil && !b.dry {
		return fail(fmt.Errorf("qemu-system-x86_64 not found: this distro was built without the QEMU bundle (rebuild the rootfs)"))
	}
	if !b.dry {
		if _, err := exec.LookPath("qemu-img"); err != nil {
			return fail(fmt.Errorf("qemu-img not found: this distro was built without the QEMU bundle (rebuild the rootfs)"))
		}
		f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			return fail(fmt.Errorf("/dev/kvm is not usable (%v): enable nested virtualization for WSL2 (%%USERPROFILE%%\\.wslconfig: [wsl2] nestedVirtualization=true) and run wsl --shutdown", err))
		}
		f.Close()
	}
	// instance slot: same rule as containers (default suffix = first free slot)
	if instanceBusy(instanceRoot(b.image, b.suffix)) {
		if b.suffix != "" {
			return fail(fmt.Errorf("instance %s of %s is already running; pass a free --instance NAME", b.suffix, b.image))
		}
		n := 1
		for instanceBusy(instanceRoot(b.image, strconv.Itoa(n))) {
			n++
		}
		fmt.Fprintf(errw, "note: %s instance 0 is already running; booting parallel instance %d\n", b.image, n)
		b.suffix = strconv.Itoa(n)
	}
	key := snapmgr.Key(b.image, b.suffix)
	st, err := snapmgr.Open(b.snapRoot, key, true)
	if err != nil {
		return fail(err)
	}
	if err := st.WithImage(b.res, b.imageDir); err != nil {
		return fail(err)
	}
	if st.Tree.BaseSHA256 != "" && b.res.Image.SHA256 != "" && !strings.EqualFold(st.Tree.BaseSHA256, b.res.Image.SHA256) {
		return fail(fmt.Errorf("snapshot tree %s belongs to a different base image (sha256 differs): delete the instance or the image", key))
	}
	if b.dry {
		st.Tree = st.Tree.Clone() // plan only
	}
	// first-boot wizard (the same init.json the containers use) -> cloud-init seed + the desktop password
	ini, skipInit, err := boot.ResolveInit(&b.res.Config, vmHints(b.res), b.image, b.imageDir, b.accept, b.dry)
	if err != nil {
		return fail(err)
	}
	var seed *wslvm.Seed
	if ini != nil && !skipInit {
		seed = vmSeed(b.res, ini, b.image, b.suffix, key)
	}
	st.DiskSize = vmDiskBytes(b.res, ini)
	id, err := planVMLayer(st, b.snap, b.eph, !b.dry)
	if err != nil {
		return fail(err)
	}
	pass := vmPassword(b.res, ini)
	spec := vmSpecWith(b.res.Image.VM, ini)
	// SPICE (Windows virt-viewer) is the default: under WSLg the SDL window cannot
	// give a native titlebar, drag/maximize/close, synchronized mouse or clipboard.
	display := wslvm.DisplaySpice
	if spec != nil && spec.Display != "" {
		display = spec.Display
	}
	cfg := wslvm.Config{Name: key, Index: vmPortIndex(b.suffix), Suffix: b.suffix, Disk: filepath.Join(st.Dir(), id+".qcow2"), Vars: filepath.Join(st.Dir(), "vars.fd"),
		MemMiB: vmMemMiB(spec), CPUs: vmCPUs(spec), Display: display, QMP: filepath.Join(vmRunDir(key), "qmp.sock"), VNCPassword: pass, SpiceAddr: wslvm.InternalIP()}
	if seed != nil {
		cfg.SeedDir = filepath.Join(vmRunDir(key), "cidata") // written below, before QEMU starts
	}
	if pass != "" && display != wslvm.DisplayNone {
		cfg.VNCPasswordFile = filepath.Join(vmRunDir(key), "vnc.pw")
	}
	if b.eph || st.Tree.Nodes[id].Ephemeral {
		cfg.Vars = filepath.Join(vmRunDir(key), "vars.fd") // a throwaway boot does not keep UEFI variables either
	}
	args, err := cfg.Args()
	if err != nil {
		return fail(err)
	}
	desc := "continuing live state"
	if st.Tree.Nodes[id].Ephemeral {
		desc = "ephemeral boot (nothing kept)"
	}
	fmt.Fprintf(out, "omloader: boot-wsl %s: %s [layer %s]\n", b.image, desc, id)
	if b.dry {
		fmt.Fprintf(out, "qemu-system-x86_64 %s\n", strings.Join(args, " "))
		return 0
	}
	if err := os.MkdirAll(vmRunDir(key), 0o755); err != nil {
		return fail(err)
	}
	if _, err := os.Stat(cfg.Vars); err != nil {
		if err := copyFile(filepath.Join(wslvm.FwDir, "OVMF_VARS.fd"), cfg.Vars); err != nil {
			return fail(fmt.Errorf("UEFI variable store: %w (the QEMU firmware is missing from this distro)", err))
		}
	}
	if cfg.VNCPasswordFile != "" {
		if err := os.WriteFile(cfg.VNCPasswordFile, []byte(pass), 0o600); err != nil {
			return fail(err)
		}
	}
	// the slot lock: instanceBusy() / the TUI see this instance as running while the file is flocked
	os.MkdirAll("/newroot", 0o755)
	lock, err := os.OpenFile(filepath.Join("/newroot", ".#"+key+".lck"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fail(fmt.Errorf("instance %s is already running", key))
	}
	if err := st.MarkInUse(id); err != nil {
		fmt.Fprintf(errw, "warning: cannot mark the image in use: %v\n", err)
	}
	defer func() {
		_ = st.ClearInUse()
		os.RemoveAll(vmRunDir(key))
	}()

	p := wslvm.PortsFor(cfg.Index)
	info := vmInfo{Key: key, Display: display, SSH: fmt.Sprintf("localhost:%d", p.SSH), RDP: fmt.Sprintf("localhost:%d", p.RDP), Pass: pass}
	if seed != nil {
		if err := seed.WriteDir(cfg.SeedDir); err != nil {
			return fail(fmt.Errorf("cannot prepare the first-boot data for the guest: %w", err))
		}
	}
	var web io.Closer
	switch display {
	case wslvm.DisplayVNC, wslvm.DisplayWindow:
		info.VNC = fmt.Sprintf("localhost:%d", p.VNC)
		if startWebUI != nil {
			if web, err = startWebUI(p.Web, p.WS, pass); err != nil {
				fmt.Fprintf(errw, "warning: the browser desktop page is unavailable (%v); use a VNC client on localhost:%d\n", err, p.VNC)
			} else {
				info.Web = fmt.Sprintf("http://localhost:%d/", p.Web)
				defer web.Close()
			}
		}
	case wslvm.DisplaySpice:
		addr := cfg.SpiceAddr
		if addr == "" {
			addr = "localhost"
		}
		info.Spice = fmt.Sprintf("spice://%s:%d", addr, p.Spice)
	}
	fmt.Fprint(out, cfg.Banner())

	cmd := exec.Command(qemu, args...)
	if display == wslvm.DisplayWindow {
		cmd.Env = append(os.Environ(), wslvm.WindowEnv()...)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	info.PID = cmd.Process.Pid
	if j, err := json.Marshal(info); err == nil {
		os.WriteFile(filepath.Join(vmRunDir(key), "vm.json"), j, 0o644)
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for s := range sigs {
			cmd.Process.Signal(s) // QEMU shuts down on SIGTERM/SIGHUP
		}
	}()
	err = cmd.Wait()
	signal.Stop(sigs)
	close(sigs)
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	if err != nil {
		return fail(err)
	}
	return 0
}

// vmSeed turns the first-boot init (wizard values over the config defaults) into the cloud-init seed of the guest.
func vmSeed(res *config.Resolved, ini *boot.InitState, image, suffix, key string) *wslvm.Seed {
	keep := func(k string) bool {
		for _, x := range ini.Keep {
			if x == k {
				return true
			}
		}
		return false
	}
	s := &wslvm.Seed{InstanceID: key + "-" + ini.Hash()[:8]}
	// The hostname is always set, even when the wizard row was left on what "the image provides": for an LXD VM image that is a
	// template LXD fills in, which plain QEMU never does (the guest would keep its build-time name or fall back to "localhost").
	s.Hostname = boot.ScaleInitHostname(ini.Hostname, image, suffix)
	if !keep(boot.FTimezone) {
		s.Timezone = ini.Timezone
	}
	if !keep(boot.FLocale) {
		s.Locale = ini.Locale
	}
	if !keep(boot.FKeymap) {
		s.Keymap = ini.Keymap
	}
	rt := config.EffectiveRuntime(res.Config.GuestDefaults, res.Image.Runtime)
	if ini.User != "" {
		s.Users = append(s.Users, wslvm.SeedUser{Name: ini.User, Password: ini.Password, Sudo: true})
	}
	for _, u := range rt.Users { // the other configured accounts; the wizard's user replaces the one with its name
		if u.Name == ini.User || u.Name == "" {
			continue
		}
		s.Users = append(s.Users, wslvm.SeedUser{Name: u.Name, Password: u.Password, Sudo: u.Sudo, Shell: u.Shell, SSHKeys: u.SSHKeys})
	}
	for i := range s.Users { // keys configured for the wizard's own account
		if s.Users[i].Name == ini.User {
			for _, u := range rt.Users {
				if u.Name == ini.User {
					s.Users[i].SSHKeys = u.SSHKeys
				}
			}
		}
	}
	s.RootPassword = rt.RootPassword
	return s
}

// vmPassword is the one password of the desktop (VNC/SPICE): the account password of the first-boot wizard,
// else the configured default account / root password. "" = none configured (the desktop then has no password).
func vmPassword(res *config.Resolved, ini *boot.InitState) string {
	if ini != nil && ini.Password != "" {
		return ini.Password
	}
	rt := config.EffectiveRuntime(res.Config.GuestDefaults, res.Image.Runtime)
	for _, u := range rt.Users {
		if u.Password != "" {
			return u.Password
		}
	}
	return rt.RootPassword
}
