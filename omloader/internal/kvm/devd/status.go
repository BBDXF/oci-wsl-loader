package devd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// File names inside the VM run dir (/run/omloader/kvm/<name>/).
const (
	StatusFile  = "devd-status.json"  // read by `devd status --json` and the TUI
	RestoreFile = "devd-restore.json" // what devd changed; used by `devd restore`
	LockFile    = "devd.lock"         // flock: one devd per VM
	StatusVer   = 1
)

// XHCIStatus is the guest controller budget.
type XHCIStatus struct {
	ID         string `json:"id"`
	P2         int    `json:"p2"`
	P3         int    `json:"p3"`
	PortsUsed  int    `json:"bus_ports_used"`
	PortsTotal int    `json:"bus_ports_total"`
}

// Status is the JSON document devd keeps up to date (schema v1; L4 depends on it).
//
//	ports[].state: empty|connected|excluded|optout|overflow
//	ports[].via:   usb-host|evdev|window (when a device is present)
//	ports[].reason: hub|boot|store|mounted|exception-host|optout|hid-window|hid-evdev|add-failed|...
type Status struct {
	Version  int         `json:"version"`
	Updated  time.Time   `json:"updated"`
	PID      int         `json:"pid"`
	DryRun   bool        `json:"dry_run,omitempty"`
	Policy   string      `json:"policy"`
	HIDMode  string      `json:"hid_mode"`
	XHCI     XHCIStatus  `json:"xhci"`
	Ports    []*PortPlan `json:"ports"`
	Evdev    []EvdevWant `json:"evdev,omitempty"`
	Attached []USBInfo   `json:"qemu_usb,omitempty"` // `info usb` as seen from QEMU
	Warnings []string    `json:"warnings,omitempty"`
	Notes    []string    `json:"notes,omitempty"`
}

// WriteJSON atomically writes v (tmp + rename, 0644).
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadStatus loads a status file.
func ReadStatus(runDir string) (*Status, error) {
	b, err := os.ReadFile(filepath.Join(runDir, StatusFile))
	if err != nil {
		return nil, err
	}
	var s Status
	return &s, json.Unmarshal(b, &s)
}
