package kvm

import (
	"bufio"
	"net"
	"testing"
)

func TestQMPClientFakeServer(t *testing.T) {
	cl, sv := net.Pipe()
	go func() {
		w := bufio.NewWriter(sv)
		r := bufio.NewReader(sv)
		w.WriteString(`{"QMP":{"version":{}}}` + "\n")
		w.Flush()
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case contains(l, "qmp_capabilities"):
				w.WriteString(`{"return":{}}` + "\n")
			case contains(l, "system_powerdown"):
				w.WriteString(`{"event":"POWERDOWN","data":{}}` + "\n" + `{"return":{}}` + "\n")
			default:
				w.WriteString(`{"error":{"class":"CommandNotFound","desc":"nope"}}` + "\n")
			}
			w.Flush()
		}
	}()
	q, err := newQMP(cl)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if _, err := q.Execute("system_powerdown", nil); err != nil {
		t.Fatal(err)
	}
	if ev := <-q.Events(); ev.Name != "POWERDOWN" {
		t.Fatal(ev)
	}
	if _, err := q.Execute("bogus", nil); err == nil {
		t.Fatal("error reply must surface")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestIsPowerPress(t *testing.T) {
	b := make([]byte, 24)
	b[16], b[18], b[20] = 1, 116, 1
	if !IsPowerPress(b) {
		t.Fatal("press")
	}
	b[20] = 0
	if IsPowerPress(b) || IsPowerPress(b[:10]) {
		t.Fatal("release/short")
	}
}
