package devd

import (
	"fmt"
	"strings"
	"syscall"
)

// Uevent is a kernel uevent (NETLINK_KOBJECT_UEVENT group 1).
type Uevent struct {
	Action, DevPath, Subsystem, DevType string
	Env                                 map[string]string
}

// ParseUevent parses "add@/devices/..\0ACTION=add\0DEVPATH=..\0SUBSYSTEM=usb\0..." Messages that are not
// kernel uevents (libudev-framed "libudev\0" packets) return ok=false.
func ParseUevent(b []byte) (Uevent, bool) {
	parts := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	if len(parts) < 2 || !strings.Contains(parts[0], "@") {
		return Uevent{}, false
	}
	u := Uevent{Env: map[string]string{}}
	for _, p := range parts[1:] {
		if k, v, ok := strings.Cut(p, "="); ok {
			u.Env[k] = v
		}
	}
	u.Action, u.DevPath, u.Subsystem, u.DevType = u.Env["ACTION"], u.Env["DEVPATH"], u.Env["SUBSYSTEM"], u.Env["DEVTYPE"]
	return u, u.Action != ""
}

// Relevant: usb devices/interfaces and input nodes change the plan.
func (u Uevent) Relevant() bool {
	return u.Subsystem == "usb" || u.Subsystem == "input" || u.Subsystem == "block"
}

// ListenUevents opens a kernel-uevent netlink socket (pure Go, no cgo, no udev daemon needed) and
// forwards parsed events until stop is closed. It only *listens*; it never touches a device.
func ListenUevents(stop <-chan struct{}) (<-chan Uevent, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, syscall.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return nil, fmt.Errorf("uevent socket: %w", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1}); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("uevent bind: %w", err)
	}
	tv := syscall.Timeval{Sec: 1}
	syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
	ch := make(chan Uevent, 64)
	go func() {
		defer syscall.Close(fd)
		defer close(ch)
		buf := make([]byte, 16384)
		for {
			select {
			case <-stop:
				return
			default:
			}
			n, _, err := syscall.Recvfrom(fd, buf, 0)
			if err != nil {
				if err == syscall.EAGAIN || err == syscall.EINTR {
					continue
				}
				return
			}
			if u, ok := ParseUevent(buf[:n]); ok && u.Relevant() {
				select {
				case ch <- u:
				default: // full: the daemon rescans the whole tree anyway
				}
			}
		}
	}()
	return ch, nil
}
