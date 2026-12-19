package imgimport

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	"omloader/internal/boot"
	"omloader/internal/config"
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]*$`)

// Options for Import.
type Options struct {
	Kind   string // oci-dir | oci-archive | docker-archive | lxd
	Path   string
	Name   string
	Out    string // images root
	TmpDir string
	Runner boot.StdinRunner
	Warn   io.Writer
	Force  bool // overwrite an existing image dir
	// Autologin sets runtime.autologin (serial-getty autologin on ttyS0; for tests/debug).
	Autologin bool
	// Data declares extra data volumes: "name:/mount:backend[:size[:snapshot]]" (replaces an imported VOLUME with the same mount).
	Data []string
	// ExperimentalOCI opts in to oci-dir/oci-archive/docker-archive (also OML_EXPERIMENTAL=oci).
	ExperimentalOCI bool
	// OCIDisabled: experimental.oci_images is false in the config (OCI is experimental but on by default); ExperimentalOCI overrides.
	OCIDisabled bool
	// NoProbe (lxd-vm): skip the loop-attach kernel/initrd/root-partition detection (needs root); fill image.yaml kernel.* by hand.
	NoProbe bool
	// Qcow2Chain (lxd-vm): keep the disk as a qcow2 base and use snapshots.mode qcow2-chain (WSL/no device-mapper snapshot target).
	Qcow2Chain bool
	// Compress (lxd-vm): store the disk as raw-squashfs (base.raw.sqfs, zstd) instead of a plain base.raw.
	Compress bool
	// KVM: kvm-vm options (Kind kvm-vm); Compress also applies (raw-squashfs).
	KVM KVMOptions
}

// ParseData parses --data specs.
func ParseData(specs []string) ([]map[string]any, error) {
	var out []map[string]any
	for _, sp := range specs {
		f := strings.Split(sp, ":")
		if len(f) < 3 || len(f) > 5 || f[0] == "" || !strings.HasPrefix(f[1], "/") || strings.Contains(f[1], "..") {
			return nil, fmt.Errorf("bad --data %q (want name:/mount:backend[:size[:snapshot]])", sp)
		}
		switch f[2] {
		case "dir", "ext4-file":
		default:
			return nil, fmt.Errorf("bad --data %q: backend must be dir or ext4-file", sp)
		}
		m := map[string]any{"name": f[0], "mount": f[1], "backend": f[2], "snapshot": false, "shared": false}
		if len(f) > 3 && f[3] != "" {
			m["size"] = f[3]
		}
		if len(f) > 4 {
			m["snapshot"] = f[4] == "true"
		}
		out = append(out, m)
	}
	return out, nil
}

func mergeData(cur []map[string]any, extra []map[string]any) []map[string]any {
	for _, e := range extra {
		repl := false
		for i, c := range cur {
			if c["mount"] == e["mount"] {
				cur[i], repl = e, true
			}
		}
		if !repl {
			cur = append(cur, e)
		}
	}
	return cur
}

// MksquashfsArgs are the flags for creating base.squashfs from a tar on stdin.
// uid/gid/xattrs come from the tar headers (no -all-root), so this runs rootless.
func MksquashfsArgs(out string) []string {
	return []string{"-", out, "-tar", "-noappend", "-quiet", "-no-progress", "-comp", "gzip"}
}

func sha256File(p string) (string, error) {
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

// Import converts the image to <out>/<name>/{base.squashfs,image.yaml}.
func Import(o Options) (string, error) {
	if o.Kind != "lxd" && o.Kind != "lxd-vm" && o.Kind != KindKVMVM && o.Kind != "wsl" && o.Kind != "vm-disk" && !o.ExperimentalOCI && !config.EnvOCI() && (o.OCIDisabled || config.EnvOCIOff()) {
		return "", fmt.Errorf("%s", config.OCIDisabledMsg)
	}
	if !nameRe.MatchString(o.Name) {
		return "", fmt.Errorf("invalid --name %q", o.Name)
	}
	if o.Out == "" || o.Path == "" {
		return "", fmt.Errorf("--out and a source path are required")
	}
	if o.Warn == nil {
		o.Warn = io.Discard
	}
	dir := filepath.Join(o.Out, o.Name)
	if _, err := os.Stat(dir); err == nil && !o.Force {
		return "", fmt.Errorf("%s already exists (use --force to replace)", dir)
	}
	tmp := dir + ".importing"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(tmp)
		}
	}()
	sq := filepath.Join(tmp, "base.squashfs")
	fmt.Fprintf(o.Warn, "import: building image %s (%s) in %s\n", o.Name, o.Kind, dir)
	var yml map[string]any
	extra, err := ParseData(o.Data)
	if err != nil {
		return "", err
	}
	switch o.Kind {
	case "lxd":
		yml, err = importLXD(o, sq)
	case "wsl":
		yml, err = importWSL(o, sq)
	case "vm-disk": // a bare VM disk image (a distributor's cloud image): becomes the qcow2 base
		yml, err = importDiskQcow2(o, tmp)
	case "lxd-vm":
		if len(extra) > 0 {
			return "", fmt.Errorf("data volumes are only supported for containers")
		}
		if o.Qcow2Chain {
			yml, err = importLXDVMQcow2(o, tmp)
		} else {
			yml, err = importLXDVM(o, tmp)
		}
	case KindKVMVM:
		if len(extra) > 0 {
			return "", fmt.Errorf("data volumes are only supported for containers")
		}
		if yml, err = importKVM(o, tmp); err == nil && o.Compress {
			yml, err = compressVM(o, tmp, yml)
		}
	default:
		yml, err = importOCI(o, sq)
	}
	if err != nil {
		return "", err
	}
	if len(extra) > 0 {
		cur, _ := yml["data"].([]map[string]any)
		yml["data"] = mergeData(cur, extra)
	}
	baseName, _ := yml["base"].(string)
	sum, err := sha256File(filepath.Join(tmp, baseName))
	if err != nil {
		return "", err
	}
	yml["sha256"] = sum
	b, err := yaml.Marshal(yml)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, "image.yaml"), b, 0o644); err != nil {
		return "", err
	}
	if o.Force {
		os.RemoveAll(dir)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	ok = true
	if st, err := os.Stat(filepath.Join(dir, baseName)); err == nil {
		fmt.Fprintf(o.Warn, "import: wrote %s (%s, sha256 %s…); the image is read-only, guest changes go to snapshots\n", filepath.Join(dir, baseName), sizeMiB(st.Size()), sum[:12])
	}
	return dir, nil
}

func sizeMiB(n int64) string { return fmt.Sprintf("%.1f MiB", float64(n)/1048576) }

func baseYAML(o Options, typ string) map[string]any {
	return map[string]any{
		"name": o.Name, "type": typ, "format": "squashfs", "base": "base.squashfs",
		"snapshots": map[string]any{"mode": "overlayfs"},
	}
}

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]+`)

