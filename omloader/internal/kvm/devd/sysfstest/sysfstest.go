// Package sysfstest builds fake sysfs trees (USB topology, block devices, /proc/mounts) for tests and
// for `omloader devd plan --sysfs`. It only writes below the given root.
package sysfstest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Tree is a fixture under Root.
type Tree struct {
	Root string
	dirs map[string]string // usb device name -> real dir
	pci  map[int]string
}

func New(root string) *Tree {
	return &Tree{Root: root, dirs: map[string]string{}, pci: map[int]string{}}
}

func (t *Tree) must(err error) {
	if err != nil {
		panic(err)
	}
}

func (t *Tree) write(dir, name, val string) {
	t.must(os.MkdirAll(dir, 0o755))
	t.must(os.WriteFile(filepath.Join(dir, name), []byte(val+"\n"), 0o644))
}

func (t *Tree) link(devName, dir string) {
	bd := filepath.Join(t.Root, "sys/bus/usb/devices")
	t.must(os.MkdirAll(bd, 0o755))
	rel, _ := filepath.Rel(bd, dir)
	t.must(os.Symlink(rel, filepath.Join(bd, devName)))
	t.dirs[devName] = dir
}

// RootHub adds usb<bus> below PCI controller `pci` with `speed` ("480", "5000") and nports ports.
func (t *Tree) RootHub(bus int, pci, speed string, nports int) {
	name := fmt.Sprintf("usb%d", bus)
	dir := filepath.Join(t.Root, "sys/devices/pci0000:00", pci, name)
	t.write(dir, "idVendor", "1d6b")
	t.write(dir, "idProduct", "0002")
	t.write(dir, "product", "xHCI Host Controller")
	t.write(dir, "bDeviceClass", "09")
	t.write(dir, "speed", speed)
	t.write(filepath.Join(dir, fmt.Sprintf("%d-0:1.0", bus)), "bInterfaceClass", "09")
	t.link(name, dir)
	t.Ports(name, nports)
}

func (t *Tree) intfDir(hub string) string {
	d := t.dirs[hub]
	if strings.HasPrefix(hub, "usb") {
		return filepath.Join(d, strings.TrimPrefix(hub, "usb")+"-0:1.0")
	}
	return filepath.Join(d, hub+":1.0")
}

// Ports creates n port directories under hub (device name, e.g. "usb1" or "1-6").
func (t *Tree) Ports(hub string, n int) {
	for i := 1; i <= n; i++ {
		t.write(filepath.Join(t.intfDir(hub), fmt.Sprintf("%s-port%d", hub, i)), "connect_type", "hotplug")
	}
}

// Peer links port path a (hub-relative via its path) to b: sysfs `peer` symlink on the port of a.
// hubA/numA identify the port; hubB/numB the target port.
func (t *Tree) Peer(hubA string, numA int, hubB string, numB int) {
	pa := filepath.Join(t.intfDir(hubA), fmt.Sprintf("%s-port%d", hubA, numA))
	target := fmt.Sprintf("../../../%s/%s-port%d", filepath.Base(t.intfDir(hubB)), hubB, numB)
	t.must(os.Symlink(target, filepath.Join(pa, "peer")))
}

// Dev describes a USB device.
type Dev struct {
	VID, PID, Product, Speed string
	Class                    string   // device class hex, default "00"
	Ifaces                   []string // interface classes, default {"ff"}
	Block                    string   // block device name below interface 0 (e.g. "sdb"); partition <name>1 is added
	Evdev                    []string // event nodes, one per HID interface in order
	Hub                      int      // >0: device is a hub with that many ports
}

// Device adds a device at path ("1-6.1", "1-4").
func (t *Tree) Device(path string, d Dev) {
	parent := ""
	if i := strings.LastIndex(path, "."); i >= 0 {
		parent = path[:i]
	} else {
		parent = "usb" + path[:strings.Index(path, "-")]
	}
	pdir, ok := t.dirs[parent]
	if !ok {
		panic("sysfstest: no parent " + parent + " for " + path)
	}
	dir := filepath.Join(pdir, path)
	if d.Class == "" {
		d.Class = "00"
	}
	if d.Hub > 0 {
		d.Class, d.Ifaces = "09", []string{"09"}
	}
	if len(d.Ifaces) == 0 {
		d.Ifaces = []string{"ff"}
	}
	t.write(dir, "idVendor", d.VID)
	t.write(dir, "idProduct", d.PID)
	t.write(dir, "product", d.Product)
	t.write(dir, "speed", d.Speed)
	t.write(dir, "bDeviceClass", d.Class)
	for i, c := range d.Ifaces {
		idir := filepath.Join(dir, fmt.Sprintf("%s:1.%d", path, i))
		t.write(idir, "bInterfaceClass", c)
		if c == "03" && i < len(d.Evdev) {
			t.must(os.MkdirAll(filepath.Join(idir, "0003:046D:C52B.0001/input/input5", d.Evdev[i]), 0o755))
		}
		if i == 0 && d.Block != "" {
			b := filepath.Join(idir, "host6/target6:0:0/6:0:0:0/block", d.Block)
			t.must(os.MkdirAll(filepath.Join(b, d.Block+"1"), 0o755))
			cb := filepath.Join(t.Root, "sys/class/block")
			t.must(os.MkdirAll(cb, 0o755))
			t.must(os.Symlink(b, filepath.Join(cb, d.Block)))
			t.must(os.Symlink(filepath.Join(b, d.Block+"1"), filepath.Join(cb, d.Block+"1")))
		}
	}
	t.link(path, dir)
	if d.Hub > 0 {
		t.Ports(path, d.Hub)
	}
}

