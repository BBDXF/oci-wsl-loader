// Package devdcfg is the devd.json schema: written by the launcher (L2), read by `omloader devd` (L3).
// Types only (plus defaults/validation); no behaviour. Owner: L0 (frozen).
package devdcfg

import (
	"encoding/json"
	"fmt"
	"os"
)

type XHCI struct {
	ID string `json:"id"`
	P2 int    `json:"p2"`
	P3 int    `json:"p3"`
}

// Port is one named physical connector. HostPorts holds the USB2 and (if known) USB3 sysfs paths
// (e.g. ["1-6.1","2-8.1"]); GuestSlot is the fixed guest xHCI root port number.
type Port struct {
	Name      string   `json:"name"`
	HostPorts []string `json:"hostports"`
	GuestSlot int      `json:"guest_slot"`
	Optout    bool     `json:"optout,omitempty"`
}

// Ports: Policy "all" (default, Table ignored, Excludes honoured) or "table".
type Ports struct {
	Policy   string   `json:"policy"`
	Table    []Port   `json:"table,omitempty"`
	Excludes []string `json:"excludes,omitempty"` // policy "all": host port paths never to forward (per-machine opt-outs)
}

// HID.Mode is "window", "evdev" or "usb-host" (already resolved; never "auto").
type HID struct {
	Mode string `json:"mode"`
}

// Exclude are the permanent exclusions resolved by the launcher (block device names, not paths).
type Exclude struct {
	BootDevs  []string `json:"boot_devs,omitempty"`
	StoreDevs []string `json:"store_devs,omitempty"`
	EvdevKeep []string `json:"evdev_keep,omitempty"`
}

type Match struct {
	VID   string `json:"vid,omitempty"`
	PID   string `json:"pid,omitempty"`
	Class string `json:"class,omitempty"`
	Port  string `json:"port,omitempty"`
}

// Exception.Action: "host" (never forward) | "vm" (always forward).
type Exception struct {
	Match  Match  `json:"match"`
	Action string `json:"action"`
}

type Hotkeys struct {
	ForceStop string `json:"force_stop,omitempty"`
}

type Config struct {
	QMP        string      `json:"qmp"`
	XHCI       XHCI        `json:"xhci"`
	Ports      Ports       `json:"ports"`
	HID        HID         `json:"hid"`
	Exclude    Exclude     `json:"exclude"`
	Exceptions []Exception `json:"exceptions,omitempty"`
	Hotkeys    Hotkeys     `json:"hotkeys"`
}

// Defaults fills empty fields: xhci omxhci 15/15, policy all, hid window, force_stop hotkey.
func (c *Config) Defaults() {
	if c.XHCI.ID == "" {
		c.XHCI.ID = "omxhci"
	}
	if c.XHCI.P2 == 0 {
		c.XHCI.P2 = 15
	}
	if c.XHCI.P3 == 0 {
		c.XHCI.P3 = 15
	}
	if c.Ports.Policy == "" {
		c.Ports.Policy = "all"
	}
	if c.HID.Mode == "" {
		c.HID.Mode = "window"
	}
	if c.Hotkeys.ForceStop == "" {
		c.Hotkeys.ForceStop = "ctrl+alt+shift+f12"
	}
}

// Validate checks the (defaulted) config.
func (c *Config) Validate() error {
	if c.QMP == "" {
		return fmt.Errorf("devd.json: qmp socket path required")
	}
	if c.XHCI.P2 < 1 || c.XHCI.P2 > 15 || c.XHCI.P3 < 1 || c.XHCI.P3 > 15 {
		return fmt.Errorf("devd.json: xhci p2/p3 must be 1..15")
	}
	switch c.Ports.Policy {
	case "all", "table":
	default:
		return fmt.Errorf("devd.json: ports.policy %q (want all|table)", c.Ports.Policy)
	}
	if c.Ports.Policy == "table" && len(c.Ports.Table) == 0 {
		return fmt.Errorf("devd.json: ports.policy=table needs a non-empty table")
	}
	switch c.HID.Mode {
	case "window", "evdev", "usb-host":
	default:
		return fmt.Errorf("devd.json: hid.mode %q (want window|evdev|usb-host)", c.HID.Mode)
	}
	for _, e := range c.Exceptions {
		if e.Action != "host" && e.Action != "vm" {
			return fmt.Errorf("devd.json: exception action %q (want host|vm)", e.Action)
		}
	}
	return nil
}

// Load reads, defaults and validates a devd.json.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.Defaults()
	return &c, c.Validate()
}

// Save writes c as indented JSON (0644).
func Save(path string, c *Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
