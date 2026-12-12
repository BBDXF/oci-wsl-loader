package kvm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"omloader/internal/config"
)

// Check is one preflight/doctor line.
type Check struct {
	Name   string
	Status string // ok | warn | fail
	Detail string
}

func (c Check) String() string { return fmt.Sprintf("[%-4s] %-14s %s", c.Status, c.Name, c.Detail) }

// Failed reports whether any check failed.
func Failed(cs []Check) bool {
	for _, c := range cs {
		if c.Status == "fail" {
			return true
		}
	}
	return false
}

// Firmware search lists (Debian ovmf package layout first).
var (
	ovmfCode    = []string{"/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/edk2/ovmf/OVMF_CODE.fd", "/usr/share/qemu/OVMF_CODE.fd"}
	ovmfCodeSec = []string{"/usr/share/OVMF/OVMF_CODE_4M.secboot.fd", "/usr/share/OVMF/OVMF_CODE.secboot.fd", "/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd"}
	ovmfVars    = []string{"/usr/share/OVMF/OVMF_VARS_4M.fd", "/usr/share/OVMF/OVMF_VARS.fd", "/usr/share/edk2/ovmf/OVMF_VARS.fd", "/usr/share/qemu/OVMF_VARS.fd"}
	ovmfVarsSec = []string{"/usr/share/OVMF/OVMF_VARS_4M.ms.fd", "/usr/share/OVMF/OVMF_VARS.ms.fd", "/usr/share/edk2/ovmf/OVMF_VARS.ms.fd"}
)

func (e *Env) first(list []string) string {
	for _, p := range list {
		if st, err := os.Stat(e.path(p)); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// OVMFCode returns the OVMF code file (secure-boot variant when requested; "" = not installed).
func (e *Env) OVMFCode(secure bool) string {
	if secure {
		return e.first(ovmfCodeSec)
	}
	return e.first(ovmfCode)
}

// OVMFVarsTemplate is the distro VARS template (last-resort NVRAM seed).
func (e *Env) OVMFVarsTemplate(secure bool) string {
	if secure {
		return e.first(ovmfVarsSec)
	}
	return e.first(ovmfVars)
}

// PreflightOpts selects which checks apply.
type PreflightOpts struct {
	Img       config.KVMImage // resolved
	Accel     string          // kvm | tcg
	Local     bool            // local display wanted (cage)
	Share     bool
	DryRun    bool // do not auto-attach the add-on
	NeedLibs  bool // run ldd checks (doctor)
	CheckDisk string
}

// Preflight runs the checks. It may auto-attach the add-on once when the qemu binary is missing (unless DryRun).
func (e *Env) Preflight(o PreflightOpts) []Check {
	var cs []Check
	add := func(n, st, f string, a ...any) { cs = append(cs, Check{n, st, fmt.Sprintf(f, a...)}) }

	if o.Accel == "kvm" {
		if f, err := os.OpenFile(e.path("/dev/kvm"), os.O_RDWR, 0); err != nil {
			add("kvm", "fail", "/dev/kvm not usable (%v): load kvm_intel/kvm_amd, enable virtualization in the firmware, or set kvm.debug.accel: tcg for tests", err)
		} else {
			f.Close()
			add("kvm", "ok", "/dev/kvm accessible")
		}
		if b, err := os.ReadFile(e.path("/proc/cpuinfo")); err == nil {
			s := string(b)
			switch {
			case strings.Contains(s, " vmx") || strings.Contains(s, " svm"):
				add("cpu-flags", "ok", "hardware virtualization flag present (vmx/svm)")
			default:
				add("cpu-flags", "fail", "no vmx/svm CPU flag: virtualization is disabled in the firmware (or this is a VM without nested virtualization)")
			}
		}
	} else {
		add("kvm", "warn", "accel=tcg (software emulation, test only)")
	}
	if b, err := os.ReadFile(e.path("/proc/sys/kernel/io_uring_disabled")); err == nil && strings.TrimSpace(string(b)) == "2" && o.Img.Disk.AIO == "io_uring" {
		add("io_uring", "warn", "io_uring is disabled by the kernel: aio falls back to native")
	}
	if g, _ := filepathGlob(e.path("/sys/class/iommu/*")); len(g) > 0 {
		add("iommu", "ok", "IOMMU present (informational; passthrough is not part of this release)")
	} else {
		add("iommu", "ok", "no IOMMU (not needed)")
	}

	qemu, err := e.LookPath("qemu-system-x86_64")
	if err != nil && !o.DryRun && e.AttachAddon != nil {
		e.printf("omloader: qemu not found, attaching the kvm add-on\n")
		if aerr := e.AttachAddon(); aerr != nil {
			add("addon", "fail", "auto-attach failed: %v (run `omloader kvm addon attach`)", aerr)
		} else {
			qemu, err = e.LookPath("qemu-system-x86_64")
		}
	}
	if err != nil {
		if !Failed(cs) || !hasName(cs, "addon") {
			add("qemu", "fail", "qemu-system-x86_64 not found: attach the add-on (`omloader kvm addon attach`)")
		}
	} else {
		add("qemu", "ok", "%s", qemu)
		if o.NeedLibs {
			e.libsCheck(&cs, "qemu", qemu)
		}
	}
	if o.Img.Firmware == "uefi" {
		if c := e.OVMFCode(o.Img.SecureBoot); c == "" {
			add("ovmf", "fail", "OVMF firmware not found (secure_boot=%v): the add-on must ship the ovmf package", o.Img.SecureBoot)
		} else {
			add("ovmf", "ok", "%s", c)
		}
	}
	if o.Local {
		if g, _ := filepathGlob(e.path("/dev/dri/card*")); len(g) == 0 {
			add("drm", "warn", "no /dev/dri/card*: no local display possible; the VM runs headless (use debug_vnc to look at it)")
		} else {
			add("drm", "ok", "%d DRM device(s) (pixman renderer on dumb buffers; no GL needed)", len(g))
			if cage, err := e.LookPath("cage"); err != nil {
				add("cage", "fail", "cage not found: attach the add-on")
			} else {
				add("cage", "ok", "%s", cage)
				if o.NeedLibs {
					e.libsCheck(&cs, "cage", cage)
				}
			}
			if _, err := os.Stat(e.path("/usr/bin/Xwayland")); err != nil {
				add("xwayland", "fail", "/usr/bin/Xwayland missing: QEMU's SDL runs on cage's Xwayland (SDL's Wayland backend hangs without Mesa); attach the add-on")
			} else {
				if o.NeedLibs {
					e.libsCheck(&cs, "xwayland", "/usr/bin/Xwayland")
				}
				if _, err := e.LookPath("xkbcomp"); err != nil {
					add("xkbcomp", "fail", "xkbcomp missing (x11-xkb-utils): Xwayland cannot start")
				}
			}
			if st, err := os.Stat(e.path("/usr/share/X11/xkb")); err != nil || !st.IsDir() {
				add("xkb", "warn", "xkb data (/usr/share/X11/xkb) missing: cage cannot map keys (xkb-data must be in the add-on)")
			}
			if o.NeedLibs {
				if g, _ := filepathGlob(e.path("/usr/lib/*/qemu/ui-sdl.so")); len(g) > 0 {
					e.libsCheck(&cs, "sdl-ui", g[0])
				} else {
					add("sdl-ui", "warn", "QEMU SDL UI module (ui-sdl.so) not found: `-display sdl` needs it")
				}
			}
		}
	}
	if o.Share {
		if v := e.findVirtiofsd(); v == "" {
			add("virtiofsd", "warn", "virtiofsd not found (only needed when shares.folder.enabled)")
		} else {
			add("virtiofsd", "ok", "%s", v)
		}
	}
	return cs
}

func hasName(cs []Check, n string) bool {
	for _, c := range cs {
		if c.Name == n {
			return true
		}
	}
	return false
}

// libsCheck runs `ldd` and reports "not found" libraries.
func (e *Env) libsCheck(cs *[]Check, name, bin string) {
	out, _ := e.R.Run("ldd", bin)
	var missing []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "not found") {
			missing = append(missing, strings.Fields(l)[0])
		}
	}
	if len(missing) > 0 {
		*cs = append(*cs, Check{name + "-libs", "fail", "missing libraries: " + strings.Join(missing, ", ")})
	} else {
		*cs = append(*cs, Check{name + "-libs", "ok", "all shared libraries resolve"})
	}
}

