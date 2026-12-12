package snapmgr

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"omloader/internal/snapshot"
)

// State sidecar of a snapshot node (kvm-vm, dm-snapshot mode): <root>/<image>/<node>.state/{OVMF_VARS.fd,tpm/}.
// tree.json is NOT changed. The state of a node is whatever QEMU read/wrote there while that node was live; a frozen
// node is never booted directly (booting a snapshot makes a child), so frozen state stays unchanged.
// The names mirror internal/kvm/contract.go (StateExt, NVRAMFile); a test in package kvm pins them (no import: cycle).
const (
	StateExt  = ".state"
	NVRAMFile = "OVMF_VARS.fd"
)

// ErrNoStateSource: neither an ancestor state nor a fallback file exists.
var ErrNoStateSource = errors.New("no NVRAM source (ancestor state or firmware vars template)")

// StateDirOf is <root>/<image>/<node>.state (node id or "<id>.cow").
func StateDirOf(root, image, node string) string {
	return filepath.Join(root, image, strings.TrimSuffix(node, ".cow")+StateExt)
}

// StateDir is the sidecar dir of node n.
func (s *Store) StateDir(n string) string { return StateDirOf(s.Root, s.Image, n) }

// RemoveState deletes the sidecar of node (no error when absent).
func RemoveState(root, image, node string) error {
	return os.RemoveAll(StateDirOf(root, image, node))
}

// NearestState returns the state dir of the nearest ancestor of node (excluding node) that has one ("" = none).
func NearestState(t *snapshot.Tree, root, image, node string) string {
	for _, a := range t.Ancestors(node) {
		d := StateDirOf(root, image, a)
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	return ""
}

// SeedState makes sure <node>.state exists and returns it. Absent: it is copied from the nearest ancestor's state, else
// the first existing file of fallbacks becomes OVMF_VARS.fd (images/<name>/firmware/OVMF_VARS.base.fd, then the distro
// template). Copies go to <dir>.tmp and are renamed into place (a crash never leaves a half-seeded dir).
func SeedState(t *snapshot.Tree, root, image, node string, fallbacks ...string) (dir string, created bool, err error) {
	dir = StateDirOf(root, image, node)
	if st, e := os.Stat(dir); e == nil && st.IsDir() {
		return dir, false, nil
	}
	tmp := dir + ".tmp"
	os.RemoveAll(tmp)
	if err = os.MkdirAll(tmp, 0o755); err != nil {
		return dir, false, err
	}
	done := false
	defer func() {
		if !done {
			os.RemoveAll(tmp)
		}
	}()
	if src := NearestState(t, root, image, node); src != "" {
		if err = copyTree(src, tmp); err != nil {
			return dir, false, err
		}
	} else {
		var from string
		for _, f := range fallbacks {
			if f == "" {
				continue
			}
			if st, e := os.Stat(f); e == nil && st.Mode().IsRegular() {
				from = f
				break
			}
		}
		if from == "" {
			return dir, false, ErrNoStateSource
		}
		if err = copyFile(from, filepath.Join(tmp, NVRAMFile)); err != nil {
			return dir, false, err
		}
	}
	if err = os.Rename(tmp, dir); err != nil {
		return dir, false, err
	}
	done = true
	return dir, true, nil
}

// ResolveState returns the state dir that describes node: its own, else the nearest ancestor's ("" = none).
func ResolveState(t *snapshot.Tree, root, image, node string) string {
	d := StateDirOf(root, image, node)
	if st, err := os.Stat(d); err == nil && st.IsDir() {
		return d
	}
	return NearestState(t, root, image, node)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// CopyFile copies src to dst via tmp+rename (exported for flatten).
func CopyFile(src, dst string) error { return copyFile(src, dst) }

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		switch {
		case fi.IsDir():
			return os.MkdirAll(t, 0o755)
		case fi.Mode().IsRegular():
			return copyFile(p, t)
		}
		return fmt.Errorf("%s: unsupported file type in state dir", p)
	})
}
