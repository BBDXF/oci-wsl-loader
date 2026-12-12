package kvm

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"
)

// QMPEvent is an asynchronous QMP event ("SHUTDOWN", "POWERDOWN", "RESET", ...).
type QMPEvent struct {
	Name string
	Data json.RawMessage
}

// QMPConn is one QMP session.
type QMPConn interface {
	Execute(cmd string, args any) (json.RawMessage, error)
	Events() <-chan QMPEvent // closed when the connection ends
	Close() error
}

// QMPDialer opens a session (greeting read, capabilities negotiated).
type QMPDialer func(sock string) (QMPConn, error)

type qmpClient struct {
	c      net.Conn
	mu     sync.Mutex
	resp   chan qmpMsg
	events chan QMPEvent
}

type qmpMsg struct {
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Class, Desc string
	} `json:"error"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
	QMP   json.RawMessage `json:"QMP"`
}

// DialQMP connects to a QMP unix socket and negotiates capabilities.
func DialQMP(sock string) (QMPConn, error) {
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return nil, err
	}
	return newQMP(c)
}

func newQMP(c net.Conn) (QMPConn, error) {
	q := &qmpClient{c: c, resp: make(chan qmpMsg, 8), events: make(chan QMPEvent, 32)}
	br := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := br.ReadBytes('\n')
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("qmp greeting: %w", err)
	}
	var g qmpMsg
	if json.Unmarshal(line, &g) != nil || g.QMP == nil {
		c.Close()
		return nil, fmt.Errorf("qmp: unexpected greeting %q", line)
	}
	c.SetReadDeadline(time.Time{})
	go func() {
		defer close(q.events)
		defer close(q.resp)
		for {
			l, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var m qmpMsg
			if json.Unmarshal(l, &m) != nil {
				continue
			}
			if m.Event != "" {
				select {
				case q.events <- QMPEvent{m.Event, m.Data}:
				default: // slow consumer: drop (only shutdown-class events matter and they are rare)
				}
				continue
			}
			q.resp <- m
		}
	}()
	if _, err := q.Execute("qmp_capabilities", nil); err != nil {
		c.Close()
		return nil, err
	}
	return q, nil
}

func (q *qmpClient) Execute(cmd string, args any) (json.RawMessage, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	req := map[string]any{"execute": cmd}
	if args != nil {
		req["arguments"] = args
	}
	b, _ := json.Marshal(req)
	q.c.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := q.c.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	select {
	case m, ok := <-q.resp:
		if !ok {
			return nil, fmt.Errorf("qmp: connection closed during %s", cmd)
		}
		if m.Error != nil {
			return nil, fmt.Errorf("qmp %s: %s: %s", cmd, m.Error.Class, m.Error.Desc)
		}
		return m.Return, nil
	case <-time.After(10 * time.Second):
		return nil, fmt.Errorf("qmp %s: timeout", cmd)
	}
}

func (q *qmpClient) Events() <-chan QMPEvent { return q.events }
func (q *qmpClient) Close() error            { return q.c.Close() }
