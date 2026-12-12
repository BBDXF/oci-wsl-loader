// Package payload builds omloader-payload.cpio.gz: the omloader-specific overlay (binary, units, scripts,
// autologin, banner; everything under build/payload/rootfs) that is applied identically on both bases:
//   - omloader-mini.iso: GRUB appends it as an extra initrd, stage 1 copies /omloader-payload/root into the new root;
//     without it stage 1 reads <data>/omloader/inject/omloader-payload.cpio.gz itself.
//   - Debian live (live-boot): GRUB appends it as an extra initrd; scripts/live-bottom/zz-omloader copies it into the live root.
//
// Format: newc cpio (optionally gzip'd; GRUB passes it through, the kernel unpacks each initrd segment on its own).
// Only Debian is supported as third-party live.
package payload

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"omloader/internal/cpio"
)

//go:embed files/zz-omloader
var hook []byte

// liveOrder is Debian live-boot's scripts/live-bottom/ORDER (the Debian initrd has no
// such file; scripts/live runs run_scripts /scripts/live-bottom).
const liveOrder = "/scripts/live-bottom/zz-omloader \"$@\"\n[ -e /conf/param.conf ] && . /conf/param.conf\n"

// Dir is where the payload sits inside the initramfs; hook/stage 1 copy Dir/root/. into the new root.
const Dir = "omloader-payload"

// File is one archive member (Path relative to the initramfs root).
type File struct {
	Path string
	Mode uint32 // permission bits; ignored for symlinks
	Data []byte
	Link string // symlink target if non-empty
}

// HookFiles returns the Debian live-boot hook files.
func HookFiles() []File {
	return []File{
		{Path: "scripts/live-bottom/zz-omloader", Mode: 0o755, Data: hook},
		{Path: "scripts/live-bottom/ORDER", Mode: 0o644, Data: []byte(liveOrder)},
	}
}

// Tree reads dir recursively and returns its files/symlinks as live-root payload members
// (Dir/root/<relative path>), preserving modes and symlinks. An empty or missing tree is an error.
func Tree(dir string) ([]File, error) { return TreeAt(dir, "root") }

// TreeAt is Tree with the members placed under Dir/<sub>/ ("root": omloader files, copied over the base;
// "extra": add-on tools such as kexec + libs, copied without overwriting what the base already has).
func TreeAt(dir, sub string) ([]File, error) {
	var out []File
	root := Dir + "/" + sub + "/"
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out = append(out, File{Path: root + rel, Link: l})
			return nil
		}
		if d.IsDir() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, File{Path: root + rel, Mode: uint32(st.Mode().Perm()), Data: b})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("payload tree %s: %w", dir, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("payload tree %s is empty", dir)
	}
	return out, nil
}

// Build returns the newc archive: hook + the rootfs tree + the omloader binary (usr/local/bin/omloader)
// + extra members (e.g. from Tree of an --add directory). Gzip-compressed when gz.
func Build(rootfs string, bin []byte, gz bool, extra ...File) ([]byte, error) {
	if len(bin) == 0 {
		return nil, fmt.Errorf("empty omloader binary")
	}
	t, err := Tree(rootfs)
	if err != nil {
		return nil, err
	}
	all := append(HookFiles(), t...)
	all = append(all, File{Path: Dir + "/root/usr/local/bin/omloader", Mode: 0o755, Data: bin})
	all = append(all, extra...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Path < all[j].Path })
	w := cpio.New()
	for _, f := range all {
		if f.Link != "" {
			w.Symlink(f.Path, f.Link)
		} else {
			w.File(f.Path, f.Mode, f.Data)
		}
	}
	if gz {
		return w.Gzip()
	}
	return w.Bytes(), nil
}
