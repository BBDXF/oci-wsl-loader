package snapmgr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ModeQcow2 is the snapshot mode for VM images on hosts without the device-mapper
// snapshot target (the stock WSL2 kernel): every node of the tree is one qcow2 file
// <root>/<image>/<node>.qcow2 whose backing file is its parent's file (the read-only
// base image for a top-level node). Freezing a snapshot keeps the file, the next live
// node is a fresh qcow2 on top of it; reverting deletes the live file and starts a new
// one on the chosen snapshot. QEMU opens the live file and follows the chain itself.
const ModeQcow2 = "qcow2-chain"

// QemuImg runs qemu-img (a variable so tests can stub it).
var QemuImg = func(args ...string) ([]byte, error) {
	cmd := exec.Command("qemu-img", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

// qcow2Path is the node's layer file.
func (s *Store) qcow2Path(n string) string { return filepath.Join(s.dir(), n+".qcow2") }

// fileFormat sniffs a disk image: qcow2 by its magic, anything else is raw.
func fileFormat(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return "raw"
	}
	defer f.Close()
	var m [4]byte
	if _, err := f.Read(m[:]); err == nil && string(m[:]) == "QFI\xfb" {
		return "qcow2"
	}
	return "raw"
}

// createQcow2Layer makes the node's empty qcow2 on top of its parent (or the base image).
// The backing path is stored relative to the layer's directory, so the whole /omloader
// tree can be moved or backed up and restored elsewhere.
func (s *Store) createQcow2Layer(n string) error {
	parent := s.Tree.Nodes[n].Parent
	var backing, bfmt string
	if parent == "" {
		if s.BaseFile == "" {
			return fmt.Errorf("base image file unknown; cannot create the qcow2 layer of %s", n)
		}
		backing, bfmt = s.BaseFile, fileFormat(s.BaseFile)
	} else {
		backing, bfmt = s.qcow2Path(parent), "qcow2"
		if _, err := os.Stat(backing); err != nil {
			return fmt.Errorf("parent layer of %s is missing: %w", n, err)
		}
	}
	rel, err := filepath.Rel(s.dir(), backing)
	if err != nil {
		rel = backing
	}
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return err
	}
	dst := s.qcow2Path(n)
	// qemu-img resolves a relative -b against the new file's directory, not the cwd
	args := []string{"create", "-f", "qcow2", "-b", rel, "-F", bfmt, dst}
	if parent == "" && s.DiskSize > 0 { // only the first layer can be larger; deeper layers inherit their parent's size
		if vs := baseVirtualSize(s.BaseFile); vs > 0 && s.DiskSize > vs {
			args = append(args, strconv.FormatInt(s.DiskSize, 10))
		}
	}
	out, err := QemuImg(args...)
	if err != nil {
		os.Remove(dst)
		return fmt.Errorf("qemu-img create %s: %v: %s", filepath.Base(dst), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// baseVirtualSize is the virtual size (bytes) of a disk image (0 when unknown).
func baseVirtualSize(p string) int64 {
	out, err := QemuImg("info", "--output=json", p)
	if err != nil {
		return 0
	}
	var v struct {
		Size int64 `json:"virtual-size"`
	}
	if json.Unmarshal(out, &v) != nil {
		return 0
	}
	return v.Size
}

// LiveFile is the qcow2 file QEMU opens for the live node (Mode qcow2-chain).
func (s *Store) LiveFile() (string, error) {
	if s.Mode != ModeQcow2 {
		return "", fmt.Errorf("LiveFile: %s is not a %s image", s.Image, ModeQcow2)
	}
	if s.Tree.Current == "" {
		return "", fmt.Errorf("no live layer yet")
	}
	return s.qcow2Path(s.Tree.Current), nil
}
