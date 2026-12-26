package boot

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"omloader/internal/config"
	"omloader/internal/snapmgr"
	"omloader/internal/snapshot"
)

// DMOptions for FlattenDM / ExportDM. These need root (loop + dm): run them from the loader.
type DMOptions struct {
	SnapRoot, ImagesRoot, Image, Node string
	RootWant                          int64                        // effective vm_root_size in bytes (0 = keep): the origin the guest saw is extended to it
	NewName                           string                       // flatten: new image name (default <image>-flat-<node>)
	Raw, Qcow2                        string                       // export targets
	SquashMnt                         string                       // raw-squashfs: mount point of the compressed base (default /run/omloader/base-<image>-x)
	Compress                          bool                         // flatten: write the new image as raw-squashfs (base.raw.sqfs)
	Statfs                            snapmgr.StatfsFunc           // flatten --compress free-space check (default statfs)
	Which                             func(string) (string, error) // default exec.LookPath
	Copy                              func(src, dst string) error  // sparse copy (default: Go implementation; the loader's busybox dd lacks conv=sparse)
}

type dmImage struct {
	tree   *snapshot.Tree
	chain  []string
	yaml   map[string]any
	imgDir string
	base   string
	kvm    bool  // kvm-vm: flatten also carries the node state (NVRAM)
	squash bool  // base is a raw-squashfs (base = the .sqfs file)
	size   int64 // virtual size of the base disk (inner base.raw for squashfs)
	total  int64 // virtual size the guest saw (>= size when vm_root_size grew the origin)
}

func (d *dmImage) baseFileSize() int64 {
	if st, err := os.Stat(d.base); err == nil {
		return st.Size()
	}
	return 0
}

func loadDMImage(o DMOptions) (*dmImage, error) {
	t, err := loadTree(o.SnapRoot, o.Image)
	if err != nil {
		return nil, err
	}
	chain, err := t.Chain(o.Node)
	if err != nil {
		return nil, err
	}
	d := &dmImage{tree: t, chain: chain, imgDir: filepath.Join(o.ImagesRoot, o.Image)}
	yb, err := os.ReadFile(filepath.Join(d.imgDir, "image.yaml"))
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(yb, &d.yaml); err != nil {
		return nil, err
	}
	if t := d.yaml["type"]; t != "lxd-vm" && t != config.TypeKVMVM {
		return nil, fmt.Errorf("image %s is not an lxd-vm/kvm-vm image (type %v)", o.Image, d.yaml["type"])
	}
	d.kvm = d.yaml["type"] == config.TypeKVMVM
	base, _ := d.yaml["base"].(string)
	if base == "" {
		return nil, fmt.Errorf("image.yaml has no base")
	}
	if !filepath.IsAbs(base) {
		base = filepath.Join(d.imgDir, base)
	}
	st, err := os.Stat(base)
	if err != nil {
		return nil, err
	}
	d.base, d.size = base, st.Size()
	if f, _ := d.yaml["format"].(string); f == config.FormatRawSquashfs {
		rs, _ := d.yaml["raw_size"].(int)
		if rs <= 0 {
			return nil, fmt.Errorf("image.yaml: format raw-squashfs needs raw_size")
		}
		d.squash, d.size = true, int64(rs)
	}
	d.total = ChainOriginBytes(t, chain, d.size, o.RootWant)
	for _, n := range chain {
		if _, err := os.Stat(filepath.Join(o.SnapRoot, o.Image, t.Nodes[n].File)); err != nil {
			return nil, fmt.Errorf("layer of %q missing: %w (run `omloader snapshot verify %s`)", n, err, o.Image)
		}
	}
	return d, nil
}

// OriginBytes is the virtual disk size the guest saw: the base size, or the 1 MiB-aligned vm_root_size when that is larger
// (the snapshot origin is extended at boot, so data beyond the base size lives in the COW layers).
func OriginBytes(base, want int64) int64 {
	if g := GrowSectors(base, want); g > 0 {
		return g * 512
	}
	return base
}

// ChainOriginBytes is the virtual size to flatten/export: max(base, recorded origin sizes along the chain). Chains without any
// recorded size (booted before it was stored) fall back to OriginBytes(base, current vm_root_size).
func ChainOriginBytes(t *snapshot.Tree, chain []string, base, want int64) int64 {
	var rec int64
	for _, n := range chain {
		if v := t.Nodes[n].OriginBytes; v > rec {
			rec = v
		}
	}
	if rec == 0 {
		return OriginBytes(base, want)
	}
	if rec < base {
		rec = base
	}
	return rec
}