// Remove deletes a device (and its subtree) from the fixture, as an unplug would.
func (t *Tree) Remove(path string) {
	t.must(os.RemoveAll(t.dirs[path]))
	t.must(os.Remove(filepath.Join(t.Root, "sys/bus/usb/devices", path)))
	for k := range t.dirs {
		if k == path || strings.HasPrefix(k, path+".") {
			delete(t.dirs, k)
		}
	}
}

// Mounts writes /proc/mounts.
func (t *Tree) Mounts(lines ...string) {
	t.write(filepath.Join(t.Root, "proc"), "mounts", strings.Join(lines, "\n"))
}

// NVMe adds a non-USB block device (e.g. "nvme0n1") under a PCI path.
func (t *Tree) NVMe(name string) {
	d := filepath.Join(t.Root, "sys/devices/pci0000:00/0000:00:1d.0/nvme", name)
	t.must(os.MkdirAll(d, 0o755))
	cb := filepath.Join(t.Root, "sys/class/block")
	t.must(os.MkdirAll(cb, 0o755))
	t.must(os.Symlink(d, filepath.Join(cb, name)))
}

// Loop adds loopN with a backing file.
func (t *Tree) Loop(name, backing string) {
	d := filepath.Join(t.Root, "sys/class/block", name)
	t.write(filepath.Join(d, "loop"), "backing_file", backing)
}

// Reference builds the standard test machine:
//
//	pci 0000:00:14.0: usb1 (HS, 10 ports) + usb2 (SS, 10 ports); peer links 1-6<->2-8 style:
//	  HS port 6 <-> SS port 8 (Realtek-like hub 1-6 / 2-8 with 4 ports each, ports paired via peer)
//	  1-6.1 composite keyboard (3 HID interfaces, 3 event nodes)
//	  1-6.2 mouse (pure HID), 1-6.3 empty, 1-6.4 empty
//	  1-4 boot stick (sdb, mass storage) with peer 2-9
//	  2-10 USB3 stick (sdc), 1-3 single-path device (no peer), 1-7 composite keyboard+card reader
func Reference(root string) *Tree {
	t := New(root)
	t.RootHub(1, "0000:00:14.0", "480", 10)
	t.RootHub(2, "0000:00:14.0", "5000", 10)
	t.Peer("usb1", 6, "usb2", 8)
	t.Peer("usb2", 8, "usb1", 6)
	t.Peer("usb1", 4, "usb2", 9)
	t.Peer("usb2", 9, "usb1", 4)
	t.Device("1-6", Dev{VID: "0bda", PID: "5411", Product: "USB2.1 Hub", Speed: "480", Hub: 4})
	t.Device("2-8", Dev{VID: "0bda", PID: "0411", Product: "USB3.0 Hub", Speed: "5000", Hub: 4})
	for i := 1; i <= 4; i++ {
		t.Peer("1-6", i, "2-8", i)
		t.Peer("2-8", i, "1-6", i)
	}
	t.Device("1-6.1", Dev{VID: "2225", PID: "3206", Product: "InduKey", Speed: "12", Ifaces: []string{"03", "03", "03"}, Evdev: []string{"event4", "event5", "event6"}})
	t.Device("1-6.2", Dev{VID: "046d", PID: "c52b", Product: "Unifying Receiver", Speed: "12", Ifaces: []string{"03"}, Evdev: []string{"event7"}})
	t.Device("1-4", Dev{VID: "0781", PID: "5581", Product: "Boot Stick", Speed: "480", Ifaces: []string{"08"}, Block: "sdb"})
	t.Device("2-10", Dev{VID: "154b", PID: "00ee", Product: "USB3 Stick", Speed: "5000", Ifaces: []string{"08"}, Block: "sdc"})
	t.Device("1-3", Dev{VID: "1234", PID: "0001", Product: "Gadget", Speed: "480"})
	t.Device("1-7", Dev{VID: "05e3", PID: "0723", Product: "KB+Reader", Speed: "480", Ifaces: []string{"03", "08"}, Evdev: []string{"event8"}})
	t.Mounts("/dev/sdb1 /run/live/medium vfat rw 0 0", "/dev/sdc1 /mnt/x exfat rw 0 0", "tmpfs /run tmpfs rw 0 0")
	return t
}