func importOCI(o Options, sq string) (map[string]any, error) {
	if o.Runner == nil {
		return nil, fmt.Errorf("no runner")
	}
	src, err := Open(o.Kind, o.Path, o.TmpDir)
	if err != nil {
		return nil, err
	}
	if src.Cleanup != nil {
		defer src.Cleanup()
	}
	if a := src.Config.Architecture; a != "" && a != "amd64" {
		return nil, fmt.Errorf("image architecture %q is not amd64", a)
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(MergeLayers(src.Layers, pw, o.Warn)) }()
	_, err = o.Runner.RunStdin(pr, "mksquashfs", MksquashfsArgs(sq)...)
	pr.CloseWithError(err)
	if err != nil {
		return nil, err
	}
	y := baseYAML(o, "oci")
	c := src.Config.Config
	rt := map[string]any{"network": "dhcp"}
	if o.Autologin {
		rt["autologin"] = true
	}
	if len(c.Entrypoint) > 0 {
		rt["entrypoint"] = c.Entrypoint
	}
	if len(c.Cmd) > 0 {
		rt["cmd"] = c.Cmd
	}
	if c.WorkingDir != "" {
		rt["workdir"] = c.WorkingDir
	}
	env := map[string]string{}
	for _, e := range c.Env {
		if k, v, ok := strings.Cut(e, "="); ok {
			env[k] = v
		}
	}
	if len(env) > 0 {
		rt["env"] = env
	}
	y["runtime"] = rt
	var vols []string
	for v := range c.Volumes {
		vols = append(vols, v)
	}
	sort.Strings(vols)
	var data []map[string]any
	for _, v := range vols {
		if !strings.HasPrefix(v, "/") || strings.Contains(v, "..") {
			continue
		}
		n := "vol-" + strings.Trim(nonAlnum.ReplaceAllString(v, "-"), "-")
		data = append(data, map[string]any{"name": n, "mount": v, "backend": "dir", "snapshot": false, "shared": false})
	}
	if len(data) > 0 {
		y["data"] = data
	}
	return y, nil
}

