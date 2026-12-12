package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omloader/internal/config"
	"omloader/internal/kvm"
)

func TestParseDoctorAndAddon(t *testing.T) {
	d := parseDoctor("[ok  ] kvm            /dev/kvm\n[warn] ovmf           no VARS template\nhost: 8 threads\ndoctor: ok\n")
	if len(d) != 2 || d[1].Status != "warn" || d[1].Name != "ovmf" || d[1].Detail != "no VARS template" {
		t.Fatalf("%+v", d)
	}
	a := parseAddon("file:      /mnt/x/kvm.sqfs (310.0 MiB)\nstate:     attached\nglibc:     2.36 (host)\n")
	if !a.Attached || a.File != "/mnt/x/kvm.sqfs" || a.Size != "310.0 MiB" {
		t.Fatalf("%+v", a)
	}
	a = parseAddon("file:      not found\nstate:     detached\nproblem:   no add-on\n")
	if a.Attached || a.File != "" || a.Problem != "no add-on" {
		t.Fatalf("%+v", a)
	}
}

func TestKVMStatusViaFakeExec(t *testing.T) {
	var calls []string
	s := &realSvc{exec: func(ctx context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[1] == "doctor" {
			return []byte("[fail] kvm  no /dev/kvm\n"), os.ErrInvalid
		}
		return []byte("file: not found\nstate: detached\n"), nil
	}}
	st := s.KVMStatus()
	if len(st.Doctor) != 1 || st.Doctor[0].Status != "fail" || st.Err != "" || strings.Join(calls, "|") != "kvm addon status|kvm doctor" {
		t.Fatalf("%+v %v", st, calls)
	}
}

func TestMergePorts(t *testing.T) {
	ports := []portJSON{
		{ID: "1-1", Paths: []string{"1-1", "2-1"}, Device: "Boot stick"},
		{ID: "1-2", Paths: []string{"1-2", "2-2"}, Device: "Mouse"},
		{ID: "1-3", Paths: []string{"1-3"}},
	}
	var plan planJSON
	plan.Status.Ports = append(plan.Status.Ports, struct {
		ID        string   `json:"id"`
		State     string   `json:"state"`
		Reason    string   `json:"reason"`
		HostPorts []string `json:"hostports"`
	}{ID: "1-1", State: "excluded", Reason: "boot"})
	v := mergePorts(ports, plan, []config.KVMPortEntry{{Name: "front", HostPorts: []string{"1-2", "2-2"}, GuestSlot: 1}}, nil)
	if v.Rows[0].AllFwd || v.Rows[0].State != "excluded" || v.Rows[0].Reason != "boot" {
		t.Fatalf("boot stick: %+v", v.Rows[0])
	}
	if !v.Rows[1].AllFwd || !v.Rows[1].TableFwd || v.Rows[1].TableName != "front" {
		t.Fatalf("%+v", v.Rows[1])
	}
	if !v.Rows[2].AllFwd || v.Rows[2].TableFwd || v.Rows[2].State != "empty" {
		t.Fatalf("%+v", v.Rows[2])
	}
	// policy "all": an excluded path is an opt-out (row.OptOut, AllFwd off)
	v = mergePorts(ports, plan, nil, []string{"1-2", "2-2"})
	if !v.Rows[1].OptOut || v.Rows[1].AllFwd {
		t.Fatalf("excluded path: %+v", v.Rows[1])
	}
}

func TestWritePortTableKeepsFileAndIsAtomic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "boot.yaml")
	os.WriteFile(p, []byte("# my config\nboot:\n  timeout: 7  # keep\n"), 0o600)
	tbl := []config.KVMPortEntry{{Name: "front", HostPorts: []string{"1-6", "2-6"}, GuestSlot: 1}}
	if err := writePortConfig(p, "MID-1", "tables", tbl); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	for _, w := range []string{"# my config", "timeout: 7", "# keep", "MID-1", "front", "1-6"} {
		if !strings.Contains(string(b), w) {
			t.Fatalf("lost %q:\n%s", w, b)
		}
	}
	r, err := config.Load(p, "")
	if err != nil || len(r.Config.KVM.Ports.Tables["MID-1"]) != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if _, err := os.Stat(p + ".tmp"); err == nil {
		t.Fatal("tmp left behind")
	}
	// second machine + replace: other tables stay
	if err := writePortConfig(p, "MID-2", "tables", tbl); err != nil {
		t.Fatal(err)
	}
	if err := writePortConfig(p, "MID-1", "tables", nil); err != nil {
		t.Fatal(err)
	}
	r, err = config.Load(p, "")
	if err != nil || len(r.Config.KVM.Ports.Tables["MID-2"]) != 1 || len(r.Config.KVM.Ports.Tables["MID-1"]) != 0 {
		t.Fatalf("%v %+v", err, r.Config.KVM.Ports.Tables)
	}
	// new file
	n := filepath.Join(t.TempDir(), "new.yaml")
	if err := writePortConfig(n, "M", "tables", tbl); err != nil {
		t.Fatal(err)
	}
	// excludes round-trips under the same writer
	ex := filepath.Join(t.TempDir(), "ex.yaml")
	if err := writePortConfig(ex, "M1", "excludes", []string{"1-6", "2-8.1"}); err != nil {
		t.Fatal(err)
	}
	r, err = config.Load(ex, "")
	if err != nil || len(r.Config.KVM.Ports.Excludes["M1"]) != 2 || r.Config.KVM.Ports.Excludes["M1"][0] != "1-6" {
		t.Fatalf("%v %+v", err, r.Config.KVM.Ports.Excludes)
	}
}

func TestPortsLearnParsesLine(t *testing.T) {
	s := &realSvc{learnReader: func(ctx context.Context) io.Reader {
		return strings.NewReader(`{"connector":"1-6","paths":["1-6","2-6"],"pair":"peer","device":"Gadget","vidpid":"1:2","speed":"480"}` + "\n")
	}}
	ch, err := s.PortsLearn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-ch:
		if f.Connector != "1-6" || len(f.Paths) != 2 || f.Device != "Gadget" {
			t.Fatalf("%+v", f)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}
}

func TestKVMExitNote(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "win11")
	os.MkdirAll(dir, 0o755)
	// fallback: no result file -> rc + qemu.log tail
	os.WriteFile(filepath.Join(dir, "qemu.log"), []byte("a\nqemu: could not open disk\n"), 0o644)
	if s, warn := kvmExitNote("win11", 0, root); warn || !strings.Contains(s, "win11 stopped") {
		t.Fatal(s)
	}
	s, warn := kvmExitNote("win11", 1, root)
	if !warn || !strings.Contains(s, "rc=1") || !strings.HasSuffix(s, "could not open disk") {
		t.Fatal(s)
	}
	// the launcher's durable result file wins (run dir may be cleaned)
	os.WriteFile(filepath.Join(dir, "result"), []byte("ok\n"), 0o644)
	if s, warn := kvmExitNote("win11", 0, root); warn || !strings.Contains(s, "win11 stopped") {
		t.Fatal("result ok:", s)
	}
	os.WriteFile(filepath.Join(dir, "result"), []byte("fail rc=1: qemu: could not open disk\n"), 0o644)
	s, warn = kvmExitNote("win11", 0, root) // rc ignored when the result file exists
	if !warn || !strings.Contains(s, "win11 failed") || !strings.HasSuffix(s, "could not open disk") {
		t.Fatal("result fail:", s)
	}
	_ = kvm.RunRoot
}
