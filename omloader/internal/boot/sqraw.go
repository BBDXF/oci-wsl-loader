package boot

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"omloader/internal/config"
	"omloader/internal/snapmgr"
)

// raw-squashfs: an lxd-vm base stored as <dir>/base.raw.sqfs, a zstd squashfs holding exactly one file base.raw (the disk image).
// exFAT has no sparse files, so a raw base occupies its full virtual size there; the squashfs keeps only the data (zeros are free).
// The loader mounts it read-only (loop) and uses the inner base.raw as the dm-snapshot origin (loop -r on top).
const (
	SquashRawName = "base.raw"
	SquashRawFile = "base.raw.sqfs"
	// SquashBlock: 256 KiB blocks (compression ratio vs. random-read amplification: a 4 KiB guest read decompresses one block;
	// 128K would be ~equal in latency but ~2-4% larger; 1M compresses a bit better but reads 4x more per miss).
	SquashBlock = "256K"
	// SquashLevel: zstd level 12 (writing is one-off and offline; decompression speed is nearly level independent).
	SquashLevel = "12"
)

// SquashFlags are the common mksquashfs flags for raw-squashfs bases.
func SquashFlags() []string {
	return []string{"-noappend", "-quiet", "-no-progress", "-no-xattrs", "-comp", "zstd", "-Xcompression-level", SquashLevel, "-b", SquashBlock}
}

// SquashFileArgs packs the single file src (must be named base.raw) into out.
func SquashFileArgs(src, out string) []string { return append([]string{src, out}, SquashFlags()...) }

// SquashTarArgs packs a tar stream on stdin into out.
func SquashTarArgs(out string) []string { return append([]string{"-", out, "-tar"}, SquashFlags()...) }

// IsRawSquashfs reports whether the image uses the compressed raw base.
func IsRawSquashfs(img *config.Image) bool {
	return img != nil && img.Format == config.FormatRawSquashfs
}

// MountSquashBase attaches sqfs read-only (loop) and mounts it on mnt; returns the inner base.raw path and an undo func
// (umount + detach + rmdir; best effort, safe to call once).
func MountSquashBase(r Runner, sqfs, mnt string, dry bool) (string, func(), error) {
	if !dry {
		if err := os.MkdirAll(mnt, 0o755); err != nil {
			return "", func() {}, err
		}
	}
	out, err := r.Run("losetup", "-r", "-f", "--show", sqfs)
	if err != nil {
		return "", func() {}, fmt.Errorf("attaching %s: %w", sqfs, err)
	}
	lo := firstLine(out)
	undo := func() {
		r.Run("umount", mnt)
		r.Run("losetup", "-d", lo)
		if !dry {
			os.Remove(mnt)
		}
	}
	if _, err := r.Run("mount", "-t", "squashfs", "-o", "ro", lo, mnt); err != nil {
		undo()
		return "", func() {}, fmt.Errorf("mounting %s: %w (the loader kernel needs squashfs)", sqfs, err)
	}
	return filepath.Join(mnt, SquashRawName), undo, nil
}

// squashMountDir is where the loader mounts the compressed base of an image.
func squashMountDir(image string) string { return filepath.Join("/run/omloader", "base-"+image) }

// PackStream writes size bytes from src as the single file base.raw of a new squashfs out (tar stream into mksquashfs).
func PackStream(r Runner, src io.Reader, size int64, out string) error {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: SquashRawName, Mode: 0o644, Size: size, Format: tar.FormatPAX})
		if err == nil {
			_, err = io.CopyN(tw, src, size)
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	_, err := runStdin(r, pr, "mksquashfs", SquashTarArgs(out)...)
	pr.CloseWithError(err)
	return err
}

// CompressNeed estimates the bytes the squashfs of a raw disk will take: hint (compressed/raw of an earlier base) or 50%.
func CompressNeed(raw int64, hint float64) uint64 {
	if hint <= 0 || hint > 1 {
		hint = 0.5
	}
	return uint64(float64(raw)*hint) + 64<<20
}