func importLXD(o Options, sq string) (map[string]any, error) {
	meta, root := o.Path, ""
	if st, err := os.Stat(o.Path); err == nil && st.IsDir() {
		for _, n := range []string{"lxd.tar.xz", "incus.tar.xz", "meta.tar.xz"} {
			if _, err := os.Stat(filepath.Join(o.Path, n)); err == nil {
				meta = filepath.Join(o.Path, n)
				break
			}
		}
		root = filepath.Join(o.Path, "rootfs.squashfs")
	} else {
		root = filepath.Join(filepath.Dir(o.Path), "rootfs.squashfs")
	}
	if _, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("lxd image needs rootfs.squashfs next to the metadata tarball: %w", err)
	}
	mb, err := readMetadata(o, meta)
	if err != nil {
		if !strings.HasSuffix(meta, ".xz") {
			return nil, err
		}
		// e.g. no xz binary in the loader: the metadata is only used for an architecture sanity check
		fmt.Fprintf(o.Warn, "warning: cannot read metadata from %s (%v); skipping the architecture check (the image itself is not affected)\n", filepath.Base(meta), err)
		mb = []byte("{}")
	}
	var md struct {
		Architecture string            `yaml:"architecture"`
		Properties   map[string]string `yaml:"properties"`
	}
	if err := yaml.Unmarshal(mb, &md); err != nil {
		return nil, fmt.Errorf("metadata.yaml: %w", err)
	}
	if a := md.Architecture; a != "" && a != "x86_64" && a != "amd64" {
		return nil, fmt.Errorf("lxd image architecture %q is not x86_64", a)
	}
	if err := copyFileTo(root, sq); err != nil {
		return nil, err
	}
	y := baseYAML(o, "lxd-container")
	rt := map[string]any{"network": "dhcp"}
	if o.Autologin {
		rt["autologin"] = true
	}
	y["runtime"] = rt
	if t := TemplatePaths(mb); len(t) > 0 {
		y["lxd_templates"] = t
	}
	return y, nil
}

