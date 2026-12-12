package kvm

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The KVM add-on is ONE read-only squashfs (omloader/addons/kvm.sqfs, built by `make kvm-addon`): the files of the packages
// added on top of the Debian trixie live base (qemu, ovmf, swtpm, virtiofsd, cage + SDL; no Mesa/LLVM/GTK: cage uses the pixman renderer, QEMU `-display sdl,gl=off`). `attach` loop-mounts it at
// AddonMount, overlays its usr/ onto /usr (base files stay on top; the merged /usr is read-only), copies its etc/ files that
// the base lacks (cp -n semantics, remembered for detach), runs ldconfig and proves the result with `qemu-system-x86_64 --version`.
// attach and detach are idempotent; a failed attach rolls everything back.

// AddonRunner executes external commands (boot.Runner satisfies it).
type AddonRunner interface {
	Run(name string, args ...string) (string, error)
}

// Addon holds the injectable environment of attach/detach/status (zero fields get the real defaults via NewAddon).
type Addon struct {
	Run       AddonRunner
	MountInfo func() (string, error)            // /proc/self/mountinfo
	Stat      func(string) (fs.FileInfo, error) // os.Stat
	ReadFile  func(string) ([]byte, error)      // os.ReadFile
	Roots     func() []string                   // data-partition roots searched for AddonRel
	UsrDir    string                            // "/usr"
	EtcDst    string                            // "/etc"
	Mount     string                            // AddonMount
	StateDir  string                            // where the copied-/etc list is kept (default: Mount+".state")
	Out       io.Writer
}

// NewAddon returns an Addon wired to the real system.
func NewAddon(run AddonRunner, out io.Writer) *Addon {
	return &Addon{
		Run:       run,
		MountInfo: func() (string, error) { b, err := os.ReadFile("/proc/self/mountinfo"); return string(b), err },
		Stat:      os.Stat,
		ReadFile:  os.ReadFile,
		Roots:     defaultAddonRoots,
		UsrDir:    "/usr",
		EtcDst:    "/etc",
		Mount:     AddonMount,
		Out:       out,
	}
}

func (a *Addon) state() string {
	if a.StateDir != "" {
		return a.StateDir
	}
	return a.Mount + ".state"
}

func (a *Addon) logf(f string, v ...any) {
	if a.Out != nil {
		fmt.Fprintf(a.Out, f+"\n", v...)
	}
}

func defaultAddonRoots() []string {
	roots := []string{"/mnt/images", "/mnt/snap"}
	if b, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		for _, m := range parseAddonMounts(string(b)) {
			if strings.HasPrefix(m.Point, "/mnt/") || strings.HasPrefix(m.Point, "/media/") || strings.HasPrefix(m.Point, "/run/media/") {
				roots = append(roots, m.Point)
			}
		}
	}
	return roots
}

// ---- release info ----

// Release is usr/lib/omloader/kvm-addon.release (KEY=VALUE written at build time).
type Release struct {
	Version       string // KVM_ADDON_VERSION
	Debian        string // DEBIAN_VERSION at build time
	Libc6         string // LIBC6_VERSION (deb version at build time)
	RequiresGlibc string // REQUIRES_GLIBC: highest GLIBC_x.y symbol version the shipped ELFs use
	BuildDate     string
	Packages      string
}

// ParseRelease parses the KEY=VALUE release file.
func ParseRelease(s string) Release {
	var r Release
	for _, ln := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(ln), "=")
		if !ok {
			continue
		}
		switch k {
		case "KVM_ADDON_VERSION":
			r.Version = v
		case "DEBIAN_VERSION":
			r.Debian = v
		case "LIBC6_VERSION":
			r.Libc6 = v
		case "REQUIRES_GLIBC":
			r.RequiresGlibc = v
		case "BUILD_DATE":
			r.BuildDate = v
		case "PACKAGES":
			r.Packages = v
		}
	}
	return r
}