// recordOrigin stores the grown origin size on the live (last) layer's node in tree.json, best effort.
func recordOrigin(p *Plan, dry bool) {
	if dry || p.Tree == nil || len(p.Layers) == 0 {
		return
	}
	id := p.Layers[len(p.Layers)-1].Node
	n, ok := p.Tree.Nodes[id]
	want := p.GrowSectors * 512
	if !ok || n.OriginBytes >= want {
		return
	}
	n.OriginBytes = want
	p.Tree.Nodes[id] = n
	p.Tree.Save(p.TreePath)
}

// withStack assembles base + chain (loop + dm snapshot stack), runs fn on the final device and tears everything down.
func withStack(r Runner, o DMOptions, d *dmImage, fn func(dev string) error) error {
	var layers []stackLayer
	for _, n := range d.chain {
		layers = append(layers, stackLayer{DMName: "oml-x-" + o.Image + "-" + n, Cow: filepath.Join(o.SnapRoot, o.Image, d.tree.Nodes[n].File)})
	}
	base := d.base
	if d.squash {
		var undo func()
		var serr error
		mnt := o.SquashMnt
		if mnt == "" {
			mnt = squashMountDir(o.Image) + "-x"
		}
		if base, undo, serr = MountSquashBase(r, d.base, mnt, false); serr != nil {
			return serr
		}
		defer undo()
		if st, e := os.Stat(base); e != nil || st.Size() != d.size {
			return fmt.Errorf("%s: inner %s does not match raw_size %d", d.base, SquashRawName, d.size)
		}
	}
	dev, loops, dms, err := buildStackGrow(r, base, "oml-x-"+o.Image+"-base", d.size/512, d.total/512, layers)
	defer func() {
		for i := len(dms) - 1; i >= 0; i-- {
			r.Run("dmsetup", "remove", dms[i])
		}
		for i := len(loops) - 1; i >= 0; i-- {
			r.Run("losetup", "-d", loops[i])
		}
	}()
	if err != nil {
		return err
	}
	return fn(dev)
}

// SparseCopy copies src to dst skipping all-zero 64KiB blocks (holes), preserving the size.
func SparseCopy(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	buf := make([]byte, 64<<10)
	var off int64
	for {
		n, rerr := io.ReadFull(in, buf)
		if n > 0 {
			if allZero(buf[:n]) {
				off += int64(n)
			} else {
				if _, err := out.WriteAt(buf[:n], off); err != nil {
					out.Close()
					return err
				}
				off += int64(n)
			}
		}
		if rerr != nil {
			if rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
				out.Close()
				return rerr
			}
			break
		}
	}
	if err := out.Truncate(off); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// FullCopy copies src to dst writing every byte (zeros included) and fsyncs. For destinations that cannot hold holes (exFAT/vfat):
