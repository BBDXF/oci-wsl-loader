package main

import (
	"fmt"
	"io"

	"omloader/internal/novnc"
)

// The browser desktop of a VM: an embedded noVNC page that connects to QEMU's VNC websocket.
func init() {
	startWebUI = func(port, wsPort int) (io.Closer, error) {
		return novnc.Serve(fmt.Sprintf("127.0.0.1:%d", port), wsPort)
	}
}