// ---- base verification stamp (<snaproot>/<image>/base.verified) ----

// Stamp is the already-verified record of a base file.
type Stamp struct {
	Size    int64  `json:"size"`
	MTimeNS int64  `json:"mtime_ns"`
	SHA256  string `json:"sha256"`
}

// VerifyBase implements the kvm-vm base check: mode "skip" or an image without sha256 verifies nothing; otherwise a stamp whose
// size+mtime+sha match is trusted (no re-hash of a 15-60 GB file on every boot); a missing/changed stamp triggers one sha256
// pass, and success rewrites the stamp. Returns a note for the user ("" = nothing to say).
func VerifyBase(stampPath, base, wantSHA, mode string, hash func(path string) (string, error)) (note string, err error) {
	if mode == "skip" {
		return "", nil
	}
	if wantSHA == "" {
		return "base has no sha256 in image.yaml: integrity not checked", nil
	}
	st, err := os.Stat(base)
	if err != nil {
		return "", err
	}
	cur := Stamp{Size: st.Size(), MTimeNS: st.ModTime().UnixNano(), SHA256: strings.ToLower(wantSHA)}
	if b, e := os.ReadFile(stampPath); e == nil {
		var old Stamp
		if json.Unmarshal(b, &old) == nil && old == cur {
			return "", nil
		}
	}
	if hash == nil {
		hash = fileSHA256
	}
	got, err := hash(base)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(got, wantSHA) {
		return "", fmt.Errorf("base %s: sha256 %s does not match image.yaml %s", base, got, wantSHA)
	}
	b, _ := json.Marshal(cur)
	os.MkdirAll(filepath.Dir(stampPath), 0o755)
	if werr := os.WriteFile(stampPath, b, 0o644); werr != nil {
		return "base verified, but the stamp could not be written: " + werr.Error(), nil
	}
	return "base verified (sha256), stamp written", nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// virtiofsdPaths: Debian installs virtiofsd under /usr/libexec (not in PATH); /usr/lib/qemu is the legacy location.
var virtiofsdPaths = []string{"/usr/libexec/virtiofsd", "/usr/lib/qemu/virtiofsd"}

// findVirtiofsd returns the virtiofsd command to run ("" = not installed): "virtiofsd" when PATH has it, else a known absolute path.
func (e *Env) findVirtiofsd() string {
	if _, err := e.LookPath("virtiofsd"); err == nil {
		return "virtiofsd"
	}
	for _, p := range virtiofsdPaths {
		if st, err := os.Stat(e.path(p)); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
