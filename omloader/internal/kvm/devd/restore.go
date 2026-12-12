package devd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Restore returns everything devd changed to the host. It acts ONLY on what the restore file records
// (written after QEMU existed), so it is a no-op when no VM session ever ran:
//
//  1. if QMP still answers: object-del of recorded input-linux objects (releases evdev grabs) and
//     device_del of recorded usb-host placeholders (QEMU re-attaches the kernel drivers);
//  2. for every recorded USB path, rebind interfaces that have no driver (write the interface name to
//     /sys/bus/usb/drivers_probe) — needed when QEMU was killed before it could re-attach;
//  3. remove the restore file.
//
// L2 calls `omloader devd restore --run-dir <dir>` from its cleanup/ExecStopPost-equivalent (after QEMU
// exits or crashes, and after SIGKILLed devd); it is idempotent.
func Restore(root, runDir string, out io.Writer) error {
	path := filepath.Join(runDir, RestoreFile)
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var rec restoreRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if QMPAlive(rec.QMP) {
		if q, err := Dial(rec.QMP); err == nil {
			for _, id := range rec.Evdev {
				ObjectDel(q, id)
			}
			for _, p := range rec.Placeholder {
				if DeviceDel(q, p) == nil {
					q.WaitDeleted(PlaceholderID(p), 2*time.Second)
				}
			}
			q.Close()
		}
	}
	reprobe(root, rec.Placeholder, out)
	os.Remove(path)
	return nil
}

func reprobe(root string, paths []string, out io.Writer) {
	t, err := Scan(root)
	if err != nil {
		return
	}
	probe := filepath.Join(root, "sys/bus/usb/drivers_probe")
	for _, p := range paths {
		d := t.Devices[p]
		if d == nil {
			continue
		}
		for _, i := range d.Ifaces {
			if _, err := os.Lstat(filepath.Join(d.dir, i.Name, "driver")); err == nil {
				continue
			}
			if err := os.WriteFile(probe, []byte(i.Name), 0o200); err == nil {
				fmt.Fprintf(out, "devd: reprobe %s\n", i.Name)
			}
		}
	}
}
