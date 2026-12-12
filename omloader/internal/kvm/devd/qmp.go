package devd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// QMP is the command surface the daemon needs (implemented by Client and by the dry-run recorder).
type QMP interface {
	Execute(cmd string, args any) (json.RawMessage, error)
	WaitDeleted(id string, timeout time.Duration) bool
	Close() error
}

// Client is a minimal synchronous QMP client. QEMU serves ONE QMP client per chardev at a time, so devd
// uses short sessions (dial, run a batch, Close) and never holds the socket between batches.
type Client struct {
	c      net.Conn
	r      *bufio.Reader
	mu     sync.Mutex
	events []Event
}

// Event is an asynchronous QMP event.
type Event struct {
	Name string
	Data map[string]any
}

// QMPError is a QMP error reply.
type QMPError struct{ Class, Desc string }

func (e *QMPError) Error() string { return "qmp " + e.Class + ": " + e.Desc }

// NewClient performs the greeting and qmp_capabilities handshake on an established connection.
func NewClient(c net.Conn) (*Client, error) {
	cl := &Client{c: c, r: bufio.NewReader(c)}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := cl.readLine(); err != nil { // greeting
		c.Close()
		return nil, fmt.Errorf("qmp greeting: %w", err)
	}
	if _, err := cl.Execute("qmp_capabilities", nil); err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return cl, nil
}

// Dial connects to a QMP unix socket.
func Dial(path string) (*Client, error) {
	c, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return NewClient(c)
}

func (c *Client) readLine() (map[string]json.RawMessage, error) {
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return nil, fmt.Errorf("qmp: bad json %q: %w", strings.TrimSpace(string(line)), err)
	}
	return m, nil
}

// Execute runs one command and returns the "return" payload.
func (c *Client) Execute(cmd string, args any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	req := map[string]any{"execute": cmd}
	if args != nil {
		req["arguments"] = args
	}
	b, _ := json.Marshal(req)
	c.c.SetDeadline(time.Now().Add(15 * time.Second))
	defer c.c.SetDeadline(time.Time{})
	if _, err := c.c.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	for {
		m, err := c.readLine()
		if err != nil {
			return nil, err
		}
		if raw, ok := m["event"]; ok {
			ev := Event{}
			json.Unmarshal(raw, &ev.Name)
			if d, ok := m["data"]; ok {
				json.Unmarshal(d, &ev.Data)
			}
			c.events = append(c.events, ev)
			continue
		}
		if raw, ok := m["error"]; ok {
			var e struct{ Class, Desc string }
			json.Unmarshal(raw, &e)
			return nil, &QMPError{e.Class, e.Desc}
		}
		if raw, ok := m["return"]; ok {
			return raw, nil
		}
	}
}

// WaitDeleted waits for DEVICE_DELETED of id (already queued or arriving within timeout).
func (c *Client) WaitDeleted(id string, timeout time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	end := time.Now().Add(timeout)
	for {
		for i, e := range c.events {
			if e.Name == "DEVICE_DELETED" && e.Data["device"] == id {
				c.events = append(c.events[:i], c.events[i+1:]...)
				return true
			}
		}
		left := time.Until(end)
		if left <= 0 {
			return false
		}
		c.c.SetReadDeadline(time.Now().Add(left))
		m, err := c.readLine()
		c.c.SetReadDeadline(time.Time{})
		if err != nil {
			return false
		}
		if raw, ok := m["event"]; ok {
			ev := Event{}
			json.Unmarshal(raw, &ev.Name)
			if d, ok := m["data"]; ok {
				json.Unmarshal(d, &ev.Data)
			}
			c.events = append(c.events, ev)
		}
	}
}

func (c *Client) Close() error { return c.c.Close() }

// ---- the commands devd uses ----

// PlaceholderID is the QOM/qdev id of the usb-host placeholder of a path.
func PlaceholderID(path string) string { return "omh-" + path }

// DeviceAdd creates a usb-host placeholder filtered by host bus + exact hostport string on guest bus
// port n of the xHCI `xhciID` (bus "<id>.0"). hostbus is a number, hostport and port are strings (as libvirt sends them).
func DeviceAdd(q QMP, xhciID, path string, guestPort int) error {
	bus, port, ok := HostPort(path)
	if !ok {
		return fmt.Errorf("bad usb path %q", path)
	}
	_, err := q.Execute("device_add", map[string]any{
		"driver": "usb-host", "id": PlaceholderID(path), "bus": xhciID + ".0",
		"port": fmt.Sprint(guestPort), "hostbus": bus, "hostport": port,
	})
	return err
}

// DeviceDel removes a placeholder.
func DeviceDel(q QMP, path string) error {
	_, err := q.Execute("device_del", map[string]any{"id": PlaceholderID(path)})
	return err
}

// ObjectAddEvdev creates an input-linux object (grab_all so composite nodes toggle together).
func ObjectAddEvdev(q QMP, id, evdevPath string) error {
	_, err := q.Execute("object-add", map[string]any{
		"qom-type": "input-linux", "id": id, "evdev": evdevPath, "grab_all": true, "repeat": true,
	})
	return err
}

// ObjectDel removes a QOM object.
func ObjectDel(q QMP, id string) error {
	_, err := q.Execute("object-del", map[string]any{"id": id})
	return err
}

// InfoUSB runs the HMP `info usb` through QMP.
func InfoUSB(q QMP) ([]USBInfo, error) {
	raw, err := q.Execute("human-monitor-command", map[string]any{"command-line": "info usb"})
	if err != nil {
		return nil, err
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return ParseInfoUSB(s), nil
}

// USBInfo is one line of `info usb`: "  Device 0.2, Port 1, Speed 480 Mb/s, Product X, ID: omh-1-6.1".
type USBInfo struct {
	Port    string `json:"port"`
	Speed   string `json:"speed"`
	Product string `json:"product"`
	ID      string `json:"id"`
}

// ParseInfoUSB parses `info usb` output.
func ParseInfoUSB(s string) []USBInfo {
	var out []USBInfo
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "Device ") {
			continue
		}
		var u USBInfo
		for _, f := range strings.Split(l, ", ") {
			switch {
			case strings.HasPrefix(f, "Port "):
				u.Port = strings.TrimPrefix(f, "Port ")
			case strings.HasPrefix(f, "Speed "):
				u.Speed = strings.TrimPrefix(f, "Speed ")
			case strings.HasPrefix(f, "Product "):
				u.Product = strings.TrimPrefix(f, "Product ")
			case strings.HasPrefix(f, "ID: "):
				u.ID = strings.TrimPrefix(f, "ID: ")
			}
		}
		out = append(out, u)
	}
	return out
}

// Recorder is the dry-run QMP: records the commands instead of sending them.
type Recorder struct {
	Cmds []string
	Out  func(string)
}

func (r *Recorder) Execute(cmd string, args any) (json.RawMessage, error) {
	m := map[string]any{"execute": cmd}
	if args != nil {
		m["arguments"] = args
	}
	b, _ := json.Marshal(m)
	r.Cmds = append(r.Cmds, string(b))
	if r.Out != nil {
		r.Out(string(b))
	}
	if cmd == "human-monitor-command" {
		return json.RawMessage(`""`), nil
	}
	return json.RawMessage(`{}`), nil
}
func (r *Recorder) WaitDeleted(string, time.Duration) bool { return true }
func (r *Recorder) Close() error                           { return nil }
