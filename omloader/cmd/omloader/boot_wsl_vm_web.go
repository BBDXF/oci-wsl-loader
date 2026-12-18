package main

import (
	"fmt"
	"io"

	"omloader/internal/novnc"
)

// The browser desktop of a VM: an embedded noVNC page that connects to QEMU's VNC websocket.
func init() {
	startWebUI = func(port, wsPort int, password string) (io.Closer, error) {
		return novnc.ServePassword(fmt.Sprintf("127.0.0.1:%d", port), wsPort, password)
	}
}