// CompareVersion compares dotted numeric versions ("2.41" vs "2.36.1"): -1, 0, 1. Non-numeric tails are ignored.
func CompareVersion(a, b string) int {
	pa, pb := vparts(a), vparts(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func vparts(s string) []int {
	var out []int
	for _, f := range strings.Split(s, ".") {
		n := 0
		for _, c := range f {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		out = append(out, n)
	}
	return out
}

// CheckGlibc fails if the running base's glibc is older than what the add-on's binaries need.
func CheckGlibc(r Release, host string) error {
	if r.RequiresGlibc == "" || host == "" {
		return nil
	}
	if CompareVersion(host, r.RequiresGlibc) < 0 {
		return fmt.Errorf("add-on needs glibc >= %s (built against libc6 %s, Debian %s) but this system has glibc %s: use a loader/live base built from Debian trixie or newer",
			r.RequiresGlibc, r.Libc6, r.Debian, host)
	}
	return nil
}

// hostGlibc returns the running system's glibc version ("2.41") from `getconf GNU_LIBC_VERSION` ("glibc 2.41").
func (a *Addon) hostGlibc() string {
	out, err := a.Run.Run("getconf", "GNU_LIBC_VERSION")
	if err != nil {
		return ""
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

// ---- mount state ----

type addonMount struct{ Point, FSType, Source, Super string }

func parseAddonMounts(s string) []addonMount {
	var out []addonMount
	for _, ln := range strings.Split(s, "\n") {
		f := strings.Fields(ln)
		sep := -1
		for i, x := range f {
			if x == "-" {
				sep = i
				break
			}
		}
		if sep < 6 || len(f) < sep+4 {
			continue
		}
		out = append(out, addonMount{Point: unesc(f[4]), FSType: f[sep+1], Source: f[sep+2], Super: f[sep+3]})
	}
	return out
}

func unesc(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// AddonState is what is currently mounted.
type AddonState struct {
	SquashMounted bool   // kvm.sqfs mounted at Mount
	Loop          string // its loop device
	Overlaid      bool   // overlay on /usr with the add-on's usr/ as a lower layer
}

// lastMount returns the topmost mount at point (mountinfo lists in mount order, so the last one wins).
func (a *Addon) State() (AddonState, error) {
	var st AddonState
	mi, err := a.MountInfo()
	if err != nil {
		return st, err
	}
	for _, m := range parseAddonMounts(mi) {
		if m.Point == a.Mount && m.FSType == "squashfs" {
			st.SquashMounted, st.Loop = true, m.Source
		}
		if m.Point == a.UsrDir && m.FSType == "overlay" && strings.Contains(m.Super, a.Mount+"/usr") {
			st.Overlaid = true
		} else if m.Point == a.UsrDir {
			st.Overlaid = false
		}
	}
	return st, nil
}

// Locate finds kvm.sqfs: an explicit file, else <root>/AddonRel under the data-partition roots.
func (a *Addon) Locate(explicit string) (string, error) {
	if explicit != "" {
		if _, err := a.Stat(explicit); err != nil {
			return "", fmt.Errorf("add-on file %s: %w", explicit, err)
		}
		return explicit, nil
	}
	var tried []string
	seen := map[string]bool{}
	for _, r := range a.Roots() {
		p := filepath.Join(r, AddonRel)
		if seen[p] {
			continue
		}
		seen[p] = true
		tried = append(tried, p)
		if fi, err := a.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", fmt.Errorf("kvm add-on not found (looked for %s); download kvm.sqfs (make kvm-addon) into <data partition>/%s or pass --file", strings.Join(tried, ", "), AddonRel)
}

func (a *Addon) readRelease() (Release, error) {
	b, err := a.ReadFile(filepath.Join(a.Mount, AddonReleaseRel))
	if err != nil {
		return Release{}, fmt.Errorf("%s missing in the add-on (not a kvm.sqfs built by make kvm-addon?): %w", AddonReleaseRel, err)
	}
	return ParseRelease(string(b)), nil
}

// ---- attach / detach / status ----

// Attach mounts and overlays the add-on. Idempotent: already attached = no-op.
func (a *Addon) Attach(explicit string) error {
	st, err := a.State()
	if err != nil {
		return err
	}
	if st.SquashMounted && st.Overlaid {
		a.logf("kvm add-on already attached (%s)", a.Mount)
		return nil
	}
	file, err := a.Locate(explicit)
	if err != nil {
		return err
	}
	var undo []func()
	rollback := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	if !st.SquashMounted {
		if err := os.MkdirAll(a.Mount, 0o755); err != nil {
			return err
		}
		lo, err := a.Run.Run("losetup", "-r", "-f", "--show", file)
		if err != nil {
			return fmt.Errorf("attaching %s: %w", file, err)
		}
		loop := strings.TrimSpace(firstLine(lo))
		undo = append(undo, func() { a.Run.Run("losetup", "-d", loop) })
		if _, err := a.Run.Run("mount", "-t", "squashfs", "-o", "ro", loop, a.Mount); err != nil {
			rollback()
			return fmt.Errorf("mounting %s: %w (the loader kernel needs squashfs)", file, err)
		}
		undo = append(undo, func() { a.Run.Run("umount", a.Mount) })
		a.logf("mounted %s at %s (%s)", file, a.Mount, loop)
	}
	rel, err := a.readRelease()
	if err == nil {
		err = CheckGlibc(rel, a.hostGlibc())
	}
	if err != nil {
		rollback()
		return err
	}
	if !st.Overlaid {
		if _, err := a.Run.Run("mount", "-t", "overlay", "overlay", "-o", "lowerdir="+a.UsrDir+":"+a.Mount+"/usr", a.UsrDir); err != nil {
			rollback()
			return fmt.Errorf("overlaying %s/usr onto %s: %w", a.Mount, a.UsrDir, err)
		}
		undo = append(undo, func() { a.Run.Run("umount", a.UsrDir) })
		a.logf("overlaid %s/usr onto %s", a.Mount, a.UsrDir)
	}
	copied, err := a.copyEtc()
	if err != nil {
		rollback()
		return err
	}
	undo = append(undo, func() { a.removeEtc() })
	a.logf("copied %d new /etc files from the add-on", len(copied))
	a.Run.Run("ldconfig")
	out, err := a.Run.Run("qemu-system-x86_64", "--version")
	if err != nil {
		rollback()
		a.Run.Run("ldconfig")
		return fmt.Errorf("add-on attached but `qemu-system-x86_64 --version` failed (rolled back): %w", err)
	}
	if dh, err := a.Run.Run("qemu-system-x86_64", "-display", "help"); err != nil || !hasWord(dh, "sdl") {
		rollback()
		a.Run.Run("ldconfig")
		return fmt.Errorf("add-on attached but QEMU has no sdl display (ui-sdl/ui-opengl module or its libs missing; rolled back): %s", firstLine(dh))
	}
	if ld, err := a.Run.Run("ldd", "/usr/bin/qemu-system-x86_64"); err == nil && strings.Contains(ld, "not found") {
		rollback()
		a.Run.Run("ldconfig")
		return fmt.Errorf("add-on libraries missing for qemu-system-x86_64 (rolled back):\n%s", missingLines(ld))
	}
	a.Run.Run("udevadm", "control", "--reload")
	a.logf("kvm add-on attached: %s", firstLine(out))
	return nil
}

// Detach reverses Attach. Idempotent: nothing attached = no-op.
func (a *Addon) Detach() error {
	st, err := a.State()
	if err != nil {
		return err
	}
	if !st.SquashMounted && !st.Overlaid {
		a.removeEtc()
		a.logf("kvm add-on not attached")
		return nil
	}
	if st.Overlaid {
		if _, err := a.Run.Run("umount", a.UsrDir); err != nil {
			return fmt.Errorf("unmounting the %s overlay (busy? stop running VMs/cage first): %w", a.UsrDir, err)
		}
	}
	a.removeEtc()
	if st.SquashMounted {
		if _, err := a.Run.Run("umount", a.Mount); err != nil {
			return fmt.Errorf("unmounting %s: %w", a.Mount, err)
		}
		if st.Loop != "" {
			a.Run.Run("losetup", "-d", st.Loop)
		}
		os.Remove(a.Mount)
	}
	a.Run.Run("ldconfig")
	a.logf("kvm add-on detached")
	return nil
}

// StatusInfo is the data behind `kvm addon status`.
type StatusInfo struct {
	File       string
	Size       int64
	Attached   bool
	State      AddonState
	Release    Release
	HasRelease bool
	Glibc      string
	Compatible bool
	Problem    string
}

// Status gathers the add-on state (never fails for a missing file: Problem says why).
func (a *Addon) Status(explicit string) StatusInfo {
	var si StatusInfo
	si.State, _ = a.State()
	si.Attached = si.State.SquashMounted && si.State.Overlaid
	si.Glibc = a.hostGlibc()
	if f, err := a.Locate(explicit); err == nil {
		si.File = f
		if fi, err := a.Stat(f); err == nil {
			si.Size = fi.Size()
		}
	} else {
		si.Problem = err.Error()
	}
	if si.State.SquashMounted {
		if r, err := a.readRelease(); err == nil {
			si.Release, si.HasRelease = r, true
			if err := CheckGlibc(r, si.Glibc); err != nil {
				si.Problem = err.Error()
			} else {
				si.Compatible = true
			}
		} else {
			si.Problem = err.Error()
		}
	}
	return si
}

// ---- /etc copy (cp -n semantics, remembered for detach) ----

func (a *Addon) listFile() string { return filepath.Join(a.state(), "etc.list") }

func (a *Addon) copyEtc() ([]string, error) {
	src := filepath.Join(a.Mount, "etc")
	var copied []string
	if _, err := os.Stat(src); err != nil {
		return nil, nil
	}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel == "." {
			return nil
		}
		dst := filepath.Join(a.EtcDst, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if _, err := os.Lstat(dst); err == nil {
			return nil // never overwrite the base
		}
		if d.Type()&fs.ModeSymlink != 0 {
			t, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.Symlink(t, dst); err != nil {
				return err
			}
		} else {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fi, _ := d.Info()
			mode := fs.FileMode(0o644)
			if fi != nil {
				mode = fi.Mode().Perm()
			}
			if err := os.WriteFile(dst, b, mode); err != nil {
				return err
			}
		}
		copied = append(copied, dst)
		return nil
	})
	if err != nil {
		for _, f := range copied {
			os.Remove(f)
		}
		return nil, fmt.Errorf("copying add-on /etc files: %w", err)
	}
	if err := os.MkdirAll(a.state(), 0o755); err == nil {
		sort.Strings(copied)
		os.WriteFile(a.listFile(), []byte(strings.Join(copied, "\n")+"\n"), 0o644)
	}
	return copied, nil
}

func (a *Addon) removeEtc() {
	b, err := os.ReadFile(a.listFile())
	if err != nil {
		return
	}
	for _, f := range strings.Split(string(b), "\n") {
		if f != "" && strings.HasPrefix(f, a.EtcDst) {
			os.Remove(f)
		}
	}
	os.Remove(a.listFile())
	os.Remove(a.state())
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func missingLines(s string) string {
	var out []string
	for _, ln := range strings.Split(s, "\n") {
		if strings.Contains(ln, "not found") {
			out = append(out, strings.TrimSpace(ln))
		}
	}
	return strings.Join(out, "\n")
}

// FormatStatus renders StatusInfo for `kvm addon status`.
func FormatStatus(s StatusInfo) string {
	var b strings.Builder
	if s.File != "" {
		fmt.Fprintf(&b, "file:      %s (%.1f MiB)\n", s.File, float64(s.Size)/(1<<20))
	} else {
		b.WriteString("file:      not found\n")
	}
	state := "detached"
	switch {
	case s.Attached:
		state = "attached"
	case s.State.SquashMounted || s.State.Overlaid:
		state = "partially attached (run attach or detach)"
	}
	fmt.Fprintf(&b, "state:     %s\n", state)
	fmt.Fprintf(&b, "glibc:     %s (host)\n", s.Glibc)
	if s.HasRelease {
		r := s.Release
		fmt.Fprintf(&b, "build:     version %s, Debian %s, libc6 %s, needs glibc >= %s, %s packages, %s\n", r.Version, r.Debian, r.Libc6, r.RequiresGlibc, r.Packages, r.BuildDate)
		fmt.Fprintf(&b, "compatible: %v\n", s.Compatible)
	}
	if s.Problem != "" {
		fmt.Fprintf(&b, "problem:   %s\n", s.Problem)
	}
	return b.String()
}

func hasWord(s, w string) bool {
	for _, ln := range strings.Split(s, "\n") {
		if strings.TrimSpace(ln) == w {
			return true
		}
	}
	return false
}