// a skipped block there is allocated but never written, so its on-disk content is stale (kernel >= 6.14 exfat no longer zeroes it),
// which a VM guest reading the file through its raw extents (FIEMAP/FIBMAP + dm-linear) would see.
func FullCopy(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.CopyBuffer(out, in, make([]byte, 1<<20)); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (o DMOptions) copyFn() func(src, dst string) error {
	if o.Copy != nil {
		return o.Copy
	}
	return func(src, dst string) error {
		if t, err := snapmgr.RealFSType(filepath.Dir(dst)); err == nil && snapmgr.NoSparse(t) {
			return FullCopy(src, dst)
		}
		return SparseCopy(src, dst)
	}
}

// flattenRawNeed is the free space the raw (uncompressed) flatten/export copy needs: the copy is the FULL
// origin the guest saw (d.total bytes — vm_root_size grows it beyond the base), not the base size. On exFAT/vfat
// (no sparse files) FullCopy allocates every byte; on a sparse filesystem SparseCopy allocates at most the
// content, so the full origin is the bound that holds on every filesystem. Plus headroom for the NVRAM
// template and image.yaml. (0.5.0 field bug: a 20G origin flattened onto a nearly-full exFAT images
// partition — the compress branch had a free-space check, the raw branch had none at all.)
func flattenRawNeed(total int64) uint64 { return uint64(total) + 64<<20 }

// rawNeedWhat names the raw copy target in the space-refusal error.
func rawNeedWhat(what string, total int64) string {
	return fmt.Sprintf("%s (the full %s origin the guest saw must fit; exFAT/vfat have no sparse files)", what, snapmgr.Human(total))
}

// ExportDM writes the state of a snapshot as a raw (or qcow2) disk image.
func ExportDM(r Runner, o DMOptions) error {
	if (o.Raw == "") == (o.Qcow2 == "") {
		return fmt.Errorf("give exactly one of --raw OUT or --qcow2 OUT")
	}
	if o.Qcow2 != "" {
		which := o.Which
		if which == nil {
			which = exec.LookPath
		}
		if _, err := which("qemu-img"); err != nil {
			return fmt.Errorf("qemu-img is not available in this environment (the loader does not ship it): export with --raw and convert on a host: qemu-img convert -O qcow2 out.img out.qcow2")
		}
	}
	d, err := loadDMImage(o)
	if err != nil {
		return err
	}
	if o.Raw != "" {
		if err := checkFreeFor(filepath.Dir(o.Raw), flattenRawNeed(d.total), o.Statfs,
			rawNeedWhat("the exported image", d.total), "free space or export to a larger filesystem"); err != nil {
			return err
		}
	}
	return withStack(r, o, d, func(dev string) error {
		if o.Raw != "" {
			return o.copyFn()(dev, o.Raw)
		}
		_, err := r.Run("qemu-img", "convert", "-f", "raw", "-O", "qcow2", dev, o.Qcow2)
		return err
	})
}

// FlattenDM builds a new standalone image <images-root>/<NewName>/base.raw from base + chain(Node),
// with a copy of image.yaml (new name and sha256). The original image and its snapshots are untouched.
func FlattenDM(r Runner, o DMOptions) (string, error) {
	d, err := loadDMImage(o)
	if err != nil {
		return "", err
	}
	name := o.NewName
	if name == "" {
		name = snapmgr.FlatName(o.Image, o.Node)
	}
	if !devRe.MatchString(name) {
		return "", fmt.Errorf("invalid new image name %q", name)
	}
	newDir := filepath.Join(o.ImagesRoot, name)
	if _, err := os.Stat(newDir); err == nil {
		return "", fmt.Errorf("%s already exists", newDir)
	}
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		return "", err
	}
	out := filepath.Join(newDir, "base.raw")
	fail := func(err error) (string, error) { os.RemoveAll(newDir); return "", err }
	if o.Compress {
		out = filepath.Join(newDir, SquashRawFile)
		hint := 0.0
		if d.squash {
			hint = float64(d.baseFileSize()) / float64(d.size)
		}
		if err := checkFreeFor(newDir, CompressNeed(d.total, hint), o.Statfs, "the compressed base (estimated)", ""); err != nil {
			return fail(err)
		}
		err := withStack(r, o, d, func(dev string) error {
			f, err := os.Open(dev)
			if err != nil {
				return err
			}
			defer f.Close()
			return PackStream(r, f, d.total, out)
		})
		if err != nil {
			return fail(err)
		}
		if _, err := verifyPacked(out, d.total); err != nil {
			return fail(err)
		}
	} else {
		if err := checkFreeFor(newDir, flattenRawNeed(d.total), o.Statfs,
			rawNeedWhat("the flattened base.raw", d.total), "free space, use --compress, or flatten to a larger filesystem"); err != nil {
			return fail(err)
		}
		if err := withStack(r, o, d, func(dev string) error { return o.copyFn()(dev, out) }); err != nil {
			return fail(err)
		}
	}
	if _, err := r.Run("sync"); err != nil {
		return fail(err)
	}
	sum, err := sha256Hex(out)
	if err != nil {
		return fail(err)
	}
	if d.kvm { // the final node's NVRAM becomes the new image's firmware template
		if sd := snapmgr.ResolveState(d.tree, o.SnapRoot, o.Image, o.Node); sd != "" {
			src := filepath.Join(sd, snapmgr.NVRAMFile)
			if _, e := os.Stat(src); e == nil {
				if err := os.MkdirAll(filepath.Join(newDir, "firmware"), 0o755); err != nil {
					return fail(err)
				}
				if err := snapmgr.CopyFile(src, filepath.Join(newDir, "firmware", "OVMF_VARS.base.fd")); err != nil {
					return fail(err)
				}
			}
		}
	}
	d.yaml["name"], d.yaml["base"], d.yaml["sha256"] = name, "base.raw", sum
	if o.Compress {
		d.yaml["format"], d.yaml["base"], d.yaml["raw_size"] = config.FormatRawSquashfs, SquashRawFile, d.total
	} else {
		d.yaml["format"] = "raw"
		delete(d.yaml, "raw_size")
	}
	b, err := yaml.Marshal(d.yaml)
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "image.yaml"), b, 0o644); err != nil {
		return fail(err)
	}
	return newDir, nil
}