// checkFreeFor refuses when the filesystem holding dir has less than need bytes free (fn nil = real statfs;
// when the filesystem cannot be determined it does not block). what names the output, hint the way out ("" = none).
func checkFreeFor(dir string, need uint64, fn snapmgr.StatfsFunc, what, hint string) error {
	if fn == nil {
		fn = snapmgr.RealStatfs
	}
	_, free, err := fn(dir)
	if err != nil || free >= need {
		return nil
	}
	msg := fmt.Sprintf("not enough space on %s for %s: %.0f MiB needed, %.0f MiB free", dir, what, float64(need)/1048576, float64(free)/1048576)
	if hint != "" {
		msg += "; " + hint
	}
	return errors.New(msg)
}

// verifyPacked fails (and removes out) when the result is not smaller than the raw size; returns the ratio.
func verifyPacked(out string, raw int64) (float64, error) {
	st, err := os.Stat(out)
	if err != nil {
		return 0, err
	}
	if st.Size() >= raw {
		os.Remove(out)
		return 1, fmt.Errorf("compression gained nothing (%d >= %d bytes); keep the raw image", st.Size(), raw)
	}
	return float64(st.Size()) / float64(raw), nil
}

// CompressOptions for CompressImage.
type CompressOptions struct {
	ImagesRoot, Image string
	SnapRoot          string // when set, tree.json of the image gets the new base_sha256
	Statfs            snapmgr.StatfsFunc
	KeepRaw           bool // keep base.raw after success (default: removed)
	Log               io.Writer
}

// CompressImage converts a raw lxd-vm image in place to format raw-squashfs: base.raw -> base.raw.sqfs, image.yaml updated
// (format, base, raw_size, sha256 of the .sqfs file), then base.raw is removed. The image must not be in use; snapshots stay valid
// (the disk content is identical). Returns compressed/raw ratio.
func CompressImage(r Runner, o CompressOptions) (float64, error) {
	dir := filepath.Join(o.ImagesRoot, o.Image)
	yp := filepath.Join(dir, "image.yaml")
	yb, err := os.ReadFile(yp)
	if err != nil {
		return 0, err
	}
	var y map[string]any
	if err := yaml.Unmarshal(yb, &y); err != nil {
		return 0, err
	}
	if y["type"] != "lxd-vm" {
		return 0, fmt.Errorf("image %s is not an lxd-vm image", o.Image)
	}
	if f, _ := y["format"].(string); f == config.FormatRawSquashfs {
		return 0, fmt.Errorf("image %s is already raw-squashfs", o.Image)
	}
	b, _ := y["base"].(string)
	if b == "" || strings.Contains(b, "/") || strings.Contains(b, "://") {
		return 0, fmt.Errorf("image %s: base %q is not a plain file name in the image directory", o.Image, b)
	}
	src := filepath.Join(dir, b)
	st, err := os.Stat(src)
	if err != nil {
		return 0, err
	}
	if b != SquashRawName {
		return 0, fmt.Errorf("image %s: base file must be named %s to compress (is %q)", o.Image, SquashRawName, b)
	}
	out := filepath.Join(dir, SquashRawFile)
	if err := checkFreeFor(dir, CompressNeed(st.Size(), 0), o.Statfs, "the compressed base (estimated)", ""); err != nil {
		return 0, err
	}
	tmp := out + ".new"
	os.Remove(tmp)
	if _, err := r.Run("mksquashfs", SquashFileArgs(src, tmp)...); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	ratio, err := verifyPacked(tmp, st.Size())
	if err != nil {
		return 0, err
	}
	sum, err := sha256Hex(tmp)
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, out); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	y["format"], y["base"], y["raw_size"], y["sha256"] = config.FormatRawSquashfs, SquashRawFile, st.Size(), sum
	nb, err := yaml.Marshal(y)
	if err != nil {
		os.Remove(out)
		return 0, err
	}
	if err := os.WriteFile(yp+".new", nb, 0o644); err != nil {
		os.Remove(out)
		return 0, err
	}
	if err := os.Rename(yp+".new", yp); err != nil {
		os.Remove(out)
		return 0, err
	}
	if o.SnapRoot != "" {
		if t, err := loadTree(o.SnapRoot, o.Image); err == nil {
			t.BaseSHA256 = sum
			if err := t.Save(filepath.Join(o.SnapRoot, o.Image, "tree.json")); err != nil {
				return ratio, fmt.Errorf("updating tree.json base_sha256: %w (base_sha256 should be %s)", err, sum)
			}
		}
	}
	if !o.KeepRaw {
		os.Remove(src)
	}
	return ratio, nil
}