// importWSL imports a WSL2 official-distro rootfs exported via `wsl --export`
// (a tar of a plain rootfs, e.g. Ubuntu/Debian). It extracts the tar, drops the
// WSL-only artifacts that must not become part of the image (`wslXXXX/` reserved
// dirs and `/etc/wsl.conf`), then packages the cleaned tree as base.squashfs so
// it enters the same read-only base + overlayfs COW model as every other image
// and boots via `boot-wsl` on the shared WSL kernel.
func importWSL(o Options, sq string) (map[string]any, error) {
	if o.Runner == nil {
		return nil, fmt.Errorf("no runner")
	}
	tmp, err := os.MkdirTemp(o.TmpDir, "omloader-wsl-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	root := filepath.Join(tmp, "rootfs")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	fmt.Fprintf(o.Warn, "import: [1/3] extracting the rootfs archive (a large distro takes a minute or more)\n")
	if _, err := o.Runner.Run("tar", "-xf", o.Path, "-C", root); err != nil {
		return nil, fmt.Errorf("extract %s: %w", o.Path, err)
	}
	fmt.Fprintf(o.Warn, "import: [2/3] removing WSL-only files that must not reach the guest\n")
	if err := cleanWSL(root, o.Warn); err != nil {
		return nil, err
	}
	// directory-mode squashfs (uid/gid preserved from the extracted tree)
	fmt.Fprintf(o.Warn, "import: [3/3] packing the read-only base image (mksquashfs, gzip; the slowest step)\n")
	if _, err := o.Runner.Run("mksquashfs", root, sq, "-noappend", "-quiet", "-no-progress", "-comp", "gzip"); err != nil {
		return nil, err
	}
	y := baseYAML(o, "lxd-container")
	rt := map[string]any{"network": "dhcp"}
	if o.Autologin {
		rt["autologin"] = true
	}
	y["runtime"] = rt
	return y, nil
}

// cleanWSL removes WSL-specific artifacts from an extracted WSL rootfs so it can
// boot as an independent system via boot-wsl. It is conservative: only WSL-owned
// structures are touched, user files are kept. Removes:
//   - `wslXXXXXX/` reserved dirs that `wsl --export` leaves at the rootfs top level
//     (empty WSL-internal markers, not part of a real distro rootfs);
//   - `/etc/wsl.conf` (WSL-only config that must not reach the guest init).
func cleanWSL(root string, warn io.Writer) error {
	ents, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() && len(n) == 9 && strings.HasPrefix(n, "wsl") && wslSuffix(n[3:]) {
			if err := os.RemoveAll(filepath.Join(root, n)); err != nil {
				fmt.Fprintf(warn, "warning: cannot remove WSL reserved dir %s: %v\n", n, err)
			} else {
				fmt.Fprintf(warn, "import: removed WSL reserved dir %s (WSL-internal marker, not part of a distro)\n", n)
			}
		}
	}
	// /etc/wsl.conf is WSL-only; it must not reach the guest init.
	if p := filepath.Join(root, "etc/wsl.conf"); isRegularFile(p) {
		if err := os.Remove(p); err != nil {
			fmt.Fprintf(warn, "warning: cannot remove %s: %v\n", p, err)
		} else {
			fmt.Fprintf(warn, "import: removed /etc/wsl.conf (WSL-only config; the guest boots with its own init)\n")
		}
	}
	return nil
}

// wslSuffix reports whether s is the 6-char alpha suffix of a `wslXXXXXX/`
// reserved dir left by `wsl --export` (e.g. "BPMJdH", "oDHHeH").
func wslSuffix(s string) bool {
	if len(s) != 6 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}

func isRegularFile(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}

// TemplatePaths lists the guest paths templated by an LXD metadata.yaml (templates: {/etc/hostname: {template: ..}}), sorted.
func TemplatePaths(metadata []byte) []string {
	var md struct {
		Templates map[string]any `yaml:"templates"`
	}
	if yaml.Unmarshal(metadata, &md) != nil {
		return nil
	}
	var out []string
	for p := range md.Templates {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func readMetadata(o Options, p string) ([]byte, error) {
	if strings.HasSuffix(p, ".xz") {
		if o.Runner == nil {
			return nil, fmt.Errorf("no runner")
		}
		out, err := o.Runner.Run("tar", "-xJOf", p, "metadata.yaml")
		if err != nil {
			return nil, err
		}
		return []byte(out), nil
	}
	rc, err := FileOpener(p)()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("metadata.yaml not found in %s", p)
		}
		if cleanName(h.Name) == "metadata.yaml" {
			return io.ReadAll(tr)
		}
	}
}

func copyFileTo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
